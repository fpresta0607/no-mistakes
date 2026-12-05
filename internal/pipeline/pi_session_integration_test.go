package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
)

func writeFakeAgentExecutable(t *testing.T, dir, name, posixScript, windowsScript string) string {
	t.Helper()

	script := posixScript
	if runtime.GOOS == "windows" {
		name += ".cmd"
		script = windowsScript
	}
	bin := filepath.Join(dir, name)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake %s: %v", name, err)
	}
	return bin
}

func TestPiDeadlineDuringRecordingKeepsStreamEvidence(t *testing.T) {
	dir := t.TempDir()
	const events = `{"type":"tool_execution_start"}
{"type":"tool_execution_update","partialResult":{"content":"private progress"}}
{"type":"tool_execution_end","toolName":"no_mistakes_output","toolCallId":"one","isError":false,"result":{"terminate":true,"details":{"output":{"findings":[]}}}}
{"type":"agent_end","messages":[{"role":"assistant","content":"finished"}]}
`
	if err := os.WriteFile(filepath.Join(dir, "events"), []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := writeFakeAgentExecutable(t, dir, "pi", "#!/bin/sh\ncat >/dev/null\ncat events\n", "@echo off\r\nmore >nul\r\ntype events\r\n")
	pi, err := agent.New("pi", bin, nil)
	if err != nil {
		t.Fatal(err)
	}
	backstop := &timeoutAgent{inner: pi, timeout: time.Minute}
	for _, tc := range []struct {
		name          string
		isDirect      bool
		waitOnAttempt bool
	}{
		{name: "exit recording"},
		{name: "attempt recording", waitOnAttempt: true},
		{name: "direct call under a caller deadline", isDirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			opts := agent.RunOpts{CWD: dir, Prompt: "review"}
			if !tc.waitOnAttempt {
				opts.OnLifecycle = func(event agent.LifecycleEvent) {
					if event.Phase == agent.LifecyclePhaseExit {
						if !strings.Contains(event.Message, "status=success") || ctx.Err() != nil {
							t.Errorf("Pi must have finished before exit recording, got %q (%v)", event.Message, ctx.Err())
						}
						<-ctx.Done()
					}
				}
			} else {
				opts.OnAttempt = func(attempt agent.Attempt) {
					if attempt.Err != nil || ctx.Err() != nil {
						t.Errorf("Pi must have finished before attempt recording, got %v (%v)", attempt.Err, ctx.Err())
					}
					<-ctx.Done()
				}
			}

			sctx := &StepContext{Ctx: ctx, Agent: backstop}
			run := sctx.RunAgentContext
			if tc.isDirect {
				run = backstop.Run
			}
			result, err := run(ctx, opts)

			const summary = "pi stream: tool starts=1, tool updates=1, tool ends=1, output tool=observed, agent_end=observed"
			if result != nil || !errors.Is(err, context.DeadlineExceeded) || strings.Count(err.Error(), summary) != 1 || strings.Contains(err.Error(), "private progress") {
				t.Fatalf("result = %+v, error = %v, want rejected late output with its bounded stream evidence", result, err)
			}
		})
	}
}

func TestPiFallbackDeadlineKeepsEvidenceBeforeLongSchemaError(t *testing.T) {
	dir := t.TempDir()
	diagnostic := "Invalid json schema: " + strings.Repeat("unsupported array ", 40) + "diagnostic tail"
	codexBin := writeFakeAgentExecutable(t, dir, "codex", "#!/bin/sh\ncat >/dev/null\necho '"+diagnostic+"' >&2\nexit 1\n",
		"@echo off\r\nmore >nul\r\necho "+diagnostic+" 1>&2\r\nexit /b 1\r\n")
	codex, err := agent.New("codex", codexBin, nil)
	if err != nil {
		t.Fatal(err)
	}
	const events = `{"type":"tool_execution_start"}
{"type":"tool_execution_update","partialResult":{"content":"private progress"}}
{"type":"tool_execution_end"}
{"type":"agent_end","messages":[{"role":"assistant","content":"finished"}]}
`
	if err := os.WriteFile(filepath.Join(dir, "events"), []byte(events), 0o600); err != nil {
		t.Fatal(err)
	}
	piBin := writeFakeAgentExecutable(t, dir, "pi", "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 0.1.0; exit; fi\ncat >/dev/null\ncat events\nsleep 30\n",
		"@echo off\r\nif \"%1\"==\"--version\" (echo 0.1.0 & exit /b 0)\r\nmore >nul\r\ntype events\r\nping -n 31 127.0.0.1 >nul\r\n")
	pi, err := agent.New("pi", piBin, nil)
	if err != nil {
		t.Fatal(err)
	}
	backstop := &timeoutAgent{inner: agent.NewFallback([]agent.Agent{codex, pi}), timeout: time.Minute}
	sctx := &StepContext{Agent: backstop}
	for name, run := range map[string]func(context.Context, agent.RunOpts) (*agent.Result, error){
		"step": sctx.RunAgentContext, "direct": backstop.Run,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			deadline := errors.New("review deadline")
			ctx, cancel := context.WithTimeoutCause(context.Background(), 3*time.Second, deadline)
			defer cancel()
			result, err := run(ctx, agent.RunOpts{CWD: dir, Prompt: "review", JSONSchema: []byte(`{"type":"object","properties":{"findings":{"type":"array","items":{"type":"string"}}}}`)})
			const evidence = "pi stream: tool starts=1, tool updates=1, tool ends=1, output tool=absent, agent_end=observed"
			if result != nil || !errors.Is(err, deadline) || !agent.IsTerminalProviderError(err) || strings.Count(err.Error(), evidence) != 1 ||
				!strings.Contains(err.Error(), "codex structured-output incompatibility") || strings.Contains(err.Error(), "diagnostic tail") || strings.Contains(err.Error(), "private progress") {
				t.Fatalf("result = %+v, error = %v, want the deadline with Pi's evidence and the bounded Codex rejection", result, err)
			}
		})
	}
}

// TestRunSessions_PiAdapterPersistsAndFallsBack drives the real piAgent
// (backed by a fake pi executable) through RunSessions to prove the
// adapter-specific contract the generic fake-based tests cannot: Pi's minted
// UUID is persisted as run_agent_sessions metadata, a dead resumed session
// triggers a marked fresh-session fallback that re-runs the same turn, and the
// replacement identity replaces the stored row.
func TestRunSessions_PiAdapterPersistsAndFallsBack(t *testing.T) {
	const (
		id1 = "019ff2f3-5f31-744b-90b8-679074ff7681"
		id2 = "019ff2f3-5f31-744b-90b8-679074ff7682"
		id3 = "019ff2f3-5f31-744b-90b8-679074ff7683"
	)
	dir := t.TempDir()
	bin := writeFakeAgentExecutable(t, dir, "pi", `#!/bin/sh
set -eu
cat > /dev/null
req=""
prev=""
for a in "$@"; do
	if [ "$prev" = "--session" ]; then
		req="$a"
	fi
	prev="$a"
done
if [ -f pi-expire ] && [ -n "$req" ]; then
	echo "session file missing" >&2
	exit 20
fi
if [ -n "$req" ]; then
	id="$req"
else
	n=$(cat pi-counter 2>/dev/null || echo 0)
	n=$((n+1))
	printf '%s\n' "$n" > pi-counter
	case "$n" in
		1) id=`+id1+` ;;
		2) id=`+id2+` ;;
		*) id=`+id3+` ;;
	esac
fi
printf '%s\n' "{\"type\":\"session\",\"id\":\"$id\"}"
printf '%s\n' '{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}'
`, strings.Join([]string{
		"@echo off",
		"setlocal EnableDelayedExpansion",
		"more > nul",
		"set req=",
		"set prev=",
		"for %%a in (%*) do (",
		"  if \"!prev!\"==\"--session\" set req=%%a",
		"  set prev=%%a",
		")",
		"if exist pi-expire if not \"!req!\"==\"\" (",
		"  echo session file missing 1>&2",
		"  exit /b 20",
		")",
		"if not \"!req!\"==\"\" (",
		"  set id=!req!",
		"  goto emit",
		")",
		"rem Every %n% below sits on its own sequential line, so cmd.exe expands it",
		"rem at that line's parse time - after set /a n=n+1 has run. Never move them",
		"rem into one parenthesized block: parse-time expansion there would freeze",
		"rem %n% at its pre-increment value and emit a stale session identity.",
		"if exist pi-counter (set /p n=<pi-counter) else (set n=0)",
		"set /a n=n+1",
		"echo !n!>pi-counter",
		"set id=" + id1,
		"if \"%n%\"==\"2\" set id=" + id2,
		"if \"%n%\"==\"3\" set id=" + id3,
		":emit",
		"echo {\"type\":\"session\",\"id\":\"!id!\"}",
		"echo {\"type\":\"agent_end\",\"messages\":[{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"ok\"}]}]}",
	}, "\r\n"))

	d, run := sessionTestDB(t)
	pa, err := agent.New("pi", bin, nil)
	if err != nil {
		t.Fatalf("new pi agent: %v", err)
	}
	rs := NewRunSessions(d, run.ID, pa, true)

	var fallbackFlags []bool
	opts := agent.RunOpts{
		Prompt: "fix",
		CWD:    dir,
		OnAttempt: func(a agent.Attempt) {
			fallbackFlags = append(fallbackFlags, a.SessionFallback)
		},
	}

	storedSession := func() string {
		t.Helper()
		sessions, err := d.GetRunAgentSessions(run.ID)
		if err != nil {
			t.Fatalf("get run sessions: %v", err)
		}
		if len(sessions) != 1 {
			t.Fatalf("stored %d session rows, want 1: %+v", len(sessions), sessions)
		}
		s := sessions[0]
		if s.Role != string(SessionRoleFixer) || s.Agent != "pi" {
			t.Fatalf("stored session row = %+v, want role=%s agent=pi", s, SessionRoleFixer)
		}
		return s.SessionID
	}

	first, err := rs.Run(context.Background(), pa, SessionRoleFixer, opts, nil)
	if err != nil {
		t.Fatalf("first fixer turn: %v", err)
	}
	if first.SessionID != id1 || first.Resumed {
		t.Fatalf("first result = %+v, want started session %s", first, id1)
	}
	if got := storedSession(); got != id1 {
		t.Fatalf("persisted session = %q, want %q", got, id1)
	}

	// The next resume hits a dead session: while the expire marker exists the
	// fake pi exits nonzero for any --session invocation. RunSessions must drop
	// the identity, re-run the same turn in a fresh session marked as fallback,
	// and persist the replacement.
	expire := filepath.Join(dir, "pi-expire")
	if err := os.WriteFile(expire, []byte("x"), 0o644); err != nil {
		t.Fatalf("write expire marker: %v", err)
	}
	second, err := rs.Run(context.Background(), pa, SessionRoleFixer, opts, nil)
	if err != nil {
		t.Fatalf("fixer turn after dead resume must fall back, got error: %v", err)
	}
	if second.SessionID != id2 || second.Resumed {
		t.Fatalf("fallback result = %+v, want fresh session %s", second, id2)
	}
	if got := storedSession(); got != id2 {
		t.Fatalf("persisted session after fallback = %q, want %q", got, id2)
	}

	// Attempt instrumentation: turn one emitted one non-fallback attempt; turn
	// two emitted the failed resume attempt plus the marked fresh-session retry.
	wantFlags := []bool{false, false, true}
	if len(fallbackFlags) != len(wantFlags) {
		t.Fatalf("attempt fallback flags = %v, want %v", fallbackFlags, wantFlags)
	}
	for i, want := range wantFlags {
		if fallbackFlags[i] != want {
			t.Fatalf("attempt[%d] fallback = %v, want %v (all: %v)", i, fallbackFlags[i], want, fallbackFlags)
		}
	}

	// With the marker gone the replacement session is resumed normally.
	if err := os.Remove(expire); err != nil {
		t.Fatalf("remove expire marker: %v", err)
	}
	third, err := rs.Run(context.Background(), pa, SessionRoleFixer, opts, nil)
	if err != nil {
		t.Fatalf("third fixer turn: %v", err)
	}
	if third.SessionID != id2 || !third.Resumed {
		t.Fatalf("third result = %+v, want resumed session %s", third, id2)
	}
}
