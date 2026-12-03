package db

import (
	"context"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

// A fix response selecting only the repair-agent-budget notice keeps what the
// cut turn left and rechecks it in a fix round that, by design, records no
// selection on the round it answers (#418). The family ledger must count that
// operator decision rather than refuse every authored successor of the run.
func TestValidationFamilyCountsARepairCutRecheckAsManualSpending(t *testing.T) {
	for _, test := range []struct {
		name               string
		cutRoundFindings   string
		shouldAdmit        bool
		wantManualSpending int
	}{
		{
			name:               "recheck of a repair cut at its agent budget",
			cutRoundFindings:   `{"findings":[{"id":"F1","action":"auto-fix","description":"repair"},{"id":"repair-agent-budget","severity":"warning","action":"ask-user","description":"cut"}]}`,
			shouldAdmit:        true,
			wantManualSpending: 2,
		},
		{
			name:             "unselected fix round after an ordinary round",
			cutRoundFindings: `{"findings":[{"id":"F1","action":"auto-fix","description":"repair"}]}`,
			shouldAdmit:      false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: the issue's Review ledger - a user-selected initial round,
			// the fix round it started, and a second fix round with no selection
			// recorded on the round before it, which the operator then approved.
			database, proposal := admissionFixture(t)
			step := proposal.Snapshot.Steps[0]
			if _, err := database.sql.Exec(`DELETE FROM step_rounds WHERE step_result_id = ?`, step.ID); err != nil {
				t.Fatal(err)
			}
			initialFindings, selected := `{"findings":[{"id":"F1","action":"auto-fix","description":"repair"}]}`, `["F1"]`
			initial, err := database.InsertStepRound(step.ID, 1, "initial", &initialFindings, nil, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.SetStepRoundSelection(initial.ID, &selected, RoundSelectionSourceUser); err != nil {
				t.Fatal(err)
			}
			if _, err := database.InsertStepRound(step.ID, 2, "auto_fix", &test.cutRoundFindings, nil, 1); err != nil {
				t.Fatal(err)
			}
			recheck, err := database.InsertStepRound(step.ID, 3, "auto_fix", &initialFindings, nil, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.SetStepRoundDeclined(recheck.ID); err != nil {
				t.Fatal(err)
			}
			snapshot, err := database.ReadTerminalSnapshot(proposal.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			proposal.Snapshot, proposal.Request.SnapshotDigest = *snapshot, snapshot.Digest()

			// Act
			event, _, err := database.AcceptValidationAdmission(context.Background(), proposal)

			// Assert
			if !test.shouldAdmit {
				if err == nil || !strings.Contains(err.Error(), "has no provable automatic/manual selection") {
					t.Fatalf("admission of an unprovable fix round = %v, want the provable-selection refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("authored admission refused: %v", err)
			}
			family, err := database.ValidationFamily(event.ChildID)
			if err != nil {
				t.Fatal(err)
			}
			if spending := family.Spending[types.StepReview]; spending.Automatic != 0 || spending.Manual != test.wantManualSpending {
				t.Fatalf("family spending = %+v, want %d manual and no automatic", spending, test.wantManualSpending)
			}
		})
	}
}

// authoredFamilyOfThree admits two authored children in a row, so the original
// run and the first child are both frozen as predecessors, and returns the
// run IDs oldest first. With isStampedAtFreeze each predecessor already holds a
// terminal head stamp and source state when it is frozen, as a run whose custody
// was verified before its first admission does.
func authoredFamilyOfThree(t *testing.T, isStampedAtFreeze bool) (*DB, [3]string) {
	t.Helper()
	database, proposal := admissionFixture(t)
	freeze := func(admission *ValidationAdmission, predecessorID, candidate string) {
		if isStampedAtFreeze {
			if _, err := database.sql.Exec(`UPDATE runs SET terminal_head_verified_at = 1111, terminal_source_state = 'clean:frozen' WHERE id = ?`, predecessorID); err != nil {
				t.Fatal(err)
			}
		}
		snapshot, err := database.ReadTerminalSnapshot(predecessorID)
		if err != nil {
			t.Fatal(err)
		}
		admission.Snapshot = *snapshot
		admission.Request.PredecessorID, admission.Request.SnapshotDigest = predecessorID, snapshot.Digest()
		admission.Request.LaunchNonce = *snapshot.Run.LaunchNonce
		admission.Request.CandidateSHA = candidate
	}
	var ids [3]string
	ids[0] = proposal.Request.PredecessorID
	freeze(&proposal, ids[0], proposal.Request.CandidateSHA)
	first, _, err := database.AcceptValidationAdmission(context.Background(), proposal)
	if err != nil {
		t.Fatal(err)
	}
	ids[1] = first.ChildID
	if err := database.UpdateRunStatus(ids[1], types.RunCancelled); err != nil {
		t.Fatal(err)
	}
	second := proposal
	freeze(&second, ids[1], strings.Repeat("9", 40))
	secondEvent, _, err := database.AcceptValidationAdmission(context.Background(), second)
	if err != nil {
		t.Fatal(err)
	}
	ids[2] = secondEvent.ChildID
	if err := database.UpdateRunStatus(ids[2], types.RunCancelled); err != nil {
		t.Fatal(err)
	}
	return database, ids
}

func admitAuthoredSuccessor(t *testing.T, database *DB, predecessorID string) (*ValidationAdmission, error) {
	t.Helper()
	snapshot, err := database.ReadTerminalSnapshot(predecessorID)
	if err != nil {
		t.Fatal(err)
	}
	_, proposal := admissionFixture(t)
	proposal.Snapshot = *snapshot
	proposal.Request.PredecessorID, proposal.Request.SnapshotDigest = predecessorID, snapshot.Digest()
	proposal.Request.RepoID, proposal.Request.Branch = snapshot.Run.RepoID, snapshot.Run.Branch
	proposal.Request.LaunchNonce = *snapshot.Run.LaunchNonce
	proposal.Request.CandidateSHA = strings.Repeat("8", 40)
	event, _, err := database.AcceptValidationAdmission(context.Background(), proposal)
	return event, err
}

// Custody recovery (`axi sync --recover`) stamps terminal_head_verified_at and
// records terminal_source_state on a terminal run, and a run frozen as a
// predecessor can still be recovered afterwards. That is custody state, not
// validation history, so it must never make the family read as changed (#535).
func TestValidationFamilySurvivesCustodyRecoveryOfAFrozenPredecessor(t *testing.T) {
	for _, test := range []struct {
		name              string
		isStampedAtFreeze bool
		recover           func(t *testing.T, database *DB, run *Run)
	}{
		{
			name: "head verified and clean source observed",
			recover: func(t *testing.T, database *DB, run *Run) {
				isVerified, err := database.VerifyTerminalRunObservedCleanHead(run.ID, run.Status, run.HeadSHA, run.TerminalSourceState)
				if err != nil || !isVerified {
					t.Fatalf("verify clean head: verified=%v error=%v", isVerified, err)
				}
			},
		},
		{
			name:              "stamp already held at freeze is stamped again with a new source state",
			isStampedAtFreeze: true,
			recover: func(t *testing.T, database *DB, run *Run) {
				if err := database.RecordTerminalSourceState(run.ID, "clean:recovered"); err != nil {
					t.Fatal(err)
				}
				if err := database.UpdateRunStatusWithVerifiedHead(run.ID, run.Status, run.HeadSHA); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: a family whose original run and first child are frozen predecessors.
			database, ids := authoredFamilyOfThree(t, test.isStampedAtFreeze)
			recoverRun := func(id string) {
				run, err := database.GetRun(id)
				if err != nil {
					t.Fatal(err)
				}
				test.recover(t, database, run)
				if err := database.SetRunsCustodyReturned([]string{id}); err != nil {
					t.Fatal(err)
				}
			}

			// Act: recover both frozen predecessors.
			recoverRun(ids[0])
			recoverRun(ids[1])

			// Assert: the family still reads and still admits a successor.
			if _, err := database.ValidationFamily(ids[2]); err != nil {
				t.Fatalf("family after recovering frozen predecessors: %v", err)
			}
			third, err := admitAuthoredSuccessor(t, database, ids[2])
			if err != nil {
				t.Fatalf("successor refused after recovering frozen predecessors: %v", err)
			}
			recoverRun(ids[2])
			if _, err := database.ValidationFamily(third.ChildID); err != nil {
				t.Fatalf("family after recovering the newest predecessor: %v", err)
			}
		})
	}
}

func TestValidationFamilyStillPinsAFrozenPredecessorsHead(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(database *DB, run *Run) error
	}{
		{name: "head moved", mutate: func(database *DB, run *Run) error {
			return database.UpdateRunStatusWithHead(run.ID, run.Status, strings.Repeat("7", 40))
		}},
		{name: "head moved by a verified rewrite", mutate: func(database *DB, run *Run) error {
			return database.UpdateRunStatusWithVerifiedHead(run.ID, run.Status, strings.Repeat("7", 40))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			database, ids := authoredFamilyOfThree(t, false)
			run, err := database.GetRun(ids[0])
			if err != nil {
				t.Fatal(err)
			}

			// Act
			if err := test.mutate(database, run); err != nil {
				t.Fatal(err)
			}
			_, familyErr := database.ValidationFamily(ids[1])

			// Assert
			if familyErr == nil || !strings.Contains(familyErr.Error(), "immutable validation predecessor history changed") {
				t.Fatalf("family error = %v, want the immutable predecessor refusal", familyErr)
			}
		})
	}
}
