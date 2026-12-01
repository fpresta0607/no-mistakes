package steps

import (
	"fmt"

	"github.com/kunchenguid/no-mistakes/internal/pipeline"
)

// settledReviewFindings returns the findings a person declined at an earlier
// gate of this step whose code is unchanged at head (issue #499).
func settledReviewFindings(sctx *pipeline.StepContext, head string) ([]Finding, error) {
	if sctx.DB == nil || sctx.StepResultID == "" {
		return nil, nil
	}
	rounds, err := sctx.DB.GetRoundsByStep(sctx.StepResultID)
	if err != nil {
		return nil, fmt.Errorf("read earlier review rounds: %w", err)
	}
	return pipeline.SettledReviewFindings(sctx.Ctx, sctx.WorkDir, head, rounds), nil
}

// dropSettledFindings leaves out each report of a settled finding, so the
// round neither parks on it nor asks for the decision again.
func dropSettledFindings(log func(string), findings *Findings, settled []Finding) {
	kept, dropped := pipeline.WithoutSettledFindings(findings.Items, settled)
	if len(dropped) == 0 {
		return
	}
	findings.Items = kept
	findings.Summary = filteredReviewSummary(kept)
	log(pipeline.SettledFindingsMessage(dropped))
}
