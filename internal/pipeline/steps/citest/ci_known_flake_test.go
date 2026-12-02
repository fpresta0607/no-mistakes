package citest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps/internal/stepstest"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

const (
	flakeCheckFailed = `{"id":42,"name":"test","state":"FAILURE","bucket":"fail","completedAt":"2026-07-26T12:00:00Z","link":"https://github.com/test/repo/actions/runs/900/job/901"}`
	flakeCheckAgain  = `{"id":43,"name":"test","state":"FAILURE","bucket":"fail","completedAt":"2026-07-26T12:08:00Z","link":"https://github.com/test/repo/actions/runs/900/job/902"}`
	flakeCheckPasses = `{"id":43,"name":"test","state":"SUCCESS","bucket":"pass","completedAt":"2026-07-26T12:08:00Z","link":"https://github.com/test/repo/actions/runs/900/job/902"}`
	flakeCheckBuild  = `{"id":7,"name":"build","state":"SUCCESS","bucket":"pass","completedAt":"2026-07-26T11:50:00Z","link":"https://github.com/test/repo/actions/runs/900/job/899"}`
	flakeCheckLint   = `{"id":8,"name":"lint","state":"FAILURE","bucket":"fail","completedAt":"2026-07-26T11:55:00Z","link":"https://github.com/test/repo/actions/runs/900/job/903"}`
	flakeCheckPend   = `{"name":"test","state":"IN_PROGRESS","bucket":"pending"}`

	flakeNoChangeNamingIssue12 = `{"summary":"test is the flake tracked in issue 12","code_change_needed":false,"known_flakes":[{"check":"test","issue":"#12"}]}`
)

func flakeChecks(entries ...string) string { return "[" + strings.Join(entries, ",") + "]" }

type knownFlakeScenario struct {
	// polls is the sequence of check reads: the monitor's first poll, the
	// fix round's snapshot, then each later poll.
	polls []string
	// issueStates is FAKE_CLI_ISSUE_STATES, the issues gh can see.
	issueStates string
	// fixerOutput is what the CI fixer answers.
	fixerOutput string
	// rerunBudget is ci.rerun_transient.
	rerunBudget int
	// persistedBudget seeds the durable rerun budget before the step runs.
	persistedBudget string
	// moveRemoteHead pushes a commit this run never delivered onto the PR
	// branch before the step runs.
	moveRemoteHead bool
}

type knownFlakeRun struct {
	outcome *pipeline.StepOutcome
	err     error
	logs    []string
	ghLog   string
	agent   *stepstest.MockAgent
}

func (r knownFlakeRun) reruns() int { return strings.Count(r.ghLog, "run rerun") }

func (r knownFlakeRun) log() string { return strings.Join(r.logs, "\n") }

// runKnownFlakeScenario drives the CI step through the executor's auto-fix loop
// against a fake gh that serves the scripted check reads and issue states.
// Releasing at green makes a passing rerun finish the step with an outcome, so
// the round's fix summary can be read.
func runKnownFlakeScenario(t *testing.T, scenario knownFlakeScenario) knownFlakeRun {
	t.Helper()
	dir, upstream, baseSHA, headSHA := setupCIRerunRepo(t)
	if scenario.moveRemoteHead {
		if err := os.WriteFile(filepath.Join(dir, "other.txt"), []byte("someone else"), 0o644); err != nil {
			t.Fatal(err)
		}
		stepstest.GitCmd(t, dir, "add", "-A")
		stepstest.GitCmd(t, dir, "commit", "-m", "someone else pushed")
		stepstest.GitCmd(t, dir, "push", "origin", "feature")
		stepstest.GitCmd(t, dir, "reset", "--hard", headSHA)
	}
	env, logFile := stepstest.FakeCIGHLoggedSequence(t, "OPEN", scenario.polls, "", "")
	env = append(env, "FAKE_CLI_ISSUE_STATES="+scenario.issueStates)

	prURL := "https://github.com/test/repo/pull/42"
	ag := &stepstest.MockAgent{AgentName: "test", RunFn: func(context.Context, agent.RunOpts) (*agent.Result, error) {
		return &agent.Result{Output: json.RawMessage(scenario.fixerOutput)}, nil
	}}
	sctx := stepstest.NewTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Env = env
	sctx.Run.PRURL = &prURL
	sctx.Repo.UpstreamURL = upstream
	sctx.Config.CITimeout = 30 * time.Minute
	sctx.Config.AutoFix = config.AutoFix{CI: 3}
	sctx.Config.CI = config.CI{RerunTransient: scenario.rerunBudget, ReleaseAfterChecksPass: true}
	if scenario.persistedBudget != "" {
		if err := sctx.DB.SetRunCIRerunState(sctx.Run.ID, scenario.persistedBudget); err != nil {
			t.Fatal(err)
		}
	}

	var logs []string
	sctx.Log = func(s string) { logs = append(logs, s) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sctx.Ctx = ctx

	// A release at green waits one more read, a settle window later, so the
	// poll wait must pass the time it was asked to sleep.
	clock := newSettleClock()
	step := (&steps.CIStep{}).SetNow(clock.now).SetWaitForNextPoll(func(ctx context.Context, interval time.Duration) error {
		if clock.waits >= 11 {
			cancel()
			return ctx.Err()
		}
		return clock.wait(ctx, interval)
	})
	outcome, err := stepstest.ExecuteWithAutoFix(t, step, sctx, 0)
	run := knownFlakeRun{outcome: outcome, err: err, logs: logs, ghLog: ghLog(t, logFile), agent: ag}
	t.Logf("CI step log:\n%s", run.log())
	return run
}

func parkedFindings(t *testing.T, outcome *pipeline.StepOutcome) types.Findings {
	t.Helper()
	if outcome == nil || !outcome.NeedsApproval || outcome.AutoFixable {
		t.Fatalf("outcome = %#v, want an ask-user park", outcome)
	}
	findings, err := types.ParseFindingsJSON(outcome.Findings)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

// The fixer finds every failure to be a recorded flake, so nobody has to re-run
// the jobs by hand: the failed job is re-run once, the new attempt is watched,
// and a pass completes the step with the issue on the round's record.
func TestCIStep_KnownFlakeRerunPassesWithoutAsking(t *testing.T) {
	t.Parallel()
	run := runKnownFlakeScenario(t, knownFlakeScenario{
		polls: []string{
			flakeChecks(flakeCheckBuild, flakeCheckFailed),
			flakeChecks(flakeCheckBuild, flakeCheckFailed),
			flakeChecks(flakeCheckBuild, flakeCheckFailed),
			flakeChecks(flakeCheckBuild, flakeCheckPend),
			flakeChecks(flakeCheckBuild, flakeCheckPasses),
		},
		issueStates: "12=OPEN",
		fixerOutput: flakeNoChangeNamingIssue12,
		rerunBudget: 1,
	})

	if run.err != nil {
		t.Fatalf("CI step returned error: %v", run.err)
	}
	if run.outcome == nil || run.outcome.NeedsApproval || run.outcome.CIReadyNoCI == nil {
		t.Fatalf("outcome = %#v, want the step to complete at green after the rerun", run.outcome)
	}
	if got := run.reruns(); got != 1 || !strings.Contains(run.ghLog, "run rerun --job 901") {
		t.Fatalf("rerun requests = %d, want one for the failed job, gh log:\n%s", got, run.ghLog)
	}
	if got := len(run.agent.Calls); got != 1 {
		t.Fatalf("fixer turns = %d, want the single round that named the flake", got)
	}
	fixerTurn := run.agent.Calls[0]
	for _, want := range []string{
		"If a test is flaky because of this change, make it deterministic.",
		"add one known_flakes entry per such failing check",
	} {
		if !strings.Contains(fixerTurn.Prompt, want) {
			t.Fatalf("fixer prompt lacks %q:\n%s", want, fixerTurn.Prompt)
		}
	}
	var schema struct {
		Properties struct {
			KnownFlakes struct {
				Type  string `json:"type"`
				Items struct {
					Type     string   `json:"type"`
					Required []string `json:"required"`
				} `json:"items"`
			} `json:"known_flakes"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(fixerTurn.JSONSchema, &schema); err != nil {
		t.Fatalf("fixer schema: %v", err)
	}
	knownFlakes := schema.Properties.KnownFlakes
	if knownFlakes.Type != "array" || knownFlakes.Items.Type != "object" || strings.Join(knownFlakes.Items.Required, ",") != "check,issue" {
		t.Fatalf("fixer schema known_flakes = %+v, want an array of objects requiring check and issue", knownFlakes)
	}
	if !strings.Contains(run.log(), "re-running CI check test once (1/1): the CI fixer named open flaky-test issue #12") {
		t.Fatalf("log does not name the flaky-test issue behind the rerun:\n%s", run.log())
	}
	if !strings.Contains(run.outcome.FixSummary, "test (flaky-test issue #12)") {
		t.Fatalf("FixSummary = %q, want the round to name the check and its issue", run.outcome.FixSummary)
	}
	if run.outcome.RepairPublished {
		t.Fatal("a rerun publishes no repair")
	}
}

// A rerun that fails too is a real question: the step asks, naming the issue,
// and neither re-runs again nor starts another fixer turn.
func TestCIStep_KnownFlakeRerunThatFailsAgainAsksOnce(t *testing.T) {
	t.Parallel()
	run := runKnownFlakeScenario(t, knownFlakeScenario{
		polls: []string{
			flakeChecks(flakeCheckBuild, flakeCheckFailed),
			flakeChecks(flakeCheckBuild, flakeCheckFailed),
			flakeChecks(flakeCheckBuild, flakeCheckFailed),
			flakeChecks(flakeCheckBuild, flakeCheckPend),
			flakeChecks(flakeCheckBuild, flakeCheckAgain),
		},
		issueStates: "12=OPEN",
		fixerOutput: flakeNoChangeNamingIssue12,
		rerunBudget: 2,
	})

	if run.err != nil {
		t.Fatalf("CI step returned error: %v", run.err)
	}
	findings := parkedFindings(t, run.outcome)
	if len(findings.Items) != 1 {
		t.Fatalf("findings = %+v, want one finding for the check that failed again", findings.Items)
	}
	finding := findings.Items[0]
	if finding.Category != types.FindingCategoryCICheck || finding.Action != types.ActionAskUser || finding.Check != "test" {
		t.Fatalf("finding = %+v, want an ask-user ci-check finding for test", finding)
	}
	if !strings.Contains(finding.Description, "#12") || !strings.Contains(finding.Description, "failed again") {
		t.Fatalf("description = %q, want the flaky-test issue and that the rerun failed too", finding.Description)
	}
	if got := run.reruns(); got != 1 {
		t.Fatalf("rerun requests = %d, want exactly one even with budget left, gh log:\n%s", got, run.ghLog)
	}
	if got := len(run.agent.Calls); got != 1 {
		t.Fatalf("fixer turns = %d, want no second round for a check already re-run for its flake", got)
	}
	if !strings.Contains(run.outcome.FixSummary, "#12") {
		t.Fatalf("FixSummary = %q, want the round to name the issue", run.outcome.FixSummary)
	}
}

// With nothing to spend the fixer's conclusion parks exactly as it always did.
func TestCIStep_KnownFlakeParksWhenTheRerunBudgetIsSpent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		rerunBudget     int
		persistedBudget string
		wantLog         string
	}{
		{name: "rerun_transient is off", rerunBudget: 0, wantLog: "ci.rerun_transient allows no reruns"},
		{name: "the check already spent its budget", rerunBudget: 1, persistedBudget: `{"spent":{"test":1}}`, wantLog: "the rerun budget for test is spent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runKnownFlakeScenario(t, knownFlakeScenario{
				polls:           []string{flakeChecks(flakeCheckFailed), flakeChecks(flakeCheckFailed)},
				issueStates:     "12=OPEN",
				fixerOutput:     flakeNoChangeNamingIssue12,
				rerunBudget:     tc.rerunBudget,
				persistedBudget: tc.persistedBudget,
			})

			if run.err != nil {
				t.Fatalf("CI step returned error: %v", run.err)
			}
			findings := parkedFindings(t, run.outcome)
			if len(findings.Items) != 1 || findings.Items[0].Check != "test" || findings.Items[0].Action != types.ActionAskUser {
				t.Fatalf("findings = %+v, want the failing check parked as ask-user", findings.Items)
			}
			if got := run.reruns(); got != 0 {
				t.Fatalf("rerun requests = %d, want none, gh log:\n%s", got, run.ghLog)
			}
			if !strings.Contains(run.log(), tc.wantLog) {
				t.Fatalf("log does not say why no rerun happened (%q):\n%s", tc.wantLog, run.log())
			}
		})
	}
}

// The fixer's claim is checked before anything is re-run, and every doubt falls
// back to the park the step had before the claim existed.
func TestCIStep_KnownFlakeClaimThatDoesNotHoldParksWithoutARerun(t *testing.T) {
	t.Parallel()
	oneFailing := flakeChecks(flakeCheckFailed)
	twoFailing := flakeChecks(flakeCheckFailed, flakeCheckLint)
	for _, tc := range []struct {
		name        string
		check       string
		issueStates string
		fixerOutput string
		wantLog     string
	}{
		{
			name:        "the named issue is closed",
			check:       oneFailing,
			issueStates: "12=CLOSED",
			fixerOutput: flakeNoChangeNamingIssue12,
			wantLog:     "issue #12 is not open",
		},
		{
			name:        "the issue state cannot be read",
			check:       oneFailing,
			issueStates: "99=OPEN",
			fixerOutput: flakeNoChangeNamingIssue12,
			wantLog:     "issue #12 could not be verified",
		},
		{
			name:        "the named issue belongs to another repository",
			check:       oneFailing,
			issueStates: "12=OPEN",
			fixerOutput: `{"summary":"flaky elsewhere","code_change_needed":false,"known_flakes":[{"check":"test","issue":"https://github.com/other/repo/issues/12"}]}`,
			wantLog:     "could not be verified",
		},
		{
			name:        "the fixer names a flake for only some of the failing checks",
			check:       twoFailing,
			issueStates: "12=OPEN",
			fixerOutput: flakeNoChangeNamingIssue12,
			wantLog:     "it named no issue for the failing check lint",
		},
		{
			name:        "the fixer names a check that is not failing",
			check:       oneFailing,
			issueStates: "12=OPEN",
			fixerOutput: `{"summary":"flaky","code_change_needed":false,"known_flakes":[{"check":"other","issue":"#12"}]}`,
			wantLog:     "it named no issue for the failing check test",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runKnownFlakeScenario(t, knownFlakeScenario{
				polls:       []string{tc.check, tc.check},
				issueStates: tc.issueStates,
				fixerOutput: tc.fixerOutput,
				rerunBudget: 1,
			})

			if run.err != nil {
				t.Fatalf("CI step returned error: %v", run.err)
			}
			if got := run.reruns(); got != 0 {
				t.Fatalf("rerun requests = %d, want none, gh log:\n%s", got, run.ghLog)
			}
			if !strings.Contains(run.log(), tc.wantLog) {
				t.Fatalf("log does not say why no rerun happened (%q):\n%s", tc.wantLog, run.log())
			}
			if findings := parkedFindings(t, run.outcome); len(findings.Items) == 0 {
				t.Fatal("the unverified claim must park the failing checks")
			}
		})
	}
}

// A rerun certifies whatever commit the branch points at, so it is never issued
// once someone else moved the branch: the step stops with the evidence.
func TestCIStep_KnownFlakeIsNotRerunOnceTheBranchMoved(t *testing.T) {
	t.Parallel()
	run := runKnownFlakeScenario(t, knownFlakeScenario{
		polls:          []string{flakeChecks(flakeCheckFailed), flakeChecks(flakeCheckFailed)},
		issueStates:    "12=OPEN",
		fixerOutput:    flakeNoChangeNamingIssue12,
		rerunBudget:    1,
		moveRemoteHead: true,
	})

	if run.err != nil {
		t.Fatalf("CI step returned error: %v", run.err)
	}
	parkedFindings(t, run.outcome)
	if got := run.reruns(); got != 0 {
		t.Fatalf("rerun requests = %d, want none against a head this run did not deliver, gh log:\n%s", got, run.ghLog)
	}
	if !strings.Contains(run.outcome.Findings, "could not be re-run") {
		t.Fatalf("findings = %s, want the moved head named", run.outcome.Findings)
	}
}
