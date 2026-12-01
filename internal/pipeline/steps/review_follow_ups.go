package steps

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// recordBelowErrorAsFollowUps moves every finding below error severity from
// Items to FollowUps. Only an error can park a run or hold back approval; a
// warning or note is on the round's record and is filed with the run's
// follow-up issue instead of asking for a decision of its own (issue #517).
//
// Nothing moves while a finding awaiting verification has not been named
// closed, the rule repairRoundScope.isFollowUp keeps too: any report may be
// that finding moved, reworded or reported where it still reaches, and taking
// it out of Items could clear that finding on silence
// (pipeline.resolveVerifiedFindingsJSON) and approve a round that says the
// repair did not close it.
func recordBelowErrorAsFollowUps(log func(string), findings *Findings, hasUnclosed bool) {
	if hasUnclosed {
		return
	}
	var kept []Finding
	var locations []string
	for _, finding := range findings.Items {
		if finding.Severity == types.FindingSeverityError {
			kept = append(kept, finding)
			continue
		}
		findings.FollowUps = append(findings.FollowUps, finding)
		locations = append(locations, fmt.Sprintf("%s:%d", sanitizePromptText(finding.File), finding.Line))
	}
	if len(locations) == 0 {
		return
	}
	findings.Items = kept
	findings.Summary = filteredReviewSummary(kept)
	log(fmt.Sprintf("recorded %d review follow-up(s) below error severity, not blocking: %s", len(locations), strings.Join(locations, ", ")))
}

// hasUnclosedFindingAwaitingVerification reports whether a finding a repair
// was sent to close is not named in closed. A review question is left to its
// answer, and an id with no finding in the step's three finding sets keeps its
// doubt.
func hasUnclosedFindingAwaitingVerification(sctx *pipeline.StepContext, closed []string) bool {
	questions := make(map[string]bool)
	for _, raw := range []string{sctx.PreviousFindings, sctx.DeferredFindings, sctx.CarriedFindings} {
		if raw == "" {
			continue
		}
		parsed, err := types.ParseFindingsJSON(raw)
		if err != nil {
			continue
		}
		for _, finding := range parsed.Items {
			if finding.Category == types.FindingCategoryReviewQuestion {
				questions[finding.ID] = true
			}
		}
	}
	for _, id := range sctx.PendingVerificationIDs {
		if !slices.Contains(closed, id) && !questions[id] {
			return true
		}
	}
	return false
}
