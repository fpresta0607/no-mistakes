package citest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/cimonitor"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps/internal/stepstest"
)

// TestCIStep_GreenChecksReleaseWithoutWaitingForTheMerge proves the opt-in
// ci.release_after_checks_pass: a green that holds across the settle window
// finishes the step, so it never waits for the merge (the recorded step
// duration is the CI window) and it leaves the checks verdict for the executor
// to complete atomically. The window costs exactly one more wait and one more
// read, the one that confirms the green, and reading the PR state exactly twice
// pins the other half: with no poll after the release, a merge that happens
// afterwards cannot be observed and cannot change what this run records.
func TestCIStep_GreenChecksReleaseWithoutWaitingForTheMerge(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := stepstest.SetupGitRepo(t)

	env, logFile := stepstest.FakeCIGHLoggedSequence(t, "OPEN",
		[]string{`[{"name":"build","state":"SUCCESS","bucket":"pass"}]`}, "MERGEABLE", "")

	prURL := "https://github.com/test/repo/pull/42"
	ag := &stepstest.MockAgent{AgentName: "test"}
	sctx := stepstest.NewTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.CIReadinessChanged = func(ready, _ bool) {
		if ready {
			t.Error("release must not publish live-monitor readiness")
		}
	}
	sctx.Env = env
	sctx.Run.PRURL = &prURL
	sctx.Config.CITimeout = 10 * time.Minute
	sctx.Config.CI.ReleaseAfterChecksPass = true

	var logs []string
	sctx.Log = func(s string) { logs = append(logs, s) }

	clock := newSettleClock()
	step := (&steps.CIStep{}).SetNow(clock.now).SetWaitForNextPoll(clock.wait)
	outcome, err := step.Execute(sctx)
	if err != nil {
		t.Fatalf("CI step returned error: %v", err)
	}
	if outcome == nil || outcome.NeedsApproval || outcome.AutoFixable || outcome.Findings != "" {
		t.Fatalf("outcome = %#v, want a plain success verdict", outcome)
	}
	if clock.waits != 1 {
		t.Fatalf("waits = %d, want the one that confirms the green and none after the release", clock.waits)
	}

	run, err := sctx.DB.GetRun(sctx.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CIReadyAt != nil {
		t.Fatal("release readiness must wait for atomic step completion")
	}
	if outcome.CIReadyNoCI == nil || *outcome.CIReadyNoCI {
		t.Fatal("green verdict must request completion with observed-check readiness")
	}
	if run.CIReadyNoCI {
		t.Fatal("green checks must not claim the trusted no_ci declaration")
	}
	if run.PRState == nil || *run.PRState != "open" {
		t.Fatalf("PR state = %v, want open at the release point", deref(run.PRState))
	}

	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, cimonitor.ChecksPassedCompleteMsg) {
		t.Fatalf("logs = %v, want the release verdict", logs)
	}
	if strings.Contains(joined, cimonitor.ChecksPassedMsg) {
		t.Fatalf("logs = %v, must not claim the monitor is still watching", logs)
	}
	if !strings.Contains(joined, cimonitor.ChecksSettlingMsg) {
		t.Fatalf("logs = %v, want the green confirmed before the release", logs)
	}

	if got := countGHStateReads(t, logFile); got != 2 {
		t.Fatalf("PR state reads = %d, want the first green and the read that confirms it", got)
	}
}

// TestCIStep_ReleaseSeesACheckThatRegistersAfterTheFirstGreenRead pins the
// settle window under the opt-in release (issue #478): a workflow the forge had
// not created yet shows up seconds after the first green read and fails. The
// release must not have ended the run on that first read, and the late failure
// is an ordinary CI failure.
func TestCIStep_ReleaseSeesACheckThatRegistersAfterTheFirstGreenRead(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := stepstest.SetupGitRepo(t)

	env := stepstest.FakeCIGHSequence(t, "OPEN", []string{
		`[{"name":"build","state":"SUCCESS","bucket":"pass"}]`,
		`[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"lint-and-build","state":"FAILURE","bucket":"fail"}]`,
	})

	prURL := "https://github.com/test/repo/pull/42"
	ag := &stepstest.MockAgent{AgentName: "test"}
	sctx := stepstest.NewTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.CIReadinessChanged = func(ready, _ bool) {
		if ready {
			t.Error("a green that did not hold must not publish readiness")
		}
	}
	sctx.Env = env
	sctx.Run.PRURL = &prURL
	sctx.Config.CITimeout = 10 * time.Minute
	sctx.Config.CI.ReleaseAfterChecksPass = true

	var logs []string
	sctx.Log = func(s string) { logs = append(logs, s) }

	clock := newSettleClock()
	step := (&steps.CIStep{}).SetNow(clock.now).SetWaitForNextPoll(clock.wait)
	outcome, err := step.Execute(sctx)
	if err != nil {
		t.Fatalf("CI step returned error: %v", err)
	}
	if outcome == nil || outcome.CIReadyNoCI != nil {
		t.Fatalf("outcome = %#v, want no release over a check that failed", outcome)
	}
	if !outcome.AutoFixable || !strings.Contains(outcome.Findings, "lint-and-build") {
		t.Fatalf("outcome = %#v, want an auto-fixable finding naming lint-and-build", outcome)
	}
	joined := strings.Join(logs, "\n")
	if strings.Contains(joined, cimonitor.ChecksPassedCompleteMsg) || !strings.Contains(joined, cimonitor.ChecksSettlingMsg) {
		t.Fatalf("logs = %v, want the green held back and never released", logs)
	}
	if clock.waits != 1 {
		t.Fatalf("waits = %d, want the one confirming wait after the first green", clock.waits)
	}
}

// TestCIStep_TrustedNoCIReleasesWithoutWaiting is the same opt-in release for
// the other readiness path: a trusted default-branch no_ci declaration with zero
// registered checks. The declaration stays inspectable on the release line, and
// the release waits for the same confirming read: a workflow the forge has not
// registered yet is a check an empty list cannot show.
func TestCIStep_TrustedNoCIReleasesWithoutWaiting(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := stepstest.SetupGitRepo(t)

	env := stepstest.FakeCIGH(t, "OPEN", "[]")

	prURL := "https://github.com/test/repo/pull/42"
	ag := &stepstest.MockAgent{AgentName: "test"}
	sctx := stepstest.NewTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.CIReadinessChanged = func(ready, _ bool) {
		if ready {
			t.Error("release must not publish live-monitor readiness")
		}
	}
	sctx.Env = env
	sctx.Run.PRURL = &prURL
	sctx.Config.CITimeout = 10 * time.Minute
	sctx.Config.NoCI = true
	sctx.Config.CI.ReleaseAfterChecksPass = true

	var logs []string
	sctx.Log = func(s string) { logs = append(logs, s) }

	clock := newSettleClock()
	step := (&steps.CIStep{}).SetNow(clock.now).SetWaitForNextPoll(clock.wait)
	outcome, err := step.Execute(sctx)
	if err != nil {
		t.Fatalf("CI step returned error: %v", err)
	}
	if outcome == nil || outcome.NeedsApproval || outcome.AutoFixable || outcome.Findings != "" {
		t.Fatalf("outcome = %#v, want a plain success verdict", outcome)
	}
	if clock.waits != 1 {
		t.Fatalf("waits = %d, want the one that confirms the empty list and none after the release", clock.waits)
	}

	run, err := sctx.DB.GetRun(sctx.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CIReadyAt != nil {
		t.Fatal("release readiness must wait for atomic step completion")
	}
	if outcome.CIReadyNoCI == nil || !*outcome.CIReadyNoCI {
		t.Fatal("no-CI verdict must request completion with declared readiness")
	}
	if !strings.Contains(strings.Join(logs, "\n"), cimonitor.NoChecksPassedCompleteMsg) {
		t.Fatalf("logs = %v, want the declared no-CI release verdict", logs)
	}
}

// TestCIStep_DefaultKeepsMonitoringAfterGreenChecks pins the default the opt-in
// leaves untouched: a green observation only clears the failure signal, the step
// never declares the release verdict, and the monitor keeps polling until the PR
// is merged, closed, or its idle timeout elapses.
func TestCIStep_DefaultKeepsMonitoringAfterGreenChecks(t *testing.T) {
	t.Parallel()
	dir, baseSHA, headSHA := stepstest.SetupGitRepo(t)

	checksJSON := `[{"name":"build","state":"SUCCESS","bucket":"pass"}]`
	env := stepstest.FakeCIGH(t, "OPEN", checksJSON)

	prURL := "https://github.com/test/repo/pull/42"
	ag := &stepstest.MockAgent{AgentName: "test"}
	sctx := stepstest.NewTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	sctx.Run.PRURL = &prURL
	sctx.Config.CITimeout = 10 * time.Minute

	var logs []string
	sctx.Log = func(s string) { logs = append(logs, s) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sctx.Ctx = ctx

	polls := 0
	step := (&steps.CIStep{}).SetWaitForNextPoll(func(ctx context.Context, interval time.Duration) error {
		polls++
		cancel()
		return ctx.Err()
	})
	outcome, err := step.Execute(sctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("default mode must keep monitoring after green checks, got outcome=%#v err=%v", outcome, err)
	}
	if polls != 1 {
		t.Fatalf("polls after green checks = %d, want the monitor's wait", polls)
	}
	if outcome != nil && outcome.CIReadyNoCI != nil {
		t.Fatal("default mode must never declare the opt-in release verdict")
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, cimonitor.ChecksPassedMsg) {
		t.Fatalf("logs = %v, want the still-monitoring checks-passed line", logs)
	}
	if strings.Contains(joined, cimonitor.ChecksPassedCompleteMsg) {
		t.Fatalf("logs = %v, must not claim the release verdict by default", logs)
	}
}

// countGHStateReads counts the `gh pr view --json state` invocations the CI
// step issued, which is its observation window over the PR's lifecycle.
func countGHStateReads(t *testing.T, logFile string) int {
	t.Helper()
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(ghLog(t, logFile)), "\n") {
		if strings.Contains(line, "pr view") && strings.Contains(line, "--json state") {
			count++
		}
	}
	return count
}

// deref returns the text a *string holds, or "" for nil, so a failure message
// prints the text rather than the pointer's address.
func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
