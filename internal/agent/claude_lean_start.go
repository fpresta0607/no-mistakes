package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/shellenv"
)

// claudeStartHookEvent is the hook event whose output Claude Code adds to a
// session's first request.
const claudeStartHookEvent = "SessionStart"

// claudePluginListTimeout bounds `claude plugin list --json`, which reads the
// installed plugins from disk.
const claudePluginListTimeout = 30 * time.Second

// leanStartArgs returns the flags a lean start adds to a claude turn
// (agent_config.claude.lean_start), or nil when it is off.
// --disable-slash-commands drops every skill and command, so the first request
// carries no skill list. Claude Code has no switch for start hooks alone:
// --bare, --safe-mode and disableAllHooks stop every hook, and the hooks of all
// settings files merge, so no overlay can take one out. A --settings overlay
// therefore turns off, for this turn only, each enabled plugin whose hooks are
// all start hooks and which runs no server (claudeStartOnlyPlugins). A plugin
// that also hooks any other event keeps its start text, and so does a start
// hook in a settings file, so every hook that guards tool use still runs. The
// overlay is left out when the operator passes their own --settings, which a
// second one would replace.
func (a *claudeAgent) leanStartArgs(ctx context.Context, opts RunOpts) []string {
	if !a.isLeanStart {
		return nil
	}
	var args []string
	if !slices.Contains(a.extraArgs, "--disable-slash-commands") {
		args = append(args, "--disable-slash-commands")
	}
	if claudeUserSetSettings(a.extraArgs) {
		logLeanStart(opts, "plugin start hooks still run, because agent_args_override passes its own --settings")
		return args
	}
	listing, err := a.pluginList(ctx, opts)
	if err != nil {
		logLeanStart(opts, fmt.Sprintf("plugin start hooks still run, because the plugins could not be listed: %v", err))
		return args
	}
	turnedOff, err := claudeStartOnlyPlugins(listing)
	if err != nil {
		logLeanStart(opts, fmt.Sprintf("plugin start hooks still run, because the plugin list could not be read: %v", err))
		return args
	}
	if len(turnedOff) == 0 {
		return args
	}
	overlay := map[string]map[string]bool{"enabledPlugins": {}}
	for _, id := range turnedOff {
		overlay["enabledPlugins"][id] = false
	}
	data, err := json.Marshal(overlay)
	if err != nil {
		logLeanStart(opts, fmt.Sprintf("plugin start hooks still run: %v", err))
		return args
	}
	logLeanStart(opts, "turned off for this turn the plugins whose only hooks are start hooks: "+strings.Join(turnedOff, ", "))
	return append(args, "--settings", string(data))
}

func logLeanStart(opts RunOpts, message string) {
	if opts.OnChunk != nil {
		opts.OnChunk("lean start: " + message)
	}
}

// pluginList returns the output of `claude plugin list --json`, run where and
// as the turn runs, so it sees the plugins the turn would load.
func (a *claudeAgent) pluginList(ctx context.Context, opts RunOpts) ([]byte, error) {
	if a.listPlugins != nil {
		return a.listPlugins(ctx, opts)
	}
	listCtx, cancel := context.WithTimeout(ctx, claudePluginListTimeout)
	defer cancel()
	cmd := exec.CommandContext(listCtx, a.bin, "plugin", "list", "--json")
	cmd.Dir = opts.CWD
	cmd.Env = a.gitSafeEnv(opts.CWD, opts.Env)
	shellenv.ConfigureShellCommand(cmd)
	return shellenv.OutputShellCommand(cmd)
}

// claudeUserSetSettings reports whether extraArgs pass their own --settings.
func claudeUserSetSettings(extraArgs []string) bool {
	for _, arg := range extraArgs {
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			return true
		}
	}
	return false
}

// claudeInstalledPlugin is one entry of `claude plugin list --json`.
type claudeInstalledPlugin struct {
	ID             string          `json:"id"`
	Enabled        bool            `json:"enabled"`
	ProjectEnabled bool            `json:"projectEnabled"`
	InstallPath    string          `json:"installPath"`
	MCPServers     json.RawMessage `json:"mcpServers"`
}

// claudeStartOnlyPlugins returns, sorted, the ids of the enabled plugins in a
// `claude plugin list --json` output whose hooks are all start hooks and which
// run no MCP or LSP server. Anything it cannot read keeps its plugin on, so a
// doubt never turns off a hook that guards tool use.
func claudeStartOnlyPlugins(listing []byte) ([]string, error) {
	var plugins []claudeInstalledPlugin
	if err := json.Unmarshal(listing, &plugins); err != nil {
		return nil, err
	}
	var ids []string
	for _, plugin := range plugins {
		if plugin.ID == "" || plugin.InstallPath == "" || !(plugin.Enabled || plugin.ProjectEnabled) || hasJSONValue(plugin.MCPServers) {
			continue
		}
		if claudePluginOnlyStarts(plugin.InstallPath) {
			ids = append(ids, plugin.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// claudePluginOnlyStarts reports whether the plugin installed at root hooks
// only session starts and declares no server. Its hooks are read from
// hooks/hooks.json and from the hook files its manifest names. A manifest that
// declares hooks inline, or any file that cannot be read, answers false.
func claudePluginOnlyStarts(root string) bool {
	manifest := map[string]json.RawMessage{}
	data, err := os.ReadFile(filepath.Join(root, ".claude-plugin", "plugin.json"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return false
	default:
		if err := json.Unmarshal(data, &manifest); err != nil {
			return false
		}
	}
	if hasJSONValue(manifest["mcpServers"]) || hasJSONValue(manifest["lspServers"]) {
		return false
	}
	for _, serverFile := range []string{".mcp.json", ".lsp.json"} {
		if _, err := os.Stat(filepath.Join(root, serverFile)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	hookFiles := []string{filepath.Join(root, "hooks", "hooks.json")}
	if declared := manifest["hooks"]; hasJSONValue(declared) {
		var one string
		var many []string
		switch {
		case json.Unmarshal(declared, &one) == nil:
			hookFiles = append(hookFiles, filepath.Join(root, filepath.FromSlash(one)))
		case json.Unmarshal(declared, &many) == nil:
			for _, file := range many {
				hookFiles = append(hookFiles, filepath.Join(root, filepath.FromSlash(file)))
			}
		default:
			return false
		}
	}
	isStartHooked := false
	for i, file := range hookFiles {
		data, err := os.ReadFile(file)
		if i == 0 && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false
		}
		var config struct {
			Hooks map[string]json.RawMessage `json:"hooks"`
		}
		if err := json.Unmarshal(data, &config); err != nil {
			return false
		}
		for event, groups := range config.Hooks {
			if !hasJSONValue(groups) {
				continue
			}
			if event != claudeStartHookEvent {
				return false
			}
			isStartHooked = true
		}
	}
	return isStartHooked
}

// hasJSONValue reports whether a JSON value is present and not null, empty or
// an empty object or array.
func hasJSONValue(value json.RawMessage) bool {
	switch strings.TrimSpace(string(value)) {
	case "", "null", "{}", "[]", `""`:
		return false
	}
	return true
}
