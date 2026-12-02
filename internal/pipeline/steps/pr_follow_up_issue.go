package steps

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/scm"
)

// fileReviewFollowUpIssue files the run's review follow-ups, every review
// finding below error severity and every one outside a repair's change, as one
// issue, which the pull request links (issue #517). The issue belongs to the
// run that recorded the Review rounds, so a run files at most one, from every
// review round it recorded, however often the PR step runs and however often a
// retry carries that Review, and a run with no follow-ups files none.
//
// The issue publishes the reviewer's text, so it is filed only where the pull
// request body publishes that text too (pr.publish_intent). The follow-ups
// block nothing, so filing them never fails the step: a forge that cannot
// file issues, a create that fails, or a run record that cannot be read or
// written is logged, and the follow-ups stay in the pull request body and the
// run's record.
func fileReviewFollowUpIssue(sctx *pipeline.StepContext, host scm.Host, branch string, provider scm.Provider, bodyLimit int) {
	if !shouldPublishPRIntent(sctx) {
		return
	}
	issueRunID, err := pipeline.ReviewRoundsRunID(sctx.DB, sctx.Run.ID)
	if err != nil {
		sctx.Log(fmt.Sprintf("could not read the review follow-up issue (%v), so none is filed", err))
		return
	}
	url, err := sctx.DB.GetRunFollowUpIssueURL(issueRunID)
	if err != nil {
		sctx.Log(fmt.Sprintf("could not read the review follow-up issue (%v), so none is filed", err))
		return
	}
	if url != "" {
		return
	}
	followUps, err := pipeline.RunReviewFollowUps(sctx.DB, issueRunID)
	if err != nil {
		sctx.Log(fmt.Sprintf("could not read the review follow-ups (%v), so no follow-up issue is filed", err))
		return
	}
	if len(followUps) == 0 {
		return
	}
	creator, ok := host.(scm.IssueCreator)
	if !ok {
		sctx.Log(fmt.Sprintf("this forge cannot file issues, so the %d review follow-up(s) stay in the pull request body", len(followUps)))
		return
	}
	isClaimed, err := sctx.DB.ClaimRunFollowUpIssue(issueRunID)
	if err != nil {
		sctx.Log(fmt.Sprintf("could not claim the review follow-up issue (%v), so none is filed", err))
		return
	}
	if !isClaimed {
		sctx.Log("an earlier attempt of this run already claimed the review follow-up issue and recorded no URL, so none is filed again")
		return
	}
	flavor := prBodyFlavorFor(provider)
	var body strings.Builder
	fmt.Fprintf(&body, "The no-mistakes review of branch `%s` recorded these findings without blocking the pull request: findings below error severity, and findings outside a repair's change.\n\n", escapePRText(branch, flavor))
	for _, finding := range followUps {
		writeFindingLine(&body, finding, flavor)
	}
	issueBody := redactPRContent(prContent{Body: body.String()}, sctx.WorkDir, nmWorktreesRoot(), testEvidenceDir(sctx)).Body
	// A forge that names no limit for a pull request body still has one for an
	// issue: GitHub refuses a body over 65536 characters. So the issue is held to
	// the bound the pull request body is already held to.
	issueLimit := bodyLimit
	if issueLimit <= 0 {
		issueLimit = maxPullRequestBodyBytes
	}
	issueBody = scm.ClampPRBody(issueBody, issueLimit)
	url, err = creator.CreateIssue(sctx.Ctx, "Review follow-ups for "+branch, issueBody)
	if err != nil {
		sctx.Log(fmt.Sprintf("could not file the review follow-up issue (%v), so the follow-ups stay in the pull request body", err))
		return
	}
	sctx.Log(fmt.Sprintf("filed %d review follow-up(s) as %s", len(followUps), url))
	if err := sctx.DB.SetRunFollowUpIssueURL(issueRunID, url); err != nil {
		sctx.Log(fmt.Sprintf("could not record the review follow-up issue %s (%v), so the pull request body does not link it", url, err))
	}
}

// reviewFollowUpsSection tells the pull request reader where the run's
// review follow-ups are. Where the body publishes finding text it links the
// follow-up issue. Where it withholds that text it says how many the run kept
// and the command that reads them, with no finding text.
func reviewFollowUpsSection(sctx *pipeline.StepContext, shouldPublishValidationText bool) string {
	if shouldPublishValidationText {
		issueRunID, err := pipeline.ReviewRoundsRunID(sctx.DB, sctx.Run.ID)
		if err != nil {
			slog.Warn("failed to read the review follow-up issue for the pipeline summary", "error", err)
			return ""
		}
		url, err := sctx.DB.GetRunFollowUpIssueURL(issueRunID)
		if err != nil {
			slog.Warn("failed to read the review follow-up issue for the pipeline summary", "error", err)
			return ""
		}
		if url == "" {
			return ""
		}
		return "### Review follow-ups\n\nThe review's non-blocking findings are filed as one follow-up issue: " + url
	}
	followUps, err := pipeline.RunReviewFollowUps(sctx.DB, sctx.Run.ID)
	if err != nil {
		slog.Warn("failed to read the review follow-ups for the pipeline summary", "error", err)
		return ""
	}
	if len(followUps) == 0 {
		return ""
	}
	return fmt.Sprintf("### Review follow-ups\n\nThe review kept %d non-blocking note(s) in the run record. Read them with `no-mistakes axi logs --step review` on this branch.", len(followUps))
}
