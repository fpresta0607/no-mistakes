package daemon

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// useTempLeavingPiAgent points the daemon root's agent at a fake pi that
// leaves a file in its temporary folder, as Node's compile cache, Claude
// Code's task output and Go test homes do, and records which folder that was.
func useTempLeavingPiAgent(t *testing.T, p *paths.Paths) string {
	t.Helper()
	capturePath := filepath.Join(t.TempDir(), "agent-temp.txt")
	const response = `{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}`
	bin := filepath.Join(t.TempDir(), "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf x >\"$TMPDIR/leftover.txt\"\nprintf '%s' \"$TMPDIR\" >" + shellQuoteForTest(capturePath) + "\nprintf '%s\\n' '" + response + "'\n"
	if runtime.GOOS == "windows" {
		bin += ".cmd"
		script = "@echo off\r\nmore >nul\r\n(echo x)>\"%TMPDIR%\\leftover.txt\"\r\n(echo %TMPDIR%)>\"" + capturePath + "\"\r\necho " + response + "\r\n"
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.ConfigFile(), []byte("agent: pi\nagent_path_override:\n  pi: "+bin+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return capturePath
}

// tempLeavingStep runs the run's agent and records the folder it wrote in and
// whether its leftover was there while the run was still running.
type tempLeavingStep struct {
	capturePath     string
	agentTemp       string
	isLeftoverInRun bool
}

func (*tempLeavingStep) Name() types.StepName { return types.StepTest }

func (s *tempLeavingStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	if _, err := sctx.Agent.Run(sctx.Ctx, agent.RunOpts{Prompt: "leave a temporary file", CWD: sctx.WorkDir, Purpose: "test-evidence"}); err != nil {
		return nil, err
	}
	captured, err := os.ReadFile(s.capturePath)
	if err != nil {
		return nil, err
	}
	s.agentTemp = strings.TrimSpace(string(captured))
	_, err = os.Stat(filepath.Join(s.agentTemp, "leftover.txt"))
	s.isLeftoverInRun = err == nil
	return &pipeline.StepOutcome{}, nil
}

// seedRunTempDir gives runID a temporary folder holding one leftover file.
func seedRunTempDir(t *testing.T, p *paths.Paths, runID string) string {
	t.Helper()
	dir := filepath.Join(p.Root(), "tmp", "runs", runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leftover.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func seedRunWithStatus(t *testing.T, d *db.DB, repoID, branch string, status types.RunStatus) string {
	t.Helper()
	run, err := d.InsertRun(repoID, branch, "head-"+branch, "base-"+branch)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateRunStatus(run.ID, status); err != nil {
		t.Fatal(err)
	}
	return run.ID
}

// TestFinishedRunsTemporaryFolderIsRemovedAndARunningRunsIsKept is the
// regression for #510: every run's agents and commands wrote their temporary
// files into the daemon's one shared temporary folder, and nothing removed
// them, so it grew to 18.8 GB on a busy machine. A run now writes in a folder
// of its own, which goes when the run finishes, along with every other
// finished run's that a crash or a failed removal left; a running run's stays.
func TestFinishedRunsTemporaryFolderIsRemovedAndARunningRunsIsKept(t *testing.T) {
	p, database := newRefreshRunFixture(t)
	capturePath := useTempLeavingPiAgent(t, p)
	repo, head := setupTestGitRepo(t, p, database, "run-temp")
	other, err := database.InsertRepoWithID("run-temp-other", "/nonexistent/work", "https://example.com/owner/other", "main")
	if err != nil {
		t.Fatal(err)
	}
	running := seedRunTempDir(t, p, seedRunWithStatus(t, database, other.ID, "running", types.RunRunning))
	crashed := seedRunTempDir(t, p, seedRunWithStatus(t, database, other.ID, "crashed", types.RunFailed))
	orphan := seedRunTempDir(t, p, "no-run-row")
	step := &tempLeavingStep{capturePath: capturePath}
	manager := NewRunManager(database, p, func() []pipeline.Step { return []pipeline.Step{step} })
	t.Cleanup(manager.Shutdown)

	runID, err := manager.startRunWithPRText(context.Background(), repo, "main", head, refreshTestZeroSHA, "test", nil, "leave a temporary file", "", false, "", nil, nil, nil, db.RunPRText{})
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	if run := waitForRunTerminalState(t, database, runID); run.Status != types.RunCompleted {
		t.Fatalf("run status = %s, error = %v", run.Status, deref(run.Error))
	}
	// Shutdown waits for the run's goroutine, whose last act is its cleanup.
	manager.Shutdown()

	runTemp := filepath.Join(p.Root(), "tmp", "runs", runID)
	if !samePath(step.agentTemp, runTemp) {
		t.Fatalf("the run's agent wrote in %q, want the run's own folder %q", step.agentTemp, runTemp)
	}
	if !step.isLeftoverInRun {
		t.Fatal("the agent's leftover was not in the run's folder while the run was running")
	}
	for name, dir := range map[string]string{"the finished run's": runTemp, "a crashed run's": crashed, "a folder with no run": orphan} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s temporary folder %s survived cleanup (stat: %v)", name, dir, err)
		}
	}
	if _, err := os.Stat(filepath.Join(running, "leftover.txt")); err != nil {
		t.Errorf("a running run's temporary folder lost its file: %v", err)
	}
}
