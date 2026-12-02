package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// leftWorkError is what a turn that requires completed children returns when
// the agent ended with work it started still running: a stopped Monitor's
// tail and grep (issue #319), a server or test run whose stop did not reach
// the processes under its shell (issue #363), or a re-run left waiting for its
// test-line turn (issue #416).
var leftWorkError = fmt.Errorf("claude completion is unverified: background work outlived the result by 10s: %w: agent exited with active owned children: pid 7 (Git usr/bin/tail.exe), pid 8 (Git usr/bin/grep.exe)", agent.ErrCompletionUnverified)

// A Test turn whose agent left its own work running has no result that counts,
// but that is not a code failure: the step parks for a decision with the
// turn's edits kept, instead of failing the run and losing a passed baseline or
// an uncommitted repair.
func TestTestStep_TurnThatLeftItsOwnWorkRunningParks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		isFixing         bool
		isApproveRefused bool
	}{
		{name: "evidence turn after a passing baseline"},
		{name: "evidence turn after a repair whose report was discarded", isFixing: true, isApproveRefused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			dir, baseSHA, headSHA := setupGitRepo(t)
			gitCmd(t, dir, "checkout", "--detach", headSHA)
			calls := 0
			ag := &mockAgent{name: "test", runFn: func(context.Context, agent.RunOpts) (*agent.Result, error) {
				calls++
				if tc.isFixing {
					if err := os.WriteFile(filepath.Join(dir, "fix.txt"), []byte("fixed"), 0o644); err != nil {
						return nil, err
					}
				}
				return &agent.Result{Output: json.RawMessage(passingScenarioFindingsJSON)}, leftWorkError
			}}
			sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{Test: "exit 0"})
			sctx.Fixing = tc.isFixing

			// Act
			outcome, err := (&TestStep{}).Execute(sctx)

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v, want the step parked for a decision", err)
			}
			if outcome == nil || !outcome.NeedsApproval {
				t.Fatalf("outcome = %#v, want the Test step parked for a decision", outcome)
			}
			wantCalls := 1
			if tc.isFixing {
				wantCalls = 2
			}
			if calls != wantCalls {
				t.Fatalf("agent calls = %d, want %d: a repair turn that left work running goes on to the evidence turn, which parks", calls, wantCalls)
			}
			notice := testFindingByID(t, outcome.Findings, types.FindingIDTestAgentLeftWork)
			if notice.Action != types.ActionAskUser || !strings.Contains(notice.Description, "tail.exe") || !strings.Contains(notice.Description, "result does not count") {
				t.Fatalf("finding = %+v, want an ask-user notice naming the processes and refusing the result", notice)
			}
			findings, err := types.ParseFindingsJSON(outcome.Findings)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range findings.Items {
				if item.ID == types.FindingIDTestAgentTimeout {
					t.Fatalf("findings = %+v, want no budget-cut notice for a turn that was not cut at its budget", findings.Items)
				}
			}
			if got := pipeline.HasUnvalidatedWorkRefusal(outcome.Findings); got != tc.isApproveRefused {
				t.Fatalf("approve refused = %t, want %t: only a turn that left unvalidated edits refuses approval", got, tc.isApproveRefused)
			}
			if tc.isFixing {
				if got := gitCmd(t, dir, "ls-tree", "--name-only", "HEAD", "fix.txt"); got != "fix.txt" {
					t.Fatalf("HEAD tree holds %q, want the repair's fix.txt committed", got)
				}
			} else if got := gitCmd(t, dir, "rev-parse", "HEAD"); got != headSHA {
				t.Fatalf("HEAD = %s, want unchanged %s", got, headSHA)
			}
		})
	}
}

// Fixing only the notice runs validation again with no repair turn, as fixing
// a budget cut alone does: there is nothing for a repair agent to repair.
func TestTestStep_FixOfALeftWorkNoticeAloneRerunsOnlyValidation(t *testing.T) {
	t.Parallel()
	// Arrange
	dir, baseSHA, headSHA := setupGitRepo(t)
	var prompts []string
	ag := &mockAgent{name: "test", runFn: func(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
		prompts = append(prompts, opts.Prompt)
		return &agent.Result{Output: json.RawMessage(passingScenarioFindingsJSON)}, nil
	}}
	sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{})
	sctx.Fixing = true
	sctx.PreviousFindings = `{"findings":[{"id":"test-agent-left-work","severity":"warning","action":"ask-user","description":"left work running"}]}`

	// Act
	outcome, err := (&TestStep{}).Execute(sctx)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if outcome.NeedsApproval {
		t.Fatalf("outcome = %+v, want the re-run validation to pass", outcome)
	}
	if len(prompts) != 1 || strings.Contains(prompts[0], "Fix the failing tests") {
		t.Fatalf("prompts = %q, want exactly one evidence turn and no repair turn", prompts)
	}
}

// Issue #470: a repair turn that ends with work it started still running
// keeps its edits and loses its report (bar its questions, see
// TestTestStep_RefusedRepairStillAsksItsQuestion), and the step goes on to the
// baseline and the evidence turn instead of parking. Its report never counts:
// when it changed nothing, a live pass or a command it reported would otherwise
// be recorded as proof for this head, which is the unawaited check #1449
// refuses.
func TestTestStep_RepairTurnThatLeftWorkRunningKeepsItsEditsAndLosesItsReport(t *testing.T) {
	t.Parallel()
	const agentSummary = "the repair agent's own summary"
	const reportedCommand = "go test ./reported/by/the/repair"
	const scenario = "browser history"
	// The adapter refuses this report only under the requirement, as the
	// native owned-children probe does.
	refusedReport := `{"summary":"` + agentSummary + `",` +
		`"commands_run":[{"command":"` + reportedCommand + `","exit_code":0}],` +
		`"scenarios_driven":[{"name":"` + scenario + `","result":"pass","live":true,"evidence":"history.png"}]}`
	for _, tc := range []struct {
		name       string
		isEditing  bool
		isSameHead bool
	}{
		{name: "a repair with edits keeps them under the step's own subject", isEditing: true},
		{name: "a repair that changed nothing records no pass and no command from its report", isSameHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			dir, baseSHA, headSHA := detachedRepo(t)
			const recheck = `{"findings":[],"summary":"","tested":["drove late response"],"testing_summary":"late response passed.","artifacts":[],` +
				`"scenarios":[{"name":"late response","result":"pass","live":true,"evidence":"late.png","reason":""}],"verdict":"go"}`
			var isRepairRequired, isEvidenceRequired []bool
			var evidencePrompts []string
			ag := &mockAgent{name: "test", runFn: func(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
				if !isRepairTurn(opts) {
					isEvidenceRequired = append(isEvidenceRequired, opts.RequireCompletedChildren)
					evidencePrompts = append(evidencePrompts, opts.Prompt)
					return &agent.Result{Output: json.RawMessage(recheck)}, nil
				}
				isRepairRequired = append(isRepairRequired, opts.RequireCompletedChildren)
				if tc.isEditing {
					if err := os.WriteFile(filepath.Join(dir, "fix.txt"), []byte("fixed"), 0o644); err != nil {
						return nil, err
					}
				}
				if !opts.RequireCompletedChildren {
					return &agent.Result{Output: json.RawMessage(refusedReport)}, nil
				}
				return nil, leftWorkError
			}}
			answered := marshalFindings(t, types.Findings{
				Items: []types.Finding{{ID: "test-1", Severity: "error", Action: types.ActionAutoFix, Description: "the late response is dropped"}},
				Scenarios: []types.TestScenario{
					{Name: "late response", Result: types.ScenarioResultFail, Live: true, Evidence: "late-old.png"},
					{Name: scenario, Result: types.ScenarioResultUntested, Reason: "dependencies are missing"},
				},
				Verdict:       types.TestVerdictNoGo,
				TestedHeadSHA: headSHA,
			})
			sctx := repairContext(t, ag, dir, baseSHA, headSHA, config.Commands{Test: "exit 0"}, answered)
			if tc.isSameHead {
				sctx.Shared.RecordLiveCheck(headSHA)
			}

			// Act
			outcome, err := (&TestStep{}).Execute(sctx)

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v, want the step to go on past the refused repair", err)
			}
			if outcome == nil || outcome.NeedsApproval {
				t.Fatalf("outcome = %#v, want the repair validated without a park", outcome)
			}
			if strings.Contains(outcome.Findings, types.FindingIDTestAgentLeftWork) {
				t.Fatalf("findings = %s, want no left-work park for a refused repair", outcome.Findings)
			}
			if len(isRepairRequired) != 1 || !isRepairRequired[0] {
				t.Fatalf("repair turns requiring completed children = %v, want one repair turn that does", isRepairRequired)
			}
			if len(isEvidenceRequired) != 1 || !isEvidenceRequired[0] {
				t.Fatalf("evidence turns requiring completed children = %v, want one evidence turn that does", isEvidenceRequired)
			}
			if strings.Contains(evidencePrompts[0], reportedCommand) || strings.Contains(evidencePrompts[0], agentSummary) {
				t.Fatalf("evidence prompt carries the refused repair's report:\n%s", evidencePrompts[0])
			}
			findings := parsedOutcomeFindings(t, outcome)
			for _, entry := range findings.Tested {
				if strings.Contains(entry, reportedCommand) {
					t.Fatalf("tested = %q, want nothing from the refused repair's commands", findings.Tested)
				}
			}
			for _, recorded := range findings.Scenarios {
				if recorded.Name == scenario && recorded.Result == types.ScenarioResultPass {
					t.Fatalf("scenario %q = %+v, want no pass from the refused repair's report", scenario, recorded)
				}
			}
			if tc.isEditing {
				if got := gitCmd(t, dir, "ls-tree", "--name-only", "HEAD", "fix.txt"); got != "fix.txt" {
					t.Fatalf("HEAD tree holds %q, want the repair's fix.txt kept", got)
				}
				if subject := gitCmd(t, dir, "log", "-1", "--format=%s"); strings.Contains(subject, agentSummary) {
					t.Fatalf("HEAD subject = %q, want the step's own subject, not the refused repair's summary", subject)
				}
			} else if got := gitCmd(t, dir, "rev-parse", "HEAD"); got != headSHA {
				t.Fatalf("HEAD = %s, want unchanged %s for a repair that changed nothing", got, headSHA)
			}
		})
	}
}

// Issue #470: a refused repair turn loses its scenarios, commands and summary,
// but a question it asked is an escalation to a person and never proof, so the
// step still parks on it for the operator instead of validating past it.
func TestTestStep_RefusedRepairStillAsksItsQuestion(t *testing.T) {
	t.Parallel()
	const question = "TestLegacyCopy pins the old wording, is it still wanted?"
	const agentSummary = "the repair agent's own summary"
	const reportedCommand = "go test ./reported/by/the/repair"
	const scenario = "browser history"
	refusedReport := `{"summary":"` + agentSummary + `",` +
		`"commands_run":[{"command":"` + reportedCommand + `","exit_code":0}],` +
		`"scenarios_driven":[{"name":"` + scenario + `","result":"pass","live":true,"evidence":"history.png"}],` +
		`"needs_decision":["` + question + `"]}`
	for _, tc := range []struct {
		name       string
		isEditing  bool
		isSameHead bool
	}{
		{name: "a repair with edits keeps them and its question", isEditing: true},
		{name: "a repair that changed nothing keeps only its question", isSameHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			dir, baseSHA, headSHA := detachedRepo(t)
			const recheck = `{"findings":[],"summary":"","tested":["drove late response"],"testing_summary":"late response passed.","artifacts":[],` +
				`"scenarios":[{"name":"late response","result":"pass","live":true,"evidence":"late.png","reason":""}],"verdict":"go"}`
			var evidencePrompts []string
			ag := &mockAgent{name: "test", runFn: func(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
				if !isRepairTurn(opts) {
					evidencePrompts = append(evidencePrompts, opts.Prompt)
					return &agent.Result{Output: json.RawMessage(recheck)}, nil
				}
				if tc.isEditing {
					if err := os.WriteFile(filepath.Join(dir, "fix.txt"), []byte("fixed"), 0o644); err != nil {
						return nil, err
					}
				}
				if !opts.RequireCompletedChildren {
					return nil, fmt.Errorf("repair turn must require completed children")
				}
				// The adapter returns the finished output beside the refusal.
				return &agent.Result{Output: json.RawMessage(refusedReport)}, leftWorkError
			}}
			answered := marshalFindings(t, types.Findings{
				Items: []types.Finding{{ID: "test-1", Severity: "error", Action: types.ActionAutoFix, Description: "the late response is dropped"}},
				Scenarios: []types.TestScenario{
					{Name: "late response", Result: types.ScenarioResultFail, Live: true, Evidence: "late-old.png"},
					{Name: scenario, Result: types.ScenarioResultUntested, Reason: "dependencies are missing"},
				},
				Verdict:       types.TestVerdictNoGo,
				TestedHeadSHA: headSHA,
			})
			sctx := repairContext(t, ag, dir, baseSHA, headSHA, config.Commands{Test: "exit 0"}, answered)
			if tc.isSameHead {
				sctx.Shared.RecordLiveCheck(headSHA)
			}

			// Act
			outcome, err := (&TestStep{}).Execute(sctx)

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v, want the step to go on past the refused repair", err)
			}
			if outcome == nil || !outcome.NeedsApproval || outcome.AutoFixable {
				t.Fatalf("outcome = %#v, want a park for the operator that no automatic round answers", outcome)
			}
			findings := parsedOutcomeFindings(t, outcome)
			if !slices.ContainsFunc(findings.Items, func(item types.Finding) bool {
				return item.Description == question && item.ActionOrDefault() == types.ActionAskUser
			}) {
				t.Fatalf("findings = %+v, want the refused repair's question as an ask-user finding", findings.Items)
			}
			if strings.Contains(outcome.Findings, types.FindingIDTestAgentLeftWork) {
				t.Fatalf("findings = %s, want no left-work park for a refused repair", outcome.Findings)
			}
			for _, prompt := range evidencePrompts {
				if strings.Contains(prompt, reportedCommand) || strings.Contains(prompt, agentSummary) {
					t.Fatalf("evidence prompt carries the refused repair's report:\n%s", prompt)
				}
			}
			for _, entry := range findings.Tested {
				if strings.Contains(entry, reportedCommand) {
					t.Fatalf("tested = %q, want nothing from the refused repair's commands", findings.Tested)
				}
			}
			for _, recorded := range findings.Scenarios {
				if recorded.Name == scenario && recorded.Result == types.ScenarioResultPass {
					t.Fatalf("scenario %q = %+v, want no pass from the refused repair's report", scenario, recorded)
				}
			}
			if tc.isEditing {
				if got := gitCmd(t, dir, "ls-tree", "--name-only", "HEAD", "fix.txt"); got != "fix.txt" {
					t.Fatalf("HEAD tree holds %q, want the repair's fix.txt kept", got)
				}
				if subject := gitCmd(t, dir, "log", "-1", "--format=%s"); strings.Contains(subject, agentSummary) {
					t.Fatalf("HEAD subject = %q, want the step's own subject, not the refused repair's summary", subject)
				}
			} else if got := gitCmd(t, dir, "rev-parse", "HEAD"); got != headSHA {
				t.Fatalf("HEAD = %s, want unchanged %s for a repair that changed nothing", got, headSHA)
			}
		})
	}
}

// Issue #470, with issue #124's one-shot bound: a refused repair that changed
// nothing may have run a command the operator allowed once, and its report is
// gone. The same-head evidence turn must be told the report was discarded and
// the allowance may be spent, never that the repair returned no report. A
// repair that really returned no report still says so, so the receipt follows
// the refusal itself and not an empty report.
func TestTestStep_RefusedSameHeadRepairReceiptTreatsABoundCommandAsSpent(t *testing.T) {
	t.Parallel()
	const operatorInstruction = "Run make e2e-staging at most once."
	const noReport = "(the repair turn returned no report)"
	const discarded = "discarded the turn's report, except the questions it asked"
	const spent = "treat that allowance as already used: do not run it again"
	for _, tc := range []struct {
		name      string
		isRefused bool
	}{
		{name: "a refused repair's receipt says its report was discarded", isRefused: true},
		{name: "a repair that returned no report says so", isRefused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			dir, baseSHA, headSHA := detachedRepo(t)
			var evidencePrompts []string
			ag := &mockAgent{name: "test", runFn: func(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
				if !isRepairTurn(opts) {
					evidencePrompts = append(evidencePrompts, opts.Prompt)
					return &agent.Result{Output: json.RawMessage(passingScenarioFindingsJSON)}, nil
				}
				if tc.isRefused {
					return nil, leftWorkError
				}
				return &agent.Result{Output: json.RawMessage(`{}`)}, nil
			}}
			answered := marshalFindings(t, types.Findings{
				Items:         []types.Finding{{ID: "test-1", Severity: "error", Action: types.ActionAutoFix, Description: "the staging check fails", UserInstructions: operatorInstruction}},
				Scenarios:     []types.TestScenario{{Name: "staging check", Result: types.ScenarioResultFail, Live: true, Evidence: "staging.log"}},
				Verdict:       types.TestVerdictNoGo,
				TestedHeadSHA: headSHA,
			})
			sctx := repairContext(t, ag, dir, baseSHA, headSHA, config.Commands{Test: "exit 0"}, answered)
			sctx.Shared.RecordLiveCheck(headSHA)

			// Act
			if _, err := (&TestStep{}).Execute(sctx); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			// Assert
			if len(evidencePrompts) != 1 {
				t.Fatalf("evidence turns = %d, want one", len(evidencePrompts))
			}
			prompt := evidencePrompts[0]
			if !strings.Contains(prompt, operatorInstruction) {
				t.Fatalf("evidence prompt lost the operator's bound:\n%s", prompt)
			}
			for _, want := range []struct {
				text      string
				isPresent bool
			}{
				{discarded, tc.isRefused},
				{spent, tc.isRefused},
				{noReport, !tc.isRefused},
			} {
				if strings.Contains(prompt, want.text) != want.isPresent {
					t.Errorf("evidence prompt holds %q: %v, want %v:\n%s", want.text, !want.isPresent, want.isPresent, prompt)
				}
			}
		})
	}
}
