package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

// An operator skip at the PR step's forge-outage park must hit the same --closes
// refusal every other path that would skip the PR step already hits: otherwise
// CI skips with no PR URL and the run completes with its closure never published.
func TestExecutor_SkipAtAParkedPRGateWithClosingIssueRefsFails(t *testing.T) {
	for _, refs := range [][]string{nil, {"95"}} {
		for _, entry := range []string{"live", "recovered"} {
			name := entry + "/no_refs"
			if refs != nil {
				name = entry + "/closes"
			}
			t.Run(name, func(t *testing.T) {
				database, p, run, repo := setupTest(t)
				if refs != nil {
					if err := database.UpdateRunClosingIssueRefs(run.ID, refs); err != nil {
						t.Fatal(err)
					}
				}
				findings := ForgeUnavailableOutcome(errors.New("connection refused")).Findings
				pr := newApprovalStep(types.StepPR, findings)
				exec := NewExecutor(database, p, nil, nil, []Step{pr}, nil)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				done := make(chan error, 1)
				if entry == "live" {
					go func() { done <- exec.Execute(ctx, run, repo, t.TempDir()) }()
				} else {
					if err := database.UpdateRunStatus(run.ID, types.RunRunning); err != nil {
						t.Fatal(err)
					}
					stepResult, err := database.InsertStepResult(run.ID, types.StepPR)
					if err != nil {
						t.Fatal(err)
					}
					if err := database.StartStep(stepResult.ID); err != nil {
						t.Fatal(err)
					}
					if err := database.SetStepFindings(stepResult.ID, findings); err != nil {
						t.Fatal(err)
					}
					if _, err := database.InsertStepRound(stepResult.ID, 1, "initial", &findings, nil, 25); err != nil {
						t.Fatal(err)
					}
					if err := database.UpdateStepStatusWithDuration(stepResult.ID, types.StepStatusAwaitingApproval, 25); err != nil {
						t.Fatal(err)
					}
					if err := database.SetRunAwaitingAgent(run.ID); err != nil {
						t.Fatal(err)
					}
					recovered, err := database.GetRun(run.ID)
					if err != nil {
						t.Fatal(err)
					}
					go func() { done <- exec.Resume(ctx, recovered, repo, t.TempDir()) }()
				}

				deadline := time.Now().Add(5 * time.Second)
				for {
					if err := exec.Respond(types.StepPR, types.ActionSkip, nil); err == nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("PR gate never accepted the skip")
					}
					time.Sleep(10 * time.Millisecond)
				}
				var err error
				select {
				case err = <-done:
				case <-time.After(10 * time.Second):
					t.Fatal("executor timed out")
				}

				steps, stepsErr := database.GetStepsByRun(run.ID)
				if stepsErr != nil || len(steps) != 1 {
					t.Fatalf("steps = %+v, err = %v", steps, stepsErr)
				}
				gotRun, runErr := database.GetRun(run.ID)
				if runErr != nil {
					t.Fatal(runErr)
				}
				if refs == nil {
					if steps[0].Status != types.StepStatusSkipped || gotRun.Status != types.RunCompleted {
						t.Fatalf("step = %s, run = %s, err = %v; want skipped and completed", steps[0].Status, gotRun.Status, err)
					}
					return
				}
				if steps[0].Status != types.StepStatusFailed || steps[0].Error == nil || !strings.Contains(*steps[0].Error, "--closes requires publishing a pull request") {
					t.Fatalf("step = %+v; want failed with the --closes refusal", steps[0])
				}
				if gotRun.Status != types.RunFailed {
					t.Fatalf("run status = %s, want %s (err = %v)", gotRun.Status, types.RunFailed, err)
				}
				if entry == "live" && (err == nil || !strings.Contains(err.Error(), "--closes requires publishing a pull request")) {
					t.Fatalf("err = %v; want --closes refusal", err)
				}
			})
		}
	}
}
