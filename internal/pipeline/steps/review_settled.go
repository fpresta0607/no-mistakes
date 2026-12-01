package steps

import (
	"fmt"

	"github.com/kunchenguid/no-mistakes/internal/pipeline"
)

// settledReviewFindings returns the findings a person declined at an earlier
// gate of this step whose code is unchanged at head (issue #499).
func settledReviewFindings(sctx *pipeline.StepContext, head string) ([]pipeline.SettledFinding, error) {
	if sctx.DB == nil || sctx.StepResultID == "" {
		return nil, nil
	}
	rounds, err := sctx.DB.GetRoundsByStep(sctx.StepResultID)
	if err != nil {
		return nil, fmt.Errorf("read earlier review rounds: %w", err)
	}
	return pipeline.SettledReviewFindings(sctx.Ctx, sctx.WorkDir, head, rounds), nil
}

// dropSettledFindings leaves out each report at head of a settled finding, so
// the round neither parks on it nor asks for the decision again.
func dropSettledFindings(sctx *pipeline.StepContext, head string, findings *Findings, settled []pipeline.SettledFinding) {
	kept, dropped := pipeline.WithoutSettledFindings(sctx.Ctx, sctx.WorkDir, head, findings.Items, settled)
	if len(dropped) == 0 {
		return
	}
	findings.Items = kept
	findings.Summary = filteredReviewSummary(kept)
	sctx.Log(pipeline.SettledFindingsMessage(dropped))
}
