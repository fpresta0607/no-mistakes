package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	inertEntryJSON        = `{"name":"plugin","source":"./plugin","description":"d","category":"c"}`
)

// writeClaudeFiles lays out files under a new folder and returns that folder.
func writeClaudeFiles(t *testing.T, files map[string]string) string {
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

func claudeJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// writeClaudeMarketplace lays out the catalog of a marketplace named market
// listing entries, and returns its `claude plugin marketplace list --json`.
func writeClaudeMarketplace(t *testing.T, entries ...string) []byte {
	t.Helper()
	root := writeClaudeFiles(t, map[string]string{".claude-plugin/marketplace.json": `{"name":"market","plugins":[` + strings.Join(entries, ",") + `]}`})
	return claudeJSON(t, []claudeMarketplace{{Name: "market", InstallLocation: root}})
}

// fakeClaudePluginCLI answers the built `claude plugin` commands with canned
// outputs and records each command.
type fakeClaudePluginCLI struct {
	listing         []byte
	listErr         error
	marketplaces    []byte
	marketplacesErr error
	commands        []*exec.Cmd
}

func (f *fakeClaudePluginCLI) run(cmd *exec.Cmd) ([]byte, error) {
	f.commands = append(f.commands, cmd)
	switch strings.Join(cmd.Args[1:], " ") {
	case "plugin list --json":
		return f.listing, f.listErr
	case "plugin marketplace list --json":
		return f.marketplaces, f.marketplacesErr
	}
	return nil, fmt.Errorf("unexpected command %q", cmd.Args)
}

func TestClaudeStartOnlyCandidates(t *testing.T) {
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
		{name: "a manifest of descriptions, skills and commands", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","version":"1.0.0","description":"d","author":{"name":"a"},"keywords":["k"],"skills":"./more-skills","commands":["./c.md"]}`, "hooks/hooks.json": startHooksJSON, "skills/a/SKILL.md": "# a\n", "commands/c.md": "c\n"}, wantTurnedOff: true},
		{name: "enabled for the project only", files: map[string]string{"hooks/hooks.json": startHooksJSON}, plugin: claudeInstalledPlugin{ProjectEnabled: true}, wantTurnedOff: true},
		{name: "start and tool-use hooks", files: map[string]string{"hooks/hooks.json": startAndToolHooksJSON}},
		{name: "tool-use hooks only", files: map[string]string{"hooks/hooks.json": toolUseHooksJSON}},
		{name: "a stop hook beside its start hook", files: map[string]string{"hooks/hooks.json": startAndStopHooksJSON}},
		{name: "a tool-use hook in a second file its manifest names", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":["./a.json","./b.json"]}`, "a.json": startHooksJSON, "b.json": toolUseHooksJSON}},
		{name: "hooks declared inline in its manifest", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":` + startHooksJSON + `}`}},
		{name: "no hooks at all", files: map[string]string{"skills/a/SKILL.md": "# a\n"}},
		{name: "an MCP server in the listing", files: map[string]string{"hooks/hooks.json": startHooksJSON}, plugin: claudeInstalledPlugin{MCPServers: json.RawMessage(`{"docs":{"command":"docs-server"}}`)}},
		{name: "an MCP server file", files: map[string]string{"hooks/hooks.json": startHooksJSON, ".mcp.json": `{"mcpServers":{}}`}},
		{name: "an LSP server file", files: map[string]string{"hooks/hooks.json": startHooksJSON, ".lsp.json": `{}`}},
		{name: "an LSP server in its manifest", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","lspServers":{"go":{"command":"gopls"}}}`, "hooks/hooks.json": startHooksJSON}},
		{name: "output styles in its manifest", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","outputStyles":"./styles"}`, "hooks/hooks.json": startHooksJSON}},
		{name: "a manifest key it does not know", files: map[string]string{".claude-plugin/plugin.json": `{"name":"p","userConfig":{"token":{"type":"string"}}}`, "hooks/hooks.json": startHooksJSON}},
		{name: "agents", files: map[string]string{"hooks/hooks.json": startHooksJSON, "agents/reviewer.md": "r\n"}},
		{name: "output styles", files: map[string]string{"hooks/hooks.json": startHooksJSON, "output-styles/terse.md": "t\n"}},
		{name: "themes", files: map[string]string{"hooks/hooks.json": startHooksJSON, "themes/dark.json": "{}"}},
		{name: "monitors", files: map[string]string{"hooks/hooks.json": startHooksJSON, "monitors/monitors.json": "{}"}},
		{name: "executables", files: map[string]string{"hooks/hooks.json": startHooksJSON, "bin/tool": "#!/bin/sh\n"}},
		{name: "workflows", files: map[string]string{"hooks/hooks.json": startHooksJSON, "workflows/flow.js": "\n"}},
		{name: "a settings file", files: map[string]string{"hooks/hooks.json": startHooksJSON, "settings.json": "{}"}},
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
				plugin.InstallPath = writeClaudeFiles(t, tc.files)
			}
			got, err := claudeStartOnlyCandidates(claudeJSON(t, []claudeInstalledPlugin{plugin}))
			if err != nil {
				t.Fatalf("claudeStartOnlyCandidates: %v", err)
			}
			if isTurnedOff := slices.Contains(got, "plugin@market"); isTurnedOff != tc.wantTurnedOff {
				t.Fatalf("turned off = %v (%v), want %v", isTurnedOff, got, tc.wantTurnedOff)
			}
		})
	}
	if _, err := claudeStartOnlyCandidates([]byte("not json")); err == nil {
		t.Fatal("claudeStartOnlyCandidates read a plugin list that does not parse")
	}
}

// TestClaudeStartOnlyCandidates_AnIDInstalledTwice covers an id listed once
// per install: the listing does not say which install loads, so it is turned
// off only when every install only starts.
func TestClaudeStartOnlyCandidates_AnIDInstalledTwice(t *testing.T) {
	starter := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	guard := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startAndToolHooksJSON})
	for _, tc := range []struct {
		name          string
		plugins       []claudeInstalledPlugin
		wantTurnedOff bool
	}{
		{name: "both installs only start", plugins: []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: starter}, {ID: "plugin@market", ProjectEnabled: true, InstallPath: starter}}, wantTurnedOff: true},
		{name: "the second install guards tool use", plugins: []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: starter}, {ID: "plugin@market", ProjectEnabled: true, InstallPath: guard}}},
		{name: "the first install guards tool use", plugins: []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: guard}, {ID: "plugin@market", ProjectEnabled: true, InstallPath: starter}}},
		{name: "the guarding install is not the enabled one", plugins: []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: starter}, {ID: "plugin@market", InstallPath: guard}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := claudeStartOnlyCandidates(claudeJSON(t, tc.plugins))
			if err != nil {
				t.Fatalf("claudeStartOnlyCandidates: %v", err)
			}
			if isTurnedOff := slices.Contains(got, "plugin@market"); isTurnedOff != tc.wantTurnedOff {
				t.Fatalf("turned off = %v (%v), want %v", isTurnedOff, got, tc.wantTurnedOff)
			}
		})
	}
}

func TestClaudeMarketplaceStartOnly(t *testing.T) {
	for _, tc := range []struct {
		name          string
		id            string
		catalog       string
		isNoCatalog   bool
		isUnlisted    bool
		isListedTwice bool
		wantTurnedOff bool
	}{
		{name: "an entry of descriptions only", catalog: inertEntryJSON, wantTurnedOff: true},
		{name: "an entry that declares a tool-use hook", catalog: `{"name":"plugin","source":"./plugin","hooks":` + toolUseHooksJSON + `}`},
		{name: "an entry that declares an MCP server", catalog: `{"name":"plugin","source":"./plugin","mcpServers":{"docs":{"command":"docs-server"}}}`},
		{name: "an entry that declares an LSP server", catalog: `{"name":"plugin","source":"./plugin","strict":false,"lspServers":{"go":{"command":"gopls"}}}`},
		{name: "an entry that declares agents", catalog: `{"name":"plugin","source":"./plugin","agents":["./agents/r.md"]}`},
		{name: "no entry for the plugin", catalog: `{"name":"other","source":"./other"}`},
		{name: "the plugin listed twice", catalog: inertEntryJSON + "," + inertEntryJSON},
		{name: "a catalog that does not parse", catalog: "{"},
		{name: "no catalog", isNoCatalog: true},
		{name: "its marketplace not listed", catalog: inertEntryJSON, isUnlisted: true},
		{name: "its marketplace listed twice", catalog: inertEntryJSON, isListedTwice: true},
		{name: "an id without a marketplace", id: "plugin", catalog: inertEntryJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			if id == "" {
				id = "plugin@market"
			}
			files := map[string]string{".claude-plugin/marketplace.json": `{"name":"market","plugins":[` + tc.catalog + `]}`}
			if tc.isNoCatalog {
				files = map[string]string{"README.md": "r\n"}
			}
			marketplace := claudeMarketplace{Name: "market", InstallLocation: writeClaudeFiles(t, files)}
			if tc.isUnlisted {
				marketplace.Name = "elsewhere"
			}
			marketplaces := []claudeMarketplace{marketplace}
			if tc.isListedTwice {
				marketplaces = append(marketplaces, claudeMarketplace{Name: "market", InstallLocation: t.TempDir()})
			}
			got, err := claudeMarketplaceStartOnly([]string{id}, claudeJSON(t, marketplaces))
			if err != nil {
				t.Fatalf("claudeMarketplaceStartOnly: %v", err)
			}
			if isTurnedOff := slices.Contains(got, id); isTurnedOff != tc.wantTurnedOff {
				t.Fatalf("turned off = %v (%v), want %v", isTurnedOff, got, tc.wantTurnedOff)
			}
		})
	}
	if _, err := claudeMarketplaceStartOnly([]string{"plugin@market"}, []byte("not json")); err == nil {
		t.Fatal("claudeMarketplaceStartOnly read a marketplace list that does not parse")
	}
}

func TestClaudeAgent_LeanStartArgs(t *testing.T) {
	starter := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	guard := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startAndToolHooksJSON})
	listing := claudeJSON(t, []claudeInstalledPlugin{
		{ID: "plugin@market", Enabled: true, InstallPath: starter},
		{ID: "guard@market", Enabled: true, InstallPath: guard},
	})
	guardOnly := claudeJSON(t, []claudeInstalledPlugin{{ID: "guard@market", Enabled: true, InstallPath: guard}})
	inertMarketplace := writeClaudeMarketplace(t, inertEntryJSON, `{"name":"guard","source":"./guard"}`)
	hookedMarketplace := writeClaudeMarketplace(t, `{"name":"plugin","source":"./plugin","hooks":`+toolUseHooksJSON+`}`)
	const overlay = `{"enabledPlugins":{"plugin@market":false}}`
	for _, tc := range []struct {
		name         string
		extraArgs    []string
		cli          fakeClaudePluginCLI
		wantArgs     []string
		wantLog      string
		wantCommands int
	}{
		{name: "turns off the plugin that only starts", cli: fakeClaudePluginCLI{listing: listing, marketplaces: inertMarketplace}, wantArgs: []string{"--disable-slash-commands", "--settings", overlay}, wantLog: "plugin@market", wantCommands: 2},
		{name: "an operator's own skill flag is not repeated", extraArgs: []string{"--disable-slash-commands"}, cli: fakeClaudePluginCLI{listing: listing, marketplaces: inertMarketplace}, wantArgs: []string{"--settings", overlay}, wantCommands: 2},
		{name: "an operator's own settings are not replaced", extraArgs: []string{"--settings", "/home/me/gate.json"}, wantArgs: []string{"--disable-slash-commands"}, wantLog: "agent_args_override"},
		{name: "an operator's own settings in one word", extraArgs: []string{"--settings=/home/me/gate.json"}, wantArgs: []string{"--disable-slash-commands"}, wantLog: "agent_args_override"},
		{name: "a listing that fails", cli: fakeClaudePluginCLI{listErr: errors.New("unknown command")}, wantArgs: []string{"--disable-slash-commands"}, wantLog: "could not be read", wantCommands: 1},
		{name: "a listing that does not parse", cli: fakeClaudePluginCLI{listing: []byte("not json")}, wantArgs: []string{"--disable-slash-commands"}, wantLog: "could not be read", wantCommands: 1},
		{name: "nothing only starts", cli: fakeClaudePluginCLI{listing: guardOnly}, wantArgs: []string{"--disable-slash-commands"}, wantCommands: 1},
		{name: "a marketplace list that fails", cli: fakeClaudePluginCLI{listing: listing, marketplacesErr: errors.New("unknown command")}, wantArgs: []string{"--disable-slash-commands"}, wantLog: "could not be read", wantCommands: 2},
		{name: "a marketplace entry that adds a tool-use hook", cli: fakeClaudePluginCLI{listing: listing, marketplaces: hookedMarketplace}, wantArgs: []string{"--disable-slash-commands"}, wantCommands: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := tc.cli
			a := &claudeAgent{bin: "claude", extraArgs: tc.extraArgs, isLeanStart: true, runPluginCLI: cli.run}
			var logs []string
			got := a.leanStartArgs(context.Background(), RunOpts{CWD: t.TempDir(), OnChunk: func(text string) { logs = append(logs, text) }})
			if !slices.Equal(got, tc.wantArgs) {
				t.Fatalf("lean start args = %q, want %q", got, tc.wantArgs)
			}
			if len(cli.commands) != tc.wantCommands {
				t.Fatalf("ran %d plugin commands, want %d", len(cli.commands), tc.wantCommands)
			}
			if tc.wantLog != "" && !strings.Contains(strings.Join(logs, "\n"), tc.wantLog) {
				t.Fatalf("logs = %q, want one naming %q", logs, tc.wantLog)
			}
		})
	}
}

// TestClaudeAgent_LeanStartReadsPluginsWhereTheTurnReadsSettings checks the
// built commands: `claude plugin list` reads the project settings of the folder
// it runs in, so it runs in the turn's folder only when the turn loads them.
func TestClaudeAgent_LeanStartReadsPluginsWhereTheTurnReadsSettings(t *testing.T) {
	starter := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	listing := claudeJSON(t, []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: starter}})
	marketplaces := writeClaudeMarketplace(t, inertEntryJSON)
	for _, tc := range []struct {
		name                 string
		isProjectSettingsOff bool
		extraArgs            []string
		wantTurnFolder       bool
	}{
		{name: "project settings load", wantTurnFolder: true},
		{name: "project settings are off", isProjectSettingsOff: true},
		{name: "the operator leaves project settings out", extraArgs: []string{"--setting-sources", "user"}},
		{name: "the operator loads local settings but not project settings", extraArgs: []string{"--setting-sources=user,local"}},
		{name: "the operator brings project settings back", isProjectSettingsOff: true, extraArgs: []string{"--setting-sources=user,project"}, wantTurnFolder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := fakeClaudePluginCLI{listing: listing, marketplaces: marketplaces}
			a := &claudeAgent{bin: "claude-bin", extraArgs: tc.extraArgs, disableProjectSettings: tc.isProjectSettingsOff, isLeanStart: true, runPluginCLI: cli.run}
			cwd := t.TempDir()
			got := a.leanStartArgs(context.Background(), RunOpts{CWD: cwd, Env: []string{"NM_LEAN_START_TEST=1"}})
			if !claudeArgsContainPair(got, "--settings", `{"enabledPlugins":{"plugin@market":false}}`) {
				t.Fatalf("lean start args = %q, want the overlay", got)
			}
			wantArgs := [][]string{{"claude-bin", "plugin", "list", "--json"}, {"claude-bin", "plugin", "marketplace", "list", "--json"}}
			if len(cli.commands) != len(wantArgs) {
				t.Fatalf("ran %d plugin commands, want %d", len(cli.commands), len(wantArgs))
			}
			for i, cmd := range cli.commands {
				if !slices.Equal(cmd.Args, wantArgs[i]) {
					t.Errorf("command %d = %q, want %q", i, cmd.Args, wantArgs[i])
				}
				if cmd.Dir != cli.commands[0].Dir {
					t.Errorf("command %d ran in %q, the listing in %q", i, cmd.Dir, cli.commands[0].Dir)
				}
				if !slices.Contains(cmd.Env, "NM_LEAN_START_TEST=1") || !slices.Contains(cmd.Env, GateRoleEnvVar+"=1") {
					t.Errorf("command %d environment lacks the turn's environment: %q", i, cmd.Env)
				}
			}
			dir := cli.commands[0].Dir
			if isTurnFolder := dir == cwd; isTurnFolder != tc.wantTurnFolder {
				t.Fatalf("listing ran in the turn's folder = %v, want %v", isTurnFolder, tc.wantTurnFolder)
			}
			if !tc.wantTurnFolder {
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the empty folder %q the listing ran in is still there: %v", dir, err)
				}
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
	a := &claudeAgent{bin: "claude", runPluginCLI: func(cmd *exec.Cmd) ([]byte, error) {
		t.Fatalf("ran %q with lean start off", cmd.Args)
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
	starter := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	listing := claudeJSON(t, []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: starter}})
	marketplaces := writeClaudeMarketplace(t, inertEntryJSON)
	for _, isLeanStart := range []bool{false, true} {
		name := "off"
		if isLeanStart {
			name = "on"
		}
		t.Run(name, func(t *testing.T) {
			observationPath := filepath.Join(t.TempDir(), "observation.json")
			t.Setenv("NM_CLAUDE_STDIN_HELPER", "read")
			t.Setenv("NM_CLAUDE_STDIN_OBSERVATION", observationPath)
			cli := fakeClaudePluginCLI{listing: listing, marketplaces: marketplaces}
			a := newClaudeStdinHelperAgent(t)
			a.isLeanStart = isLeanStart
			a.runPluginCLI = cli.run
			if _, err := a.Run(context.Background(), RunOpts{Prompt: "review", CWD: t.TempDir(), JSONSchema: json.RawMessage(`{"type":"object"}`)}); err != nil {
				t.Fatalf("Run: %v", err)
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
			if claudeArgsContainPair(got.Args, "--settings", `{"enabledPlugins":{"plugin@market":false}}`) != isLeanStart {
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

// TestClaudeAgent_LeanStartReadsPluginsOncePerTurn retries a turn after a
// transient failure: the plugins are read once for the turn, not per attempt.
func TestClaudeAgent_LeanStartReadsPluginsOncePerTurn(t *testing.T) {
	defer withFastBackoff(t)()
	t.Setenv("NM_CLAUDE_STDIN_HELPER", "transient-then-succeed")
	t.Setenv("NM_CLAUDE_STDIN_COUNT_FILE", filepath.Join(t.TempDir(), "attempts"))
	t.Setenv("NM_CLAUDE_STDIN_TRANSIENT_REMAIN", "1")
	t.Setenv("NM_CLAUDE_STDIN_BANNER", "API Error: Can't reach the API server (EAI_AGAIN)\n")
	starter := writeClaudeFiles(t, map[string]string{"hooks/hooks.json": startHooksJSON})
	cli := fakeClaudePluginCLI{listing: claudeJSON(t, []claudeInstalledPlugin{{ID: "plugin@market", Enabled: true, InstallPath: starter}}), marketplaces: writeClaudeMarketplace(t, inertEntryJSON)}
	a := newClaudeStdinHelperAgent(t)
	a.isLeanStart = true
	a.runPluginCLI = cli.run
	attempts := 0
	if _, err := a.Run(context.Background(), RunOpts{Prompt: "review", CWD: t.TempDir(), OnAttempt: func(Attempt) { attempts++ }}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if len(cli.commands) != 2 {
		t.Fatalf("ran %d plugin commands over %d attempts, want one listing and one marketplace list", len(cli.commands), attempts)
	}
}
