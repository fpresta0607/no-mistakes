package steps

import (
	"fmt"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/scm"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// maxKnownFlakeSummaryRunes bounds the one-line record of a known-flake rerun,
// which becomes the round's fix summary.
const maxKnownFlakeSummaryRunes = 400

// knownFlakePlan is one failing check to re-run for the open flaky-test issue
// the CI fixer named for it.
type knownFlakePlan struct {
	check scm.Check
	issue string
}

// rerunKnownFlakes re-runs the failed checks of a fix round whose fixer
// concluded that no code change is warranted because every failure is a
// recorded flaky test, instead of parking them for a human to re-run by hand.
// It returns true when at least one rerun was requested and monitoring should
// resume to watch the new attempt, and a terminal outcome when the published
// branch head no longer matches the commit this run delivered.
//
// The fixer's claim is only a claim, so every part of it is checked before a
// single job is re-run, and the rerun happens at most once per check per head:
//
//   - every selected finding is a failing CI check (a merge conflict, a behind
//     base or a review-bot comment is not cleared by a rerun) and the fixer
//     named an issue for every one of those checks;
//   - the host can read issue state and says every named issue is open, and can
//     re-run checks, and ci.rerun_transient leaves each check budget (the same
//     per-check budget that pays for transient reruns);
//   - the check is still a terminal failure in the snapshot taken before the
//     round, and the published branch head is still the run's head.
//
// Any other answer declines, with one log line naming why, and the caller parks
// the findings exactly as it did before this policy existed. The budget spend
// and the issue record are persisted before the request, as for transient
// reruns, so a recovered run can neither re-run the check twice nor forget the
// issue it was re-run for.
func (s *CIStep) rerunKnownFlakes(sctx *pipeline.StepContext, host scm.Host, pr *scm.PR, targets ciFixTargets, snapshot []scm.Check, claims []ciKnownFlake, fixCompletedAt map[string]checkFreshness) (bool, *pipeline.StepOutcome) {
	if len(claims) == 0 {
		return false, nil
	}
	issueByCheck := make(map[string]string, len(claims))
	var named []string
	for _, claim := range claims {
		if _, dup := issueByCheck[claim.Check]; !dup {
			issueByCheck[claim.Check] = claim.Issue
		}
		named = append(named, claim.Issue)
	}
	declined := func(reason string) (bool, *pipeline.StepOutcome) {
		sctx.Log(fmt.Sprintf("not re-running the failing CI checks for the flaky-test issues the CI fixer named (%s): %s", strings.Join(named, ", "), reason))
		return false, nil
	}

	if len(targets.Checks) == 0 || targets.MergeConflict || targets.BehindBase {
		return declined("the selected findings are not all failing CI checks")
	}
	for _, finding := range targets.Findings.Items {
		if finding.Category != types.FindingCategoryCICheck {
			return declined("the selected findings are not all failing CI checks")
		}
	}
	for _, target := range targets.Checks {
		if _, ok := issueByCheck[target.Name]; !ok {
			return declined(fmt.Sprintf("it named no issue for the failing check %s", target.Name))
		}
	}

	limit := sctx.Config.CI.RerunTransient
	if limit <= 0 {
		return declined("ci.rerun_transient allows no reruns")
	}
	rerunner, ok := host.(scm.CheckRerunner)
	if !ok {
		return declined("the provider cannot re-run checks")
	}
	reader, ok := host.(scm.IssueStateReader)
	if !ok {
		return declined("the provider cannot read issue state")
	}
	checkedIssues := map[string]bool{}
	for _, target := range targets.Checks {
		issue := issueByCheck[target.Name]
		if checkedIssues[issue] {
			continue
		}
		checkedIssues[issue] = true
		open, err := reader.IssueOpen(sctx.Ctx, issue)
		if err != nil {
			return declined(fmt.Sprintf("issue %s could not be verified: %v", issue, err))
		}
		if !open {
			return declined(fmt.Sprintf("issue %s is not open", issue))
		}
	}

	head := sctx.Run.HeadSHA
	var plans []knownFlakePlan
	reserved := map[string]int{}
	for _, target := range targets.Checks {
		var failed *scm.Check
		for i := range snapshot {
			if checkMatchesTarget(snapshot[i], target) && checkFailedTerminally(snapshot[i]) {
				failed = &snapshot[i]
				break
			}
		}
		if failed == nil {
			return declined(fmt.Sprintf("%s is no longer a failing check", target.Name))
		}
		if _, already := s.transientReruns.knownFlakeAt(target.Name, head); already {
			return declined(fmt.Sprintf("%s was already re-run once for a flaky-test issue at this head", target.Name))
		}
		if s.transientReruns.remaining(target.Name, limit)-reserved[target.Name] <= 0 {
			return declined(fmt.Sprintf("the rerun budget for %s is spent", target.Name))
		}
		reserved[target.Name]++
		plans = append(plans, knownFlakePlan{check: *failed, issue: issueByCheck[target.Name]})
	}

	published, err := publishedBranchHead(sctx)
	if err != nil {
		return declined(fmt.Sprintf("the published branch head could not be verified: %v", err))
	}
	if published != head {
		sctx.Log(fmt.Sprintf("published branch head moved (expected %s, observed %s); not re-running checks", shortSHA(head), shortSHA(published)))
		return false, ciRerunHeadMismatchOutcome(head, published)
	}

	var rerun []scm.CheckTarget
	var records []string
	for _, plan := range plans {
		name := plan.check.Name
		used := s.transientReruns.spend(plan.check, snapshot, head)
		s.transientReruns.recordKnownFlake(name, plan.issue, head)
		if err := s.persistRerunBudget(sctx); err != nil {
			sctx.Log(fmt.Sprintf("warning: could not reserve the rerun budget for %s: %v", name, err))
			delete(s.transientReruns.knownFlakes, name)
			break
		}
		if err := rerunner.RerunCheck(sctx.Ctx, pr, plan.check); err != nil {
			sctx.Log(fmt.Sprintf("warning: could not re-run CI check %s for flaky-test issue %s: %v", name, plan.issue, err))
			delete(s.transientReruns.knownFlakes, name)
			if err := s.persistRerunBudget(sctx); err != nil {
				sctx.Log(fmt.Sprintf("warning: could not persist the rerun budget after the failed request for %s: %v", name, err))
			}
			continue
		}
		sctx.Log(fmt.Sprintf("re-running CI check %s once (%d/%d): the CI fixer named open flaky-test issue %s", name, used, limit, plan.issue))
		rerun = append(rerun, scm.CheckTarget{Name: name, ProviderID: plan.check.ProviderID})
		records = append(records, fmt.Sprintf("%s (flaky-test issue %s)", name, plan.issue))
	}
	if len(rerun) == 0 {
		return false, nil
	}

	s.lastFixedChecks = encodeLastFixedChecks(rerun, false, "")
	s.lastFixedCompletedAt = completionTimesForTargets(fixCompletedAt, rerun)
	summary := "re-ran failed CI checks once for open flaky-test issues: " + strings.Join(records, "; ")
	if runes := []rune(summary); len(runes) > maxKnownFlakeSummaryRunes {
		summary = string(runes[:maxKnownFlakeSummaryRunes]) + "..."
	}
	s.pendingFixSummary = summary
	return true, nil
}
