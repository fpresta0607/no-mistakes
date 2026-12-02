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

// claudePluginListTimeout bounds each `claude plugin ... --json` read of the
// installed plugins and their marketplaces.
const claudePluginListTimeout = 30 * time.Second

// claudeInertPluginKeys are the plugin.json and marketplace entry keys that
// bring nothing into a lean-started session: descriptions, the plugin's
// source, and the skills and commands --disable-slash-commands drops anyway.
// Any other key keeps the plugin on, so a part this list does not know about
// is never dropped.
var claudeInertPluginKeys = map[string]bool{
	"$schema":           true,
	"name":              true,
	"displayName":       true,
	"version":           true,
	"description":       true,
	"author":            true,
	"homepage":          true,
	"repository":        true,
	"license":           true,
	"keywords":          true,
	"category":          true,
	"tags":              true,
	"icon":              true,
	"supportUrl":        true,
	"documentationUrl":  true,
	"privacyPolicyUrl":  true,
	"termsOfServiceUrl": true,
	"source":            true,
	"strict":            true,
	"skills":            true,
	"commands":          true,
}

// claudePluginPartPaths are the default places in a plugin's folder of the
// parts a lean start must not drop: agents, servers, output styles, themes,
// monitors, executables, workflows and settings. Any of them keeps the plugin
// on.
var claudePluginPartPaths = []string{"agents", "output-styles", "themes", "monitors", "bin", "workflows", "settings.json", ".mcp.json", ".lsp.json"}

// leanStartArgs returns the flags a lean start adds to a claude turn
// (agent_config.claude.lean_start), or nil when it is off. Run reads them once
// for all of a turn's attempts.
// --disable-slash-commands drops every skill and command, so the first request
// carries no skill list. Claude Code has no switch for start hooks alone:
// --bare, --safe-mode and disableAllHooks stop every hook, and the hooks of all
// settings files merge, so no overlay can take one out. A --settings overlay
// therefore turns off, for this turn only, each plugin whose every other part
// is a start hook (startOnlyPlugins). A plugin that also hooks any other event
// keeps its start text, and so does a start hook in a settings file, so every
// hook that guards tool use still runs. The overlay is left out when the
// operator passes their own --settings, which a second one would replace.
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
	turnedOff, err := a.startOnlyPlugins(ctx, opts)
	if err != nil {
		logLeanStart(opts, fmt.Sprintf("plugin start hooks still run, because the installed plugins could not be read: %v", err))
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
	logLeanStart(opts, "turned off for this turn the plugins whose only other part is a start hook: "+strings.Join(turnedOff, ", "))
	return append(args, "--settings", string(data))
}

func logLeanStart(opts RunOpts, message string) {
	if opts.OnChunk != nil {
		opts.OnChunk("lean start: " + message)
	}
}

// startOnlyPlugins returns, sorted, the ids of the plugins the turn would load
// whose every part but skills and commands is a session start hook, judged by
// their files (claudeStartOnlyCandidates) and their marketplace entries
// (claudeMarketplaceStartOnly). `claude plugin list` reads the project
// settings of the folder it runs in, whatever --setting-sources says, so when
// the turn leaves those settings out it runs from an empty folder instead.
func (a *claudeAgent) startOnlyPlugins(ctx context.Context, opts RunOpts) ([]string, error) {
	dir := opts.CWD
	if a.dropsProjectSettings() {
		empty, err := os.MkdirTemp("", "nm-claude-plugins-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(empty)
		dir = empty
	}
	listing, err := a.pluginCLI(ctx, opts, dir, "list", "--json")
	if err != nil {
		return nil, fmt.Errorf("plugin list: %w", err)
	}
	candidates, err := claudeStartOnlyCandidates(listing)
	if err != nil {
		return nil, fmt.Errorf("plugin list: %w", err)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	marketplaces, err := a.pluginCLI(ctx, opts, dir, "marketplace", "list", "--json")
	if err != nil {
		return nil, fmt.Errorf("plugin marketplace list: %w", err)
	}
	turnedOff, err := claudeMarketplaceStartOnly(candidates, marketplaces)
	if err != nil {
		return nil, fmt.Errorf("plugin marketplace list: %w", err)
	}
	return turnedOff, nil
}

// dropsProjectSettings reports whether the turn's effective --setting-sources
// leave out the project settings of the folder it runs in. A turn that loads
// only local settings from it still reads from an empty folder, so a plugin
// enabled there is not listed and stays on.
func (a *claudeAgent) dropsProjectSettings() bool {
	value, isPinned := claudeUserSettingSources(a.extraArgs)
	if !isPinned {
		return a.disableProjectSettings
	}
	for _, source := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(source), "project") {
			return false
		}
	}
	return true
}

// pluginCLI runs `claude plugin <args>` from dir with the turn's environment
// and returns its output.
func (a *claudeAgent) pluginCLI(ctx context.Context, opts RunOpts, dir string, args ...string) ([]byte, error) {
	listCtx, cancel := context.WithTimeout(ctx, claudePluginListTimeout)
	defer cancel()
	cmd := exec.CommandContext(listCtx, a.bin, append([]string{"plugin"}, args...)...)
	cmd.Dir = dir
	cmd.Env = a.gitSafeEnv(dir, opts.Env)
	shellenv.ConfigureShellCommand(cmd)
	if a.runPluginCLI != nil {
		return a.runPluginCLI(cmd)
	}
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

// claudeStartOnlyCandidates returns, sorted, the ids of the enabled plugins in
// a `claude plugin list --json` output whose files hold no part but skills,
// commands and session start hooks. An id installed more than once qualifies
// only when every install does, since the listing does not say which one
// loads. Anything it cannot read keeps its plugin on, so a doubt never turns
// off a hook that guards tool use.
func claudeStartOnlyCandidates(listing []byte) ([]string, error) {
	var plugins []claudeInstalledPlugin
	if err := json.Unmarshal(listing, &plugins); err != nil {
		return nil, err
	}
	isActive := map[string]bool{}
	isKept := map[string]bool{}
	for _, plugin := range plugins {
		if plugin.ID == "" {
			continue
		}
		if plugin.Enabled || plugin.ProjectEnabled {
			isActive[plugin.ID] = true
		}
		if !isKept[plugin.ID] && (plugin.InstallPath == "" || hasJSONValue(plugin.MCPServers) || !claudePluginOnlyStarts(plugin.InstallPath)) {
			isKept[plugin.ID] = true
		}
	}
	var ids []string
	for id := range isActive {
		if !isKept[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// claudePluginOnlyStarts reports whether the plugin installed at root holds no
// part but skills, commands and session start hooks, with at least one start
// hook. Its hooks are read from hooks/hooks.json and from the hook files its
// manifest names. A manifest key outside claudeInertPluginKeys, hooks declared
// inline in the manifest, a part at one of claudePluginPartPaths, or any file
// that cannot be read answers false.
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
	for key := range manifest {
		if key != "hooks" && !claudeInertPluginKeys[key] {
			return false
		}
	}
	for _, part := range claudePluginPartPaths {
		if _, err := os.Stat(filepath.Join(root, part)); !errors.Is(err, fs.ErrNotExist) {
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

// claudeMarketplace is one entry of `claude plugin marketplace list --json`.
type claudeMarketplace struct {
	Name            string `json:"name"`
	InstallLocation string `json:"installLocation"`
}

// claudeMarketplaceStartOnly returns the candidates whose entry in their
// marketplace's catalog adds no part either. An entry can declare hooks,
// servers and agents of its own, so a candidate whose marketplace or entry
// cannot be found or read, or is found more than once, stays on.
func claudeMarketplaceStartOnly(candidates []string, listing []byte) ([]string, error) {
	var marketplaces []claudeMarketplace
	if err := json.Unmarshal(listing, &marketplaces); err != nil {
		return nil, err
	}
	locations := map[string][]string{}
	for _, marketplace := range marketplaces {
		locations[marketplace.Name] = append(locations[marketplace.Name], marketplace.InstallLocation)
	}
	var ids []string
	for _, id := range candidates {
		at := strings.LastIndex(id, "@")
		if at <= 0 {
			continue
		}
		found := locations[id[at+1:]]
		if len(found) == 1 && found[0] != "" && claudeMarketplaceEntryIsInert(found[0], id[:at]) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// claudeMarketplaceEntryIsInert reports whether the catalog of the marketplace
// at location lists the plugin name exactly once with only inert keys.
func claudeMarketplaceEntryIsInert(location, name string) bool {
	data, err := os.ReadFile(filepath.Join(location, ".claude-plugin", "marketplace.json"))
	if err != nil {
		return false
	}
	var catalog struct {
		Plugins []map[string]json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return false
	}
	matches := 0
	isInert := false
	for _, entry := range catalog.Plugins {
		var entryName string
		if json.Unmarshal(entry["name"], &entryName) != nil || entryName != name {
			continue
		}
		matches++
		isInert = true
		for key := range entry {
			if !claudeInertPluginKeys[key] {
				isInert = false
			}
		}
	}
	return matches == 1 && isInert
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
