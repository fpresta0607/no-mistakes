package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/shellenv"
)

// codexAgent spawns the codex CLI for each invocation.
type codexAgent struct {
	bin       string
	extraArgs []string
	subprocessContext
	// disableProjectSettings is the resolved, trusted-only opt-out. When true,
	// buildArgs suppresses codex's project-level settings/instructions surface.
	disableProjectSettings bool
}

func (a *codexAgent) Name() string { return "codex" }

// SupportsSessionResume reports codex's native durable-session capability:
// `codex exec --json` emits thread.started with a thread_id, and
// `codex exec resume <id> -` continues that thread with the prompt on stdin.
func (a *codexAgent) SupportsSessionResume() bool { return true }

func (a *codexAgent) ReportsAgentAttempts() bool { return true }

// NeutralizesGateInstructions reports whether codex is currently launched with
// the target repo's project-level settings/instructions suppressed. It is
// meaningful only under the opt-out (disableProjectSettings): the gate only
// consults it when the repo opted out. Under the opt-out buildArgs always
// passes `-c project_doc_max_bytes=0` after every operator argument, and codex
// applies the later of two -c values for one key, so the effective value is 0
// even when the operator pinned a larger project_doc_max_bytes globally for the
// repositories that load their AGENTS.md. Verified empirically: with the project
// doc loaded codex adopts the AGENTS.md identity; with project_doc_max_bytes=0
// (plus --ignore-rules) it does not.
func (a *codexAgent) NeutralizesGateInstructions() bool {
	return a.disableProjectSettings
}

func (a *codexAgent) Run(ctx context.Context, opts RunOpts) (*Result, error) {
	classify := func(err error) (string, bool) {
		if IsTerminalProviderError(err) {
			return "", false
		}
		return classifyTransient(err)
	}
	return runWithRetry(ctx, "codex", opts, claudeMaxRetries, classify, nil, nil, func() (*Result, error) {
		return a.runOnce(ctx, opts)
	})
}

func (a *codexAgent) runOnce(ctx context.Context, opts RunOpts) (*Result, error) {
	schemaPath := ""
	validationSchema := opts.JSONSchema
	if len(opts.JSONSchema) > 0 {
		f, err := os.CreateTemp("", "no-mistakes-codex-schema-*.json")
		if err != nil {
			return nil, fmt.Errorf("codex schema temp file: %w", err)
		}
		schemaPath = f.Name()
		schema, err := codexOutputSchema(opts.JSONSchema)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(schemaPath)
			return nil, fmt.Errorf("codex schema normalize: %w", err)
		}
		validationSchema = schema
		if _, err := f.Write(schema); err != nil {
			_ = f.Close()
			_ = os.Remove(schemaPath)
			return nil, fmt.Errorf("codex schema temp file write: %w", err)
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(schemaPath)
			return nil, fmt.Errorf("codex schema temp file close: %w", err)
		}
		defer os.Remove(schemaPath)
	}

	resumeID := ""
	if opts.Session != nil {
		resumeID = opts.Session.ID
	}
	args := a.buildArgs(schemaPath, resumeID)
	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Dir = opts.CWD
	cmd.Stdin = strings.NewReader(opts.Prompt)
	cmd.Env = a.gitSafeEnv(opts.CWD, opts.Env)
	shellenv.ConfigureShellCommand(cmd)

	var stderrBuf []byte
	var stderrWG sync.WaitGroup
	started, err := startNativeAgentCommand(cmd, opts.Desktop, nativeAgentActivityObserver(opts, "codex"), opts.RequireCompletedChildren)
	if err != nil {
		return nil, fmt.Errorf("codex start: %w", err)
	}
	defer started.closePipes()
	pid := started.pid()
	emitAgentStarted(opts, "codex", pid)

	stderrWG.Add(1)
	go func() {
		defer stderrWG.Done()
		stderrBuf, _ = io.ReadAll(started.stderr)
	}()

	var usage TokenUsage
	var lastMessage string
	var resultReceived bool
	var codexErr string
	var threadID string
	metrics := newCodexMetricsAccumulator()
	// An error return carries the same session facts the success path sets
	// below, so cumulative thread usage is never read as a per-round delta.
	partialResult := func() *Result {
		res := resultFromUsage(usage)
		if res != nil {
			res.SessionID = threadID
			res.Resumed = resumeID != ""
			res.SessionUsageCumulative = true
		}
		return res
	}
	// finishedResult builds the Result of the turn's final message. The success
	// path returns it, and so does a turn the owned-children check refused after
	// it finished (ErrCompletionUnverified).
	finishedResult := func() (*Result, error) {
		// Codex's strict output mode treats every property as required after
		// addAdditionalPropertiesFalse, but it may still omit properties that were
		// optional in the caller's schema. The normalized schema makes those fields
		// nullable; materialize them as null before the shared validator sees the
		// response so omission remains compatible without weakening required fields.
		message := codexFillNullableRequiredFields(lastMessage, opts.JSONSchema)
		res, err := finalizeTextResult("codex", message, validationSchema, usage)
		if res != nil {
			res.SessionID = threadID
			res.Resumed = resumeID != ""
			// codex reports usage cumulatively across a resumed thread and does not
			// surface cache-creation cost, so mark both so the pipeline records
			// correct per-round deltas and an honest unknown for cache creation.
			res.SessionUsageCumulative = true
			m := metrics.metrics()
			res.Metrics = &m
			res.Model, res.ModelProvider = resolveCodexModel(threadID, time.Now())
		}
		return res, err
	}
	if err := parseCodexEvents(ctx, started.stdout, opts.OnChunk, &usage, &lastMessage, &resultReceived, &codexErr, &threadID, metrics); err != nil {
		err = started.waitAfterParseError(err)
		if !started.closedByWaitDelay(err) || lastMessage == "" || codexErr != "" {
			stderrWG.Wait()
			retErr := fmt.Errorf("codex parse events (result received: %t): %w", resultReceived, err)
			if detail := strings.TrimSpace(strings.Join([]string{codexErr, string(stderrBuf)}, "\n")); detail != "" {
				retErr = fmt.Errorf("%w: %s", retErr, detail)
			}
			if isNativeSafetyRefusal(codexErr) || isNativeSafetyRefusal(string(stderrBuf)) {
				retErr = NewSafetyRefusal(retErr, SessionRef{ID: threadID, Agent: a.Name()})
			}
			emitAgentExited(opts, "codex", pid, retErr)
			return partialResult(), retErr
		}
	}

	isResultFinished := lastMessage != "" && codexErr == ""
	waitErr := started.waitKeepingResult(isResultFinished)
	stderrWG.Wait()
	isRefusal := isNativeSafetyRefusal(codexErr) || isNativeSafetyRefusal(string(stderrBuf))
	// Stderr can retain a recovered request's diagnostic after a successful
	// turn. Only a failed exit makes it authoritative; JSONL error events are
	// still failures even if Codex exits zero.
	if !isRefusal && schemaPath != "" && (codexRejectsOutputSchema(codexErr) || waitErr != nil && codexRejectsOutputSchema(string(stderrBuf))) {
		cause := waitErr
		if cause == nil {
			cause = fmt.Errorf("provider rejected output schema")
		}
		retErr := &codexSchemaIncompatibility{err: fmt.Errorf("%w: %s", cause, strings.TrimSpace(codexErr+"\n"+string(stderrBuf)))}
		emitAgentExited(opts, "codex", pid, retErr)
		return partialResult(), retErr
	}
	if waitErr != nil || isRefusal {
		detail := strings.TrimSpace(codexErr)
		stderr := strings.TrimSpace(string(stderrBuf))
		if detail != "" && stderr != "" {
			detail += "; " + stderr
		} else if detail == "" {
			detail = stderr
		}
		var retErr error
		if waitErr != nil {
			retErr = fmt.Errorf("codex exited: %w: %s", waitErr, detail)
		} else {
			retErr = fmt.Errorf("codex reported: %s", detail)
		}
		if isRefusal {
			retErr = NewSafetyRefusal(retErr, SessionRef{ID: threadID, Agent: a.Name()})
		}
		emitAgentExited(opts, "codex", pid, retErr)
		if errors.Is(waitErr, ErrCompletionUnverified) && !isRefusal && isResultFinished {
			if res, finishErr := finishedResult(); finishErr == nil {
				return res, retErr
			}
		}
		return partialResult(), retErr
	}

	res, err := finishedResult()
	emitAgentExited(opts, "codex", pid, err)
	return res, err
}

func (a *codexAgent) Close() error { return nil }

// buildArgs constructs the codex CLI arguments. User-supplied extraArgs are
// inserted between "exec" and the stdin prompt marker so user flags (e.g. -m, --sandbox)
// take effect. If the user declared their own execution-mode flag, the
// default --dangerously-bypass-approvals-and-sandbox is not added.
// A non-empty resumeID routes through `codex exec resume <id> -`,
// which exposes a narrower flag surface than `codex exec` (no --color, no
// -s/--sandbox as of codex 0.144): unsupported user extraArgs make the
// invocation fail fast and the caller's cold fallback preserves correctness.
func (a *codexAgent) buildArgs(schemaPath, resumeID string) []string {
	args := make([]string, 0, len(a.extraArgs)+11)
	args = append(args, "exec")
	if resumeID != "" {
		args = append(args, "resume")
	}
	args = append(args, a.extraArgs...)
	if resumeID != "" {
		args = append(args, resumeID)
	}
	args = append(args, "-", "--json")
	if schemaPath != "" {
		args = append(args, "--output-schema", schemaPath)
	}
	if !codexUserSetExecutionMode(a.extraArgs) {
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	}
	if resumeID == "" {
		args = append(args, "--color", "never")
	}
	// Project-settings opt-out (trusted-only; see config.DisableProjectSettings):
	// suppress codex's project-level settings/instructions so the target repo's
	// AGENTS.md cannot install a fleet-captain identity on the gate agent. The
	// full project surface codex loads from the checkout is the project doc
	// (AGENTS.md) plus project execpolicy `.rules`; codex config itself is
	// user-level ($CODEX_HOME), not project. Both knobs are global overrides
	// accepted by `codex exec` AND `codex exec resume`, appended last so they
	// never disturb codex's `[resume] <id> -` positionals:
	//   - `-c project_doc_max_bytes=0` makes codex read zero bytes of AGENTS.md
	//     (the identity-bearing surface). It always follows the operator's own
	//     arguments, because codex applies the later -c: an operator's global
	//     project_doc_max_bytes keeps serving the repositories that load their
	//     AGENTS.md and can never re-open the doc of one that opted out.
	//   - `--ignore-rules` drops project (and user) execpolicy `.rules` for full
	//     project-settings coverage. It is functionally redundant under the gate's
	//     --dangerously-bypass-approvals-and-sandbox (which bypasses execpolicy
	//     anyway) but completes the contract and is robust to future sandbox
	//     changes. Skipped only if the operator already passed it.
	// When the repo did not opt out, none of this is added and codex loads
	// AGENTS.md exactly as before (backward-compat for ordinary repos).
	if a.disableProjectSettings {
		args = append(args, "-c", "project_doc_max_bytes=0")
		if !codexArgsContain(a.extraArgs, "--ignore-rules") {
			args = append(args, "--ignore-rules")
		}
	}
	return args
}

// codexArgsContain reports whether extraArgs already include the exact flag.
func codexArgsContain(extraArgs []string, flag string) bool {
	for _, arg := range extraArgs {
		if arg == flag {
			return true
		}
	}
	return false
}

// codexUserSetExecutionMode reports whether extraArgs already declare an
// execution/sandbox flag that conflicts with the default bypass.
func codexUserSetExecutionMode(extraArgs []string) bool {
	for _, arg := range extraArgs {
		switch {
		case arg == "--dangerously-bypass-approvals-and-sandbox",
			arg == "--ask-for-approval",
			arg == "--sandbox":
			return true
		case strings.HasPrefix(arg, "--ask-for-approval="),
			strings.HasPrefix(arg, "--sandbox="):
			return true
		}
	}
	return false
}

// codexEvent is the top-level JSONL event from codex CLI.
type codexEvent struct {
	Type     string      `json:"type"`
	Item     *codexItem  `json:"item,omitempty"`
	Usage    *codexUsage `json:"usage,omitempty"`
	Message  string      `json:"message,omitempty"`
	ThreadID string      `json:"thread_id,omitempty"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type codexItem struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Text    string `json:"text"`
	Command string `json:"command"`
}

type codexUsage struct {
	InputTokens         int `json:"input_tokens"`
	CachedInputTokens   int `json:"cached_input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	ReasoningOutputToks int `json:"reasoning_output_tokens"`
}

// parseCodexEvents reads JSONL from the reader and dispatches events.
// It captures the last agent_message text, the durable thread identity, and
// accumulates token usage.
// metrics, when non-nil, accumulates the bounded per-invocation activity
// evidence (round-trips, tool calls + categories, subprocess wait time). It is
// clocked by time.Now as events arrive, so a tool item's started->completed gap
// is its real subprocess wall time.
func parseCodexEvents(ctx context.Context, r io.Reader, onChunk func(string), usage *TokenUsage, lastMessage *string, resultReceived *bool, codexErr *string, threadID *string, metrics *codexMetricsAccumulator) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var event codexEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue // skip malformed lines
		}
		if ctx.Err() != nil && event.Type != "error" {
			continue
		}

		switch event.Type {
		case "error":
			if event.Message != "" && codexErr != nil && !isNativeSafetyRefusal(*codexErr) {
				*codexErr = event.Message
			}
		case "turn.failed":
			if event.Error != nil && event.Error.Message != "" && codexErr != nil {
				*codexErr = event.Error.Message
			}

		case "thread.started":
			if event.ThreadID != "" && threadID != nil {
				*threadID = event.ThreadID
			}

		case "item.started":
			metrics.onItem(event.Type, event.Item, time.Now())

		case "item.completed":
			metrics.onItem(event.Type, event.Item, time.Now())
			if event.Item != nil && event.Item.Type == "agent_message" {
				*resultReceived = true
				*lastMessage = event.Item.Text
				if onChunk != nil {
					onChunk(event.Item.Text)
				}
			}

		case "turn.completed":
			if event.Usage != nil {
				usage.Add(TokenUsage{
					InputTokens:       event.Usage.InputTokens,
					OutputTokens:      event.Usage.OutputTokens,
					CacheReadTokens:   event.Usage.CachedInputTokens,
					ReasoningTokens:   event.Usage.ReasoningOutputToks,
					ReasoningReported: true,
					Reported:          true,
				})
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func codexOutputSchema(schema json.RawMessage) ([]byte, error) {
	var value any
	if err := json.Unmarshal(schema, &value); err != nil {
		return nil, err
	}
	addAdditionalPropertiesFalse(value)
	return json.Marshal(value)
}

// codexFillNullableRequiredFields turns properties that were optional in the
// caller's schema but became required by addAdditionalPropertiesFalse into
// explicit nulls when Codex omitted them. It deliberately leaves genuinely
// required properties absent: the normal structured-output validator must still
// reject those responses. Invalid or non-JSON text is returned unchanged so
// the shared parser remains responsible for reporting its ordinary error.
func codexFillNullableRequiredFields(text string, schema json.RawMessage) string {
	if len(schema) == 0 || strings.TrimSpace(text) == "" {
		return text
	}

	var output any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		return text
	}
	var schemaValue any
	if err := json.Unmarshal(schema, &schemaValue); err != nil {
		return text
	}

	if !codexFillNullableFields(output, schemaValue) {
		return text
	}
	filled, err := json.Marshal(output)
	if err != nil {
		return text
	}
	return string(filled)
}

func codexFillNullableFields(value, schema any) bool {
	schemaMap, ok := schema.(map[string]any)
	if !ok {
		return false
	}

	changed := false
	if properties, ok := schemaMap["properties"].(map[string]any); ok {
		object, ok := value.(map[string]any)
		if ok {
			required := requiredSet(schemaMap)
			for name, propertySchema := range properties {
				property, present := object[name]
				if !present {
					if !required[name] {
						object[name] = nil
						changed = true
					}
					continue
				}
				if property != nil && codexFillNullableFields(property, propertySchema) {
					changed = true
				}
			}
		}
	}

	if items, ok := schemaMap["items"]; ok {
		if array, ok := value.([]any); ok {
			for _, item := range array {
				if codexFillNullableFields(item, items) {
					changed = true
				}
			}
		}
	}
	return changed
}

// addAdditionalPropertiesFalse rewrites a parsed JSON schema in place into the
// shape a strict function schema requires: every object level carries
// additionalProperties: false and a required list naming every property, and a
// property the caller left optional becomes nullable instead of omittable.
// This normalizes Codex's output schema file; Pi uses piStrictToolSchema to
// keep concrete property types for compatibility with legacy tool validation.
func addAdditionalPropertiesFalse(value any) {
	schema, ok := value.(map[string]any)
	if !ok {
		return
	}
	required := requiredSet(schema)
	if schema["type"] == "object" {
		if _, ok := schema["additionalProperties"]; !ok {
			schema["additionalProperties"] = false
		}
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		names := make([]string, 0, len(properties))
		for name := range properties {
			names = append(names, name)
		}
		sort.Strings(names)
		if schema["type"] == "object" {
			schema["required"] = names
		}
		for _, name := range names {
			property := properties[name]
			addAdditionalPropertiesFalse(property)
			if !required[name] {
				allowSchemaNull(property)
			}
		}
	}
	if items, ok := schema["items"]; ok {
		addAdditionalPropertiesFalse(items)
	}
}

func requiredSet(schema map[string]any) map[string]bool {
	required := make(map[string]bool)
	items, _ := schema["required"].([]any)
	for _, item := range items {
		name, ok := item.(string)
		if ok {
			required[name] = true
		}
	}
	return required
}

func allowSchemaNull(value any) {
	schema, ok := value.(map[string]any)
	if !ok {
		return
	}
	if enum, ok := schema["enum"].([]any); ok && !containsNil(enum) {
		schema["enum"] = append(enum, nil)
	}
	switch typ := schema["type"].(type) {
	case string:
		if typ != "null" {
			schema["type"] = []any{typ, "null"}
		}
	case []any:
		if !containsString(typ, "null") {
			schema["type"] = append(typ, "null")
		}
	}
}

func containsNil(items []any) bool {
	for _, item := range items {
		if item == nil {
			return true
		}
	}
	return false
}

func containsString(items []any, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
