package pipeline

import (
	"fmt"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// RunReviewFollowUps returns the follow-ups every review round of a run
// recorded, each finding once: its review findings below error severity and,
// in a repair round, those outside the repair's change (issue #517).
func RunReviewFollowUps(database *db.DB, runID string) ([]types.Finding, error) {
	steps, err := database.GetStepsByRun(runID)
	if err != nil {
		return nil, fmt.Errorf("read the run's steps: %w", err)
	}
	var followUps []types.Finding
	for _, step := range steps {
		if step.StepName != types.StepReview {
			continue
		}
		rounds, err := database.GetRoundsByStep(step.RoundsStepID())
		if err != nil {
			return nil, fmt.Errorf("read the review rounds: %w", err)
		}
		for _, round := range rounds {
			if round.FindingsJSON == nil {
				continue
			}
			findings, err := types.ParseFindingsJSON(*round.FindingsJSON)
			if err != nil {
				return nil, fmt.Errorf("read review round %d: %w", round.Round, err)
			}
			for _, finding := range findings.FollowUps {
				isRecorded := false
				for _, recorded := range followUps {
					isRecorded = isRecorded || SameFinding(recorded, finding)
				}
				if !isRecorded {
					followUps = append(followUps, finding)
				}
			}
		}
	}
	return followUps, nil
}
