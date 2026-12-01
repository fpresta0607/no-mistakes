package pipeline

import (
	"fmt"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// ReviewRoundsRunID returns the run that recorded a run's Review rounds: the
// source run when a retry carried its Review step, the run itself otherwise.
// The follow-up issue is keyed on it, so a retry that carried Review reuses
// the issue its source run filed for those rounds.
func ReviewRoundsRunID(database *db.DB, runID string) (string, error) {
	steps, err := database.GetStepsByRun(runID)
	if err != nil {
		return "", fmt.Errorf("read the run's steps: %w", err)
	}
	for _, step := range steps {
		if step.StepName != types.StepReview || step.RoundsStepID() == step.ID {
			continue
		}
		source, err := database.GetStepResult(step.RoundsStepID())
		if err != nil {
			return "", fmt.Errorf("read the carried review step: %w", err)
		}
		if source == nil {
			return "", fmt.Errorf("the carried review step %s is gone", step.RoundsStepID())
		}
		return source.RunID, nil
	}
	return runID, nil
}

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
