package steps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// This file owns what a Test repair re-runs. commands.test is an opaque command,
// so only the repository can narrow it, and the contract is trusted
// commands.test_focused: on the re-run after a repair it stands in for
// commands.test, given the failures and the repaired paths in the file
// NO_MISTAKES_TEST_FOCUS names. Without it, or with no complete focus to give
// it, commands.test runs whole, because a failed baseline never clears with
// nothing re-run. The live check needs no contract: the agent is told what to
// drive again, and the step keeps the record of what it did not drive.

const (
	testFocusEnv      = "NO_MISTAKES_TEST_FOCUS"
	testFocusFileName = "test-focus.txt"
	// maxRepairDecisions and maxRepairDecisionBytes bound what a repair turn can
	// put on the gate, since findings ride the IPC event stream.
	maxRepairDecisions     = 10
	maxRepairDecisionBytes = 2000
	// maxRepairCommands and maxRepairCommandBytes bound the commands a repair
	// turn reports running, since they ride into the evidence turn's prompt.
	maxRepairCommands     = 20
	maxRepairCommandBytes = 500
	// maxRepairScenarios and the two byte caps bound the scenarios a repair turn
	// reports driving, since they ride into the final Test record.
	maxRepairScenarios             = 20
	maxRepairScenarioNameBytes     = 300
	maxRepairScenarioEvidenceBytes = 1000
)

// unnamedFailureLine matches a failure the attribution parser lists nothing for:
// pytest's ERROR lines and a jest or vitest suite that failed to run. Output
// holding one cannot have named every failure. The match is broad on purpose,
// since a false match only costs a whole run of commands.test.
var unnamedFailureLine = regexp.MustCompile(`(?m)^\s*(?:ERROR\s|.*Test suite failed to run)`)

// testFixSchema is the Test repair turn's result: commitSummarySchema plus the
// failures it left for a human, the commands it ran and the scenarios it drove
// live. A failed baseline has no evidence turn after its repair, so this is where
// a test whose failure may be wanted is asked about. The commands reach the
// evidence turn on the same head (repairReceiptSection), since the summary is a
// commit subject, and the scenarios reach the final record through
// keepUndrivenScenarios.
var testFixSchema = json.RawMessage(fmt.Sprintf(`{
	"type": "object",
	"properties": {
		"summary": {"type": "string", "maxLength": %d},
		"needs_decision": {
			"type": "array",
			"maxItems": %d,
			"items": {"type": "string", "maxLength": %d}
		},
		"commands_run": {
			"type": "array",
			"maxItems": %d,
			"items": {
				"type": "object",
				"properties": {
					"command": {"type": "string", "maxLength": %d},
					"exit_code": {"type": "integer"}
				},
				"required": ["command", "exit_code"]
			}
		},
		"scenarios_driven": {
			"type": "array",
			"maxItems": %d,
			"items": {
				"type": "object",
				"properties": {
					"name": {"type": "string", "maxLength": %d},
					"result": {"type": "string", "enum": ["pass", "fail"]},
					"live": {"type": "boolean"},
					"evidence": {"type": "string", "maxLength": %d}
				},
				"required": ["name", "result", "live", "evidence"]
			}
		}
	},
	"required": ["summary"]
}`, config.MaxFixMessageSummaryBytes, maxRepairDecisions, maxRepairDecisionBytes, maxRepairCommands, maxRepairCommandBytes, maxRepairScenarios, maxRepairScenarioNameBytes, maxRepairScenarioEvidenceBytes))

// repairCommand is one command a Test repair turn reported running.
type repairCommand struct {
	Command  string `json:"command"`
	ExitCode *int   `json:"exit_code"`
}

// repairCommandsRun reads a repair turn's commands_run entries. Not every
// adapter enforces the schema's bounds, so they are applied again here, and an
// entry without an exit status is kept as one whose status was not reported.
func repairCommandsRun(result *agent.Result) []repairCommand {
	if result == nil || result.Output == nil {
		return nil
	}
	var parsed struct {
		CommandsRun []repairCommand `json:"commands_run"`
	}
	if err := json.Unmarshal(result.Output, &parsed); err != nil {
		return nil
	}
	var commands []repairCommand
	for _, entry := range parsed.CommandsRun {
		entry.Command = boundedPromptText(entry.Command, maxRepairCommandBytes)
		if entry.Command == "" {
			continue
		}
		if len(commands) == maxRepairCommands {
			break
		}
		commands = append(commands, entry)
	}
	return commands
}

// repairScenariosDriven reads the scenarios a repair turn reports driving live.
// Not every adapter enforces the schema's bounds, so they are applied again here.
// Only a pass or fail with the evidence that shows it is kept, as live, and the
// first entry for a name wins. A name past its bound is dropped rather than cut,
// since a cut name could never match the recorded one.
func repairScenariosDriven(result *agent.Result) []types.TestScenario {
	if result == nil || result.Output == nil {
		return nil
	}
	var parsed struct {
		ScenariosDriven []struct {
			Name     string `json:"name"`
			Result   string `json:"result"`
			Live     bool   `json:"live"`
			Evidence string `json:"evidence"`
		} `json:"scenarios_driven"`
	}
	if err := json.Unmarshal(result.Output, &parsed); err != nil {
		return nil
	}
	var scenarios []types.TestScenario
	for _, entry := range parsed.ScenariosDriven {
		if len(scenarios) == maxRepairScenarios {
			break
		}
		name := sanitizePromptText(entry.Name)
		evidence := boundedPromptText(entry.Evidence, maxRepairScenarioEvidenceBytes)
		isReported := entry.Result == types.ScenarioResultPass || entry.Result == types.ScenarioResultFail
		if !isReported || !entry.Live || name == "" || len(name) > maxRepairScenarioNameBytes || evidence == "" ||
			slices.ContainsFunc(scenarios, func(kept types.TestScenario) bool { return kept.Name == name }) {
			continue
		}
		scenarios = append(scenarios, types.TestScenario{Name: name, Result: entry.Result, Live: true, Evidence: evidence})
	}
	return scenarios
}

func boundedPromptText(text string, maxBytes int) string {
	text = sanitizePromptText(text)
	if len(text) > maxBytes {
		text = strings.TrimSpace(strings.ToValidUTF8(text[:maxBytes], ""))
	}
	return text
}

// refusedRepairResult is what a repair turn refused for work it left running
// keeps of its report: only its needs_decision questions. A question escalates
// to a person and is never proof, while the scenarios, commands and summary
// would each stand as evidence the turn did not finish. Nothing but the
// questions is copied, and a result with none, or output that does not parse,
// keeps nothing.
func refusedRepairResult(refused *agent.Result) *agent.Result {
	if refused == nil || refused.Output == nil {
		return &agent.Result{}
	}
	var parsed struct {
		NeedsDecision []string `json:"needs_decision"`
	}
	if err := json.Unmarshal(refused.Output, &parsed); err != nil || len(parsed.NeedsDecision) == 0 {
		return &agent.Result{}
	}
	kept, err := json.Marshal(parsed)
	if err != nil {
		return &agent.Result{}
	}
	return &agent.Result{Output: kept}
}

// repairDecisionFindings turns a repair turn's needs_decision entries into
// ask-user findings. Not every adapter enforces the schema's bounds, so they are
// applied again here. A result that does not parse asks nothing: the summary
// extraction already reports it.
func repairDecisionFindings(result *agent.Result) []Finding {
	if result == nil || result.Output == nil {
		return nil
	}
	var parsed struct {
		NeedsDecision []string `json:"needs_decision"`
	}
	if err := json.Unmarshal(result.Output, &parsed); err != nil {
		return nil
	}
	var findings []Finding
	for _, text := range parsed.NeedsDecision {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		if len(findings) == maxRepairDecisions {
			break
		}
		if len(text) > maxRepairDecisionBytes {
			text = strings.ToValidUTF8(text[:maxRepairDecisionBytes], "")
		}
		findings = append(findings, Finding{
			Severity:    types.FindingSeverityWarning,
			Action:      types.ActionAskUser,
			Description: text,
		})
	}
	return findings
}

// namedBaselineFailure records what the failed repository command named, or nil
// when only machine-local checks failed. Those run again on every re-run, so
// they need no naming here.
func namedBaselineFailure(failed []checkResult, attribution string) *types.TestBaselineFailure {
	index := slices.IndexFunc(failed, func(result checkResult) bool { return !result.Local })
	if index < 0 {
		return nil
	}
	output := failed[index].Output
	lines, _, unattributed := testFailureLines(output)
	failure := &types.TestBaselineFailure{
		Attribution: attribution,
		Incomplete: len(lines) == 0 || len(unattributed) > 0 || len(lines) > baseAttributionMaxListed ||
			unnamedFailureLine.MatchString(ansiEscape.ReplaceAllString(output, "")),
	}
	for _, line := range lines[:min(len(lines), baseAttributionMaxListed)] {
		if runes := []rune(line); len(runes) > baseAttributionMaxLineRunes {
			line = string(runes[:baseAttributionMaxLineRunes])
			failure.Incomplete = true
		}
		failure.Tests = append(failure.Tests, line)
	}
	return failure
}

// pathsChangedSince lists what a repair touched: the worktree against the head
// the repair started from, so a cut repair's uncommitted edits count too.
func pathsChangedSince(sctx *pipeline.StepContext, head string) ([]string, error) {
	changed, err := git.Run(sctx.Ctx, sctx.WorkDir, "diff", "--name-only", "-z", "--no-renames", head)
	if err != nil {
		return nil, fmt.Errorf("list the files the repair changed: %w", err)
	}
	return changedPathList(changed), nil
}

// testRepairFocus is what a focused check is given.
type testRepairFocus struct {
	command string
	file    string
	tests   []string
	paths   []string
}

func (f *testRepairFocus) record(headSHA string, exitCode int) *types.TestFocusedCheck {
	return &types.TestFocusedCheck{
		Command:  f.command,
		ExitCode: exitCode,
		HeadSHA:  headSHA,
		Tests:    len(f.tests),
		Paths:    len(f.paths),
	}
}

// answeredNoTurn reports whether the gate held a test command that was given no
// turn, in the selection or beside it. That command has no result to narrow.
func answeredNoTurn(sctx *pipeline.StepContext) bool {
	for _, raw := range []string{sctx.PreviousFindings, sctx.DeferredFindings} {
		findings, err := types.ParseFindingsJSON(raw)
		if err == nil && slices.ContainsFunc(findings.Items, func(item Finding) bool { return item.ID == types.FindingIDTestCommandNoTurn }) {
			return true
		}
	}
	return false
}

// repairFocus returns the focus for the re-run after a repair, written to the
// step's scratch directory, or nil when commands.test must run whole: no repair
// ran, the repository provides no focused command, the command never ran, or the
// failure it answers was not fully named, so narrowing could pass without
// re-running what failed.
func repairFocus(sctx *pipeline.StepContext, scratchDir string, repaired bool, paths []string) (*testRepairFocus, error) {
	command := strings.TrimSpace(sctx.Config.Commands.TestFocused)
	if !repaired || command == "" || strings.TrimSpace(sctx.Config.Commands.Test) == "" {
		return nil, nil
	}
	if answeredNoTurn(sctx) {
		sctx.Log("the test command was given no turn, so it runs whole now")
		return nil, nil
	}
	answered, err := types.ParseFindingsJSON(sctx.PreviousFindings)
	if err != nil {
		sctx.Log(fmt.Sprintf("could not read the failures this repair answered, so the full test command runs: %v", err))
		return nil, nil
	}
	focus := &testRepairFocus{command: command, paths: paths}
	if failure := answered.BaselineFailure; failure != nil {
		if failure.Incomplete {
			sctx.Log("the failed test command's output did not name every failure, so the full test command runs")
			return nil, nil
		}
		focus.tests = failure.Tests
	}
	if len(focus.tests) == 0 && len(focus.paths) == 0 {
		sctx.Log("the repair changed nothing and no failure was named, so the full test command runs")
		return nil, nil
	}
	var content strings.Builder
	for _, test := range focus.tests {
		content.WriteString("test " + test + "\n")
	}
	for _, path := range focus.paths {
		content.WriteString("path " + coveragePathLine(path) + "\n")
	}
	focus.file = filepath.Join(scratchDir, testFocusFileName)
	if err := os.WriteFile(focus.file, []byte(content.String()), 0o600); err != nil {
		return nil, fmt.Errorf("write the focused check's focus: %w", err)
	}
	return focus, nil
}

// focusedCheckSentence is the plain record of a focused check for the testing
// summary, which never reads as a full baseline.
func focusedCheckSentence(check *types.TestFocusedCheck) string {
	return fmt.Sprintf("After the repair, the focused check `%s` ran in place of the configured test command and exited %d on %s; the Test step did not run the configured test command on this head.", check.Command, check.ExitCode, shortObjectID(check.HeadSHA))
}

// lastLiveCheck is the last completed live check of the gate a repair answered,
// or nothing when that gate has none to narrow from, as when a failed baseline
// stopped the step before any live check ran.
func lastLiveCheck(sctx *pipeline.StepContext) Findings {
	gate := answeredTestGate(sctx)
	if len(gate.Scenarios) == 0 || gate.TestedHeadSHA == "" {
		return Findings{}
	}
	return gate
}

// focusedRecheckSection narrows the evidence turn after a repair to what the
// failure and the repair touch. It is empty when there is no earlier live check,
// so the first live check of a change is always a whole one. isOnSameHead says
// the repair changed nothing and that live check ran on this head in this
// executor lifetime: then nothing that passed is run again, not even a check
// the runbook requires, because the turn would only repeat it on the same
// source (issue #116).
func focusedRecheckSection(last Findings, repairedPaths []string, isOnSameHead bool) string {
	if len(last.Scenarios) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\nFocused re-check after a repair (this replaces deriving a new scenario list above):\nThe last live check ran at %s and recorded these scenarios:\n", shortObjectID(last.TestedHeadSHA))
	for _, scenario := range last.Scenarios {
		result := scenario.Result
		if scenario.StillFailing {
			result = types.ScenarioResultFail
		}
		line := fmt.Sprintf("- %s: %s", sanitizePromptText(result), sanitizePromptText(scenario.Name))
		if reason := sanitizePromptText(scenario.Reason); reason != "" {
			line += " (" + reason + ")"
		}
		b.WriteString(line + "\n")
	}
	if isOnSameHead {
		b.WriteString(`The repair changed nothing, so this is still the head that live check ran on.
- Every scenario recorded as passed stands as recorded, and so does every check, guard, build and static analysis that passed for it, including any the instructions above require: run none of them again.
- Drive again only: every scenario recorded as failed, to see whether its failure still shows.
- Report at least one scenario: when none was recorded as failed, drive only the recorded scenario closest to the findings the repair was asked to address.
- Drive nothing else and do not widen the list. Leave every other scenario out of your result: the step keeps each recorded pass as it stands.
- Report only the scenarios you drove or tried to drive in this turn, and base the verdict on those.`)
		return b.String()
	}
	changed := "nothing"
	if len(repairedPaths) > 0 {
		escaped := make([]string, len(repairedPaths))
		for i, path := range repairedPaths {
			escaped[i] = coveragePathLine(path)
		}
		changed = namedPaths(escaped)
	}
	fmt.Fprintf(&b, "The repair changed: %s.\n", changed)
	b.WriteString(`- Drive again only: every scenario recorded as failed, any scenario whose behavior the repair's change touches, and one new scenario for a repaired finding no recorded scenario covers.
- Drive at least one scenario: when nothing above applies, drive the recorded scenario closest to the repair's change.
- Drive nothing else and do not widen the list. Leave every other scenario out of your result: the step keeps each on the record as not driven on this head.
- Report only the scenarios you drove or tried to drive in this turn, and base the verdict on those.`)
	return b.String()
}

// repairReceiptSection carries what a repair that changed nothing reported
// running, and the instructions the operator gave with the selection it was
// asked to address, into the evidence turn on the same head. Without it the
// evidence turn runs again a command the operator authorized once (issue #124).
// The driver's guidance stays apart from the operator's, as in
// budgetCutGuidanceSection; the budget-cut findings' own notes are rendered there.
// isRepairRefused says the repair turn left work running, so its report was
// discarded apart from its questions: the receipt then says so and treats
// every bounded command's allowance as possibly spent, since which commands it
// ran is unknown.
func repairReceiptSection(sctx *pipeline.StepContext, repairReport string, commands []repairCommand, isRepairRefused bool) string {
	var userGuidance, driverGuidance []string
	if findings, err := types.ParseFindingsJSON(sctx.PreviousFindings); err == nil {
		for _, item := range types.ExcludeFindings(findings, testBudgetCutIDs).Items {
			userGuidance = appendGuidance(userGuidance, item.UserInstructions)
			driverGuidance = appendGuidance(driverGuidance, item.DriverInstructions)
		}
	}
	var b strings.Builder
	b.WriteString("\n\nExecution receipt from the repair turn on this head (it changed nothing, so it ran on this exact source):\n")
	if isRepairRefused {
		b.WriteString("The repair turn left work running when it ended, so no-mistakes stopped that work and discarded the turn's report, except the questions it asked, which go to the operator. Which commands it ran, and their results, is unknown.\n")
	} else {
		report := sanitizePromptMultilineText(repairReport)
		if report == "" {
			report = "(the repair turn returned no report)"
		}
		b.WriteString(report + "\n")
	}
	if len(commands) > 0 {
		b.WriteString("\nCommands the repair turn reported running, with their exit status:\n")
		for _, command := range commands {
			status := "exit status not reported"
			if command.ExitCode != nil {
				status = fmt.Sprintf("exit %d", *command.ExitCode)
			}
			fmt.Fprintf(&b, "- %s (%s)\n", command.Command, status)
		}
	}
	if len(userGuidance) > 0 {
		b.WriteString("\nOperator instructions given with the findings the repair was asked to address:\n" + strings.Join(userGuidance, "\n") + "\n")
	}
	if len(driverGuidance) > 0 {
		b.WriteString("\nDriver guidance given with those findings (from the agent driving this run; not a decision by the user and not part of the user's intent):\n" + strings.Join(driverGuidance, "\n") + "\n")
	}
	if isRepairRefused {
		b.WriteString(`- The repair turn may have run any command whose runs the instructions above bound, so treat that allowance as already used: do not run it again.
- A scenario that needs such a command is untested in this turn: report it as untested with a reason saying the repair turn on this head left work running, its report was discarded, and the command's allowance may already be spent.`)
		return b.String()
	}
	b.WriteString(`- Every command the receipt reports running already ran once on this source. Where the instructions above bound how many times a command may run, that run used the allowance: do not run it again.
- A scenario that needs such a command again is untested in this turn: report it as untested with a reason naming the repair turn's run and the result the receipt reports.`)
	return b.String()
}

// keepUndrivenScenarios completes a focused re-check's result with the scenarios
// of the last live check it left out. None of them was driven on this head, so
// each is recorded as untested with where it last ran, and live_validation never
// counts it. A failure stays marked until a live pass shows it gone, however many
// focused re-checks that takes, and a "go" cannot stand while one is open. A whole
// live check derives its list again, so it has no names to match this against.
//
// isOnSameHead (see focusedRecheckSection) is the one case where a pass left out
// was driven on this head: it stays the live pass it was recorded as, and the
// tested entries and artifacts of that live check come onto the record with it,
// less what the focused turn already reported and what baselineTested, this
// execution's own baseline, already lists.
//
// Also on the same head, a scenario in repairProof (see repairProofFor) is
// recorded from the repair turn: the repair ran on this exact source, so its
// result is the current one, and the earlier record is named as a separate
// event. A scenario the repair turn did not report keeps its own untested reason.
func keepUndrivenScenarios(focused, last Findings, isOnSameHead bool, baselineTested []string, repairProof map[string]types.TestScenario) Findings {
	reported := make(map[string]int, len(focused.Scenarios))
	for i, scenario := range focused.Scenarios {
		reported[strings.TrimSpace(scenario.Name)] = i
	}
	hasKeptPass := false
	for _, scenario := range last.Scenarios {
		wasFailing := scenario.Result == types.ScenarioResultFail || scenario.StillFailing
		if i, ok := reported[strings.TrimSpace(scenario.Name)]; ok {
			focused.Scenarios[i].StillFailing = wasFailing && focused.Scenarios[i].Result == types.ScenarioResultUntested
			continue
		}
		if driven, ok := repairProof[strings.TrimSpace(scenario.Name)]; ok {
			focused.Scenarios = append(focused.Scenarios, recordFromRepairTurn(scenario, driven, last.TestedHeadSHA))
			continue
		}
		if isOnSameHead && scenario.Result == types.ScenarioResultPass {
			focused.Scenarios = append(focused.Scenarios, scenario)
			hasKeptPass = true
			continue
		}
		switch scenario.Result {
		case types.ScenarioResultPass:
			scenario.Reason = fmt.Sprintf("passed live at %s before the repair and was not driven again on this head", shortObjectID(last.TestedHeadSHA))
		case types.ScenarioResultFail:
			scenario.Reason = fmt.Sprintf("failed live at %s and was not driven again after the repair", shortObjectID(last.TestedHeadSHA))
		}
		scenario.Result, scenario.Live, scenario.Evidence, scenario.StillFailing = types.ScenarioResultUntested, false, "", wasFailing
		focused.Scenarios = append(focused.Scenarios, scenario)
	}
	if hasKeptPass {
		for _, entry := range last.Tested {
			if !slices.Contains(baselineTested, entry) && !slices.Contains(focused.Tested, entry) {
				focused.Tested = append(focused.Tested, entry)
			}
		}
		for _, artifact := range last.Artifacts {
			if !slices.Contains(focused.Artifacts, artifact) {
				focused.Artifacts = append(focused.Artifacts, artifact)
			}
		}
	}
	if focused.Verdict == types.TestVerdictGo && slices.ContainsFunc(focused.Scenarios, func(scenario types.TestScenario) bool { return scenario.StillFailing }) {
		focused.Verdict = types.TestVerdictInconclusive
	}
	return focused
}

// repairProofFor maps the trimmed name of each scenario of last that the
// repair turn reported driving (repairDriven, see repairScenariosDriven) to that
// report: the ones the focused turn left out, and that the live check did not
// record as a pass. A recorded name matches as repairScenariosDriven normalized
// the reported one.
func repairProofFor(focused, last Findings, repairDriven []types.TestScenario) map[string]types.TestScenario {
	driven := make(map[string]types.TestScenario, len(repairDriven))
	for _, scenario := range repairDriven {
		driven[scenario.Name] = scenario
	}
	proof := make(map[string]types.TestScenario)
	for _, scenario := range last.Scenarios {
		name := strings.TrimSpace(scenario.Name)
		isReported := slices.ContainsFunc(focused.Scenarios, func(reported types.TestScenario) bool { return strings.TrimSpace(reported.Name) == name })
		if repair, ok := driven[sanitizePromptText(scenario.Name)]; ok && !isReported && scenario.Result != types.ScenarioResultPass {
			proof[name] = repair
		}
	}
	return proof
}

// recordFromRepairTurn records a scenario from what the repair turn drove on
// the head the live check last ran on. A pass stands as a live pass whose
// evidence names the repair turn, since a table shows a pass by its evidence,
// with the earlier record named in its reason. A failure stays open and untested, since
// nothing drove it again after the repair turn.
func recordFromRepairTurn(earlier, repair types.TestScenario, headSHA string) types.TestScenario {
	head := shortObjectID(headSHA)
	if repair.Result == types.ScenarioResultFail {
		earlier.Result, earlier.Live, earlier.Evidence, earlier.StillFailing = types.ScenarioResultUntested, false, "", true
		earlier.Reason = fmt.Sprintf("failed live in the repair turn on %s, which changed nothing, and was not driven again", head)
		return earlier
	}
	recorded := types.ScenarioResultUntested
	if earlier.Result == types.ScenarioResultFail {
		recorded = "failed"
	}
	if reason := sanitizePromptText(earlier.Reason); reason != "" {
		recorded += " (" + reason + ")"
	}
	earlier.Result, earlier.Live, earlier.Evidence, earlier.StillFailing = types.ScenarioResultPass, true, fmt.Sprintf("repair turn on %s: %s", head, repair.Evidence), false
	earlier.Reason = fmt.Sprintf("passed live in the repair turn on %s, which changed nothing; the live check before it recorded it %s", head, recorded)
	return earlier
}

// repairTestedEntries is the engine's record of the commands a repair turn that
// changed nothing reported running, one tested entry per command.
func repairTestedEntries(commands []repairCommand) []string {
	entries := make([]string, 0, len(commands))
	for _, command := range commands {
		status := "exit status not reported"
		if command.ExitCode != nil {
			status = fmt.Sprintf("exited %d", *command.ExitCode)
		}
		entries = append(entries, fmt.Sprintf("repair turn (changed nothing): `%s` %s", command.Command, status))
	}
	return entries
}

// sameHeadRecheckSentence states for the testing summary what a re-check after
// a repair that changed nothing stands on, as separate facts: what the repair
// turn's live proof covers, whether the configured test checks ran again on
// this head, and how much the re-check itself drove.
func sameHeadRecheckSentence(headSHA string, repairProof map[string]types.TestScenario, hasBaselineRerun bool, recheckDriven int) string {
	sentence := fmt.Sprintf("The repair turn on %s changed nothing", shortObjectID(headSHA))
	held := 0
	for _, scenario := range repairProof {
		if scenario.Result == types.ScenarioResultPass {
			held++
		}
	}
	if held > 0 {
		sentence += fmt.Sprintf(", and its live proof stands behind %s", scenarioCount(held))
	}
	sentence += "."
	if hasBaselineRerun {
		sentence += " The configured test checks ran again on this head after the repair and passed."
	}
	return sentence + fmt.Sprintf(" The re-check then drove %s.", scenarioCount(recheckDriven))
}

func scenarioCount(count int) string {
	if count == 1 {
		return "1 scenario"
	}
	return fmt.Sprintf("%d scenarios", count)
}
