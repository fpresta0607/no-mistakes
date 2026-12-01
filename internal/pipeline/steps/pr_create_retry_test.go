package steps

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

const (
	ghDNSFailure     = "error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com"
	ghResetFailure   = `Post "https://api.github.com/graphql": read tcp 10.0.0.2:50000->140.82.112.6:443: read: connection reset by peer`
	ghGraphQLFailure = "GraphQL: Something went wrong while executing your query. Please include `ABCD:1234:5678` when reporting this issue."
)

var testPRCreateRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}

// prCreateFailureEnv makes the fake gh fail the first failures creates with
// message, and returns the file that counts the creates gh received.
func prCreateFailureEnv(t *testing.T, env []string, failures int, message string, lands bool) ([]string, string) {
	t.Helper()
	countPath := filepath.Join(t.TempDir(), "pr-create-count")
	env = append(env,
		"FAKE_CLI_PR_CREATE_COUNT_PATH="+countPath,
		"FAKE_CLI_PR_CREATE_FAILURES="+strconv.Itoa(failures),
		"FAKE_CLI_PR_CREATE_FAILURE="+message,
	)
	if lands {
		env = append(env, "FAKE_CLI_PR_CREATE_LANDS=1")
	}
	return env, countPath
}

func readPRCreateCount(t *testing.T, countPath string) int {
	t.Helper()
	raw, err := os.ReadFile(countPath)
	if err != nil {
		t.Fatal(err)
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return count
}

// A run whose push landed used to fail at the PR step on one passing
// api.github.com outage, and no route re-ran only that step (issue #291). The
// step now tries again, and a create whose answer was lost is found on the
// branch rather than opened a second time, so the run goes on to CI.
func TestPRStep_ConnectionErrorOnFirstCreateStillReachesCI(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		failure     string
		lands       bool
		wantCreates int
	}{
		{name: "forge unreachable", failure: ghDNSFailure, wantCreates: 2},
		{name: "answer lost after the pull request opened", failure: ghResetFailure, lands: true, wantCreates: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			database, p, run, repo, dir, statePath, env := setupCIGateReconcileTest(t)
			env, countPath := prCreateFailureEnv(t, env, 1, test.failure, test.lands)

			// Act
			gate := runPRStepToCIGate(t, database, p, run, repo, dir, env, &PRStep{createRetryDelays: testPRCreateRetryDelays})
			if err := os.WriteFile(statePath, []byte("MERGED\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			err := <-gate.done

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if got := readPRCreateCount(t, countPath); got != test.wantCreates {
				t.Fatalf("gh pr create ran %d times, want %d", got, test.wantCreates)
			}
			persisted, err := database.GetRun(run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if persisted.Status != types.RunCompleted || persisted.PRURL == nil || *persisted.PRURL != "https://github.com/test/repo/pull/42" {
				t.Fatalf("run status=%s PR=%v, want completed with pull/42", persisted.Status, deref(persisted.PRURL))
			}
			steps, err := database.GetStepsByRun(run.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range steps {
				if step.Status != types.StepStatusCompleted {
					t.Fatalf("step %s is %s, want completed", step.StepName, step.Status)
				}
			}
		})
	}
}

// Once the step's own retries are spent the run parks on a notice instead of
// failing: its head is already pushed and nothing about the change failed
// (issue #424).
func TestPRStep_ConnectionErrorRetriesAreBoundedThenPark(t *testing.T) {
	t.Parallel()
	// Arrange
	_, _, run, _, dir, _, env := setupCIGateReconcileTest(t)
	env, countPath := prCreateFailureEnv(t, env, 99, ghDNSFailure, false)
	sctx := newTestContextWithDBRecords(t, &mockAgent{name: "test"}, dir, run.BaseSHA, run.HeadSHA, config.Commands{})
	publishValidationTextForTest(sctx)
	sctx.Env = env

	// Act
	outcome, err := (&PRStep{createRetryDelays: testPRCreateRetryDelays}).Execute(sctx)

	// Assert
	if err != nil {
		t.Fatalf("Execute() error = %v, want a park", err)
	}
	if outcome == nil || !outcome.NeedsApproval || !pipeline.HasForgeUnavailable(outcome.Findings) || !strings.Contains(outcome.Findings, "error connecting to api.github.com") {
		t.Fatalf("Execute() outcome = %+v, want an approval park on pr-forge-unavailable naming gh's error", outcome)
	}
	if got, want := readPRCreateCount(t, countPath), len(testPRCreateRetryDelays)+1; got != want {
		t.Fatalf("gh pr create ran %d times, want %d", got, want)
	}
}

// gh auth status fails during an outage too, and that is not a missing login:
// the step parks, with or without --closes, instead of skipping publication or
// refusing the skip (issue #424).
func TestPRStep_AuthStatusOutageParksInsteadOfSkipping(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		refs []string
	}{
		{name: "without closes"},
		{name: "with closes", refs: []string{"42"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			dir, baseSHA, headSHA := setupGitRepo(t)
			sctx := newTestContextWithDBRecords(t, &mockAgent{name: "test"}, dir, baseSHA, headSHA, config.Commands{})
			sctx.Env = append(fakeCIGH(t, "OPEN", `[]`), "FAKE_CLI_AUTH_ERR="+ghDNSFailure)
			if test.refs != nil {
				if err := sctx.DB.UpdateRunClosingIssueRefs(sctx.Run.ID, test.refs); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			outcome, err := (&PRStep{}).Execute(sctx)

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v, want a park", err)
			}
			if outcome == nil || outcome.Skipped || !outcome.NeedsApproval || !pipeline.HasForgeUnavailable(outcome.Findings) || !strings.Contains(outcome.Findings, "error connecting to api.github.com") {
				t.Fatalf("Execute() outcome = %+v, want an approval park on pr-forge-unavailable naming gh's error", outcome)
			}
		})
	}
}

// A forge outage that outlasts the step's retries parks the PR step on a
// notice, and fix runs only that step again on the unchanged pushed head: the
// run's push binding is untouched and it goes on to CI (issue #424).
func TestPRStep_ForgeOutageAfterPushParksAndFixCreatesThePRAndReachesCI(t *testing.T) {
	t.Parallel()
	// Arrange
	database, p, run, repo, dir, statePath, env := setupCIGateReconcileTest(t)
	if err := database.UpdateRunPushBinding(run.ID, db.PushBinding{HeadSHA: run.HeadSHA, TargetKind: "upstream", TargetFingerprint: "fingerprint", Ref: "refs/heads/feature"}); err != nil {
		t.Fatal(err)
	}
	env, countPath := prCreateFailureEnv(t, env, len(testPRCreateRetryDelays)+1, ghGraphQLFailure, false)
	prParked := make(chan struct{}, 1)
	ciParked := make(chan struct{}, 1)
	emit := func(event ipc.Event) {
		if event.Type != ipc.EventStepCompleted || event.StepName == nil || event.Status == nil || *event.Status != string(types.StepStatusAwaitingApproval) {
			return
		}
		parked := ciParked
		if *event.StepName == types.StepPR {
			parked = prParked
		}
		select {
		case parked <- struct{}{}:
		default:
		}
	}
	exec := pipeline.NewExecutor(database, p, &config.Config{Agent: types.AgentClaude, CITimeout: 80 * time.Millisecond}, &mockAgent{name: "test"}, []pipeline.Step{
		reconcileEnvStep{step: &PRStep{createRetryDelays: testPRCreateRetryDelays}, env: env},
		reconcileEnvStep{step: &CIStep{pollIntervalOverride: 10 * time.Millisecond}, env: env},
	}, emit)
	exec.SetGateReconcileTimings(20*time.Millisecond, 5*time.Second)
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- exec.Execute(ctx, run, repo, dir)
	}()
	t.Cleanup(func() {
		cancel(pipeline.ErrDaemonShutdown)
		<-finished
	})

	// Act
	select {
	case <-prParked:
	case err := <-done:
		t.Fatalf("PR step did not park: Execute() returned %v", err)
	}
	parkedSteps, err := database.GetStepsByRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var parkedFindings string
	for _, step := range parkedSteps {
		if step.StepName == types.StepPR && step.FindingsJSON != nil {
			parkedFindings = *step.FindingsJSON
		}
	}
	approveErr := exec.Respond(types.StepPR, types.ActionApprove, nil)
	if err := exec.Respond(types.StepPR, types.ActionFix, []string{types.FindingIDPRForgeUnavailable}); err != nil {
		t.Fatalf("Respond(fix) error = %v", err)
	}
	select {
	case <-ciParked:
	case err := <-done:
		t.Fatalf("CI step did not park after the fix: Execute() returned %v", err)
	}
	if err := os.WriteFile(statePath, []byte("MERGED\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	executeErr := <-done

	// Assert
	if !pipeline.HasForgeUnavailable(parkedFindings) {
		t.Fatalf("parked PR findings = %q, want pr-forge-unavailable", parkedFindings)
	}
	if approveErr == nil {
		t.Fatal("Respond(approve) error = nil, want a refusal of approval over a forge outage")
	}
	if executeErr != nil {
		t.Fatalf("Execute() error = %v", executeErr)
	}
	if got, want := readPRCreateCount(t, countPath), len(testPRCreateRetryDelays)+2; got != want {
		t.Fatalf("gh pr create ran %d times, want %d", got, want)
	}
	persisted, err := database.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status != types.RunCompleted || persisted.PRURL == nil || *persisted.PRURL != "https://github.com/test/repo/pull/42" {
		t.Fatalf("run status=%s PR=%v, want completed with pull/42", persisted.Status, deref(persisted.PRURL))
	}
	if persisted.HeadSHA != run.HeadSHA {
		t.Fatalf("run head = %s, want unchanged %s", persisted.HeadSHA, run.HeadSHA)
	}
	if persisted.PushGeneration == nil || *persisted.PushGeneration != 1 || persisted.LastPushedSHA == nil || *persisted.LastPushedSHA != run.HeadSHA {
		t.Fatalf("push binding generation=%v last pushed=%v, want the one recorded push of %s", persisted.PushGeneration, deref(persisted.LastPushedSHA), run.HeadSHA)
	}
	steps, err := database.GetStepsByRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range steps {
		if (step.StepName == types.StepPR || step.StepName == types.StepCI) && step.Status != types.StepStatusCompleted {
			t.Fatalf("step %s is %s, want completed", step.StepName, step.Status)
		}
	}
}

// A pull request found on the branch after a failed create may be one the
// author opened in the meantime, not the run's own. Adopting it would report
// success without the run's body and attestation, so the step fails instead.
func TestPRStep_ConnectionErrorRefusesAFoundPRWithAnotherBody(t *testing.T) {
	t.Parallel()
	// Arrange
	_, _, run, _, dir, _, env := setupCIGateReconcileTest(t)
	env, countPath := prCreateFailureEnv(t, env, 1, ghResetFailure, true)
	env = append(env, "FAKE_CLI_PR_FOUND_BODY=Opened from the compare banner.")
	sctx := newTestContextWithDBRecords(t, &mockAgent{name: "test"}, dir, run.BaseSHA, run.HeadSHA, config.Commands{})
	publishValidationTextForTest(sctx)
	sctx.Env = env

	// Act
	outcome, err := (&PRStep{createRetryDelays: testPRCreateRetryDelays}).Execute(sctx)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "https://github.com/test/repo/pull/42") || !strings.Contains(err.Error(), "refusing to adopt") {
		t.Fatalf("Execute() = (%+v, %v), want a refusal naming pull/42", outcome, err)
	}
	if got := readPRCreateCount(t, countPath); got != 1 {
		t.Fatalf("gh pr create ran %d times, want 1", got)
	}
	persisted, err := sctx.DB.GetRun(sctx.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.PRURL != nil {
		t.Fatalf("persisted PR URL = %q, want none", *persisted.PRURL)
	}
}
