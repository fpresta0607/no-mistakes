package pipeline

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// envProbeAgent records the environment entries every invocation arrived with.
type envProbeAgent struct {
	envs [][]string
}

func (a *envProbeAgent) Name() string { return "env-probe" }
func (a *envProbeAgent) Close() error { return nil }
func (a *envProbeAgent) Run(_ context.Context, opts agent.RunOpts) (*agent.Result, error) {
	a.envs = append(a.envs, append([]string(nil), opts.Env...))
	return &agent.Result{Output: json.RawMessage(`{}`)}, nil
}

// effectiveEnv resolves entries the way a started process sees them: the last
// entry for a name wins.
func effectiveEnv(entries []string) map[string]string {
	values := make(map[string]string)
	for _, entry := range entries {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	return values
}

// TestExecutorGivesEveryAgentInvocationTheRunsTemporaryFolder is the executor
// half of #510: every agent the run starts writes its temporary files in the
// run's own folder, and a step that names a folder of its own, as the Test
// step names its scratch, keeps it.
func TestExecutorGivesEveryAgentInvocationTheRunsTemporaryFolder(t *testing.T) {
	scratch := filepath.Join(t.TempDir(), "nm-scratch")
	tests := []struct {
		name    string
		tempDir string
	}{
		{name: "a run with its own folder", tempDir: filepath.Join(t.TempDir(), "runs", "run-1")},
		{name: "an embedding without one changes nothing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			database, p, run, repo := setupTest(t)
			probe := &envProbeAgent{}
			var stepTemp string
			step := &adaptiveCallStep{
				name: types.StepReview,
				fn: func(sctx *StepContext) (*StepOutcome, error) {
					stepTemp = sctx.TempDir
					if _, err := sctx.Agent.Run(sctx.Ctx, agent.RunOpts{Prompt: "review"}); err != nil {
						return nil, err
					}
					if _, err := sctx.Agent.Run(sctx.Ctx, agent.RunOpts{Prompt: "test", Env: TempDirEnv(scratch)}); err != nil {
						return nil, err
					}
					return &StepOutcome{}, nil
				},
			}
			exec := NewExecutor(database, p, &config.Config{Agent: types.AgentClaude}, probe, []Step{step}, nil)
			exec.SetTempDir(tc.tempDir)

			if err := exec.Execute(context.Background(), run, repo, t.TempDir()); err != nil {
				t.Fatalf("execute: %v", err)
			}

			if stepTemp != tc.tempDir {
				t.Errorf("step context TempDir = %q, want %q", stepTemp, tc.tempDir)
			}
			if len(probe.envs) != 2 {
				t.Fatalf("agent invocations = %d, want 2", len(probe.envs))
			}
			if tc.tempDir == "" {
				if got := effectiveEnv(probe.envs[0]); len(got) != 0 {
					t.Errorf("an executor without a run folder added %v", got)
				}
				return
			}
			for i, want := range []string{tc.tempDir, scratch} {
				got := effectiveEnv(probe.envs[i])
				for _, key := range []string{"TMP", "TEMP", "TMPDIR", "GOTMPDIR"} {
					if got[key] != want {
						t.Errorf("invocation %d: %s = %q, want %q", i+1, key, got[key], want)
					}
				}
			}
		})
	}
}
