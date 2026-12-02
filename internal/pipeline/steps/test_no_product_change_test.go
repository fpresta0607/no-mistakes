package steps

import (
	"context"
	"encoding/json"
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

const noProductGoSource = "package app\n\n// Greeting says hello.\nfunc Greeting() string {\n\treturn \"hello\" // the word\n}\n"

const noSurfaceFindingsJSON = `{"findings":[],"summary":"","tested":["read the change"],"testing_summary":"nothing to drive","artifacts":[],"scenarios":[{"name":"user reads the change","result":"untested","live":false,"evidence":"","reason":"the change has no runtime surface"}],"verdict":"no-surface"}`

// noProductChangeRepo commits a Go file, its test and a README to main, then
// the change on feature, and returns the repository, main's head and the
// feature's head.
func noProductChangeRepo(t *testing.T, change map[string]string) (string, string, string) {
	t.Helper()
	dir, templateBase, _ := setupGitRepo(t)
	gitCmd(t, dir, "checkout", "-B", "main", templateBase)
	writeChangeFiles(t, dir, map[string]string{"app.go": noProductGoSource, "greeting_test.go": "package app\n", "README.md": "# app\n"})
	gitCmd(t, dir, "add", "-A")
	gitCmd(t, dir, "commit", "-m", "app")
	baseSHA := gitCmd(t, dir, "rev-parse", "HEAD")
	gitCmd(t, dir, "checkout", "-B", "feature")
	writeChangeFiles(t, dir, change)
	gitCmd(t, dir, "add", "-A")
	gitCmd(t, dir, "commit", "-m", "change")
	return dir, baseSHA, gitCmd(t, dir, "rev-parse", "HEAD")
}

func writeChangeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func hasNoSurfaceQuestion(items []types.Finding) bool {
	return slices.ContainsFunc(items, func(item types.Finding) bool {
		return item.Action == types.ActionAskUser && strings.Contains(item.Description, "proceed without live validation?")
	})
}

// A live check that finds no surface asks whether to go on without one, except
// for a change with no product code once its test checks passed: then there is
// nothing a live run could drive, so the step completes and says why (issue
// #539).
func TestTestStep_NoSurfaceAsksOnlyWhenTheChangeTouchesProductCode(t *testing.T) {
	commentedSource := strings.Replace(noProductGoSource, "// Greeting says hello.", "// Greeting says hello to whoever calls it.", 1)
	cases := []struct {
		name             string
		change           map[string]string
		hasNoTestCommand bool
		wantAsk          bool
	}{
		{name: "a test-only diff", change: map[string]string{"app_test.go": "package app\n\nimport \"testing\"\n\nfunc TestGreeting(t *testing.T) {}\n", "testdata/greeting.golden": "hello\n"}},
		{name: "a docs-only diff", change: map[string]string{"README.md": "# app\n\nSays hello.\n", "docs/guide.rst": "Guide\n"}},
		{name: "a comment-only diff", change: map[string]string{"app.go": commentedSource}},
		{name: "a mixed diff", change: map[string]string{"README.md": "# app\n\nSays hi.\n", "app.go": strings.Replace(noProductGoSource, `"hello"`, `"hi"`, 1)}, wantAsk: true},
		{name: "a new product file beside tests", change: map[string]string{"app_test.go": "package app\n", "extra.go": "package app\n"}, wantAsk: true},
		{name: "a build constraint is code", change: map[string]string{"app.go": "//go:build linux\n\n" + noProductGoSource}, wantAsk: true},
		{name: "a docs-only diff with no test checks configured", change: map[string]string{"README.md": "# app\n\nSays hello.\n"}, hasNoTestCommand: true, wantAsk: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir, baseSHA, headSHA := noProductChangeRepo(t, tc.change)
			ag := &mockAgent{name: "test", runFn: func(context.Context, agent.RunOpts) (*agent.Result, error) {
				return &agent.Result{Output: json.RawMessage(noSurfaceFindingsJSON)}, nil
			}}
			commands := config.Commands{Test: "echo baseline-ran"}
			if tc.hasNoTestCommand {
				commands = config.Commands{}
			}
			sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, commands)
			logs := liveCheckLogs(sctx)

			// Act
			outcome, err := (&TestStep{}).Execute(sctx)

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			findings := liveCheckFindings(t, outcome)
			if findings.Verdict != types.TestVerdictNoSurface {
				t.Fatalf("verdict = %q, want the live check's own no-surface kept on the record", findings.Verdict)
			}
			if tc.wantAsk {
				if !outcome.NeedsApproval || !hasNoSurfaceQuestion(findings.Items) {
					t.Fatalf("outcome = %#v findings = %#v, want the no-surface question parked", outcome, findings.Items)
				}
				return
			}
			if outcome.NeedsApproval || hasNoSurfaceQuestion(findings.Items) {
				t.Fatalf("outcome = %#v findings = %#v, want the step complete without asking", outcome, findings.Items)
			}
			if !strings.HasPrefix(findings.TestingSummary, "Nothing ran live") || !strings.Contains(findings.TestingSummary, "only test files, documentation or comments") {
				t.Fatalf("testing summary = %q, want it to say nothing ran live and why", findings.TestingSummary)
			}
			if !slices.ContainsFunc(*logs, func(line string) bool { return strings.Contains(line, "completes without asking") }) {
				t.Fatalf("logs = %q, want the decision recorded", *logs)
			}
		})
	}
}

// A re-check after a repair keeps the last live check's scenarios, and one may
// still be failing, so a no-surface verdict there still asks.
func TestTestStep_NoSurfaceAfterARepairStillAsks(t *testing.T) {
	// Arrange
	dir, baseSHA, headSHA := noProductChangeRepo(t, map[string]string{"README.md": "# app\n\nSays hello.\n"})
	ag := &mockAgent{name: "test"}
	ag.runFn = func(context.Context, agent.RunOpts) (*agent.Result, error) {
		if len(ag.calls) == 1 {
			return &agent.Result{Output: json.RawMessage(`{"summary":"repair sign in"}`)}, nil
		}
		return &agent.Result{Output: json.RawMessage(noSurfaceFindingsJSON)}, nil
	}
	sctx := newTestContextWithDBRecords(t, ag, dir, baseSHA, headSHA, config.Commands{Test: "echo baseline-ran"})
	sctx.Fixing = true
	sctx.PreviousFindings = `{"findings":[{"id":"test-1","severity":"error","description":"live validation verdict: no-go (1 of 1 scenarios were driven live against the product); failed: user signs in","action":"auto-fix"}],"summary":"","verdict":"no-go","scenarios":[{"name":"user signs in","result":"fail","live":true,"evidence":"500","reason":""}],"tested_head_sha":"` + headSHA + `"}`

	// Act
	outcome, err := (&TestStep{}).Execute(sctx)

	// Assert
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !outcome.NeedsApproval {
		t.Fatalf("outcome = %#v, want a park: the scenario that failed was never shown passing", outcome)
	}
}

func TestChangeHasNoProductCodeClassifiesEachFile(t *testing.T) {
	cases := []struct {
		name   string
		change map[string]string
		remove string
		want   bool
	}{
		{name: "tests in their own folders", change: map[string]string{"tests/conftest.py": "x = 1\n", "web/__tests__/app.js": "x\n", "test/helper.rb": "x\n"}, want: true},
		{name: "documentation of every kind", change: map[string]string{"docs/a.rst": "a\n", "notes.adoc": "a\n", "GUIDE.MARKDOWN": "a\n"}, want: true},
		{name: "a comment and the layout of a Go file", change: map[string]string{"app.go": strings.ReplaceAll(noProductGoSource, "\n", "\r\n") + "// trailing note\n"}, want: true},
		{name: "a deleted test file", change: map[string]string{"README.md": "# gone\n"}, remove: "greeting_test.go", want: true},
		{name: "a text file", change: map[string]string{"requirements.txt": "requests\n"}},
		{name: "an MDX page", change: map[string]string{"docs/index.mdx": "import Card from './card'\n"}},
		{name: "a test folder below the top", change: map[string]string{"cmd/test/main.go": "package main\n"}},
		{name: "a Go code change", change: map[string]string{"app.go": strings.Replace(noProductGoSource, "Greeting()", "Greet()", 1)}},
		{name: "a go:embed directive", change: map[string]string{"app.go": strings.Replace(noProductGoSource, "// Greeting says hello.", "//go:embed greeting.txt", 1)}},
		{name: "a cgo preamble", change: map[string]string{"app.go": "package app\n\n// #include <stdio.h>\nimport \"C\"\n"}},
		{name: "Go that does not scan", change: map[string]string{"app.go": noProductGoSource + "\"unterminated\n"}},
		{name: "a deleted Go file", change: map[string]string{"README.md": "# gone\n"}, remove: "app.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir, baseSHA, _ := noProductChangeRepo(t, tc.change)
			if tc.remove != "" {
				gitCmd(t, dir, "rm", "-q", tc.remove)
			}
			sctx := &pipeline.StepContext{Ctx: context.Background(), WorkDir: dir}

			// Act
			got, err := changeHasNoProductCode(sctx, baseSHA)

			// Assert
			if err != nil {
				t.Fatalf("changeHasNoProductCode() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("changeHasNoProductCode() = %v, want %v", got, tc.want)
			}
		})
	}
}

// A focused check ran only the failures it was named, so it does not speak for
// the change: its line skips no live check, and a no-surface verdict over it
// still asks.
func TestTestStep_AFocusedCheckNeitherSkipsTheLiveCheckNorEndsTheQuestion(t *testing.T) {
	cases := []struct {
		name     string
		focused  string
		evidence string
		wantAsk  bool
	}{
		{name: "the focused check prints the line", focused: "echo " + noReaderLine, evidence: liveCheckPassingEvidence},
		{name: "the live check finds no surface", focused: "echo focused-ran", evidence: noSurfaceFindingsJSON, wantAsk: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir, baseSHA, headSHA := noProductChangeRepo(t, map[string]string{"README.md": "# app\n\nSays hello.\n"})
			gitCmd(t, dir, "checkout", "--detach", headSHA)
			ag := &mockAgent{name: "test", runFn: func(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
				if !isRepairTurn(opts) {
					return &agent.Result{Output: json.RawMessage(tc.evidence)}, nil
				}
				if err := os.WriteFile(filepath.Join(dir, "greeting_test.go"), []byte("package app\n\n// Repaired.\n"), 0o644); err != nil {
					return nil, err
				}
				return &agent.Result{Output: json.RawMessage(repairResultJSON)}, nil
			}}
			commands := config.Commands{Test: fullCommandMustNotRun, TestFocused: tc.focused}
			sctx := repairContext(t, ag, dir, baseSHA, headSHA, commands, answeredFailure(t, &types.TestBaselineFailure{Tests: []string{namedFailure}}))

			// Act
			outcome, err := (&TestStep{}).Execute(sctx)

			// Assert
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if len(ag.calls) != 2 {
				t.Fatalf("agent calls = %d, want the repair and then the evidence turn", len(ag.calls))
			}
			findings := liveCheckFindings(t, outcome)
			if findings.FocusedCheck == nil {
				t.Fatalf("findings = %#v, want the focused check standing in for the test command", findings)
			}
			if outcome.NeedsApproval != tc.wantAsk || hasNoSurfaceQuestion(findings.Items) != tc.wantAsk {
				t.Fatalf("outcome = %#v findings = %#v, want the no-surface question = %v", outcome, findings.Items, tc.wantAsk)
			}
		})
	}
}
