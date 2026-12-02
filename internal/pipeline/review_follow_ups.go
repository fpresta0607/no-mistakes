package pipeline

import (
	"fmt"
	"slices"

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

// HasUnclosedFindingAwaitingVerification reports whether a finding a repair
// was sent to close is not named in closed. A review question is left to its
// answer, and an id with no finding in the step's three finding sets keeps its
// doubt.
func HasUnclosedFindingAwaitingVerification(sctx *StepContext, closed []string) bool {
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

// recordCarriedBelowErrorAsFollowUpsJSON moves to the round's follow-ups each
// reviewer finding below error severity that the outstanding set carried in
// from an earlier round, and returns the moved ids. A round that did not name
// every finding awaiting verification closed keeps its warnings and notes
// blocking, since one may be that finding moved or reworded, and the
// append-only outstanding set carries them on. The caller moves them once a
// later round has named each such finding closed and none awaits
// verification, so they are follow-ups like that round's own (issue #517)
// rather than a gate on a warning alone. A review question, a pipeline notice,
// a person's own finding and a selected finding stay where they are, and a
// payload that cannot be read moves nothing.
func recordCarriedBelowErrorAsFollowUpsJSON(mergedRaw, carriedRaw string, selectedIDs []string) (string, []string) {
	if mergedRaw == "" || carriedRaw == "" {
		return mergedRaw, nil
	}
	merged, err := types.ParseFindingsJSON(mergedRaw)
	if err != nil {
		return mergedRaw, nil
	}
	carried, err := types.ParseFindingsJSON(carriedRaw)
	if err != nil {
		return mergedRaw, nil
	}
	kept := make([]types.Finding, 0, len(merged.Items))
	var moved []string
	for _, item := range merged.Items {
		isSameAsItem := func(other types.Finding) bool { return SameFinding(other, item) }
		isFollowUp := item.Severity != types.FindingSeverityError && item.Category == "" && item.Source != types.FindingSourceUser &&
			!IsReservedFindingID(item.ID) && !slices.Contains(selectedIDs, item.ID) && slices.ContainsFunc(carried.Items, isSameAsItem)
		if !isFollowUp {
			kept = append(kept, item)
			continue
		}
		moved = append(moved, item.ID)
		if !slices.ContainsFunc(merged.FollowUps, isSameAsItem) {
			merged.FollowUps = append(merged.FollowUps, item)
		}
	}
	if len(moved) == 0 {
		return mergedRaw, nil
	}
	merged.Items = kept
	encoded, err := types.MarshalFindingsJSON(merged)
	if err != nil {
		return mergedRaw, nil
	}
	return encoded, moved
}
