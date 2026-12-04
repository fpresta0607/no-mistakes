package pipeline

import (
	"context"

	"github.com/kunchenguid/no-mistakes/internal/agent"
)

// TempDirEnv names dir as the temporary folder of a subprocess, in every
// variable the programs a run starts read for it: Go, Node, Python, Git and
// most shells read TMPDIR, Windows programs read TMP and TEMP, and the Go
// toolchain also reads GOTMPDIR.
func TempDirEnv(dir string) []string {
	return []string{"TMP=" + dir, "TEMP=" + dir, "TMPDIR=" + dir, "GOTMPDIR=" + dir}
}

// runTempAgent gives every agent invocation of a run the run's own temporary
// folder (Executor.SetTempDir). The entries go ahead of the invocation's own,
// so a step that names a folder of its own, as the Test step names its scratch,
// keeps it.
type runTempAgent struct {
	inner agent.Agent
	dir   string
}

func (a *runTempAgent) Name() string { return a.inner.Name() }

func (a *runTempAgent) Close() error { return a.inner.Close() }

func (a *runTempAgent) SupportsSessionResume() bool {
	return agent.SupportsSessionResume(a.inner)
}

func (a *runTempAgent) SupportsSessionProvider(provider string) bool {
	return agent.SupportsSessionProvider(a.inner, provider)
}

func (a *runTempAgent) ReportsAgentAttempts() bool {
	return agent.ReportsAgentAttempts(a.inner)
}

func (a *runTempAgent) NeutralizesGateInstructions() bool {
	return agent.NeutralizesGateInstructions(a.inner)
}

func (a *runTempAgent) Run(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
	opts.Env = append(TempDirEnv(a.dir), opts.Env...)
	return a.inner.Run(ctx, opts)
}

// withRunTemp wraps ag in runTempAgent when the run has its own temporary
// folder.
func (e *Executor) withRunTemp(ag agent.Agent) agent.Agent {
	if ag == nil || e.tempDir == "" {
		return ag
	}
	return &runTempAgent{inner: ag, dir: e.tempDir}
}
