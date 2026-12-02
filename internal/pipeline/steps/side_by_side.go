package steps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/safeurl"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// This file owns global side_by_side. Without the setting none of it runs.
//
// The executor keeps exactly one step, and one approval gate, in flight. That
// does not change. The documentation pass starts when the review starts,
// on a throwaway clone of the run's worktree at the commit the review reads.
// Such a clone is a side lane. A lane
// cannot change the run: it has its own repository, its own copy of the run
// record, and no approval.
//
// Each step then decides at its own turn, in its usual order, whether the
// lane's work is still the work it would do now:
//
//   - The run's head must still be the commit the lane ran on. A review fix
//     moves the head, and the step then runs as it always has, on the new head.
//     A lane is stopped as soon as the head moves, not only at its turn.
//   - The run's worktree holds nothing uncommitted on a path the documentation commit changes.
//   - The lane must have finished without an error.
//
// Anything else discards the lane and runs the step in the run's worktree.
// A lane's result is therefore never more than the same step, on the same
// commit, started earlier. A repository whose worktree a plain clone cannot
// reproduce (submodules, Git LFS) starts nothing beside the review.
//
// What starting early cannot settle is what gets pushed. The baseline ran on
// the Test step's head, and the documentation pass, the lint step
// and the formatter can all add commits after it. baselineBeforePush closes
// that: it names every commit after the tested one, and when those commits
// touch more than documentation it runs the baseline again on the head about
// to be pushed.

const (
	// sideLaneDirName is the folder of a run's evidence directory that holds
	// what side lanes wrote there. A discarded lane's folder is removed.
	sideLaneDirName = "side-lane"
	// sideLaneBranch names a lane's commit inside its clone so the run's
	// worktree can fetch it.
	sideLaneBranch   = "no-mistakes-side-lane"
	sideLaneLogLimit = 1 << 20
	// pushGuardCommitLimit bounds how many commits a note names.
	pushGuardCommitLimit = 20
)

// sideLaneAgents are the harnesses whose adapters keep no state between
// calls, so one agent object can serve a lane's call while it serves the
// review's. Any other harness runs the steps one after another.
var sideLaneAgents = map[types.AgentName]bool{types.AgentClaude: true, types.AgentCodex: true}

// errSideLaneStopped is the cancellation cause of a lane the run no longer
// needs.
var errSideLaneStopped = errors.New("side lane stopped")

// sideLaneLog keeps the bounded tail of what a lane's step logged.
type sideLaneLog struct {
	mu        sync.Mutex
	text      []byte
	truncated bool
}

func (l *sideLaneLog) write(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(text) >= sideLaneLogLimit {
		l.truncated = l.truncated || len(l.text) > 0 || len(text) > sideLaneLogLimit
		l.text = append(l.text[:0], text[len(text)-sideLaneLogLimit:]...)
		return
	}
	if over := len(l.text) + len(text) - sideLaneLogLimit; over > 0 {
		copy(l.text, l.text[over:])
		l.text = l.text[:len(l.text)-over]
		l.truncated = true
	}
	l.text = append(l.text, text...)
}

func (l *sideLaneLog) line(text string) { l.write(strings.TrimRight(text, "\n") + "\n") }

func (l *sideLaneLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.truncated {
		return "[earlier lane log truncated]\n" + string(l.text)
	}
	return string(l.text)
}

// sideLane is one step's work started beside the review.
type sideLane struct {
	step *DocumentStep
	// head is the commit the lane runs on: the run's head when the review started.
	head    string
	started time.Time
	cancel  context.CancelCauseFunc
	done    chan struct{}
	log     sideLaneLog

	// Written by run before done is closed, read only after it.
	scratch     string
	checkout    string
	evidenceDir string
	elapsed     time.Duration
	outcome     *pipeline.StepOutcome
	err         error
	// finalHead is the clone's HEAD after the step, and leftover its
	// uncommitted changes as NUL-delimited porcelain status.
	finalHead string
	leftover  string
	// changed are the paths the lane's own commit changes, when it made one.
	changed []string
}

// sideLanes is a run's set of side lanes, kept on its RunShared.
type sideLanes struct {
	mu    sync.Mutex
	lanes map[types.StepName]*sideLane
}

// claim hands out a lane once: the step that owns it either takes its result
// or discards it, and a later round of that step starts from nothing.
func (l *sideLanes) claim(name types.StepName) *sideLane {
	l.mu.Lock()
	defer l.mu.Unlock()
	lane := l.lanes[name]
	delete(l.lanes, name)
	return lane
}

// claimStale hands out every lane started on a commit other than head.
func (l *sideLanes) claimStale(head string) []*sideLane {
	l.mu.Lock()
	defer l.mu.Unlock()
	var stale []*sideLane
	for name, lane := range l.lanes {
		if lane.head != head {
			stale = append(stale, lane)
			delete(l.lanes, name)
		}
	}
	return stale
}

// keep puts back a lane its step must still see.
func (l *sideLanes) keep(lane *sideLane) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lanes[lane.step.Name()] = lane
}

// stop stops every lane no step claimed and returns them. It cancels them all
// before it waits for any, so none starts more work while another winds down.
// A lane that ended in a native agent safety refusal stays for its step, which
// reports that refusal at its turn.
func (l *sideLanes) stop() map[types.StepName]*sideLane {
	l.mu.Lock()
	stopped := l.lanes
	l.lanes = map[types.StepName]*sideLane{}
	l.mu.Unlock()
	for _, lane := range stopped {
		lane.cancel(errSideLaneStopped)
	}
	for _, lane := range stopped {
		lane.discard()
		if agent.IsSafetyRefusal(lane.err) {
			l.keep(lane)
		}
	}
	return stopped
}

// Running returns the done channel of a lane still running, or nil when
// none runs.
func (l *sideLanes) Running() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, lane := range l.lanes {
		select {
		case <-lane.done:
		default:
			return lane.done
		}
	}
	return nil
}

// close stops every lane no step claimed. It runs when the run's execution
// ends, so a lane never outlives its run.
func (l *sideLanes) close() { l.stop() }

// Stop stops every lane no step claimed, keeping in sctx's log what each one
// logged. The executor calls it when it parks on a native agent safety
// refusal, so no lane starts an agent while the operator decides.
func (l *sideLanes) Stop(sctx *pipeline.StepContext) {
	for name, lane := range l.stop() {
		on := shortObjectID(lane.head)
		if text := lane.log.String(); text != "" {
			sctx.LogFile(fmt.Sprintf("side by side: log of the stopped %s work on %s:\n%s", name, on, text))
		}
		if agent.IsSafetyRefusal(lane.err) {
			sctx.Log(fmt.Sprintf("side by side: the %s work started beside the review on %s ended in a native agent safety refusal; it is kept at %s and its step reports the refusal at its turn", name, on, lane.checkout))
			continue
		}
		sctx.Log(fmt.Sprintf("side by side: the %s work started beside the review on %s is stopped and removed, because a native agent safety refusal stopped automatic execution", name, on))
	}
}

// startSideLanes starts the documentation pass
// beside the review that is about to run. It is called once the review has
// resolved its base, and does nothing unless the executor offered side lanes.
func startSideLanes(sctx *pipeline.StepContext, baseSHA string) {
	if sctx.SideLaneContext == nil || sctx.SideLane || sctx.Shared == nil || sctx.Config == nil || !sctx.Config.SideBySide {
		return
	}
	// Only the review's first pass has later steps still to come on the same
	// commit. A fix round, an answer round or a replay does not.
	if sctx.Fixing || sctx.FinalizingAnswers || sctx.SkipFixExecution || sctx.EvalReplay {
		return
	}
	// Once per run: a review that is entered again later starts nothing new.
	if sctx.Shared.SideLanes() != nil {
		return
	}
	lanes := &sideLanes{lanes: map[types.StepName]*sideLane{}}
	sctx.Shared.SetSideLanes(lanes)
	sctx.Shared.OnClose(lanes.close)

	if reason := sideLaneRefusal(sctx); reason != "" {
		sctx.Log("side by side: nothing starts beside the review: " + reason)
		return
	}
	// With no commands.lint the documentation pass also fixes lint, so it
	// may change code. Code changed beside the baseline would only be
	// tested again, so that pass keeps its place after the Test step.
	if strings.TrimSpace(sctx.Config.Commands.Lint) == "" {
		sctx.Log("side by side: the documentation pass keeps its place after the Test step, because with no commands.lint it also fixes lint and may change code")
		return
	}
	step := &DocumentStep{}
	name := step.Name()
	laneCtx, ok := sctx.SideLaneContext(name)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancelCause(laneCtx.Ctx)
	laneCtx.Ctx = ctx
	laneCtx.Env = sctx.Env
	lane := &sideLane{step: step, head: sctx.Run.HeadSHA, started: time.Now(), cancel: cancel, done: make(chan struct{})}
	// A refusal the lane meets must outlive this daemon, so the lane exists on
	// its step's row before its agent can start.
	if err := laneCtx.DB.StartSideLane(laneCtx.StepResultID, lane.head); err != nil {
		cancel(errSideLaneStopped)
		sctx.Log(fmt.Sprintf("side by side: nothing starts beside the review: the start of the %s step's work could not be recorded: %v", name, err))
		return
	}
	lanes.mu.Lock()
	lanes.lanes[name] = lane
	lanes.mu.Unlock()
	sctx.Log(fmt.Sprintf("side by side: the %s step's work starts beside the review, on %s", name, shortObjectID(lane.head)))
	go lane.run(laneCtx, sctx.WorkDir, baseSHA)
}

// sideLaneRefusal says why this run starts nothing beside the review, or "".
func sideLaneRefusal(sctx *pipeline.StepContext) string {
	if sctx.DB != nil && sctx.Run != nil {
		decisions, err := sctx.DB.GetReviewScopeDecisions(sctx.Run.ID)
		if err != nil || len(decisions) > 0 {
			return "accepted Review scope must be validated at each step's own turn"
		}
	}
	agents := sctx.Config.Agents
	if len(agents) == 0 {
		agents = []types.AgentName{sctx.Config.Agent}
	}
	for _, name := range agents {
		if !sideLaneAgents[name] {
			return fmt.Sprintf("the %q harness is not known to serve two calls at once", name)
		}
	}
	head, err := stepGitHeadSHA(sctx)
	if err != nil {
		return fmt.Sprintf("the worktree head could not be read: %v", err)
	}
	if head != sctx.Run.HeadSHA {
		return fmt.Sprintf("the worktree is at %s and the run's recorded head is %s", shortObjectID(head), shortObjectID(sctx.Run.HeadSHA))
	}
	return sideLaneCopyGap(sctx)
}

// sideLaneCopyGap says what a lane's copy of the worktree would lack, or "".
// A clone checks out tracked files only. It initializes no submodule, and its
// Git LFS files would come from a remote it does not have, so a test run there
// could pass or fail for a reason the run's own worktree does not share.
func sideLaneCopyGap(sctx *pipeline.StepContext) string {
	if _, err := os.Lstat(filepath.Join(sctx.WorkDir, ".gitmodules")); err == nil {
		return "the repository has submodules, which a copy of the worktree would not hold"
	}
	listed, err := stepGitRunRaw(sctx, "ls-files", "-z", "--", ":(glob)**/.gitattributes")
	if err != nil {
		return fmt.Sprintf("the repository's .gitattributes files could not be listed: %v", err)
	}
	for _, path := range changedPathList(listed) {
		data, err := os.ReadFile(filepath.Join(sctx.WorkDir, filepath.FromSlash(path)))
		if err != nil {
			return fmt.Sprintf("%s could not be read: %v", path, err)
		}
		if strings.Contains(string(data), "filter=lfs") {
			return "the repository keeps files in Git LFS, which a copy of the worktree would not hold"
		}
	}
	return ""
}

// stopStaleSideLanes stops every lane started on a commit other than head as
// soon as the run's head moves. It removes the lane unless it refused.
func stopStaleSideLanes(sctx *pipeline.StepContext, head string) {
	if sctx.SideLane || sctx.Shared == nil {
		return
	}
	lanes, _ := sctx.Shared.SideLanes().(*sideLanes)
	if lanes == nil {
		return
	}
	for _, lane := range lanes.claimStale(head) {
		lane.discard()
		if agent.IsSafetyRefusal(lane.err) {
			// A new head does not answer a refusal. The step reports it at its
			// turn rather than doing the refused work again on that head.
			lanes.keep(lane)
			sctx.Log(fmt.Sprintf("side by side: the %s work started beside the review on %s ended in a native agent safety refusal; it is kept at %s and its step reports the refusal at its turn", lane.step.Name(), shortObjectID(lane.head), lane.checkout))
			continue
		}
		sctx.Log(fmt.Sprintf("side by side: the %s work started beside the review on %s is stopped and removed, because the run's head moved to %s", lane.step.Name(), shortObjectID(lane.head), shortObjectID(head)))
	}
}

// run does the lane's step in a throwaway clone of the run's worktree. A
// separate clone rather than a linked worktree keeps the gate repository and
// the run's worktree untouched, as the base attribution run already does.
func (lane *sideLane) run(sctx *pipeline.StepContext, runWorkDir, baseSHA string) {
	defer close(lane.done)
	defer func() { lane.elapsed = time.Since(lane.started) }()
	defer lane.record(sctx)
	// The lane is speculative. A panic in it must cost the lane, never the daemon.
	defer func() {
		if recovered := recover(); recovered != nil {
			lane.outcome, lane.err = nil, fmt.Errorf("side lane panicked: %v", recovered)
		}
	}()
	lane.outcome, lane.err = lane.execute(sctx, runWorkDir, baseSHA)
}

// record settles the lane's record on its step's row before the lane is seen
// to end: a refusal is recorded for the step's turn, and any other ending
// clears the record. A refusal that cannot be recorded leaves the record saying
// the lane never said how it ended, which a later daemon stops on as well.
func (lane *sideLane) record(sctx *pipeline.StepContext) {
	var err error
	if agent.IsSafetyRefusal(lane.err) {
		err = sctx.DB.RecordSideLaneRefusal(sctx.StepResultID, lane.head, sideLaneRefusalDiagnostic(lane.err))
	} else {
		err = sctx.DB.EndSideLane(sctx.StepResultID, lane.head)
	}
	if err != nil {
		lane.log.line(fmt.Sprintf("side by side: how this work ended could not be recorded: %v", err))
	}
}

// sideLaneRefusalDiagnostic is the redacted refusal a lane records, bounded so
// a provider's long output cannot grow the step's row without limit.
func sideLaneRefusalDiagnostic(err error) string {
	const limit = 16 << 10
	diagnostic := safeurl.RedactText(err.Error())
	if len(diagnostic) > limit {
		diagnostic = strings.ToValidUTF8(diagnostic[:limit], "")
	}
	return diagnostic
}

func (lane *sideLane) execute(sctx *pipeline.StepContext, runWorkDir, baseSHA string) (*pipeline.StepOutcome, error) {
	ctx := sctx.Ctx
	scratch, err := os.MkdirTemp("", "no-mistakes-side-"+string(lane.step.Name())+"-")
	if err != nil {
		return nil, fmt.Errorf("create side lane directory: %w", err)
	}
	lane.scratch = scratch
	lane.checkout = filepath.Join(scratch, "work")
	source, err := filepath.Abs(runWorkDir)
	if err != nil {
		return nil, fmt.Errorf("resolve run worktree: %w", err)
	}
	sctx.WorkDir = runWorkDir
	if _, err := stepGitRun(sctx, "clone", "--quiet", "--shared", "--no-checkout", source, lane.checkout); err != nil {
		return nil, fmt.Errorf("clone the run worktree: %w", err)
	}
	// A pipeline commit in the clone must carry the identity it would carry
	// in the run's worktree, which may be set only there.
	for _, key := range []string{"user.name", "user.email"} {
		if value, err := stepGitRun(sctx, "config", "--get", key); err == nil && value != "" {
			if _, err := stepGitRun(sctx, "-C", lane.checkout, "config", key, value); err != nil {
				return nil, fmt.Errorf("carry %s into the side lane: %w", key, err)
			}
		}
	}
	sctx.WorkDir = lane.checkout
	if _, err := stepGitRun(sctx, "checkout", "--quiet", "--detach", lane.head); err != nil {
		return nil, fmt.Errorf("check out %s in the side lane: %w", shortObjectID(lane.head), err)
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}

	sctx.SideLaneBaseSHA = baseSHA
	if sctx.EvidenceDir != "" {
		sctx.EvidenceDir = filepath.Join(sctx.EvidenceDir, sideLaneDirName, string(lane.step.Name()))
		lane.evidenceDir = sctx.EvidenceDir
	}
	sctx.Log = lane.log.line
	sctx.LogChunk = lane.log.write
	sctx.LogFile = lane.log.line

	outcome, err := lane.step.Execute(sctx)
	if err != nil {
		return nil, err
	}
	if outcome == nil {
		return nil, errors.New("the step returned no outcome")
	}
	if lane.finalHead, err = stepGitHeadSHA(sctx); err != nil {
		return nil, fmt.Errorf("read the side lane head: %w", err)
	}
	if lane.leftover, err = stepGitRunRaw(sctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames"); err != nil {
		return nil, fmt.Errorf("read the side lane status: %w", err)
	}
	if lane.finalHead != lane.head {
		changed, err := stepGitRunRaw(sctx, "diff", "--name-only", "-z", "--no-renames", lane.head, lane.finalHead)
		if err != nil {
			return nil, fmt.Errorf("list the side lane commit's paths: %w", err)
		}
		lane.changed = changedPathList(changed)
		if _, err := stepGitRun(sctx, "branch", "-f", sideLaneBranch, lane.finalHead); err != nil {
			return nil, fmt.Errorf("name the side lane commit: %w", err)
		}
	}
	return outcome, nil
}

// discard stops a lane and removes what it wrote. It is safe on a lane that
// is still running, and it waits for the lane to stop before it removes
// anything the lane's processes may still hold. Work that ended in a native
// agent safety refusal keeps its clone, with its edits, for the operator. Its
// evidence folder is still removed: the run's evidence is published, and
// refused work never is.
func (lane *sideLane) discard() {
	lane.cancel(errSideLaneStopped)
	<-lane.done
	if !agent.IsSafetyRefusal(lane.err) {
		lane.removeClone()
	}
	if lane.evidenceDir != "" {
		_ = os.RemoveAll(lane.evidenceDir)
	}
}

// removeClone removes the lane's clone. A file a just-ended process still
// holds can refuse deletion for a moment on Windows, so it retries briefly
// and otherwise leaves the directory to the system's temp cleanup.
func (lane *sideLane) removeClone() {
	if lane.scratch == "" {
		return
	}
	for attempt := 0; attempt < 5; attempt++ {
		if err := os.RemoveAll(lane.scratch); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// takeSideLane returns the result of Document's work started beside the review
// when that work is still what the step would do now. Otherwise it discards
// the lane, says why, and returns false, and the caller runs the step as it
// always has. Work that ended in a native agent safety refusal is never run
// again: its refusal is returned as the step's error, also when an earlier
// daemon ran the work and only its record on the step's row is left.
func takeSideLane(sctx *pipeline.StepContext) (*pipeline.StepOutcome, bool, error) {
	const name = types.StepDocument
	if sctx.SideLane {
		return nil, false, nil
	}
	var lane *sideLane
	if lanes, _ := sctx.Shared.SideLanes().(*sideLanes); lanes != nil {
		lane = lanes.claim(name)
	}
	if lane == nil {
		return nil, false, takeRecordedSideLane(sctx, name)
	}
	on := shortObjectID(lane.head)
	refuse := func(reason string) (*pipeline.StepOutcome, bool, error) {
		lane.discard()
		if text := lane.log.String(); text != "" {
			sctx.LogFile(fmt.Sprintf("side by side: log of the discarded %s work on %s:\n%s", name, on, text))
		}
		if agent.IsSafetyRefusal(lane.err) {
			sctx.Log(fmt.Sprintf("side by side: the refused %s work is kept at %s", name, lane.checkout))
			refusal := fmt.Errorf("side by side: the %s work started beside the review on %s: %w", name, on, lane.err)
			if sctx.DB != nil {
				if _, err := sctx.DB.TakeSideLane(sctx.StepResultID); err != nil {
					refusal = errors.Join(refusal, fmt.Errorf("side by side: its record could not be cleared, so this step stops on it again at its next turn: %w", err))
				}
			}
			return nil, false, refusal
		}
		sctx.Log(fmt.Sprintf("side by side: the %s work started beside the review on %s is not used: %s. The step runs now, as it does without side by side.", name, on, reason))
		return nil, false, nil
	}
	// A fix round answers findings of this run's worktree. Work done on the
	// commit before those findings existed says nothing about it.
	if sctx.Fixing {
		return refuse("this is a fix round")
	}
	if sctx.DB != nil && sctx.Run != nil {
		decisions, err := sctx.DB.GetReviewScopeDecisions(sctx.Run.ID)
		if err != nil {
			refuse("accepted Review scope could not be read")
			return nil, false, fmt.Errorf("accepted Review scope unavailable: restore its source record before continuing: %w", err)
		}
		if len(decisions) > 0 {
			return refuse("Review accepted an explicit scope decision; speculative evidence cannot certify that decision")
		}
	}
	select {
	case <-lane.done:
	default:
		sctx.Log(fmt.Sprintf("side by side: waiting for the %s work started beside the review on %s", name, on))
		select {
		case <-lane.done:
		case <-sctx.Ctx.Done():
			return refuse("the run was stopped")
		}
	}
	if reason := lane.adopt(sctx); reason != "" {
		return refuse(reason)
	}
	lane.removeClone()
	if text := lane.log.String(); text != "" {
		sctx.LogFile(fmt.Sprintf("side by side: log of the %s work on %s:\n%s", name, on, text))
	}
	sctx.Log(fmt.Sprintf("side by side: took the %s result of the work started beside the review on %s, which is still the run's head. It ran for %s there.", name, on, lane.elapsed.Round(time.Second)))
	return lane.outcome, true, nil
}

// takeRecordedSideLane takes the record an earlier daemon's lane left on the
// step's row, which this daemon's memory does not hold. A recorded refusal is
// returned as the step's error, as it would have been at its turn in that
// daemon. So is a lane that never recorded how it ended: it may have been
// refused, and running its work again would repeat the request without an
// explicit decision.
func takeRecordedSideLane(sctx *pipeline.StepContext, name types.StepName) error {
	if sctx.DB == nil {
		return nil
	}
	record, err := sctx.DB.TakeSideLane(sctx.StepResultID)
	if err != nil {
		return fmt.Errorf("side by side: the record of the %s work started beside the review could not be read; restore it before continuing: %w", name, err)
	}
	if record == nil {
		return nil
	}
	on := shortObjectID(record.Head)
	if record.Refusal == "" {
		return fmt.Errorf("side by side: the %s work started beside the review on %s did not record how it ended, so it may have ended in a %w and is not run again without an explicit decision", name, on, agent.ErrSafetyRefusal)
	}
	return fmt.Errorf("side by side: the %s work started beside the review on %s ended in a %w, as its record holds: %s", name, on, agent.ErrSafetyRefusal, record.Refusal)
}

// adopt brings a finished lane's result into the run, or returns why it
// cannot be used. It changes the run's worktree only when it returns "".
func (lane *sideLane) adopt(sctx *pipeline.StepContext) string {
	if lane.err != nil {
		return fmt.Sprintf("it failed (%v)", lane.err)
	}
	if lane.outcome == nil {
		return "it produced no result"
	}
	head, err := stepGitHeadSHA(sctx)
	if err != nil {
		return fmt.Sprintf("the worktree head could not be read (%v)", err)
	}
	if head != sctx.Run.HeadSHA {
		return fmt.Sprintf("the worktree is at %s and the run's recorded head is %s", shortObjectID(head), shortObjectID(sctx.Run.HeadSHA))
	}
	if head != lane.head {
		return fmt.Sprintf("the run's head has moved to %s since", shortObjectID(head))
	}
	status, err := stepGitRunRaw(sctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return fmt.Sprintf("the worktree status could not be read (%v)", err)
	}
	dirty := porcelainZPaths(status)

	if strings.TrimSpace(lane.leftover) != "" {
		return "it left uncommitted changes in its copy"
	}
	if lane.finalHead != lane.head {
		// The files a Test step leaves uncommitted, its new tests among
		// them, may stay where they are: a later step commits them, and
		// the push answers for them. A commit that changes one of them is
		// refused, so nothing uncommitted is ever written over.
		if overlap := sharedPaths(lane.changed, dirty); len(overlap) > 0 {
			return "its commit changes paths the run's worktree holds uncommitted changes to: " + strings.Join(overlap, ", ")
		}
		if err := lane.bringCommit(sctx); err != nil {
			return fmt.Sprintf("its commit could not be brought over (%v)", err)
		}
	}
	return ""
}

// porcelainZPaths returns the paths of NUL-delimited porcelain v1 status
// entries written with --no-renames, so each entry names one path.
func porcelainZPaths(status string) []string {
	var paths []string
	for _, item := range strings.Split(status, "\x00") {
		if len(item) > 3 {
			paths = append(paths, item[3:])
		}
	}
	return paths
}

// sharedPaths returns the paths of a that b also names.
func sharedPaths(a, b []string) []string {
	inB := make(map[string]bool, len(b))
	for _, path := range b {
		inB[path] = true
	}
	var shared []string
	for _, path := range a {
		if inB[path] {
			shared = append(shared, path)
		}
	}
	return shared
}

// bringCommit fast-forwards the run's worktree to the commit a documentation
// lane made on the run's head, and records it exactly as the documentation
// step records its own commit.
func (lane *sideLane) bringCommit(sctx *pipeline.StepContext) error {
	if _, err := stepGitRun(sctx, "fetch", "--quiet", "--no-tags", lane.checkout, sideLaneBranch); err != nil {
		return fmt.Errorf("fetch the commit: %w", err)
	}
	fetched, err := stepGitRun(sctx, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("resolve the fetched commit: %w", err)
	}
	if fetched != lane.finalHead {
		return fmt.Errorf("fetched %s, want %s", shortObjectID(fetched), shortObjectID(lane.finalHead))
	}
	if _, err := stepGitRun(sctx, "merge-base", "--is-ancestor", lane.head, lane.finalHead); err != nil {
		return fmt.Errorf("%s does not descend from %s", shortObjectID(lane.finalHead), shortObjectID(lane.head))
	}
	if _, err := stepGitRun(sctx, "merge", "--ff-only", "--quiet", lane.finalHead); err != nil {
		return fmt.Errorf("fast-forward to %s: %w", shortObjectID(lane.finalHead), err)
	}
	return recordAgentFixHead(sctx, types.StepDocument, lane.finalHead)
}

// isDocumentationPath reports whether path is documentation for this run's
// repository: its trusted test.documentation_paths, else the built-in list.
func isDocumentationPath(sctx *pipeline.StepContext, path string) bool {
	for _, pattern := range sctx.Config.Test.DocumentationPatterns() {
		if matchIgnorePattern(path, pattern) {
			return true
		}
	}
	return false
}

// baselineBeforePush makes the Push step answer for every commit that came
// after the one the Test step's baseline ran on. Under side_by_side that
// commit is the one Test ran on, and the documentation pass, the
// lint step and the formatter may all have added commits since.
//
// A configured baseline requires Test's recorded comparison from this daemon
// lifetime, or the durable one an adopted CI repair's publication supplies in
// sctx.TestComparisonSHA. Missing or malformed proof refuses the push rather
// than resolving a new comparison.
//
// It names those commits when the comparison is proven or no baseline is
// configured. When they touch more than documentation, and a baseline is
// configured and passed on the tested commit, it runs the baseline again on
// head. A baseline that does not pass there stops the push: the run goes back
// to the Test step once, which owns failing tests and their fix rounds, and a
// second failure fails the run with nothing pushed.
//
// It returns the note to record on the step, and whether to go back to Test.
func baselineBeforePush(sctx *pipeline.StepContext, head string) (note string, restart bool, err error) {
	if sctx.Config == nil || !sctx.Config.SideBySide {
		return "", false, nil
	}
	steps, err := sctx.DB.GetStepsByRun(sctx.Run.ID)
	if err != nil {
		return "", false, fmt.Errorf("load step results before push: %w", err)
	}
	testRan := false
	for _, step := range steps {
		if step.StepName == types.StepTest && step.Status != types.StepStatusSkipped && step.Status != types.StepStatusPending {
			testRan = true
		}
	}
	if !testRan {
		sctx.Log("side by side: the Test step did not run in this run, so there is no tested commit to compare the pushed head with")
		return "", false, nil
	}

	testCmd := strings.TrimSpace(sctx.Config.Commands.Test)
	hasBaseline := testCmd != "" || len(sctx.Config.CommandOverrides["test"].Additional) > 0
	tested, comparison, passed, recorded := sctx.Shared.Baseline()
	if !recorded && comparison == "" {
		comparison = sctx.TestComparisonSHA
	}
	if hasBaseline {
		if err := config.ValidateTestComparisonSHA(comparison); err != nil {
			return "", false, fmt.Errorf("the Test comparison is not proven in this daemon; run Test again before pushing: %w", err)
		}
	}
	if recorded && tested == head {
		sctx.Log(fmt.Sprintf("side by side: pushing %s, the commit the Test step ran on", shortObjectID(head)))
		return "", false, nil
	}

	documentationOnly := false
	if !recorded {
		note = fmt.Sprintf("This daemon knows of no full baseline run on a commit the Test step tested, so %s is treated as untested.", shortObjectID(head))
	} else {
		commits, files, known := commitsAfter(sctx, tested, head)
		if !known {
			note = fmt.Sprintf("The head to push, %s, does not descend from %s, the commit the Test step ran on.", shortObjectID(head), shortObjectID(tested))
		} else {
			documentationOnly = true
			var other []string
			for _, file := range files {
				if !isDocumentationPath(sctx, file) {
					documentationOnly = false
					other = append(other, file)
				}
			}
			note = fmt.Sprintf("%d commit(s) came after %s, the commit the Test step ran on: %s.", len(commits), shortObjectID(tested), strings.Join(commits, "; "))
			if documentationOnly {
				note += " They touch documentation only, so the baseline test command was not run again."
			} else {
				note += " They touch more than documentation: " + strings.Join(other[:min(len(other), pushGuardCommitLimit)], ", ") + "."
			}
		}
	}
	sctx.Log("side by side: " + note)
	if documentationOnly {
		return note, false, nil
	}
	if !hasBaseline {
		note += " No baseline test command is configured, so nothing was run again."
		sctx.Log("side by side: no baseline test command is configured, so nothing is run again")
		return note, false, nil
	}
	if recorded && !passed {
		note += " The baseline did not pass on the tested commit and the Test step was completed over it, so it was not run again."
		sctx.Log("side by side: the baseline did not pass on the tested commit and the Test step was completed over it, so it is not run again here")
		return note, false, nil
	}

	if err := ensurePrepared(sctx, types.StepPush); err != nil {
		return "", false, fmt.Errorf("prepare test dependencies before push: %w", err)
	}
	previousComparison := sctx.TestComparisonSHA
	sctx.TestComparisonSHA = comparison
	defer func() { sctx.TestComparisonSHA = previousComparison }()
	declareCommandOverrides(sctx, "test")
	sctx.Log(fmt.Sprintf("side by side: running the baseline test command again on %s, the head to push", shortObjectID(head)))
	output, results, err := runConfiguredChecks(sctx, "test", testCmd)
	if err != nil {
		logConfiguredCommandOutput(sctx, output, types.StepPush)
		return "", false, fmt.Errorf("run test command before push: %w", err)
	}
	logConfiguredCommandOutput(sctx, output, types.StepPush)
	if len(noTurnChecks(results)) == 0 && len(failedChecks(results)) == 0 {
		sctx.Shared.RecordBaseline(head, comparison, true)
		sctx.Log(fmt.Sprintf("side by side: the baseline passed on %s", shortObjectID(head)))
		return note + " The baseline test command was run again on the pushed head and passed.", false, nil
	}
	sctx.Shared.RecordBaseline(head, comparison, false)
	if sctx.Shared.CountPushGuardRestart() > 1 {
		return "", false, fmt.Errorf("the baseline test command did not pass on %s, the head to push, for the second time in this run; nothing was pushed", shortObjectID(head))
	}
	sctx.Log(fmt.Sprintf("side by side: the baseline did not pass on %s, so nothing is pushed and the run goes back to the Test step", shortObjectID(head)))
	return note, true, nil
}

// commitsAfter lists the commits of tested..head, oldest first and bounded,
// and every path they change together. known is false when tested is not an
// ancestor of head, where "the commits after" has no meaning.
func commitsAfter(sctx *pipeline.StepContext, tested, head string) (commits, files []string, known bool) {
	if _, err := stepGitRun(sctx, "merge-base", "--is-ancestor", tested, head); err != nil {
		return nil, nil, false
	}
	log, err := stepGitRun(sctx, "log", "--reverse", "--format=%h %s", tested+".."+head)
	if err != nil {
		return nil, nil, false
	}
	for _, line := range strings.Split(log, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			commits = append(commits, line)
		}
	}
	if len(commits) > pushGuardCommitLimit {
		more := len(commits) - pushGuardCommitLimit
		commits = append(commits[:pushGuardCommitLimit], fmt.Sprintf("and %d more", more))
	}
	changed, err := git.Run(sctx.Ctx, sctx.WorkDir, "diff", "--name-only", "-z", "--no-renames", tested, head)
	if err != nil {
		return nil, nil, false
	}
	return commits, changedPathList(changed), true
}
