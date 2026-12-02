package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

const (
	startHooksJSON        = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo start"}]}]}}`
	toolUseHooksJSON      = `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"guard"}]}]}}`
	startAndToolHooksJSON = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo start"}]}],"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"guard"}]}]}}`
	startAndStopHooksJSON = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo start"}]}],"Stop":[{"hooks":[{"type":"command","command":"keep going"}]}]}}`
)

// writeClaudePlugin lays out a plugin's files under a new install folder and
// returns that folder.
func writeClaudePlugin(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func claudePluginListing(t *testing.T, plugins ...claudeInstalledPlugin) []byte {
	t.Helper()
	data, err := json.Marshal(plugins)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestClaudeStartOnlyPlugins(t *testing.T) {
	for _, tc := range []struct {
		name          string
		files         map[string]string
		plugin        claudeInstalledPlugin
		isNoPath      bool
		isDisabled    bool
		wantTurnedOff bool
	}{
		{name: "only start hooks", files: map[string]string{"hooks/hooks.json": startHooksJSON}, wantTurnedOff: true},
		{name: "start hooks in a file its manifest names", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":"./extra/start.json"}`, "extra/start.json": startHooksJSON}, wantTurnedOff: true},
		{name: "enabled for the project only", files: map[string]string{"hooks/hooks.json": startHooksJSON}, plugin: claudeInstalledPlugin{ProjectEnabled: true}, wantTurnedOff: true},
		{name: "start and tool-use hooks", files: map[string]string{"hooks/hooks.json": startAndToolHooksJSON}},
		{name: "tool-use hooks only", files: map[string]string{"hooks/hooks.json": toolUseHooksJSON}},
		{name: "a stop hook beside its start hook", files: map[string]string{"hooks/hooks.json": startAndStopHooksJSON}},
		{name: "a tool-use hook in a second file its manifest names", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":["./a.json","./b.json"]}`, "a.json": startHooksJSON, "b.json": toolUseHooksJSON}},
		{name: "hooks declared inline in its manifest", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":` + startHooksJSON + `}`}},
		{name: "no hooks at all", files: map[string]string{"skills/a/SKILL.md": "# a\n"}},
		{name: "an MCP server in the listing", files: map[string]string{"hooks/hooks.json": startHooksJSON}, plugin: claudeInstalledPlugin{MCPServers: json.RawMessage(`{"docs":{"command":"docs-server"}}`)}},
		{name: "an MCP server file", files: map[string]string{"hooks/hooks.json": startHooksJSON, ".mcp.json": `{"mcpServers":{}}`}},
		{name: "an LSP server in its manifest", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","lspServers":{"go":{"command":"gopls"}}}`, "hooks/hooks.json": startHooksJSON}},
		{name: "a hooks file that does not parse", files: map[string]string{"hooks/hooks.json": "{"}},
		{name: "a manifest that does not parse", files: map[string]string{".claude-plugin/plugin.json": "{", "hooks/hooks.json": startHooksJSON}},
		{name: "a hook file its manifest names that is missing", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":"./gone.json"}`, "hooks/hooks.json": startHooksJSON}},
		{name: "not enabled", files: map[string]string{"hooks/hooks.json": startHooksJSON}, isDisabled: true},
		{name: "a builtin with no install path", isNoPath: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := tc.plugin
			plugin.ID = "plugin@market"
			plugin.Enabled = !tc.isDisabled && !plugin.ProjectEnabled
			if !tc.isNoPath {
				plugin.InstallPath = writeClaudePlugin(t, tc.files)
			}
			got, err := claudeStartOnlyPlugins(claudePluginListing(t, plugin))
			if err != nil {
				t.Fatalf("claudeStartOnlyPlugins: %v", err)
			}
			if isTurnedOff := slices.Contains(got, "plugin@market"); isTurnedOff != tc.wantTurnedOff {
				t.Fatalf("turned off = %v (%v), want %v", isTurnedOff, got, tc.wantTurnedOff)
			}
		})
	}
}

func TestClaudeAgent_LeanStartArgs(t *testing.T) {
	starter := writeClaudePlugin(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	guard := writeClaudePlugin(t, map[string]string{"hooks/hooks.json": startAndToolHooksJSON})
	listing := claudePluginListing(t,
		claudeInstalledPlugin{ID: "starter@market", Enabled: true, InstallPath: starter},
		claudeInstalledPlugin{ID: "guard@market", Enabled: true, InstallPath: guard},
	)
	const overlay = `{"enabledPlugins":{"starter@market":false}}`
	for _, tc := range []struct {
		name       string
		extraArgs  []string
		listing    []byte
		listErr    error
		wantArgs   []string
		wantLog    string
		isUnlisted bool
	}{
		{name: "turns off the plugin that only starts", listing: listing, wantArgs: []string{"--disable-slash-commands", "--settings", overlay}, wantLog: "starter@market"},
		{name: "an operator's own skill flag is not repeated", extraArgs: []string{"--disable-slash-commands"}, listing: listing, wantArgs: []string{"--settings", overlay}},
		{name: "an operator's own settings are not replaced", extraArgs: []string{"--settings", "/home/me/gate.json"}, wantArgs: []string{"--disable-slash-commands"}, wantLog: "agent_args_override", isUnlisted: true},
		{name: "a listing that fails", listErr: errors.New("unknown command"), wantArgs: []string{"--disable-slash-commands"}, wantLog: "could not be listed"},
		{name: "a listing that does not parse", listing: []byte("not json"), wantArgs: []string{"--disable-slash-commands"}, wantLog: "could not be read"},
		{name: "nothing only starts", listing: claudePluginListing(t, claudeInstalledPlugin{ID: "guard@market", Enabled: true, InstallPath: guard}), wantArgs: []string{"--disable-slash-commands"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isListed := false
			a := &claudeAgent{bin: "claude", extraArgs: tc.extraArgs, isLeanStart: true, listPlugins: func(context.Context, RunOpts) ([]byte, error) {
				isListed = true
				return tc.listing, tc.listErr
			}}
			var logs []string
			got := a.leanStartArgs(context.Background(), RunOpts{OnChunk: func(text string) { logs = append(logs, text) }})
			if !slices.Equal(got, tc.wantArgs) {
				t.Fatalf("lean start args = %q, want %q", got, tc.wantArgs)
			}
			if isListed == tc.isUnlisted {
				t.Fatalf("listed plugins = %v, want %v", isListed, !tc.isUnlisted)
			}
			if tc.wantLog != "" && !strings.Contains(strings.Join(logs, "\n"), tc.wantLog) {
				t.Fatalf("logs = %q, want one naming %q", logs, tc.wantLog)
			}
		})
	}
}

// TestNewWithOptions_LeanStart covers the construction funnel: lean start
// reaches the claude adapter, and every other harness refuses it like a knob
// it cannot express.
func TestNewWithOptions_LeanStart(t *testing.T) {
	ag, err := NewWithOptions(types.AgentClaude, "claude", nil, Options{LeanStart: true})
	if err != nil {
		t.Fatalf("NewWithOptions(claude): %v", err)
	}
	if claude, ok := ag.(*claudeAgent); !ok || !claude.isLeanStart {
		t.Fatalf("claude agent = %#v, want lean start on", ag)
	}
	for _, name := range []types.AgentName{types.AgentCodex, types.AgentPi, types.AgentOpenCode} {
		if _, err := NewWithOptions(name, "bin", nil, Options{LeanStart: true}); err == nil || !strings.Contains(err.Error(), "claude only") {
			t.Errorf("NewWithOptions(%s) with lean start = %v, want a refusal", name, err)
		}
	}
}

func TestClaudeAgent_LeanStartIsOffByDefault(t *testing.T) {
	a := &claudeAgent{bin: "claude", listPlugins: func(context.Context, RunOpts) ([]byte, error) {
		t.Fatal("listed plugins with lean start off")
		return nil, nil
	}}
	if got := a.leanStartArgs(context.Background(), RunOpts{}); got != nil {
		t.Fatalf("lean start args = %q, want none", got)
	}
}

// TestClaudeAgent_LeanStartReachesTheCLI runs a turn through the stand-in claude
// binary and reads the argv it was given: a lean start drops the skill list and
// the start-only plugin, and passes nothing that stops the hooks that guard
// tool use. With lean start off the argv carries neither flag.
func TestClaudeAgent_LeanStartReachesTheCLI(t *testing.T) {
	starter := writeClaudePlugin(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	listing := claudePluginListing(t, claudeInstalledPlugin{ID: "starter@market", Enabled: true, InstallPath: starter})
	for _, isLeanStart := range []bool{false, true} {
		name := "off"
		if isLeanStart {
			name = "on"
		}
		t.Run(name, func(t *testing.T) {
			observationPath := filepath.Join(t.TempDir(), "observation.json")
			t.Setenv("NM_CLAUDE_STDIN_HELPER", "read")
			t.Setenv("NM_CLAUDE_STDIN_OBSERVATION", observationPath)
			a := newClaudeStdinHelperAgent(t)
			a.isLeanStart = isLeanStart
			a.listPlugins = func(context.Context, RunOpts) ([]byte, error) { return listing, nil }
			if _, err := a.runOnce(context.Background(), RunOpts{Prompt: "review", CWD: t.TempDir(), JSONSchema: json.RawMessage(`{"type":"object"}`)}); err != nil {
				t.Fatalf("runOnce: %v", err)
			}
			data, err := os.ReadFile(observationPath)
			if err != nil {
				t.Fatalf("read helper observation: %v", err)
			}
			var got claudeStdinObservation
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("parse helper observation: %v", err)
			}
			if slicesContain(got.Args, "--disable-slash-commands") != isLeanStart {
				t.Fatalf("argv %q: --disable-slash-commands present = %v, want %v", got.Args, !isLeanStart, isLeanStart)
			}
			if claudeArgsContainPair(got.Args, "--settings", `{"enabledPlugins":{"starter@market":false}}`) != isLeanStart {
				t.Fatalf("argv %q: start-only plugin overlay present = %v, want %v", got.Args, !isLeanStart, isLeanStart)
			}
			for _, arg := range got.Args {
				if arg == "--bare" || arg == "--safe-mode" || strings.Contains(arg, "disableAllHooks") {
					t.Fatalf("argv %q stops every hook with %q", got.Args, arg)
				}
			}
		})
	}
}
