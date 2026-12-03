package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/lifecycle"
)

var errAdmissionClosed = errors.New("daemon is shutting down")

// errAdmissionClientGone stops an admission whose client hung up before it
// created anything. No client reads it; it names the stop in the daemon log.
var errAdmissionClientGone = errors.New("the client hung up before the admission created a run; nothing was started")

// errAdmissionDeadline stops an admission that reached the point where it
// would supersede or create a run only after its caller's reply deadline.
var errAdmissionDeadline = errors.New("the admission ran out of its caller's deadline before it created a run; nothing was started")

// admissionReplyMargin is how long before its client's own deadline an
// admission gives up, so the refusal reaches the client instead of a reply
// nobody reads (#249).
const admissionReplyMargin = time.Second

// admissionContext bounds an admission by its caller's reply deadline, less
// admissionReplyMargin. A request that carries no deadline is not bounded.
func admissionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ipc.RequestDeadline(ctx)
	if !ok {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, deadline.Add(-admissionReplyMargin))
}

func (m *RunManager) beginAdmission() error {
	return m.beginAdmissionContext(context.Background())
}

// beginAdmissionContext is beginAdmission for a caller with a deadline: it
// stops waiting for the run manager lock when ctx ends (#337).
func (m *RunManager) beginAdmissionContext(ctx context.Context) error {
	if err := lockContext(ctx, &m.mu); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if m.admissionClosed || m.shuttingDown.Load() {
		return errAdmissionClosed
	}
	m.admissions++
	return nil
}

func (m *RunManager) endAdmission() {
	m.mu.Lock()
	m.admissions--
	m.mu.Unlock()
}

// prepareShutdown closes admission before a caller may stop a service or use
// a PID fallback. An in-flight launch counts as busy before it creates a row.
func (m *RunManager) prepareShutdown() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	runs, err := m.db.GetActiveRuns()
	if err != nil {
		return fmt.Errorf("check active pipeline runs: %w", err)
	}
	if len(runs) > 0 {
		return fmt.Errorf("refusing shutdown because %d active pipeline runs are in progress; pass --force to stop the daemon anyway\n%s", len(runs), lifecycle.RunList(runs))
	}
	if m.admissions > 0 || len(m.runQueue) > 0 || len(m.executors) > 0 {
		return fmt.Errorf("refusing shutdown because pipeline admission or execution is in progress; retry when idle or pass --force")
	}
	m.admissionClosed = true
	return nil
}
