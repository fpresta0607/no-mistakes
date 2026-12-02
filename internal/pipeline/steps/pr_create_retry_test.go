package steps

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// fixRoundEnvStep runs its step with env, and with fixEnv on a fix round.
type fixRoundEnvStep struct {
	step   pipeline.Step
	env    []string
	fixEnv []string
}

func (s fixRoundEnvStep) Name() types.StepName { return s.step.Name() }
func (s fixRoundEnvStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	sctx.Env = s.env
	if sctx.Fixing {
		sctx.Env = s.fixEnv
	}
	return s.step.Execute(sctx)
}

// A fix sent while the forge still fails must park again. During an outage gh
// prints the same invalid-token entry from its auth status as for a bad login,
// so reading that failure as a missing login would skip the pull request and
// let the run complete without one (issue #424).
func TestPRStep_FixWhileTheForgeStillFailsParksAgain(t *testing.T) {
	t.Parallel()
	// Arrange
	database, p, run, repo, dir, _, env := setupCIGateReconcileTest(t)
	env, countPath := prCreateFailureEnv(t, env, len(testPRCreateRetryDelays)+1, ghGraphQLFailure, false)
	fixEnv := append(append([]string{}, env...), "FAKE_CLI_AUTH_ERR=The token in default is invalid.")
	prAwaiting := make(chan struct{}, 1)
	prFixReview := make(chan struct{}, 1)
	var mu sync.Mutex
	var prStatuses []string
	emit := func(event ipc.Event) {
		if event.Type != ipc.EventStepCompleted || event.StepName == nil || event.Status == nil || *event.StepName != types.StepPR {
			return
		}
		mu.Lock()
		prStatuses = append(prStatuses, *event.Status)
		mu.Unlock()
		parked := map[string]chan struct{}{
			string(types.StepStatusAwaitingApproval): prAwaiting,
			string(types.StepStatusFixReview):        prFixReview,
		}[*event.Status]
		if parked == nil {
			return
		}
		select {
		case parked <- struct{}{}:
		default:
		}
	}
	exec := pipeline.NewExecutor(database, p, &config.Config{Agent: types.AgentClaude}, &mockAgent{name: "test"}, []pipeline.Step{
		fixRoundEnvStep{step: &PRStep{createRetryDelays: testPRCreateRetryDelays}, env: env, fixEnv: fixEnv},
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
	case <-prAwaiting:
	case err := <-done:
		t.Fatalf("PR step did not park: Execute() returned %v", err)
	}
	if err := exec.Respond(types.StepPR, types.ActionFix, []string{types.FindingIDPRForgeUnavailable}); err != nil {
		t.Fatalf("Respond(fix) error = %v", err)
	}
	select {
	case <-prFixReview:
	case err := <-done:
		t.Fatalf("PR step did not park again after the fix: Execute() returned %v", err)
	}
	steps, err := database.GetStepsByRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var parkedStatus types.StepStatus
	var parkedFindings string
	for _, step := range steps {
		if step.StepName == types.StepPR {
			parkedStatus = step.Status
			if step.FindingsJSON != nil {
				parkedFindings = *step.FindingsJSON
			}
		}
	}
	abortErr := exec.Respond(types.StepPR, types.ActionAbort, nil)
	<-done

	// Assert
	if parkedStatus != types.StepStatusFixReview || !pipeline.HasForgeUnavailable(parkedFindings) {
		t.Fatalf("PR step status=%s findings=%q, want fix_review parked on pr-forge-unavailable", parkedStatus, parkedFindings)
	}
	if !strings.Contains(parkedFindings, "still unavailable") {
		t.Fatalf("parked findings = %q, want the availability check named as the cause", parkedFindings)
	}
	if abortErr != nil {
		t.Fatalf("Respond(abort) error = %v", abortErr)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, status := range prStatuses {
		if status == string(types.StepStatusSkipped) || status == string(types.StepStatusCompleted) {
			t.Fatalf("PR step statuses = %v, want no skipped or completed step", prStatuses)
		}
	}
	if got, want := readPRCreateCount(t, countPath), len(testPRCreateRetryDelays)+1; got != want {
		t.Fatalf("gh pr create ran %d times, want %d: the fix round must stop at the availability check", got, want)
	}
	persisted, err := database.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status == types.RunCompleted || persisted.PRURL != nil {
		t.Fatalf("run status=%s PR=%v, want no completed run and no pull request", persisted.Status, deref(persisted.PRURL))
	}
}

// A --closes run cannot skip its pull request, and gh's auth status prints the
// same invalid-token entry during an outage as for a bad login, so a first-pass
// availability failure parks on the outage notice instead of ending the run
// failed with no route on, and a fix once gh answers publishes the closing PR
// (issue #424).
func TestPRStep_ClosesRunWhoseFirstAuthProbeFailsParksAndFixPublishes(t *testing.T) {
	t.Parallel()
	// Arrange
	database, p, run, repo, dir, statePath, env := setupCIGateReconcileTest(t)
	if err := database.UpdateRunClosingIssueRefs(run.ID, []string{"95"}); err != nil {
		t.Fatal(err)
	}
	fixEnv, countPath := prCreateFailureEnv(t, env, 0, "", false)
	firstEnv := append(append([]string{}, fixEnv...), "FAKE_CLI_AUTH_ERR=The token in default is invalid.")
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
		fixRoundEnvStep{step: &PRStep{createRetryDelays: testPRCreateRetryDelays}, env: firstEnv, fixEnv: fixEnv},
		reconcileEnvStep{step: &CIStep{pollIntervalOverride: 10 * time.Millisecond}, env: fixEnv},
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
	if !pipeline.HasForgeUnavailable(parkedFindings) || !strings.Contains(parkedFindings, "--closes") {
		t.Fatalf("parked PR findings = %q, want pr-forge-unavailable naming the --closes availability failure", parkedFindings)
	}
	if executeErr != nil {
		t.Fatalf("Execute() error = %v", executeErr)
	}
	if got := readPRCreateCount(t, countPath); got != 1 {
		t.Fatalf("gh pr create ran %d times, want 1", got)
	}
	if body, err := os.ReadFile(countPath + ".opened"); err != nil || !strings.Contains(string(body), "#95") {
		t.Fatalf("opened PR body = %q (%v), want the closing reference to #95", body, err)
	}
	persisted, err := database.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Status != types.RunCompleted || persisted.PRURL == nil || *persisted.PRURL != "https://github.com/test/repo/pull/42" {
		t.Fatalf("run status=%s PR=%v, want completed with pull/42", persisted.Status, deref(persisted.PRURL))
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
