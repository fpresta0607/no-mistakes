package pipeline

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/testwait"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// slotEvents records, in order, what a run did with its execution slot, its
// agent's idle process and its steps.
type slotEvents struct {
	mu     sync.Mutex
	events []string
}

func (s *slotEvents) add(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *slotEvents) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *slotEvents) waitFor(t *testing.T, want []string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Equal(s.snapshot(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("events = %q, want %q", s.snapshot(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// recordingSlot stands in for the daemon's run cap.
type recordingSlot struct{ events *slotEvents }

func (s recordingSlot) YieldExecutionSlot(string)  { s.events.add("yield") }
func (s recordingSlot) ReturnExecutionSlot(string) { s.events.add("return") }
func (s recordingSlot) ReclaimExecutionSlot(context.Context, string, func()) error {
	s.events.add("reclaim")
	return nil
}

// idleRecordingAgent stands in for an agent that keeps a server between turns.
type idleRecordingAgent struct{ events *slotEvents }

func (a idleRecordingAgent) Name() string { return "idle-recorder" }
func (a idleRecordingAgent) Run(context.Context, agent.RunOpts) (*agent.Result, error) {
	return nil, errors.New("the test agent runs no turn")
}
func (a idleRecordingAgent) Close() error { return nil }
func (a idleRecordingAgent) ReleaseIdle() { a.events.add("release") }

// settlingStep parks for a decision that its gate's first re-check settles.
type settlingStep struct{ adaptiveCallStep }

func (s *settlingStep) ReconcileApprovalGate(*StepContext) (bool, error) { return true, nil }

func parkingReview(events *slotEvents) func(*StepContext) (*StepOutcome, error) {
	return func(*StepContext) (*StepOutcome, error) {
		events.add("review")
		return &StepOutcome{NeedsApproval: true, Findings: `{"findings":[{"id":"f-1","severity":"error","description":"needs a decision","action":"ask-user"}]}`}, nil
	}
}

func startSlotTestExecutor(t *testing.T, events *slotEvents, review Step) *Executor {
	t.Helper()
	database, p, run, repo := setupTest(t)
	steps := []Step{
		review,
		&adaptiveCallStep{name: types.StepLint, fn: func(*StepContext) (*StepOutcome, error) {
			events.add("lint")
			return &StepOutcome{}, nil
		}},
	}
	executor := NewExecutor(database, p, &config.Config{SideBySide: true}, idleRecordingAgent{events: events}, steps, nil)
	executor.SetExecutionSlot(recordingSlot{events: events})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- executor.Execute(ctx, run, repo, t.TempDir()) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, done, "executor did not stop")
	})
	return executor
}

// A run parked on a decision stops its agent's idle process and gives up its
// slot, and takes the slot back before its next step works.
func TestParkedGateGivesUpItsSlotUntilTheNextStepWorks(t *testing.T) {
	events := &slotEvents{}
	executor := startSlotTestExecutor(t, events, &adaptiveCallStep{name: types.StepReview, fn: parkingReview(events)})
	events.waitFor(t, []string{"reclaim", "review", "return", "release", "yield"})

	if err := executor.Respond(types.StepReview, types.ActionApprove, nil); err != nil {
		t.Fatal(err)
	}
	events.waitFor(t, []string{"reclaim", "review", "return", "release", "yield", "return", "reclaim", "lint", "return"})
}

// A gate its first re-check settles at once never really waits, so the run
// keeps its slot and its agent's process instead of letting a run that has
// not started take the slot for a whole step.
func TestGateSettledAtItsFirstCheckKeepsItsSlot(t *testing.T) {
	events := &slotEvents{}
	startSlotTestExecutor(t, events, &settlingStep{adaptiveCallStep{name: types.StepReview, fn: parkingReview(events)}})
	events.waitFor(t, []string{"reclaim", "review", "return", "return", "reclaim", "lint", "return"})
}

// Work the review started beside it (side_by_side) still runs on the run's
// agent while the review parks, so the run keeps its slot and its agent until
// that work ends.
func TestParkedGateKeepsItsSlotWhileWorkBesideTheReviewRuns(t *testing.T) {
	events := &slotEvents{}
	lanes := &stopCountingSideLanes{running: make(chan struct{})}
	park := parkingReview(events)
	startSlotTestExecutor(t, events, &adaptiveCallStep{name: types.StepReview, fn: func(sctx *StepContext) (*StepOutcome, error) {
		sctx.Shared.SetSideLanes(lanes)
		return park(sctx)
	}})
	events.waitFor(t, []string{"reclaim", "review", "return"})
	time.Sleep(200 * time.Millisecond)
	if got := events.snapshot(); !slices.Equal(got, []string{"reclaim", "review", "return"}) {
		t.Fatalf("events while the side work runs = %q, want the slot and agent kept", got)
	}

	close(lanes.running)
	events.waitFor(t, []string{"reclaim", "review", "return", "release", "yield"})
}

// delayedSlot stands in for a run cap whose slot frees only after another run
// finishes, and measures how long the run waited for it.
type delayedSlot struct {
	delay  time.Duration
	waited time.Duration
}

func (s *delayedSlot) YieldExecutionSlot(string)  {}
func (s *delayedSlot) ReturnExecutionSlot(string) {}
func (s *delayedSlot) ReclaimExecutionSlot(ctx context.Context, _ string, waiting func()) error {
	waiting()
	start := time.Now()
	defer func() { s.waited = time.Since(start) }()
	select {
	case <-time.After(s.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Waiting for a slot is not work, as waiting for a decision is not: a step
// that waited for its slot and then finished at once records the time it
// worked, not the time it waited.
func TestStepDurationLeavesOutTheWaitForASlot(t *testing.T) {
	database, p, run, repo := setupTest(t)
	slot := &delayedSlot{delay: 2 * time.Second}
	executor := NewExecutor(database, p, nil, nil, []Step{&adaptiveCallStep{name: types.StepLint, fn: func(*StepContext) (*StepOutcome, error) {
		return &StepOutcome{}, nil
	}}}, nil)
	executor.SetExecutionSlot(slot)

	if err := executor.Execute(context.Background(), run, repo, t.TempDir()); err != nil {
		t.Fatal(err)
	}

	if slot.waited < slot.delay {
		t.Fatalf("the run waited %s for its slot, want at least %s", slot.waited, slot.delay)
	}
	limitMS := slot.waited.Milliseconds() / 2
	steps, err := database.GetStepsByRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].DurationMS == nil {
		t.Fatalf("steps = %+v, want one step with a recorded duration", steps)
	}
	if got := *steps[0].DurationMS; got >= limitMS {
		t.Fatalf("step duration_ms = %d after a %s wait for the slot, want under %d", got, slot.waited, limitMS)
	}
	rounds, err := database.GetRoundsByStep(steps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rounds) != 1 {
		t.Fatalf("rounds = %d, want 1", len(rounds))
	}
	if got := rounds[0].DurationMS; got >= limitMS {
		t.Fatalf("round duration_ms = %d after a %s wait for the slot, want under %d", got, slot.waited, limitMS)
	}
}
