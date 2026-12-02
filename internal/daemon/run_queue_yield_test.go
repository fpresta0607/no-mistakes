package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// branchGateStep parks the run on parkBranch at its gate and passes every
// other run.
type branchGateStep struct {
	name       types.StepName
	parkBranch string
}

func (s *branchGateStep) Name() types.StepName { return s.name }
func (s *branchGateStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	if sctx.Run.Branch == s.parkBranch {
		return &pipeline.StepOutcome{NeedsApproval: true, Findings: `{"findings":[],"summary":"needs a decision"}`}, nil
	}
	return &pipeline.StepOutcome{}, nil
}

// checksWaitStep stands in for the CI step. The run on waitBranch, or every
// run when it is empty, waits on its checks with no agent running, as the CI
// monitor does, until checksEnd is closed, and its checks then need a fix
// round. Every other run, and the fix round, reports on started and works
// until it is cancelled.
type checksWaitStep struct {
	waitBranch string
	waiting    func()
	checksEnd  <-chan struct{}
	started    chan<- string
}

func (s *checksWaitStep) Name() types.StepName { return types.StepCI }
func (s *checksWaitStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	if (s.waitBranch != "" && sctx.Run.Branch != s.waitBranch) || sctx.Fixing {
		label := sctx.Run.Branch
		if sctx.Fixing {
			label += " fix round"
		}
		s.started <- label
		<-sctx.Ctx.Done()
		return nil, sctx.Ctx.Err()
	}
	sctx.YieldExecutionSlot()
	s.waiting()
	select {
	case <-s.checksEnd:
	case <-sctx.Ctx.Done():
		return nil, sctx.Ctx.Err()
	}
	return &pipeline.StepOutcome{
		NeedsApproval: true,
		AutoFixable:   true,
		Findings:      `{"findings":[{"id":"ci-1","severity":"error","description":"a required check failed","action":"auto-fix"}],"summary":"a required check failed"}`,
	}, nil
}

func respondToRun(t *testing.T, p *paths.Paths, runID string, step types.StepName, action types.ApprovalAction) {
	t.Helper()
	client, err := ipc.Dial(p.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Call(ipc.MethodRespond, &ipc.RespondParams{RunID: runID, Step: step, Action: action}, &ipc.RespondResult{}); err != nil {
		t.Fatalf("respond to run %s: %v", runID, err)
	}
}

// waitForSlotWait waits until the run logs, before its step, that it waits
// to take a slot back, so it is in line before the test frees one.
func waitForSlotWait(t *testing.T, p *paths.Paths, runID string, step types.StepName) {
	t.Helper()
	logPath := filepath.Join(p.RunLogDir(runID), string(step)+".log")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if content, err := os.ReadFile(logPath); err == nil && strings.Contains(string(content), "waiting for a max_concurrent_runs slot") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run %s never waited for a slot before its %s step", runID, step)
}

// waitForIdleRuns waits until every named run has given up its execution
// slot, as a parked run does once it really waits on its decision.
func waitForIdleRuns(t *testing.T, m *RunManager, runIDs ...string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		idle := 0
		for _, runID := range runIDs {
			if m.idleRuns[runID] {
				idle++
			}
		}
		m.mu.Unlock()
		if idle == len(runIDs) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("runs %v never all gave up their execution slot", runIDs)
}

// A run parked on a decision gives up its slot, so a queued run starts in
// it. Once answered, the parked run goes ahead of a run that has not started.
func TestMaxConcurrentRuns_ParkedRunGivesUpItsSlotAndResumesFirst(t *testing.T) {
	started := make(chan string, 8)
	p, d := startTestDaemonWithMaxConcurrentRuns(t, 1, func() []pipeline.Step {
		return []pipeline.Step{
			&branchGateStep{name: types.StepReview, parkBranch: "feature/parked"},
			&notifyBlockStep{name: types.StepLint, started: started},
		}
	})
	_, headSHA := setupTestGitRepo(t, p, d, "max-conc-parked-repo")
	gateDir := p.RepoDir("max-conc-parked-repo")

	parkedID := submitBranchRun(t, p, gateDir, "feature/parked", headSHA)
	waitForParked(t, d, parkedID)
	workingID := submitBranchRun(t, p, gateDir, "feature/working", headSHA)
	waitForStartedBranch(t, started, "feature/working")
	queuedID := submitBranchRun(t, p, gateDir, "feature/queued", headSHA)
	if got := runStatus(t, d, queuedID); got != types.RunPending {
		t.Fatalf("queued run status = %s, want pending while the working run holds the slot", got)
	}

	respondToRun(t, p, parkedID, types.StepReview, types.ActionApprove)
	waitForSlotWait(t, p, parkedID, types.StepLint)

	cancelRun(t, p, workingID)
	expectQueuedBranch(t, started, "feature/parked")
	if got := runStatus(t, d, queuedID); got != types.RunPending {
		t.Fatalf("queued run status = %s, want pending behind the answered run", got)
	}

	cancelRun(t, p, parkedID)
	expectQueuedBranch(t, started, "feature/queued")
	cancelRun(t, p, queuedID)
	for _, id := range []string{parkedID, workingID, queuedID} {
		waitForRunTerminalStatus(t, d, id)
	}
}

// A run is in line for a slot as soon as its wait ends, before its next step
// asks for one, so a slot freed while it records the answer goes to it and
// not to a run that has not started.
func TestMaxConcurrentRuns_AnsweredRunKeepsItsPlaceUntilItsNextStep(t *testing.T) {
	p, d := newParkedRunEnv(t)
	m := NewRunManager(d, p, nil)
	appendGlobalConfig(t, m, "max_concurrent_runs: 1\n")
	isUnstartedSpawned := false
	m.mu.Lock()
	m.executors["working"] = &pipeline.Executor{}
	m.executors["answered"] = &pipeline.Executor{}
	m.runQueue = []queuedRun{{runID: "unstarted", spawn: func() { isUnstartedSpawned = true }}}
	m.mu.Unlock()
	m.YieldExecutionSlot("answered")

	m.ReturnExecutionSlot("answered")
	m.mu.Lock()
	delete(m.executors, "working")
	m.mu.Unlock()
	m.pumpQueue()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := m.ReclaimExecutionSlot(ctx, "answered", func() {
		t.Error("the answered run waited for a slot that was already its own")
	})

	if err != nil {
		t.Fatal(err)
	}
	if isUnstartedSpawned {
		t.Fatal("a run that had not started took the slot freed before the answered run's next step")
	}
}

// A run whose CI step only waits on the forge's checks gives up its slot, so
// a queued run starts in it. When its checks need a fix round, it goes ahead
// of a run that has not started.
func TestMaxConcurrentRuns_RunWaitingOnChecksGivesUpItsSlotAndFixesFirst(t *testing.T) {
	started := make(chan string, 8)
	waiting := make(chan struct{})
	var waitingOnce sync.Once
	checksEnd := make(chan struct{})
	p, d := startTestDaemonWithMaxConcurrentRuns(t, 1, func() []pipeline.Step {
		return []pipeline.Step{&checksWaitStep{
			waitBranch: "feature/checks",
			waiting:    func() { waitingOnce.Do(func() { close(waiting) }) },
			checksEnd:  checksEnd,
			started:    started,
		}}
	})
	_, headSHA := setupTestGitRepo(t, p, d, "max-conc-checks-repo")
	gateDir := p.RepoDir("max-conc-checks-repo")

	checksID := submitBranchRun(t, p, gateDir, "feature/checks", headSHA)
	select {
	case <-waiting:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never started waiting on its checks")
	}
	workingID := submitBranchRun(t, p, gateDir, "feature/working", headSHA)
	waitForStartedBranch(t, started, "feature/working")
	queuedID := submitBranchRun(t, p, gateDir, "feature/queued", headSHA)
	if got := runStatus(t, d, queuedID); got != types.RunPending {
		t.Fatalf("queued run status = %s, want pending while the working run holds the slot", got)
	}

	close(checksEnd)
	waitForSlotWait(t, p, checksID, types.StepCI)

	cancelRun(t, p, workingID)
	expectQueuedBranch(t, started, "feature/checks fix round")
	if got := runStatus(t, d, queuedID); got != types.RunPending {
		t.Fatalf("queued run status = %s, want pending behind the fix round", got)
	}

	cancelRun(t, p, checksID)
	expectQueuedBranch(t, started, "feature/queued")
	cancelRun(t, p, queuedID)
	for _, id := range []string{checksID, workingID, queuedID} {
		waitForRunTerminalStatus(t, d, id)
	}
}

// liveFootprint is the daemon's live heap and goroutine count after a full
// collection.
func liveFootprint() (uint64, int) {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc, runtime.NumGoroutine()
}

// A run parked on a decision, and a run waiting on its checks, holds little
// memory while it waits, so freeing its slot does not bring back the memory
// pressure the cap exists to prevent. The figures are logged as the
// measurement the change states.
func TestMaxConcurrentRuns_WaitingRunsHoldLittleMemory(t *testing.T) {
	const waitingRuns = 8
	for _, tc := range []struct {
		name  string
		steps func(waiting func()) []pipeline.Step
	}{
		{name: "parked on a decision", steps: func(waiting func()) []pipeline.Step {
			return []pipeline.Step{&mockApprovalStep{name: types.StepReview}}
		}},
		{name: "waiting on checks", steps: func(waiting func()) []pipeline.Step {
			return []pipeline.Step{&checksWaitStep{waiting: waiting, checksEnd: make(chan struct{})}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waits := make(chan struct{}, waitingRuns+1)
			p, d := startTestDaemonWithMaxConcurrentRuns(t, 1, func() []pipeline.Step {
				return tc.steps(func() { waits <- struct{}{} })
			})
			repoID := "footprint-" + strings.ReplaceAll(tc.name, " ", "-")
			_, headSHA := setupTestGitRepo(t, p, d, repoID)
			gateDir := p.RepoDir(repoID)
			waitFor := func(id string) {
				t.Helper()
				if tc.name == "parked on a decision" {
					waitForParked(t, d, id)
					return
				}
				select {
				case <-waits:
				case <-time.After(30 * time.Second):
					t.Fatal("the run never started waiting on its checks")
				}
			}
			// The first run warms the daemon's caches, so the measurement
			// counts only what each later waiting run adds.
			ids := []string{submitBranchRun(t, p, gateDir, "feature/warm", headSHA)}
			waitFor(ids[0])
			heapBefore, goroutinesBefore := liveFootprint()
			for i := range waitingRuns {
				id := submitBranchRun(t, p, gateDir, fmt.Sprintf("feature/waiting-%d", i), headSHA)
				waitFor(id)
				ids = append(ids, id)
			}
			heapAfter, goroutinesAfter := liveFootprint()
			heapPerRun := (int64(heapAfter) - int64(heapBefore)) / waitingRuns
			goroutinesPerRun := float64(goroutinesAfter-goroutinesBefore) / waitingRuns
			t.Logf("each run %s holds %d KiB of live heap and %.1f goroutines (%d runs waiting at a cap of 1)", tc.name, heapPerRun/1024, goroutinesPerRun, waitingRuns+1)
			if heapPerRun > 1<<20 {
				t.Errorf("each waiting run holds %d KiB of live heap, want under 1 MiB", heapPerRun/1024)
			}
			if goroutinesPerRun > 8 {
				t.Errorf("each waiting run holds %.1f goroutines, want at most 8", goroutinesPerRun)
			}
			for _, id := range ids {
				cancelRun(t, p, id)
			}
			for _, id := range ids {
				waitForRunTerminalStatus(t, d, id)
			}
		})
	}
}
