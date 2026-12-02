package daemon

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

type queuedRun struct {
	sequence  uint64
	recovered *db.Run
	runID     string
	repoID    string
	branch    string
	gateDir   string
	wtDir     string
	executor  *pipeline.Executor
	cancel    context.CancelCauseFunc
	done      chan struct{}
	agent     agent.Agent
	spawn     func()
}

// returningRun is a started run that gave up its execution slot and now
// waits to take one back. granted is closed when it has one.
type returningRun struct {
	runID   string
	granted chan struct{}
}

// slotFreeLocked reports whether a new execution may start under the given
// cap. A non-positive cap means unlimited. A run that gave up its slot while
// it waits on a decision or on the forge's checks does not count. Callers
// must hold m.mu: the executors count and the queue change only under it, so
// check-and-register stays atomic.
func (m *RunManager) slotFreeLocked(maxConc int) bool {
	return maxConc <= 0 || len(m.executors)-len(m.idleRuns) < maxConc
}

// YieldExecutionSlot gives up a started run's execution slot while it waits
// on a decision or on the forge's checks, so the next run can start. A run
// that waits again also gives up its place in line for a slot. Giving up a
// slot the run does not hold does nothing.
func (m *RunManager) YieldExecutionSlot(runID string) {
	m.mu.Lock()
	m.leaveReturningLocked(runID)
	if m.executors[runID] == nil || m.idleRuns[runID] {
		m.mu.Unlock()
		return
	}
	m.idleRuns[runID] = true
	m.mu.Unlock()
	m.pumpQueue()
}

// ReturnExecutionSlot puts a run that gave up its slot in line for one as
// soon as its wait ends, ahead of every run that has not started, without
// waiting for it. A run that holds its slot, or is already in line, keeps
// what it has.
func (m *RunManager) ReturnExecutionSlot(runID string) {
	m.mu.Lock()
	granted := m.returnLocked(runID)
	m.mu.Unlock()
	if granted != nil {
		m.pumpQueue()
	}
}

// ReclaimExecutionSlot takes a run's slot back before it works again. Its
// place in line is ahead of every run that has not started, so it waits only
// for a working run to end or give up its slot, and calls waiting once before
// it does. It returns the context's cause when the run ends first.
func (m *RunManager) ReclaimExecutionSlot(ctx context.Context, runID string, waiting func()) error {
	m.mu.Lock()
	granted := m.returnLocked(runID)
	m.mu.Unlock()
	if granted == nil {
		return nil
	}
	m.pumpQueue()
	select {
	case <-granted:
		return nil
	default:
	}
	waiting()
	select {
	case <-granted:
		return nil
	case <-ctx.Done():
		m.mu.Lock()
		m.leaveReturningLocked(runID)
		m.mu.Unlock()
		return context.Cause(ctx)
	}
}

// returnLocked returns the channel closed when an idle run gets its slot
// back, putting the run at the back of the returning line when it is not in
// it yet. It returns nil for a run that holds its slot. Callers must hold m.mu.
func (m *RunManager) returnLocked(runID string) chan struct{} {
	if !m.idleRuns[runID] {
		return nil
	}
	if i := slices.IndexFunc(m.returning, func(r returningRun) bool { return r.runID == runID }); i >= 0 {
		return m.returning[i].granted
	}
	granted := make(chan struct{})
	m.returning = append(m.returning, returningRun{runID: runID, granted: granted})
	return granted
}

// leaveReturningLocked takes a run out of the returning line. Callers must
// hold m.mu.
func (m *RunManager) leaveReturningLocked(runID string) {
	m.returning = slices.DeleteFunc(m.returning, func(r returningRun) bool { return r.runID == runID })
}

// runScheduledLocked reports whether a run holds an execution slot or waits in
// the queue for one, so a replay of its launch only observes it. Callers must
// hold m.mu.
func (m *RunManager) runScheduledLocked(runID string) bool {
	if m.executors[runID] != nil {
		return true
	}
	return slices.ContainsFunc(m.runQueue, func(qe queuedRun) bool {
		return qe.spawn != nil && qe.runID == runID
	})
}

// executionCapLocked reloads the cap while m.mu is held. Read the file directly:
// LoadGlobal treats a missing file as defaults, which would clear a loaded cap
// during config replacement. The initial zero still means unlimited.
func (m *RunManager) executionCapLocked() int {
	data, err := os.ReadFile(m.paths.ConfigFile())
	if err == nil {
		var global *config.GlobalConfig
		global, err = config.LoadGlobalFromBytes(data)
		if err == nil {
			m.maxConcurrentRuns = global.MaxConcurrentRuns
		}
	}
	if err != nil {
		slog.Warn("failed to load global config for execution cap; retaining previous limit", "error", err)
	}
	return m.maxConcurrentRuns
}

func (m *RunManager) reserveAdmission() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.executionCapLocked()
	m.nextAdmission++
	sequence := m.nextAdmission
	m.runQueue = append(m.runQueue, queuedRun{sequence: sequence})
	return sequence
}

func (m *RunManager) releaseAdmission(sequence uint64) {
	m.mu.Lock()
	for i, qe := range m.runQueue {
		if qe.sequence == sequence && qe.spawn == nil {
			m.runQueue = slices.Delete(m.runQueue, i, i+1)
			m.mu.Unlock()
			m.pumpQueue()
			return
		}
	}
	m.mu.Unlock()
}

func (m *RunManager) admitRun(sequence uint64, qe queuedRun) {
	m.mu.Lock()
	if m.shuttingDown.Load() {
		m.mu.Unlock()
		m.shutdownQueuedRun(qe)
		return
	}
	for i := range m.runQueue {
		if m.runQueue[i].sequence == sequence {
			qe.sequence = sequence
			m.runQueue[i] = qe
			break
		}
	}
	m.mu.Unlock()
	m.pumpQueue()
}

func (m *RunManager) pumpQueue() {
	m.mu.Lock()
	defer m.mu.Unlock()
	maxConc := m.executionCapLocked()
	// A run returning to work goes ahead of every run that has not started.
	for len(m.returning) > 0 && m.slotFreeLocked(maxConc) {
		next := m.returning[0]
		m.returning = slices.Delete(m.returning, 0, 1)
		delete(m.idleRuns, next.runID)
		close(next.granted)
	}
	for !m.shuttingDown.Load() && len(m.runQueue) > 0 && m.slotFreeLocked(maxConc) {
		i := 0
		if maxConc <= 0 {
			for i < len(m.runQueue) && m.runQueue[i].spawn == nil {
				i++
			}
		}
		if i == len(m.runQueue) || m.runQueue[i].spawn == nil {
			return
		}
		next := m.runQueue[i]
		m.runQueue = slices.Delete(m.runQueue, i, i+1)
		m.executors[next.runID] = next.executor
		m.cancels[next.runID] = next.cancel
		m.dones[next.runID] = next.done
		m.ciWakes[next.runID] = make(chan struct{}, 1)
		slog.Info("starting admitted run", "run_id", next.runID, "branch", next.branch)
		next.spawn()
	}
}

func (m *RunManager) shutdownQueuedRun(qe queuedRun) {
	if qe.spawn == nil {
		return
	}
	if qe.recovered != nil {
		qe.cancel(pipeline.ErrDaemonShutdown)
		_ = qe.agent.Close()
		return
	}
	m.cancelQueuedRun(qe, "daemon shutting down")
}

// extractQueuedLocked removes and returns the queued run with the given id,
// preserving the order of the rest. Callers must hold m.mu.
func (m *RunManager) extractQueuedLocked(runID string) (queuedRun, bool) {
	for i, qe := range m.runQueue {
		if qe.spawn != nil && qe.runID == runID {
			copy(m.runQueue[i:], m.runQueue[i+1:])
			m.runQueue[len(m.runQueue)-1] = queuedRun{}
			m.runQueue = m.runQueue[:len(m.runQueue)-1]
			return qe, true
		}
	}
	return queuedRun{}, false
}

// extractQueuedForBranchLocked removes and returns every queued run for the
// given repo and branch, in queue order. Callers must hold m.mu.
func (m *RunManager) extractQueuedForBranchLocked(repoID, branch string) []queuedRun {
	var out []queuedRun
	kept := m.runQueue[:0]
	for _, qe := range m.runQueue {
		if qe.spawn != nil && qe.repoID == repoID && qe.branch == branch {
			out = append(out, qe)
		} else {
			kept = append(kept, qe)
		}
	}
	for i := len(kept); i < len(m.runQueue); i++ {
		m.runQueue[i] = queuedRun{}
	}
	m.runQueue = kept
	return out
}

// cancelQueuedRun records a queued run terminal without starting or resuming
// its executor and releases its setup resources. A recovered run's head must
// be preserved before its worktree is removed. It frees no execution slot in
// this daemon lifetime, so no pump follows.
func (m *RunManager) cancelQueuedRun(qe queuedRun, cause string) {
	var head string
	var verified bool
	if qe.recovered != nil {
		head, verified = anchorRunHead(m.db, qe.wtDir, qe.recovered)
	}
	var err error
	if verified {
		err = m.db.UpdateRunErrorStatusWithVerifiedHead(qe.runID, cause, types.RunCancelled, head)
	} else {
		err = m.db.UpdateRunErrorStatus(qe.runID, cause, types.RunCancelled)
	}
	if err != nil {
		slog.Error("failed to mark queued run cancelled", "run_id", qe.runID, "error", err)
	}
	if err == nil && qe.recovered != nil && qe.recovered.AwaitingAgentSince != nil {
		parkStart := time.Unix(*qe.recovered.AwaitingAgentSince, 0)
		if dbErr := m.db.CompleteRunAwaitingAgent(qe.runID, time.Since(parkStart).Milliseconds()); dbErr != nil {
			slog.Warn("failed to complete queued run awaiting-agent state", "run_id", qe.runID, "error", dbErr)
		}
	}
	if err == nil {
		status := string(types.RunCancelled)
		event := ipc.Event{
			Type: ipc.EventRunCompleted, RunID: qe.runID, RepoID: qe.repoID,
			Branch: &qe.branch, Status: &status, Error: &cause,
		}
		if qe.recovered != nil {
			event.PRURL = qe.recovered.PRURL
		}
		m.broadcast(event)
	}
	if err == nil && (qe.recovered == nil || verified) {
		m.removeRunWorktree(qe.repoID, qe.runID, qe.gateDir, qe.wtDir, "queued_run_cancelled")
	}
	qe.cancel(nil)
	qe.agent.Close()
	m.closeSubscribers(qe.runID)
	slog.Info("cancelled queued run", "run_id", qe.runID, "branch", qe.branch)
}
