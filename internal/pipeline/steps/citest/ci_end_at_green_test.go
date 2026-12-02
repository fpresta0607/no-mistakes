package citest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/cimonitor"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps/internal/stepstest"
)

const endAtGreenLog = "The run ends here under ci_end_at_green"

// endAtGreenRun is a pushed run at its CI step: the feature branch is
// published on a local bare origin at the run's head, and the pull request's
// checks go from pending to green.
type endAtGreenRun struct {
	sctx    *pipeline.StepContext
	dir     string
	headSHA string
	logs    []string
	polls   int
	clock   *settleClock
	cancel  context.CancelFunc
}

func newEndAtGreenRun(t *testing.T, checks []string, endAtGreen bool) *endAtGreenRun {
	t.Helper()
	dir, upstream, baseSHA, headSHA := setupCIRerunRepo(t)
	env := stepstest.FakeCIGHSequence(t, "OPEN", checks)

	prURL := "https://github.com/test/repo/pull/42"
	sctx := stepstest.NewTestContextWithDBRecords(t, &stepstest.MockAgent{AgentName: "test"}, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	sctx.Run.PRURL = &prURL
	sctx.Repo.UpstreamURL = upstream
	sctx.Config.CITimeout = 30 * time.Minute
	sctx.Config.CIEndAtGreen = endAtGreen

	r := &endAtGreenRun{sctx: sctx, dir: dir, headSHA: headSHA, clock: newSettleClock()}
	sctx.Log = func(s string) { r.logs = append(r.logs, s) }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sctx.Ctx = ctx
	r.cancel = cancel
	return r
}

// execute runs the CI step and lets it wait at most maxPolls times before
// stopping it, as an operator abort would. Each wait passes the interval it was
// asked for on the step's clock, so a green read that follows one is at least a
// settle window after the one before it.
func (r *endAtGreenRun) execute(maxPolls int) (*pipeline.StepOutcome, error) {
	step := (&steps.CIStep{}).SetNow(r.clock.now).SetWaitForNextPoll(func(ctx context.Context, interval time.Duration) error {
		r.polls++
		if r.polls >= maxPolls {
			r.cancel()
			return ctx.Err()
		}
		return r.clock.wait(ctx, interval)
	})
	return step.Execute(r.sctx)
}

func (r *endAtGreenRun) logged(text string) bool {
	for _, line := range r.logs {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

func (r *endAtGreenRun) setPRHead(sha string) {
	for i, entry := range r.sctx.Env {
		if strings.HasPrefix(entry, "FAKE_CLI_PR_HEAD_SHA=") {
			r.sctx.Env[i] = "FAKE_CLI_PR_HEAD_SHA=" + sha
		}
	}
}

// lateRegisteringFailure is a green read that is followed by one with a second
// check the first could not see, which is already failing.
var lateRegisteringFailure = []string{
	`[{"name":"build","state":"SUCCESS","bucket":"pass"}]`,
	`[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"lint-and-build","state":"FAILURE","bucket":"fail"}]`,
}

var pendingThenGreen = []string{
	`[{"name":"build","state":"PENDING","bucket":"pending"}]`,
	`[{"name":"build","state":"SUCCESS","bucket":"pass"},{"name":"test","state":"SUCCESS","bucket":"pass"}]`,
}

// Under ci_end_at_green the run ends at a green on the head it pushed once that
// green has held across the settle window: the step completes, marked ready,
// and polls no more.
func TestCIStep_EndAtGreenEndsTheRunOnceTheGreenOnThePushedHeadHolds(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, pendingThenGreen, true)

	outcome, err := r.execute(5)
	if err != nil {
		t.Fatalf("Execute() error = %v, want the step completed at green", err)
	}
	if outcome == nil || outcome.NeedsApproval || outcome.Findings != "" {
		t.Fatalf("outcome = %#v, want a plain completed step", outcome)
	}
	if r.polls != 2 {
		t.Fatalf("polls = %d, want one wait for the pending checks, one to confirm the green, and none after", r.polls)
	}
	if !r.logged(cimonitor.ChecksSettlingMsg) {
		t.Fatalf("logs = %q, want the green confirmed before the run ends", r.logs)
	}
	if !r.logged(endAtGreenLog) || !r.logged(r.headSHA[:12]) {
		t.Fatalf("logs = %q, want the end at green and the head it was on", r.logs)
	}
	run, err := r.sctx.DB.GetRun(r.sctx.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CIReadyAt == nil {
		t.Fatal("the run ended at green without its CI readiness recorded")
	}
}

// With the setting absent the run keeps watching the pull request after
// green, until it is merged, closed or stopped: today's behaviour.
func TestCIStep_EndAtGreenOffKeepsMonitoringAfterGreen(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, pendingThenGreen, false)

	_, err := r.execute(3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want monitoring to go on after green until stopped", err)
	}
	if r.polls != 3 {
		t.Fatalf("polls = %d, want monitoring to go on after green", r.polls)
	}
	if !r.logged("all CI checks passed - still monitoring until merged or closed") || r.logged("ci_end_at_green") {
		t.Fatalf("logs = %q, want today's monitoring line and no word of the setting", r.logs)
	}
}

// A green the forge reports for another head than the one this run pushed,
// such as a commit somebody else pushed to the pull request, never ends a run.
func TestCIStep_EndAtGreenKeepsMonitoringAGreenOnAnotherHead(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, pendingThenGreen, true)
	other := strings.Repeat("1", 40)
	r.setPRHead(other)

	_, err := r.execute(3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want monitoring to go on", err)
	}
	if r.logged(endAtGreenLog) {
		t.Fatalf("logs = %q, want no end at a green on another head", r.logs)
	}
	if !r.logged("on 111111111111, the pull request's head, not on " + r.headSHA[:12]) {
		t.Fatalf("logs = %q, want the reason monitoring goes on", r.logs)
	}
}

// The pushed branch must still point at the run's head: a branch moved since
// the push keeps the run watching, as today.
func TestCIStep_EndAtGreenKeepsMonitoringWhenThePushedBranchMoved(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, pendingThenGreen, true)
	if err := os.WriteFile(filepath.Join(r.dir, "out-of-band.txt"), []byte("out of band"), 0o644); err != nil {
		t.Fatal(err)
	}
	stepstest.GitCmd(t, r.dir, "add", "-A")
	stepstest.GitCmd(t, r.dir, "commit", "-m", "out of band commit")
	moved := stepstest.GitCmd(t, r.dir, "rev-parse", "HEAD")
	stepstest.GitCmd(t, r.dir, "push", "origin", "feature")
	stepstest.GitCmd(t, r.dir, "reset", "--hard", r.headSHA)
	r.setPRHead(r.headSHA)

	_, err := r.execute(3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want monitoring to go on", err)
	}
	if r.logged(endAtGreenLog) {
		t.Fatalf("logs = %q, want no end while the branch points elsewhere", r.logs)
	}
	if !r.logged("the pushed branch now points at " + moved[:12]) {
		t.Fatalf("logs = %q, want the moved branch named", r.logs)
	}
}

// A repository that declares no CI is ready with no checks, and under the
// setting that ends the run the same way, after the same confirming read.
func TestCIStep_EndAtGreenEndsADeclaredNoCIRun(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, []string{`[]`}, true)
	r.sctx.Config.NoCI = true

	outcome, err := r.execute(5)
	if err != nil {
		t.Fatalf("Execute() error = %v, want the step completed", err)
	}
	if outcome == nil || outcome.NeedsApproval || r.polls != 1 {
		t.Fatalf("outcome = %#v after %d polls, want a completed step at the observation that confirms the first", outcome, r.polls)
	}
	if !r.logged("the repository declares no CI (no_ci: true) on " + r.headSHA[:12]) {
		t.Fatalf("logs = %q, want the declared no-CI end named", r.logs)
	}
}

// A check a workflow registers a few seconds after the first green read is a
// check that read could not see. Ending on that read would never learn it
// failed (issue #478), so the green must hold across the settle window first,
// and a failure that shows up inside it is an ordinary CI failure.
func TestCIStep_EndAtGreenSeesACheckThatRegistersAfterTheFirstGreenRead(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, lateRegisteringFailure, true)

	outcome, err := r.execute(5)
	if err != nil {
		t.Fatalf("Execute() error = %v, want the late failure reported as findings", err)
	}
	if r.logged(endAtGreenLog) {
		t.Fatalf("logs = %q, want no end at a green a later check failed", r.logs)
	}
	if outcome == nil || !outcome.AutoFixable || !strings.Contains(outcome.Findings, "lint-and-build") {
		t.Fatalf("outcome = %#v, want an auto-fixable finding naming lint-and-build", outcome)
	}
	if r.polls != 1 || !r.logged(cimonitor.ChecksSettlingMsg) {
		t.Fatalf("polls = %d, logs = %q, want one confirming wait after the first green", r.polls, r.logs)
	}
	run, err := r.sctx.DB.GetRun(r.sctx.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CIReadyAt != nil {
		t.Fatal("a run whose green did not hold was marked ready")
	}
}

// Anything but a green read restarts the window: a check that goes pending
// again, or one that a later read shows green, never lets two reads that were
// not both green and a window apart end the run.
func TestCIStep_EndAtGreenRestartsTheSettleWindowAfterANonGreenRead(t *testing.T) {
	t.Parallel()
	const green = `[{"name":"build","state":"SUCCESS","bucket":"pass"}]`
	const rerunning = `[{"name":"build","state":"PENDING","bucket":"pending"}]`
	r := newEndAtGreenRun(t, []string{green, rerunning, green, green}, true)

	outcome, err := r.execute(10)
	if err != nil {
		t.Fatalf("Execute() error = %v, want the step completed", err)
	}
	if outcome == nil || outcome.NeedsApproval || outcome.Findings != "" {
		t.Fatalf("outcome = %#v, want a plain completed step", outcome)
	}
	if r.polls != 3 {
		t.Fatalf("polls = %d, want a wait after each of the first three reads and none after the confirming green", r.polls)
	}
}

// After five minutes the poll interval is 60 seconds, longer than the settle
// window. A green first read with less than one interval but more than one
// window left before ci_timeout must be confirmed one window later, not park at
// the timeout gate on a PR that stayed green.
func TestCIStep_EndAtGreenConfirmsAGreenFirstSeenNearTheTimeout(t *testing.T) {
	t.Parallel()
	const pending = `[{"name":"build","state":"PENDING","bucket":"pending"}]`
	const green = `[{"name":"build","state":"SUCCESS","bucket":"pass"}]`
	checks := make([]string, 0, 12)
	for range 10 {
		checks = append(checks, pending)
	}
	checks = append(checks, green, green)
	r := newEndAtGreenRun(t, checks, true)
	r.sctx.Config.CITimeout = 5*time.Minute + 50*time.Second

	outcome, err := r.execute(20)
	if err != nil {
		t.Fatalf("Execute() error = %v, want the step completed at green", err)
	}
	if outcome == nil || outcome.NeedsApproval || outcome.Findings != "" {
		t.Fatalf("outcome = %#v, want a plain completed step, not the timeout gate", outcome)
	}
	if !r.logged(endAtGreenLog) {
		t.Fatalf("logs = %q, want the run ended at the confirmed green", r.logs)
	}
	if r.polls != 11 {
		t.Fatalf("polls = %d, want ten waits for the pending checks and one settle-window wait", r.polls)
	}
}

// The settle window is for the decisions that end the step. By default the
// monitor already keeps reading after a green, so it reports the green on the
// first read, exactly as before.
func TestCIStep_EndAtGreenOffReportsTheFirstGreenWithoutSettling(t *testing.T) {
	t.Parallel()
	r := newEndAtGreenRun(t, lateRegisteringFailure, false)

	if _, err := r.execute(1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want monitoring to go on after green until stopped", err)
	}
	if !r.logged(cimonitor.ChecksPassedMsg) || r.logged(cimonitor.ChecksSettlingMsg) {
		t.Fatalf("logs = %q, want the still-monitoring line on the first green and no settling", r.logs)
	}
}
