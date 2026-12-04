package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/custody"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/forgecontext"
	"github.com/kunchenguid/no-mistakes/internal/gateguidance"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/quotarouting"
	"github.com/kunchenguid/no-mistakes/internal/reviewqa"
	"github.com/kunchenguid/no-mistakes/internal/safeurl"
	"github.com/kunchenguid/no-mistakes/internal/telemetry"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// EventFunc is called when a pipeline event occurs, for streaming to subscribers.
type EventFunc func(ipc.Event)

const (
	defaultGateReconcileInterval = config.DefaultGateReconcileInterval
	defaultGateReconcileTimeout  = config.DefaultGateReconcileTimeout
)

// FixInstructions is the per-finding guidance a fix response attaches, keyed
// by finding ID. FromDriver marks guidance from an agent driving the run
// through `no-mistakes axi`; it is stored apart from the user's own
// instructions so that no later prompt presents a driver's scoping as a
// decision the user made.
type FixInstructions struct {
	ByFinding  map[string]string
	FromDriver bool
}

func (f *FixInstructions) userNotes() map[string]string {
	if f == nil || f.FromDriver {
		return nil
	}
	return f.ByFinding
}

func (f *FixInstructions) driverNotes() map[string]string {
	if f == nil || !f.FromDriver {
		return nil
	}
	return f.ByFinding
}

type approvalResponse struct {
	scopeDecision      *types.ReviewScopeDecision
	origin             types.ResponseOrigin
	action             types.ApprovalAction
	findingIDs         []string
	instructions       map[string]string
	driverInstructions map[string]string
	addedFindings      []types.Finding
	approvalReason     string
	coverageRound      *db.StepRound
	// approvalOverride is the unresolved condition an accepted approval
	// records, verified while the gate was still parked.
	approvalOverride string
	// ignoreFindingIDs is the validated decline list of a fix response. It is
	// not dispatch input (the decline set is derived from the selection on
	// read), but an accepted response that selects nothing still has to be
	// recorded as a decision: without the list the executor cannot tell an
	// explicit all-ignored response from a gate with nothing to decide.
	ignoreFindingIDs    []string
	adoption            *db.CIRepairAdoption
	publication         *forgecontext.Context
	publicationLogin    string
	publicationSnapshot *db.CIRepairAdoption
}

// Executor runs pipeline steps sequentially and coordinates approval interactions.
type Executor struct {
	db     *db.DB
	paths  *paths.Paths
	config *config.Config
	forge  *forgecontext.Context
	agent  agent.Agent
	steps  []Step
	skips  map[types.StepName]bool
	// tempDir is the run's own temporary folder (SetTempDir).
	tempDir string
	// retrySource is the failed run Execute continues instead of starting the
	// pipeline from the beginning (SetRetrySource).
	retrySource string

	onEvent EventFunc

	// sessions manages this run's durable review-loop agent sessions; shared
	// carries run-scoped step-to-step results. Both are created per Execute.
	sessions                     *RunSessions
	shared                       *RunShared
	workDir                      string
	runID                        string
	adoption                     *db.CIRepairAdoption
	adoptionRestartPending       bool
	ciAdoptionReserved           bool
	publicationForge             *forgecontext.Context
	publicationLogin             string
	publicationSnapshot          *db.CIRepairAdoption
	publicationSelectionRequired bool
	publicationOnlyResume        bool
	validationOnly               bool
	// stepRecords are this Execute's step rows by name. They let the review
	// step be offered a context for another step's early work (side_by_side).
	// Nil on a recovered run, which therefore starts nothing early.
	stepRecords map[types.StepName]*db.StepResult

	// Ephemeral proof only: recovered runs earn no retry credit.
	crashRetryBaseSHA   string
	crashRetryRecovered bool

	mu                     sync.Mutex
	approvalCh             chan approvalResponse  // buffered channel for approval responses
	waiting                bool                   // true when blocked on approval
	waitingStep            types.StepName         // which step is currently awaiting approval
	waitingApprovalRefusal string                 // non-empty: why Approve is rejected at the waiting gate
	waitingApprovalVerify  func() (string, error) // the parked step's ApprovalOverrideVerifier, nil when it has none
	waitingSafetyRefusal   bool                   // true: an answer must not release the waiting gate
	// waitingFindings and waitingStepResultID describe the parked gate: the
	// findings payload it showed and the step result whose rounds record what
	// earlier rounds of this step decided. A fix response is validated against
	// them before the gate is resolved, so the gate the caller answered is the
	// gate that was validated. Set with e.waiting under e.mu and cleared
	// wherever e.waiting is.
	waitingFindings     string
	waitingStepResultID string
	// waitingRoundID is the round the parked gate belongs to. The response path
	// records the decision against it before the caller is told what was
	// recorded, so an echo never claims a decision that is not durable.
	waitingRoundID     string
	ciHandbackCh       chan ciHandbackRequest
	ciHandbackPending  bool
	ciHandbackReleased bool
	// stepHandbackCh carries a Test or Lint handback into its parked gate's
	// wait, so it is serialized with the gate's responses.
	stepHandbackCh      chan stepHandbackRequest
	stepHandbackPending bool

	gateReconcileInterval time.Duration
	gateReconcileTimeout  time.Duration
	onPRMerged            func(context.Context, string)
	// ciObservationTransition wraps CI readiness and PR-state writes at a
	// daemon-owned synchronization boundary. It is nil in standalone executor
	// embeddings.
	ciObservationTransition func(runID string, withdrawal, completes bool, reason string, persist func() error) error
	ciMonitorLifecycle      func(runID string, active bool)
	ciWake                  func(runID string) <-chan struct{}
	executionSlot           ExecutionSlot
	handoffPending          func(runID string) bool
	gateClaimGuard          func() (release func(), ok bool)
}

// SetOnPRMerged registers a best-effort hook invoked after a merged PR state
// is persisted. The pipeline never fails the run if the hook errors.
func (e *Executor) SetOnPRMerged(fn func(context.Context, string)) {
	if e == nil {
		return
	}
	e.onPRMerged = fn
}

// SetCIObservationTransition serializes CI observations with daemon
// lifecycle decisions. The transition owns the persist callback's critical
// section; standalone executors use the direct DB path instead.
func (e *Executor) SetCIObservationTransition(fn func(runID string, withdrawal, completes bool, reason string, persist func() error) error) {
	if e == nil {
		return
	}
	e.ciObservationTransition = fn
}

func (e *Executor) SetCIMonitorLifecycle(fn func(runID string, active bool)) {
	if e == nil {
		return
	}
	e.ciMonitorLifecycle = fn
}

func (e *Executor) SetCIWake(fn func(runID string) <-chan struct{}) {
	if e == nil {
		return
	}
	e.ciWake = fn
}

// ExecutionSlot counts a run against max_concurrent_runs only while it works.
// YieldExecutionSlot gives the run's slot up while it waits on a decision or
// on the forge's checks. ReturnExecutionSlot puts the run in line for a slot
// again, ahead of every run that has not started, as soon as that wait ends,
// and ReclaimExecutionSlot waits for the slot before the run works again.
// Reclaim calls waiting once when it has to wait, and returns the context's
// cause when the run ends first.
type ExecutionSlot interface {
	YieldExecutionSlot(runID string)
	ReturnExecutionSlot(runID string)
	ReclaimExecutionSlot(ctx context.Context, runID string, waiting func()) error
}

// SetExecutionSlot hands the executor the daemon's run cap. A standalone
// executor has none and never waits for a slot.
func (e *Executor) SetExecutionSlot(slot ExecutionSlot) {
	e.executionSlot = slot
}

// yieldExecutionSlot gives up the run's execution slot while it only waits,
// and stops any process its agent keeps between turns, so a waiting run
// holds neither. Work the run started beside the review still runs on the
// agent, so while it does the run keeps both: the channel it returns then is
// closed when that work ends, and the caller yields again. It returns nil
// once the run has yielded.
func (e *Executor) yieldExecutionSlot(sctx *StepContext) <-chan struct{} {
	if lanes := sctx.Shared.SideLanes(); lanes != nil {
		if running := lanes.Running(); running != nil {
			return running
		}
	}
	agent.ReleaseIdle(e.agent)
	if e.executionSlot != nil {
		e.executionSlot.YieldExecutionSlot(sctx.Run.ID)
	}
	return nil
}

// returnExecutionSlot puts a run that gave up its slot in line for one again
// as soon as its wait ends, so nothing it records before its next step lets
// a run that has not started take the slot first.
func (e *Executor) returnExecutionSlot(runID string) {
	if e.executionSlot != nil {
		e.executionSlot.ReturnExecutionSlot(runID)
	}
}

func (e *Executor) SetHandoffPending(fn func(runID string) bool) {
	e.handoffPending = fn
}

// SetGateClaimGuard orders a parked gate's own resume or reconciliation
// against the daemon: when fn refuses, the gate stays parked and is checked
// again later; when it allows, release is called once the gate is claimed.
func (e *Executor) SetGateClaimGuard(fn func() (release func(), ok bool)) {
	e.gateClaimGuard = fn
}

// SetForgeContext configures the immutable provider context used by every
// subprocess in this run. A nil context preserves ambient behavior.
func (e *Executor) SetForgeContext(ctx *forgecontext.Context) {
	e.forge = ctx
}

// SetTempDir names the run's own temporary folder, which its owner created and
// removes with the run. Every agent invocation and step command of the run
// then names it in TMP, TEMP, TMPDIR and GOTMPDIR, unless the step names a
// folder of its own there. Empty leaves the daemon's temporary folder in place.
func (e *Executor) SetTempDir(dir string) {
	e.tempDir = dir
}

// SetSkippedSteps configures steps that should be marked skipped without running.
func (e *Executor) SetSkippedSteps(steps []types.StepName) {
	if len(steps) == 0 {
		e.skips = nil
		return
	}
	e.skips = make(map[types.StepName]bool, len(steps))
	for _, step := range steps {
		e.skips[step] = true
	}
}

// SetRetrySource makes Execute continue the failed run sourceRunID: it carries
// the source's steps before its failed step, restarts the failed step from the
// beginning, and runs every later step normally. Execute re-proves the
// checkpoint against this executor's own steps and fails the run when the
// source's record no longer matches them.
func (e *Executor) SetRetrySource(sourceRunID string) {
	e.retrySource = sourceRunID
}

// NewExecutor creates a pipeline executor.
func NewExecutor(database *db.DB, p *paths.Paths, cfg *config.Config, ag agent.Agent, steps []Step, onEvent EventFunc) *Executor {
	if onEvent == nil {
		onEvent = func(ipc.Event) {}
	}
	exec := &Executor{
		db:                    database,
		paths:                 p,
		config:                cfg,
		agent:                 ag,
		steps:                 steps,
		onEvent:               onEvent,
		approvalCh:            make(chan approvalResponse, 1),
		ciHandbackCh:          make(chan ciHandbackRequest),
		stepHandbackCh:        make(chan stepHandbackRequest),
		gateReconcileInterval: defaultGateReconcileInterval,
		gateReconcileTimeout:  defaultGateReconcileTimeout,
	}
	if cfg != nil {
		// Global config is the production path for these timings; SetGate*
		// remains for tests and specialized embeddings.
		exec.SetGateReconcileTimings(cfg.GateReconcileInterval, cfg.GateReconcileTimeout)
	}
	return exec
}

// runEvidenceDir resolves where this run's test evidence is written. The
// executor is the single owner of that answer for the pipeline: steps read it
// from StepContext rather than recomputing a path, which is what let the
// steering preamble and the test step drift apart while both hardcoded the
// system temp directory.
func (e *Executor) runEvidenceDir(runID string) string {
	if e.paths == nil {
		return ""
	}
	// A pin written at run creation wins over a since-changed evidence_dir.
	// A run from before the column existed has no pin and keeps the
	// local_root resolution, so setting evidence_dir does not retarget it.
	if e.db != nil && runID != "" {
		run, err := e.db.GetRun(runID)
		if err != nil {
			slog.Warn("evidence dir pin unreadable; using the configured root", "run_id", runID, "error", err)
		} else if run != nil && run.EvidencePath() != "" {
			return run.EvidencePath()
		}
	}
	configured := ""
	if e.config != nil {
		configured = e.config.Test.Evidence.LocalRoot
	}
	return e.paths.RunEvidenceDir(configured, runID)
}

// SetGateReconcileTimings overrides the interval between approval-gate
// reconciliation checks and the deadline for each check. It is primarily used
// by deterministic tests and specialized embeddings; non-positive values keep
// the production defaults.
func (e *Executor) SetGateReconcileTimings(interval, timeout time.Duration) {
	if interval > 0 {
		e.gateReconcileInterval = interval
	}
	if timeout > 0 {
		e.gateReconcileTimeout = timeout
	}
}

// AwaitingApproval reports whether a step is blocked at an approval gate.
func (e *Executor) AwaitingApproval() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.waiting
}

// Respond sends a gate response to the currently waiting step.
// The step parameter must match the step currently awaiting approval.
// Returns an error if no step is awaiting approval or if the step name doesn't match.
func (e *Executor) Respond(step types.StepName, action types.ApprovalAction, findingIDs []string) error {
	_, err := e.RespondWithOverrides(step, action, findingIDs, nil, nil, nil, "")
	return err
}

// ResponseOptions carries caller-supplied audit metadata and the optional
// complete-coverage binding. An omitted origin is unknown, including direct
// executor responses that did not come from an IPC client.
type ResponseOptions struct {
	ScopeDecision *types.ReviewScopeDecision
	Origin        types.ResponseOrigin
	Coverage      *ipc.CoverageBinding
}

// RespondWithOverrides is like Respond but also carries explicit declines,
// per-finding user instructions and user-authored findings. Instructions and
// added findings are merged into the round's findings on a fix action before
// the fix agent runs; ignoreFindingIDs are the findings the response declines,
// and a fix response must account for every finding the gate shows unless an
// earlier round of this step already decided it (see splitFixResponse).
// approvalReason is only accepted for Test approval and for an abort, where it
// is the operator's recorded reason; it is never passed to a fix agent.
//
// It returns the dispositions the response recorded, which the daemon echoes
// to the caller.
func (e *Executor) RespondWithOverrides(step types.StepName, action types.ApprovalAction, findingIDs, ignoreFindingIDs []string, instructions *FixInstructions, addedFindings []types.Finding, approvalReason string, options ...ResponseOptions) (RespondDispositions, error) {
	var option ResponseOptions
	if len(options) > 0 {
		option = options[0]
	}
	coverage := []*ipc.CoverageBinding{option.Coverage}
	if approvalReason != "" && action != types.ActionAbort && (step != types.StepTest || action != types.ActionApprove) {
		return RespondDispositions{}, fmt.Errorf("a reason applies only to Test approval or an abort")
	}
	// The gate loop dispatches on the action, so an unknown one is refused
	// here while the gate stays parked for a valid response, rather than
	// being delivered to a switch it cannot match.
	// ActionAnswer is review-only, but that is NOT enforced here. Narrowing this
	// check to the review step would move the refusal earlier than
	// executeStep's gate switch, and that switch's refusal is what
	// TestExecutor_AnswerActionIsRefusedForAnyStepButReview drives: deleting it
	// has to fail a test, which is the property that test was written to have.
	// No path reaches a non-review step with this action anyway - `axi respond`
	// refuses it, the TUI never sends it, and the answer handler hardcodes the
	// review step, which the step-mismatch check below enforces.
	//
	// ActionAnswer belongs here even though `axi respond` refuses it: the CLI
	// guard is what keeps an operator from releasing a review gate with open
	// questions, while the daemon's own answer handler releases the gate
	// through this path once nothing is open. Leaving it out of the vocabulary
	// refuses the handler's own release, and the gate parks forever with every
	// question answered.
	switch action {
	case types.ActionApprove, types.ActionFix, types.ActionSkip, types.ActionAbort, types.ActionAnswer, types.ActionCompleteCoverage:
	default:
		return RespondDispositions{}, fmt.Errorf("unrecognized approval action %q (valid: approve, fix, skip, abort, answer)", action)
	}
	e.mu.Lock()
	if e.ciHandbackPending || e.ciHandbackReleased {
		e.mu.Unlock()
		return RespondDispositions{}, fmt.Errorf("CI handback owns this gate; submit the additive follow-up with axi handback --resume")
	}
	if e.stepHandbackPending {
		e.mu.Unlock()
		return RespondDispositions{}, fmt.Errorf("a handback is being applied to this gate; respond after it returns")
	}
	if !e.waiting {
		e.mu.Unlock()
		return RespondDispositions{}, fmt.Errorf("no step awaiting approval")
	}
	if step != e.waitingStep {
		e.mu.Unlock()
		return RespondDispositions{}, fmt.Errorf("step mismatch: responding to %q but %q is awaiting approval", step, e.waitingStep)
	}
	if decision := option.ScopeDecision; decision != nil {
		if action != types.ActionFix || step != types.StepReview || decision.StepResultID != e.waitingStepResultID || decision.RoundID != e.waitingRoundID {
			e.mu.Unlock()
			return RespondDispositions{}, fmt.Errorf("scope decision requires a fix response bound to the parked Review step and round")
		}
		if e.config == nil || e.config.TrustedConfigSHA != decision.TrustedConfigSHA {
			e.mu.Unlock()
			return RespondDispositions{}, fmt.Errorf("scope decision trusted source differs from the executor's current trusted configuration")
		}
		ctx, cancel := context.WithTimeout(e.runContext(context.Background()), 5*time.Second)
		head, headErr := git.HeadSHA(ctx, e.workDir)
		status, statusErr := git.Run(ctx, e.workDir, "status", "--porcelain")
		cancel()
		if e.workDir == "" || headErr != nil || statusErr != nil || head != decision.SourceHeadSHA || strings.TrimSpace(status) != "" {
			e.mu.Unlock()
			return RespondDispositions{}, fmt.Errorf("scope decision requires the observed source head in a readable clean worktree; inspect the parked Review before responding")
		}
	}
	var coverageRound *db.StepRound
	if action == types.ActionCompleteCoverage {
		if err := validateCoverageResponse(step, e.waitingFindings, findingIDs, ignoreFindingIDs, instructions, addedFindings); err != nil {
			e.mu.Unlock()
			return RespondDispositions{}, err
		}
		var err error
		coverageRound, err = e.validateCoverageBinding(coverage)
		if err != nil {
			e.mu.Unlock()
			return RespondDispositions{}, err
		}
	} else if len(coverage) != 0 && coverage[0] != nil {
		e.mu.Unlock()
		return RespondDispositions{}, fmt.Errorf("coverage binding applies only to complete-coverage")
	}
	if err := e.refuseValidationRepair(action); err != nil {
		e.mu.Unlock()
		return RespondDispositions{}, err
	}
	if action == types.ActionAnswer && e.waitingSafetyRefusal {
		e.mu.Unlock()
		return RespondDispositions{}, errors.New("an answer cannot release a native agent safety refusal: it needs an explicit decision")
	}
	if step == types.StepCI && e.runID != "" && !HasProtectedPathRefusal(e.waitingFindings) {
		run, err := e.db.GetRun(e.runID)
		if err != nil || run == nil {
			e.mu.Unlock()
			return RespondDispositions{}, fmt.Errorf("cannot read CI ownership; preserve the gate")
		}
		held, err := RetainedCIHead(context.Background(), run, e.workDir)
		if held || err != nil {
			e.mu.Unlock()
			return RespondDispositions{}, fmt.Errorf("retained CI contents require explicit adoption for fresh validation")
		}
	}
	if e.publicationSelectionRequired {
		refusal := "publication credentials must be explicitly reselected"
		if HasPublicationRevalidationHold(e.waitingFindings) {
			refusal = PublicationRevalidationRefusal
		}
		e.mu.Unlock()
		return RespondDispositions{}, errors.New(refusal)
	}
	if action == types.ActionApprove && e.waitingApprovalRefusal != "" {
		refusal := e.waitingApprovalRefusal
		e.mu.Unlock()
		return RespondDispositions{}, errors.New(refusal)
	}
	if action == types.ActionSkip && step == types.StepRebase && e.waitingSafetyRefusal {
		e.mu.Unlock()
		return RespondDispositions{}, errors.New(rebaseSafetyRefusalSkipRefusal)
	}
	response := approvalResponse{
		scopeDecision:      option.ScopeDecision,
		origin:             option.Origin.OrUnknown(),
		action:             action,
		findingIDs:         findingIDs,
		instructions:       instructions.userNotes(),
		driverInstructions: instructions.driverNotes(),
		addedFindings:      addedFindings,
		approvalReason:     approvalReason,
		coverageRound:      coverageRound,
	}
	if action == types.ActionApprove && e.waitingApprovalVerify != nil {
		unresolved, err := e.waitingApprovalVerify()
		if errors.Is(err, ErrApprovalBlocked) {
			e.mu.Unlock()
			return RespondDispositions{}, &RespondRefusal{
				Message: fmt.Sprintf("cannot approve %s: %v", step, err),
				Help:    "The gate is still parked: let the required review complete at the current PR head, then approve again, or use fix, skip, or abort.",
			}
		}
		if err != nil {
			unresolved = fmt.Sprintf("could not verify: %v", err)
		}
		response.approvalOverride = unresolved
	}
	dispositions := RespondDispositions{}
	if action == types.ActionFix {
		// Validate against the parked gate while the mutex still holds it: the
		// gate cannot be resolved by anything else in this window, so the
		// findings and rounds validated here are exactly the ones the response
		// will be applied to. On refusal the gate stays parked.
		//
		// Both halves of the contract fail closed: an unreadable gate payload
		// (splitFixResponse) and an unreadable round history (here) refuse the
		// response instead of degrading to "nothing was decided", because the
		// earlier decisions are exactly what keeps an already-applied fix from
		// being recorded as declined by omission.
		rounds, refusal := e.roundsForFixValidation()
		if refusal != nil {
			e.mu.Unlock()
			return RespondDispositions{}, refusal
		}
		if step == types.StepReview && e.db != nil && e.waitingStepResultID != "" {
			limit, err := e.reviewFixRoundLimit(e.waitingStepResultID)
			if err != nil {
				e.mu.Unlock()
				return RespondDispositions{}, fmt.Errorf("read Review fix-round budget: %w", err)
			}
			if used := reviewFixRoundCount(rounds); limit > 0 && used >= limit {
				refusal := reviewFixRoundLimitRefusal(used, limit, e.waitingFindings)
				e.mu.Unlock()
				return RespondDispositions{}, refusal
			}
		}
		accountedGate := e.waitingFindings
		if isRepairCutRecheck(findingIDs, ignoreFindingIDs, addedFindings) {
			accountedGate = filterFindingsJSON(accountedGate, findingIDs)
		}
		decisionRounds := make([]*db.StepRound, 0, len(rounds))
		for _, round := range rounds {
			if !e.originalAdoptedReviewRound(e.waitingStepResultID, round.Round) {
				decisionRounds = append(decisionRounds, round)
			}
		}
		split, err := splitFixResponse(accountedGate, decisionRounds, findingIDs, ignoreFindingIDs)
		if err != nil {
			e.mu.Unlock()
			return RespondDispositions{}, err
		}
		dispositions = split
		// Dispatch and persistence must use the same ids the validation
		// accepted. splitFixResponse trims ids and matches them against the
		// gate, so a padded "--findings ' R1 '" would otherwise pass here and
		// then match no finding downstream: the fixer would receive nothing and
		// the round would record the real finding as declined.
		response.findingIDs = split.Fixed
		response.ignoreFindingIDs = split.Ignored
		previous := ""
		for _, round := range rounds {
			if round.ID != e.waitingRoundID || !humanDecidedRound(round) || round.SelectedFindingIDs == nil {
				continue
			}
			raw := ""
			if round.FindingsJSON != nil {
				raw = *round.FindingsJSON
			}
			if round.UserFindingsJSON != nil {
				raw = *round.UserFindingsJSON
			}
			previous = filterFindingsJSON(raw, findingIDsFromSelectionJSON(*round.SelectedFindingIDs))
		}
		response.addedFindings = resolveAddedFindingIDs(response.addedFindings, e.waitingFindings, previous)
		// A nonempty previous means recovery parked a round that already
		// recorded a decision, and that round's dispatch is the one that never
		// ran (see restorePendingDecision). The response that re-decides the
		// gate carries the recorded selection, its instructions and its
		// user-authored findings into the dispatch below, so accepted work is
		// not left in the saved record with nothing reading it. Those restored
		// gate findings are dispatched by this response, so they are reported
		// under fixed and not also under kept.
		var restoredGateIDs []string
		response, restoredGateIDs = restorePendingDecision(response, previous, e.waitingFindings)
		if err := e.persistResponseDecision(step, response, previous); err != nil {
			e.mu.Unlock()
			return RespondDispositions{}, err
		}
		_, _, _, normalized := normalizeFixSelection(e.waitingFindings, response, step == types.StepReview)
		// Fixed keeps gate order: a restored finding takes its place in the
		// gate's own order rather than ahead of the ones the response named.
		dispositions.Fixed = combineSelectedFindingIDs(idsInPayloadOrder(response.findingIDs, findingIDsInPayloadOrder(e.waitingFindings)), normalized)
		dispositions.Kept = excludeFindingIDs(split.Kept, restoredGateIDs)
	}
	if action != types.ActionFix && e.db != nil && e.waitingStepResultID != "" {
		if err := e.db.SetStepResponseOrigin(e.waitingStepResultID, option.Origin); err != nil {
			e.mu.Unlock()
			return RespondDispositions{}, err
		}
	}
	e.waiting = false
	e.waitingFindings = ""
	e.waitingStepResultID = ""
	e.mu.Unlock()

	e.approvalCh <- response
	return dispositions, nil
}

// roundsForFixValidation loads this step's earlier rounds for a fix response's
// validation. It fails closed for the same reason splitFixResponse refuses an
// unreadable gate payload: a response validated without the earlier decisions
// records an omission as a decline and can reverse an applied fix the history
// should have protected. The caller holds e.mu, so the step result id read here
// is the parked gate's.
func (e *Executor) roundsForFixValidation() ([]*db.StepRound, *RespondRefusal) {
	if e.db == nil || e.waitingStepResultID == "" {
		return nil, &RespondRefusal{
			Message: "this step's earlier decisions are unavailable, so the response was not recorded",
			Help:    fixResponseUnreadableHelp,
		}
	}
	rounds, err := e.db.GetRoundsByStep(e.waitingStepResultID)
	if err != nil {
		return nil, &RespondRefusal{
			Message: fmt.Sprintf("this step's earlier decisions could not be read (%v), so the response was not recorded", err),
			Help:    fixResponseUnreadableHelp,
		}
	}
	// The SQL read is not the whole guarantee: a stored decision this cannot
	// decode would silently count as nothing decided, so the decoding failure
	// parks the gate the same way a failed read does.
	for _, round := range rounds {
		if err := decodeRoundDecision(round); err != nil {
			return nil, &RespondRefusal{
				Message: fmt.Sprintf("this step's earlier decisions could not be read (%v), so the response was not recorded", err),
				Help:    fixResponseUnreadableHelp,
			}
		}
	}
	return rounds, nil
}

// Execute runs the pipeline steps sequentially for a given run.
// The workDir is the directory where steps execute (typically a git worktree).
// If the context is cancelled with a cause (via context.WithCancelCause),
// the cause message is preserved as the run's error in the DB.
func (e *Executor) Execute(ctx context.Context, run *db.Run, repo *db.Repo, workDir string) error {
	e.workDir = workDir
	e.runID = run.ID
	ctx = e.runContext(ctx)
	if err := e.initializeValidationAuthority(run); err != nil {
		return e.failRun(run, repo, err, ctx)
	}
	// Mark run as running. Route write failures through failRun so the
	// in-memory lifecycle and subscriber stream still become terminal instead
	// of leaving a silent pending run.
	if err := e.db.UpdateRunStatus(run.ID, types.RunRunning); err != nil {
		return e.failRun(run, repo, fmt.Errorf("update run status: %w", err))
	}
	run.Status = types.RunRunning
	e.emitRunEvent(ipc.EventRunUpdated, run, repo)

	// Create log directory for this run
	logDir := e.paths.RunLogDir(run.ID)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return e.failRun(run, repo, fmt.Errorf("create log dir: %w", err))
	}

	if err := recordCommandConfiguration(logDir, "start", e.config); err != nil {
		return e.failRun(run, repo, err)
	}
	e.initializeRunScopes(run.ID)
	defer func() { e.shared.Close() }()

	start := 0
	var carried []*db.StepResult
	if e.retrySource != "" {
		checkpoint, err := e.planRetry(run)
		if err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		start, carried = checkpoint.Index, checkpoint.Steps
	}

	// Record every requested skip before any step can park. Recovery and
	// revalidation already preserve skipped rows, so future skips must not
	// depend on this executor's in-memory map surviving a daemon restart.
	stepRecords := make(map[types.StepName]*db.StepResult)
	for i, step := range e.steps {
		if i < start {
			sr, err := e.db.InsertCarriedStepResult(run.ID, carried[i])
			if err != nil {
				return e.failRun(run, repo, err, ctx)
			}
			stepRecords[step.Name()] = sr
			e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, step.Name(), string(sr.Status), "", "", sr.DurationMS)
			continue
		}
		sr, err := e.db.InsertStepResult(run.ID, step.Name())
		if err != nil {
			return e.failRun(run, repo, fmt.Errorf("insert step result: %w", err))
		}
		stepRecords[step.Name()] = sr
		if e.skips[step.Name()] {
			if err := e.refuseSkippedPRWithClosingIssues(run, repo, step.Name(), sr.ID); err != nil {
				return e.failRun(run, repo, err, ctx)
			}
			if err := e.db.CompleteStepWithStatus(sr.ID, types.StepStatusSkipped, 0, 0, ""); err != nil {
				return e.failRun(run, repo, fmt.Errorf("skip step %s: %w", step.Name(), err), ctx)
			}
		}
	}

	e.stepRecords = stepRecords

	// Execute steps sequentially. A late repair may send the same run back
	// through validation before any new head is published.
	revalidating := false
	retrying := e.retrySource != ""
	for i := start; i < len(e.steps); i++ {
		step := e.steps[i]
		if ctx.Err() != nil {
			return e.failRun(run, repo, context.Cause(ctx), ctx)
		}
		if err := e.validateSkippedReview(run, repo); err != nil {
			return e.failRun(run, repo, err, ctx)
		}

		sr := stepRecords[step.Name()]
		if e.skips[step.Name()] {
			e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, step.Name(), string(types.StepStatusSkipped), "", "", nil)
			continue
		}
		state, err := e.durableExecutionState(sr.ID)
		if err != nil {
			return e.failRun(run, repo, fmt.Errorf("restore step %s execution state: %w", step.Name(), err), ctx)
		}
		if revalidating && step.Name() == types.StepReview {
			state.outstandingFindings = ""
			state.selectedOutstandingIDs = nil
		}
		state.retrying, retrying = retrying, false
		skipRemaining, restartFrom, err := e.executeStep(ctx, step, sr, run, repo, workDir, logDir, state)
		if err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if skipRemaining {
			// Mark all subsequent steps as skipped
			for _, remaining := range e.steps[i+1:] {
				rsr := stepRecords[remaining.Name()]
				if err := e.refuseSkippedPRWithClosingIssues(run, repo, remaining.Name(), rsr.ID); err != nil {
					return e.failRun(run, repo, err, ctx)
				}
				if dbErr := e.db.CompleteStepWithStatus(rsr.ID, types.StepStatusSkipped, 0, 0, ""); dbErr != nil {
					slog.Warn("failed to finalize skipped step", "step", remaining.Name(), "error", dbErr)
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, remaining.Name(), string(types.StepStatusSkipped), "", "", nil)
			}
			break
		}
		if restartFrom != "" {
			restartIndex, err := e.restartIndex(run.ID, restartFrom, i)
			if err != nil {
				return e.failRun(run, repo, fmt.Errorf("step %s requested invalid restart from %s", step.Name(), restartFrom), ctx)
			}
			revalidating = true
			i = restartIndex - 1
		}
	}

	// Mark run as completed. A failure here must emit a terminal failure rather
	// than leaving a silent running row after every step has finished.
	if err := e.completeRun(run, repo); err != nil {
		return e.failRun(run, repo, fmt.Errorf("update run status: %w", err))
	}
	return nil
}

// planRetry proves the retry source's checkpoint against this run's steps and
// adopts what the source carries forward: its per-run skips of steps that never
// ran, and the review approval of a carried Review step, which still names the
// head that step approved.
func (e *Executor) planRetry(run *db.Run) (*RetryCheckpoint, error) {
	source, err := e.db.GetRun(e.retrySource)
	if err != nil {
		return nil, fmt.Errorf("retry run %s: read the failed run: %w", e.retrySource, err)
	}
	if source == nil {
		return nil, fmt.Errorf("retry run %s: the failed run is not recorded", e.retrySource)
	}
	checkpoint, err := PlanRetryCheckpoint(e.db, source, e.steps)
	if err != nil {
		return nil, fmt.Errorf("retry run %s: %w", e.retrySource, err)
	}
	for _, row := range checkpoint.Steps[checkpoint.Index+1:] {
		if row.Status == types.StepStatusSkipped {
			if e.skips == nil {
				e.skips = make(map[types.StepName]bool)
			}
			e.skips[row.StepName] = true
		}
	}
	for _, row := range checkpoint.Steps[:checkpoint.Index] {
		if row.StepName == types.StepReview && row.Status == types.StepStatusCompleted && source.ReviewApprovedHeadSHA != nil {
			approved := *source.ReviewApprovedHeadSHA
			if err := e.db.UpdateRunReviewApprovedHeadSHA(run.ID, approved); err != nil {
				return nil, fmt.Errorf("retry run %s: carry the review approval: %w", e.retrySource, err)
			}
			run.ReviewApprovedHeadSHA = &approved
		}
	}
	return checkpoint, nil
}

func (e *Executor) stepIndex(name types.StepName) (int, error) {
	for index, step := range e.steps {
		if step.Name() == name {
			return index, nil
		}
	}
	return 0, fmt.Errorf("step %s is not in the pipeline", name)
}

func (e *Executor) prepareRestart(runID string, name types.StepName, currentIndex int) (int, error) {
	index, err := e.stepIndex(name)
	if err != nil || index >= currentIndex {
		return 0, fmt.Errorf("invalid restart boundary")
	}
	if err := e.db.ResetStepsFrom(runID, e.steps[index].Name().Order()); err != nil {
		return 0, err
	}
	if name == types.StepReview {
		e.crashRetryBaseSHA = ""
	}
	return index, nil
}

func (e *Executor) initializeRunScopes(runID string) {
	sessionsEnabled := e.config != nil && e.config.SessionReuse && e.agent != nil
	e.sessions = NewRunSessions(e.db, runID, e.agent, sessionsEnabled)
	e.shared = &RunShared{}
	e.crashRetryBaseSHA = ""
	e.crashRetryRecovered = false
}

type stepExecutionState struct {
	fixing bool
	// skipFixExecution replays an already-completed fix round's review turn
	// only, mirroring what the live loop sets alongside an answer. It exists so
	// a recovered answer round can inherit its gate's fix-round context without
	// re-running the fixer over already-fixed code.
	skipFixExecution bool
	// answering re-enters a review step whose gate parked on its reviewer's own
	// open questions, now that every one of them has an answer. No code changed
	// by the answer itself, but it CAN be set together with fixing: the question
	// may have been asked by a rereview inside a fix round, in which case the
	// gate parked as fix_review and the answer round has to keep that context or
	// the two answer paths disagree about the step's durable status. That is
	// what skipFixExecution above is for.
	answering              bool
	completingCoverage     bool
	coverageRound          *db.StepRound
	previousFindings       string
	previousReviewedPaths  []string
	deferredFindings       string
	roundNum               int
	autoFixAttempts        int
	executionMS            int64
	currentRoundID         string
	selectedOutstandingIDs []string
	// outstandingFindings is the review step's append-only set of findings that
	// are not yet positively resolved or explicitly decided. It is persisted as
	// the parked round's findings_json, so recovering a parked gate restores the
	// exact outstanding set the operator is deciding on. Unused by other steps.
	outstandingFindings string
	// retrying restarts the step a failed run failed in, at the start of the
	// run that continues it (SetRetrySource).
	retrying bool
	// handingBack re-enters a recovered Test or Lint gate on its contributor's
	// accepted correction (actionStepHandback).
	handingBack bool
}

func (e *Executor) durableExecutionState(stepResultID string) (stepExecutionState, error) {
	rounds, err := e.db.GetRoundsByStep(stepResultID)
	if err != nil {
		return stepExecutionState{}, err
	}
	state := stepExecutionState{}
	freshRounds := make([]*db.StepRound, 0, len(rounds))
	for _, round := range rounds {
		state.roundNum = max(state.roundNum, round.Round)
		if round.SelectionSource != nil && *round.SelectionSource == db.RoundSelectionSourceAutoFix {
			state.autoFixAttempts++
		}
		if e.originalAdoptedReviewRound(stepResultID, round.Round) {
			continue
		}
		freshRounds = append(freshRounds, round)
		if round.FindingsJSON != nil {
			state.outstandingFindings = *round.FindingsJSON
		} else {
			state.outstandingFindings = ""
		}
	}
	state.selectedOutstandingIDs = SelectedOutstandingFindingIDs(freshRounds)
	return state, nil
}

type recoveredGate struct {
	index                  int
	step                   Step
	stepResult             *db.StepResult
	findings               string
	round                  int
	autoFixes              int
	lastRoundID            string
	reviewedHeadSHA        string
	selectedOutstandingIDs []string
}

func ValidateRecoveredRun(database *db.DB, run *db.Run, steps []Step) error {
	if run == nil || run.Status != types.RunRunning {
		return fmt.Errorf("run is not a recoverable parked run")
	}
	if index, err := CIHandbackReviewRestart(database, run, steps); err != nil || index >= 0 {
		return err
	}
	if run.AwaitingAgentSince == nil {
		return fmt.Errorf("run is not a recoverable parked run")
	}
	if _, err := validationOnlyAuthority(database, run.ID); err != nil {
		return err
	}
	_, err := (&Executor{db: database, steps: steps}).recoveredGate(run.ID)
	return err
}

// Resume restores a run that was durably parked at an approval gate when the
// daemon stopped. It only accepts a fully recorded gate and otherwise returns
// an error so startup recovery can fail the run rather than guessing.
func (e *Executor) Resume(ctx context.Context, run *db.Run, repo *db.Repo, workDir string) error {
	e.workDir = workDir
	e.runID = run.ID
	ctx = e.runContext(ctx)
	if err := e.initializeValidationAuthority(run); err != nil {
		return err
	}
	if repo == nil {
		return fmt.Errorf("recovered run has no repository")
	}
	if err := ValidateRecoveredRun(e.db, run, e.steps); err != nil {
		return err
	}
	restartIndex, err := CIHandbackReviewRestart(e.db, run, e.steps)
	if err != nil {
		return err
	}
	if err := e.validateSkippedReview(run, repo); err != nil {
		return e.failRun(run, repo, err, ctx)
	}
	logDir := e.paths.RunLogDir(run.ID)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return e.failRun(run, repo, fmt.Errorf("create log dir: %w", err))
	}
	if err := recordCommandConfiguration(logDir, "resume", e.config); err != nil {
		return e.failRun(run, repo, err)
	}
	e.initializeRunScopes(run.ID)
	defer func() { e.shared.Close() }()
	e.crashRetryRecovered = true
	if restartIndex >= 0 {
		if err := e.db.ResetStepsFrom(run.ID, types.StepReview.Order()); err != nil {
			return err
		}
		if run.AwaitingAgentSince != nil {
			if err := e.db.CompleteRunAwaitingAgent(run.ID, time.Since(time.Unix(*run.AwaitingAgentSince, 0)).Milliseconds()); err != nil {
				return err
			}
			run.AwaitingAgentSince = nil
		}
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, restartIndex, true)
	}
	gate, err := e.recoveredGate(run.ID)
	if err != nil {
		return err
	}
	if gate.step.Name() == types.StepCI {
		isOpen, err := e.ciHandbackOpen(run.ID)
		if err != nil {
			return err
		}
		e.mu.Lock()
		e.ciHandbackReleased = isOpen
		e.mu.Unlock()
	}

	parkStart := time.Unix(*run.AwaitingAgentSince, 0)
	duration := recoveredStepDuration(gate.stepResult)
	revalidateHandback := func() error {
		state := stepExecutionState{
			roundNum:        gate.round,
			autoFixAttempts: gate.autoFixes,
			executionMS:     duration,
			currentRoundID:  gate.lastRoundID,
			handingBack:     true,
		}
		skipRemaining, restartFrom, err := e.executeStep(ctx, gate.step, gate.stepResult, run, repo, workDir, logDir, state)
		if err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if skipRemaining {
			return e.skipRecoveredRemainder(run, repo, gate.index+1)
		}
		if restartFrom != "" {
			restartIndex, indexErr := e.prepareRestart(run.ID, restartFrom, gate.index)
			if indexErr != nil {
				return e.failRun(run, repo, fmt.Errorf("step %s requested invalid restart from %s", gate.step.Name(), restartFrom), ctx)
			}
			return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, restartIndex, true)
		}
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, gate.index+1, false)
	}
	// A correction accepted before the daemon stopped moved the run head
	// without validating it; parking again would let an approval publish it.
	if isStepHandbackGate(gate.step.Name()) {
		receipt, err := e.db.GetStepHandbackByRound(gate.lastRoundID)
		if err != nil {
			return err
		}
		if receipt != nil && receipt.AcceptedHead != nil {
			if err := e.db.CompleteRunAwaitingAgent(run.ID, time.Since(parkStart).Milliseconds()); err != nil {
				return e.failRun(run, repo, fmt.Errorf("complete awaiting-agent state for accepted handback: %w", err), ctx)
			}
			return revalidateHandback()
		}
	}
	completeRecoveredGate := func() error {
		if gate.step.Name() == types.StepReview {
			if gate.reviewedHeadSHA == "" {
				return fmt.Errorf("recovered review has no durable reviewed head candidate")
			}
			if err := e.db.CompleteReviewStep(gate.stepResult.ID, run.ID, gate.reviewedHeadSHA, recoveredExitCode(gate.stepResult), duration, recoveredLogPath(gate.stepResult)); err != nil {
				return err
			}
			reviewedHead := gate.reviewedHeadSHA
			run.ReviewApprovedHeadSHA = &reviewedHead
			ClearUncertifiedPipelineRangeIfCertified(ctx, e.db, repo.ID, run.Branch, reviewedHead, workDir)
			return nil
		}
		return e.db.CompleteStepWithStatus(gate.stepResult.ID, types.StepStatusCompleted, recoveredExitCode(gate.stepResult), duration, recoveredLogPath(gate.stepResult))
	}
	completeReconciledGate := func() error {
		if err := completeRecoveredGate(); err != nil {
			return e.failRun(run, repo, fmt.Errorf("complete reconciled step %s: %w", gate.step.Name(), err), ctx)
		}
		e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusCompleted), "", "", &duration)
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, gate.index+1, false)
	}
	reconcileCtx := &StepContext{
		Ctx:          ctx,
		Run:          run,
		Repo:         repo,
		WorkDir:      workDir,
		GateDir:      e.paths.RepoDir(repo.ID),
		Config:       e.config,
		ForgeContext: e.forge,
		DB:           e.db,
		StepResultID: gate.stepResult.ID,
		Agent:        e.agent,
		Sessions:     e.sessions,
		Shared:       e.shared,
		// The same value executeStep supplies. A reconciler or resumer that
		// reads the run's evidence - ReviewStep.ResumeApprovalGate resolves the
		// conversation directory from it - would otherwise decline on every tick
		// of a RECOVERED park, which is the daemon-restart window it exists for.
		EvidenceDir: e.runEvidenceDir(run.ID),
		TempDir:     e.tempDir,
		Log: func(message string) {
			slog.Info("recovered approval gate reconciliation", "run_id", run.ID, "step", gate.step.Name(), "message", message)
		},
		LogChunk:   func(string) {},
		LogFile:    func(string) {},
		OnPRMerged: e.onPRMerged,
	}
	if reconciled, reconcileErr := e.reconcileApprovalGate(ctx, gate.step, reconcileCtx, gate.findings); reconciled {
		if dbErr := e.db.CompleteRunAwaitingAgent(run.ID, time.Since(parkStart).Milliseconds()); dbErr != nil {
			return e.failRun(run, repo, fmt.Errorf("complete reconciled awaiting-agent state: %w", dbErr), ctx)
		}
		return completeReconciledGate()
	} else if reconcileErr != nil && ctx.Err() == nil {
		if errors.Is(reconcileErr, ErrFatalGateReconciliation) {
			if dbErr := e.db.CompleteRunAwaitingAgent(run.ID, time.Since(parkStart).Milliseconds()); dbErr != nil {
				return e.failRun(run, repo, fmt.Errorf("complete fatal reconciliation awaiting-agent state: %w", dbErr), ctx)
			}
			if dbErr := e.db.FailStep(gate.stepResult.ID, reconcileErr.Error(), duration); dbErr != nil {
				slog.Warn("failed to mark recovered step as failed in db", "step", gate.step.Name(), "error", dbErr)
			}
			e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusFailed), "", reconcileErr.Error(), &duration)
			return e.failRun(run, repo, fmt.Errorf("step %s: reconcile approval gate: %w", gate.step.Name(), reconcileErr), ctx)
		}
		slog.Warn("could not reconcile recovered approval gate; preserving it", "run_id", run.ID, "step", gate.step.Name(), "error", reconcileErr)
	}

	e.mu.Lock()
	e.waiting = true
	e.waitingStep = gate.step.Name()
	e.waitingApprovalRefusal = approvalRefusal(gate.step.Name(), gate.findings)
	e.waitingSafetyRefusal = HasSafetyRefusal(gate.findings)
	e.waitingApprovalVerify = e.approvalVerifier(gate.step, reconcileCtx)
	e.waitingFindings = gate.findings
	e.waitingStepResultID = gate.stepResult.ID
	e.waitingRoundID = gate.lastRoundID
	e.publicationSelectionRequired = e.adoption != nil && gate.step.Name() == types.StepPush && (hasFindingID(gate.findings, PublicationSelectionFindingID) || hasFindingID(gate.findings, PublicationRevalidationFindingID))
	e.mu.Unlock()
	e.emitStepEventWithFindingsAndError(
		ipc.EventStepCompleted,
		run,
		repo,
		gate.step.Name(),
		string(gate.stepResult.Status),
		gate.findings,
		"",
		gate.stepResult.DurationMS,
	)
	if e.publicationSelectionRequired && e.publicationForge != nil && hasFindingID(gate.findings, PublicationSelectionFindingID) {
		e.mu.Lock()
		e.waiting = false
		e.waitingFindings = ""
		e.waitingStepResultID = ""
		e.ciAdoptionReserved = true
		e.approvalCh <- approvalResponse{action: types.ActionRevalidate, publication: e.publicationForge, publicationLogin: e.publicationLogin, publicationSnapshot: e.publicationSnapshot}
		e.mu.Unlock()
	}

	response, reconciled, err := e.waitForApprovalOrReconcile(ctx, gate.step, reconcileCtx, gate.findings, false)
	if errors.Is(err, ErrCIHandbackSuspended) {
		return err
	}
	if err == nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err != nil && e.preserveCIAdoption(run, ctx) {
		if IsUserAbort(ctx) {
			return e.failRun(run, repo, err, ctx)
		}
		return err
	}
	if errors.Is(err, ErrDaemonShutdown) {
		return ErrParkedAtShutdown
	}
	if err == nil && response.action == types.ActionRevalidate && response.adoption == nil {
		if err := e.consumePublicationSelection(response, time.Since(parkStart).Milliseconds()); err != nil {
			return err
		}
	} else if dbErr := e.db.CompleteRunAwaitingAgent(run.ID, time.Since(parkStart).Milliseconds()); dbErr != nil {
		slog.Warn("failed to complete awaiting-agent state in db", "step", gate.step.Name(), "run", run.ID, "error", dbErr)
	}
	if err != nil {
		if dbErr := e.db.FailStep(gate.stepResult.ID, err.Error(), duration); dbErr != nil {
			slog.Warn("failed to mark recovered step as failed in db", "step", gate.step.Name(), "error", dbErr)
		}
		e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusFailed), "", err.Error(), &duration)
		return e.failRun(run, repo, fmt.Errorf("step %s: waiting for approval: %w", gate.step.Name(), err), ctx)
	}
	if reconciled {
		return completeReconciledGate()
	}
	if err := e.refuseValidationRepair(response.action); err != nil {
		return e.failRun(run, repo, err, ctx)
	}
	if response.action == actionCIFollowup {
		index, err := e.prepareRestart(run.ID, types.StepReview, gate.index)
		if err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, index, true)
	}
	if response.action == actionStepHandback {
		return revalidateHandback()
	}

	approvalFields := telemetry.Fields{
		"step":       telemetry.StepName(gate.step.Name()),
		"action":     string(response.action),
		"fix_review": gate.stepResult.Status == types.StepStatusFixReview,
	}
	if agentName := e.telemetryAgentName(); agentName != "" {
		approvalFields["agent"] = agentName
	}
	if selectedCount := selectedFindingCount(gate.findings, response.findingIDs); selectedCount > 0 {
		approvalFields["selected_findings_count"] = selectedCount
	}
	telemetry.Track("approval", approvalFields)
	switch response.action {
	case types.ActionRevalidate:
		if response.adoption == nil && gate.step.Name() == types.StepPush {
			state, err := e.durableExecutionState(gate.stepResult.ID)
			if err != nil {
				return err
			}
			_, restart, err := e.executeStep(ctx, gate.step, gate.stepResult, run, repo, workDir, logDir, state)
			if err != nil {
				return err
			}
			if restart != "" {
				return fmt.Errorf("publication reselection cannot restart validation")
			}
			return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, gate.index+1, false)
		}
		if response.adoption == nil || gate.step.Name() != types.StepCI {
			return fmt.Errorf("invalid CI adoption response")
		}
		e.acceptCIAdoption(run, response.adoption, response.publication, response.publicationLogin)
		e.adoptionRestartPending = false
		index, err := e.stepIndex(types.StepReview)
		if err != nil {
			return err
		}
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, index, true)
	case types.ActionApprove:
		e.recordDeclinedRound(gate.lastRoundID, gate.findings, gate.step.Name(), gate.round)
		if err := e.applyApprovalOverride(gate.step, gate.stepResult.ID, response); err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if err := completeRecoveredGate(); err != nil {
			return e.failRun(run, repo, fmt.Errorf("complete recovered step %s: %w", gate.step.Name(), err), ctx)
		}
		e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusCompleted), "", "", &duration)
		// The live path approves with the parked outcome's restart in hand; a
		// recovered CI gate has only the durable flag a carried review
		// approval left (db.UpdateRunHeadSHAWithCarriedReview).
		if gate.step.Name() == types.StepCI {
			pending, err := e.db.RunTestRestartPending(run.ID)
			if err != nil {
				return e.failRun(run, repo, err, ctx)
			}
			if pending {
				restartIndex, err := e.prepareRestart(run.ID, types.StepTest, gate.index)
				if err != nil {
					return e.failRun(run, repo, fmt.Errorf("restart recovered run from %s: %w", types.StepTest, err), ctx)
				}
				return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, restartIndex, true)
			}
		}
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, gate.index+1, false)
	case types.ActionSkip:
		e.recordDeclinedRound(gate.lastRoundID, gate.findings, gate.step.Name(), gate.round)
		if err := e.refuseSkippedPRWithClosingIssues(run, repo, gate.step.Name(), gate.stepResult.ID); err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if err := e.db.CompleteStepWithStatus(gate.stepResult.ID, types.StepStatusSkipped, recoveredExitCode(gate.stepResult), duration, recoveredLogPath(gate.stepResult)); err != nil {
			return e.failRun(run, repo, fmt.Errorf("skip recovered step %s: %w", gate.step.Name(), err), ctx)
		}
		e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusSkipped), "", "", &duration)
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, gate.index+1, false)
	case types.ActionAbort:
		e.recordDeclinedRound(gate.lastRoundID, gate.findings, gate.step.Name(), gate.round)
		abortError := types.UserAbortStepError(response.approvalReason)
		if dbErr := e.db.FailStep(gate.stepResult.ID, abortError, duration); dbErr != nil {
			slog.Warn("failed to mark recovered step as aborted", "step", gate.step.Name(), "error", dbErr)
		}
		e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusFailed), "", abortError, &duration)
		return e.failRun(run, repo, fmt.Errorf("step %s: %s", gate.step.Name(), abortError), ctx)
	// A fix round and an answered review question re-enter the same step the
	// same way; only the bookkeeping before it and the state handed in differ.
	// An answer is not a verdict, so it records no selection on the round -
	// leaving one would read as the human declining the round's findings.
	case types.ActionFix, types.ActionAnswer, types.ActionCompleteCoverage:
		state := stepExecutionState{
			roundNum:        gate.round,
			autoFixAttempts: gate.autoFixes,
			executionMS:     duration,
			currentRoundID:  gate.lastRoundID,
		}
		if response.action == types.ActionCompleteCoverage {
			state.completingCoverage = true
			state.coverageRound = response.coverageRound
			state.outstandingFindings = gate.findings
			state.selectedOutstandingIDs = gate.selectedOutstandingIDs
		} else if response.action == types.ActionAnswer {
			state.answering = true
			// Carry the parked gate's outstanding set into the finalize round.
			// The live path keeps it in locals across `continue rounds`, so an
			// answer there never loses it; this path rebuilds the state from
			// scratch, and seeding it empty would let the finalize round start
			// with nothing outstanding and complete a review clean over
			// findings no rereview ever verified - the exact failure the
			// append-only set exists to prevent. An answer resolves the
			// question it answers, never the code findings beside it.
			state.outstandingFindings = gate.findings
			state.selectedOutstandingIDs = gate.selectedOutstandingIDs
			// Inherit the parked gate's fix-round context, or the two answer
			// paths disagree. A question can be asked by a rereview INSIDE a
			// fix round, which parks as fix_review; the live path leaves
			// sctx.Fixing set and adds SkipFixExecution, so it re-parks as
			// fix_review again. Without this the recovered path re-parked as
			// awaiting_approval for the identical state, and that label is what
			// the automatic resolvers branch on - they approve a fix_review
			// gate but send FIX for an awaiting_approval one, so a restart cost
			// an extra pipeline-authored fix round on a gate that had already
			// converged. skipFixExecution is not optional here: fixing alone
			// would re-run the fixer over already-fixed code.
			if gate.stepResult.Status == types.StepStatusFixReview {
				state.fixing = true
				state.skipFixExecution = true
			}
			if dbErr := e.db.UpdateStepStatus(gate.stepResult.ID, types.StepStatusRunning); dbErr != nil {
				return e.failRun(run, repo, fmt.Errorf("return recovered step %s to running: %w", gate.step.Name(), dbErr), ctx)
			}
			e.emitStepEvent(ipc.EventStepStarted, run, repo, gate.step.Name(), string(types.StepStatusRunning))
		} else {
			telemetry.Track("fix", e.fixTelemetryFields("user", gate.step.Name(), selectedFindingCount(gate.findings, response.findingIDs), 0))
			selected, merged, outstandingFindings, selectedForPersistence := normalizeFixSelection(gate.findings, response, gate.step.Name() == types.StepReview)
			selectedOutstandingIDs := gate.selectedOutstandingIDs
			if gate.step.Name() == types.StepReview {
				// APPEND-ONLY: mirror the live path (see the ActionFix case in
				// executeStep) so a resumed fix round carries the same merged
				// outstanding set and post-remap selected IDs as an in-process
				// one. Resuming with the pre-response gate.findings/
				// gate.selectedOutstandingIDs would strand a newly selected
				// finding without verification and could silently drop a
				// remapped user-added finding from the outstanding set.
				newSelectedIDs := combineSelectedFindingIDs(response.findingIDs, selectedForPersistence)
				selectedOutstandingIDs = combineFindingIDLists(gate.selectedOutstandingIDs, newSelectedIDs)
			}
			if dbErr := e.db.StartStepFixRound(gate.stepResult.ID, e.autoFixLimit(gate.step.Name())); dbErr != nil {
				return e.failRun(run, repo, fmt.Errorf("mark recovered step %s fixing: %w", gate.step.Name(), dbErr), ctx)
			}
			e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, gate.step.Name(), string(types.StepStatusFixing), "", "", nil)
			state.fixing = true
			state.previousFindings = merged
			if recorded, err := types.ParseFindingsJSON(gate.findings); err == nil {
				state.previousReviewedPaths = recorded.ReviewedPaths
			}
			state.deferredFindings = DeferredFindingsJSON(gate.findings, selected)
			state.outstandingFindings = outstandingFindings
			state.selectedOutstandingIDs = selectedOutstandingIDs
		}
		skipRemaining, restartFrom, err := e.executeStep(ctx, gate.step, gate.stepResult, run, repo, workDir, logDir, state)
		if err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if skipRemaining {
			return e.skipRecoveredRemainder(run, repo, gate.index+1)
		}
		if restartFrom != "" {
			restartIndex, indexErr := e.restartIndex(run.ID, restartFrom, gate.index)
			if indexErr != nil {
				return e.failRun(run, repo, fmt.Errorf("step %s requested invalid restart from %s", gate.step.Name(), restartFrom), ctx)
			}
			return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, restartIndex, true)
		}
		return e.executeRecoveredRemainder(ctx, run, repo, workDir, logDir, gate.index+1, false)
	default:
		return e.failRun(run, repo, fmt.Errorf("step %s: unsupported approval action %q", gate.step.Name(), response.action), ctx)
	}
}

func (e *Executor) runContext(ctx context.Context) context.Context {
	if e.forge == nil {
		return ctx
	}
	return git.WithEnvironment(ctx, e.forge.Environment)
}

func (e *Executor) recoveredGate(runID string) (*recoveredGate, error) {
	results, err := e.db.GetStepsByRun(runID)
	if err != nil {
		return nil, fmt.Errorf("get recovered steps: %w", err)
	}
	if len(results) != len(e.steps) {
		return nil, fmt.Errorf("recovered run has %d step records for %d steps", len(results), len(e.steps))
	}

	var gate *recoveredGate
	for index, result := range results {
		if result.StepName != e.steps[index].Name() {
			return nil, fmt.Errorf("recovered step %d is %q, want %q", index, result.StepName, e.steps[index].Name())
		}
		if result.Status == types.StepStatusAwaitingApproval || result.Status == types.StepStatusFixReview {
			if gate != nil || result.FindingsJSON == nil || result.StartedAt == nil || result.DurationMS == nil || result.AgentPID != nil {
				return nil, fmt.Errorf("recovered approval gate is incomplete")
			}
			rounds, err := e.db.GetRoundsByStep(result.ID)
			if err != nil || len(rounds) == 0 {
				return nil, fmt.Errorf("recovered approval gate has no complete round")
			}
			latest := rounds[len(rounds)-1]
			if latest.FindingsJSON == nil || *latest.FindingsJSON != *result.FindingsJSON {
				return nil, fmt.Errorf("recovered approval gate findings are incomplete")
			}
			autoFixes := 0
			selectedOutstandingIDs := []string{}
			for _, round := range rounds {
				if round.SelectionSource != nil && *round.SelectionSource == db.RoundSelectionSourceAutoFix {
					autoFixes++
				}
				if round.SelectedFindingIDs != nil && !e.originalAdoptedReviewRound(result.ID, round.Round) {
					selectedOutstandingIDs = combineFindingIDLists(selectedOutstandingIDs, findingIDsFromSelectionJSON(*round.SelectedFindingIDs))
				}
			}
			identity := selectedFindingIdentities(rounds)
			gate = &recoveredGate{
				index:                  index,
				step:                   e.steps[index],
				stepResult:             result,
				findings:               *result.FindingsJSON,
				round:                  latest.Round,
				autoFixes:              autoFixes,
				lastRoundID:            latest.ID,
				selectedOutstandingIDs: retainFindingIDsByIdentity(*result.FindingsJSON, selectedOutstandingIDs, identity),
			}
			if latest.ReviewedHeadSHA != nil {
				gate.reviewedHeadSHA = *latest.ReviewedHeadSHA
			}
			continue
		}
		if gate == nil {
			if result.Status != types.StepStatusCompleted && result.Status != types.StepStatusSkipped {
				return nil, fmt.Errorf("recovered step %s is %s before approval gate", result.StepName, result.Status)
			}
			continue
		}
		if result.Status != types.StepStatusPending && result.Status != types.StepStatusSkipped {
			return nil, fmt.Errorf("recovered step %s is %s after approval gate", result.StepName, result.Status)
		}
	}
	if gate == nil {
		return nil, fmt.Errorf("recovered run has no approval gate")
	}
	if gate.step.Name() == types.StepCI {
		receipt, err := e.db.LatestCIHandback(runID)
		if err != nil {
			return nil, err
		}
		if receipt != nil && receipt.AcceptedHead != nil && receipt.RoundID == gate.lastRoundID {
			return nil, fmt.Errorf("accepted CI follow-up requires fresh validation; its old conflict gate cannot be recovered")
		}
	}
	return gate, nil
}

func (e *Executor) executeRecoveredRemainder(ctx context.Context, run *db.Run, repo *db.Repo, workDir, logDir string, start int, revalidating bool) error {
	results, err := e.db.GetStepsByRun(run.ID)
	if err != nil {
		return e.failRun(run, repo, fmt.Errorf("get recovered steps: %w", err), ctx)
	}
	for index := start; index < len(e.steps); index++ {
		if ctx.Err() != nil {
			return e.failRun(run, repo, context.Cause(ctx), ctx)
		}
		if err := e.validateSkippedReview(run, repo); err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if index >= len(results) || results[index].StepName != e.steps[index].Name() || (!revalidating && results[index].Status != types.StepStatusPending && results[index].Status != types.StepStatusSkipped) {
			return e.failRun(run, repo, fmt.Errorf("recovered step plan changed at %d", index), ctx)
		}
		if results[index].Status == types.StepStatusSkipped {
			continue
		}
		state, stateErr := e.durableExecutionState(results[index].ID)
		if stateErr != nil {
			return e.failRun(run, repo, fmt.Errorf("restore step %s execution state: %w", e.steps[index].Name(), stateErr), ctx)
		}
		if revalidating && e.steps[index].Name() == types.StepReview {
			state.outstandingFindings = ""
			state.selectedOutstandingIDs = nil
		}
		skipRemaining, restartFrom, err := e.executeStep(ctx, e.steps[index], results[index], run, repo, workDir, logDir, state)
		if err != nil {
			return e.failRun(run, repo, err, ctx)
		}
		if skipRemaining {
			return e.skipRecoveredRemainder(run, repo, index+1)
		}
		if restartFrom != "" {
			restartIndex, indexErr := e.restartIndex(run.ID, restartFrom, index)
			if indexErr != nil {
				return e.failRun(run, repo, fmt.Errorf("step %s requested invalid restart from %s", e.steps[index].Name(), restartFrom), ctx)
			}
			revalidating = true
			index = restartIndex - 1
		}
	}
	if err := e.completeRun(run, repo); err != nil {
		return e.failRun(run, repo, fmt.Errorf("complete recovered run: %w", err), ctx)
	}
	return nil
}

func (e *Executor) skipRecoveredRemainder(run *db.Run, repo *db.Repo, start int) error {
	results, err := e.db.GetStepsByRun(run.ID)
	if err != nil {
		return e.failRun(run, repo, fmt.Errorf("get recovered steps: %w", err))
	}
	for index := start; index < len(e.steps); index++ {
		if index >= len(results) || results[index].StepName != e.steps[index].Name() || (results[index].Status != types.StepStatusPending && results[index].Status != types.StepStatusSkipped) {
			return e.failRun(run, repo, fmt.Errorf("recovered step plan changed at %d", index))
		}
		if results[index].Status == types.StepStatusSkipped {
			continue
		}
		if err := e.refuseSkippedPRWithClosingIssues(run, repo, e.steps[index].Name(), results[index].ID); err != nil {
			return e.failRun(run, repo, err)
		}
		if err := e.db.CompleteStepWithStatus(results[index].ID, types.StepStatusSkipped, 0, 0, ""); err != nil {
			return e.failRun(run, repo, fmt.Errorf("skip recovered step %s: %w", e.steps[index].Name(), err))
		}
		e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, e.steps[index].Name(), string(types.StepStatusSkipped), "", "", nil)
	}
	if err := e.completeRun(run, repo); err != nil {
		return e.failRun(run, repo, fmt.Errorf("complete recovered run: %w", err))
	}
	return nil
}

// refuseSkippedPRWithClosingIssues fails a PR step the executor would mark
// skipped without running it while the run carries --closes references:
// nothing would publish them. The claim makes a concurrent reattach fail
// closed too.
func (e *Executor) refuseSkippedPRWithClosingIssues(run *db.Run, repo *db.Repo, name types.StepName, stepResultID string) error {
	if name != types.StepPR {
		return nil
	}
	refs, err := e.db.ClaimClosingIssueRefsForPRBody(run.ID)
	if err == nil && len(refs) > 0 {
		err = fmt.Errorf("render closing issues: --closes requires publishing a pull request, but the pr step is skipped; close the issue manually, or rerun without --closes when the changes are already in the base branch")
	}
	if err == nil {
		return nil
	}
	if dbErr := e.db.FailStep(stepResultID, err.Error(), 0); dbErr != nil {
		slog.Warn("failed to mark step as failed in db", "step", name, "error", dbErr)
	}
	e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, name, string(types.StepStatusFailed), "", err.Error(), nil)
	return fmt.Errorf("step %s failed: %s", name, err)
}

func recoveredStepDuration(step *db.StepResult) int64 {
	if step != nil && step.DurationMS != nil {
		return *step.DurationMS
	}
	return 0
}

func recoveredExitCode(step *db.StepResult) int {
	if step != nil && step.ExitCode != nil {
		return *step.ExitCode
	}
	return 0
}

func recoveredLogPath(step *db.StepResult) string {
	if step != nil && step.LogPath != nil {
		return *step.LogPath
	}
	return ""
}

// sideLaneContext builds the context in which step name does its work early,
// beside the review (global side_by_side). It mirrors what executeStep gives a
// step, with three differences that keep the early work from touching the run:
// Run is a copy, Shared is the lane's own, and nothing is logged to a step
// stream or parked for approval. The caller sets WorkDir, the evidence
// directory and the log sinks. It returns false for a step this run skips or
// does not have.
func (e *Executor) sideLaneContext(ctx context.Context, run *db.Run, repo *db.Repo, name types.StepName) (*StepContext, bool) {
	sr := e.stepRecords[name]
	if sr == nil || e.skips[name] || name != types.StepDocument {
		return nil, false
	}
	runCopy := *run
	stepAgent := e.agent
	if stepAgent != nil {
		stepAgent = e.withRunTemp(stepAgent)
		stepAgent = &timeoutAgent{inner: stepAgent, timeout: AgentTimeout(e.config), working: AgentWorkingTimeout(e.config)}
		stepAgent = &gateStepBoundaryAgent{inner: stepAgent, phase: name}
		stepAgent = &perfRecordingAgent{inner: stepAgent, db: e.db, runID: run.ID, stepName: name, round: func() int { return 1 }}
		stepAgent = &roundStampingAgent{inner: stepAgent, round: func() int { return 1 }}
	}
	sctx := &StepContext{
		Ctx:          ctx,
		Run:          &runCopy,
		Repo:         repo,
		GateDir:      e.paths.RepoDir(repo.ID),
		Agent:        stepAgent,
		Config:       e.config,
		ForgeContext: e.forge,
		DB:           e.db,
		StepResultID: sr.ID,
		Shared:       &RunShared{},
		EvidenceDir:  e.runEvidenceDir(run.ID),
		TempDir:      e.tempDir,
		SideLane:     true,
		Log:          func(string) {},
		LogChunk:     func(string) {},
		LogFile:      func(string) {},
	}
	if run.Intent != nil {
		sctx.UserIntent = *run.Intent
	}
	if run.IntentSource != nil {
		sctx.IntentSource = *run.IntentSource
	}
	BindBranchDecisions(sctx)
	return sctx, true
}

func (e *Executor) autoFixLimit(stepName types.StepName) int {
	if e.validationOnly {
		return 0
	}
	if e.adoption != nil {
		for _, original := range e.adoption.Steps {
			if original.Snapshot.StepName == stepName {
				return original.EffectiveAutoFixLimit
			}
		}
		return 0
	}
	if e.config == nil {
		return 0
	}
	return e.config.AutoFixLimit(stepName)
}

// executeStep runs a single step with approval coordination.
// Returns whether to skip the remainder, an optional earlier restart step,
// and any execution error.
func (e *Executor) executeStep(ctx context.Context, step Step, sr *db.StepResult, run *db.Run, repo *db.Repo, workDir, logDir string, state stepExecutionState) (bool, types.StepName, error) {
	if _, err := validationOnlyAuthority(e.db, run.ID); err != nil {
		return false, "", err
	}
	if e.validationOnly && state.fixing {
		return false, "", fmt.Errorf("validation-only authored admission cannot dispatch a fix round")
	}
	stepName := step.Name()
	logPath := filepath.Join(logDir, string(stepName)+".log")
	finalExitCode := 0
	autoFixLimit := e.autoFixLimit(stepName)
	maxReviewFixRounds, reviewFixRounds := 0, 0
	if stepName == types.StepReview {
		// Resolve once before any agent runs. Legacy/recovered steps retain
		// their old unbounded contract; existing pins never change.
		limit := 0
		if state.roundNum == 0 && !state.fixing && e.config != nil {
			limit = e.config.Review.MaxFixRounds
		}
		if err := e.db.PinReviewMaxFixRounds(sr.ID, limit); err != nil {
			return false, "", err
		}
		var err error
		maxReviewFixRounds, err = e.reviewFixRoundLimit(sr.ID)
		if err != nil {
			return false, "", err
		}
		rounds, err := e.db.GetRoundsByStep(sr.ID)
		if err != nil {
			return false, "", err
		}
		reviewFixRounds = reviewFixRoundCount(rounds)
	}

	if !state.fixing {
		if err := e.db.StartStepWithAutoFixLimit(sr.ID, autoFixLimit); err != nil {
			return false, "", fmt.Errorf("start step %s: %w", stepName, err)
		}
		e.emitStepEvent(ipc.EventStepStarted, run, repo, stepName, string(types.StepStatusRunning))
	}

	// Track execution-only time, excluding approval wait periods.
	phaseStart := time.Now()
	executionMS := state.executionMS
	var durationOverrideMS int64 // sum of step-reported overrides (demo mode)

	// Open log file for persistent step logging
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, "", fmt.Errorf("create step log file %s: %w", stepName, err)
	}
	defer logFile.Close()

	// Build step context with log callback that emits events and writes to file.
	// lastChunkNewline tracks whether the most recent chunk ended with \n,
	// so Log knows whether it needs a leading \n to flush a streaming partial.
	lastChunkNewline := true
	userIntent := ""
	userIntentSource := ""
	if run != nil {
		if run.Intent != nil {
			userIntent = *run.Intent
		}
		// Propagate provenance alongside the text so steps can distinguish an
		// explicit, authoritative `--intent` (Source=="agent") from a
		// transcript-inferred hint. Dropping this is the provenance-erasure
		// bug that let an authoritative intent be demoted to an ignorable hint.
		if run.IntentSource != nil {
			userIntentSource = *run.IntentSource
		}
	}
	lastLogActivityAt := time.Time{}
	touchLogActivity := func(text string, force bool) {
		if activity := stepActivityFromLog(text); activity != "" {
			now := time.Now()
			if !force && !lastLogActivityAt.IsZero() && now.Sub(lastLogActivityAt) < stepActivityThrottleInterval {
				return
			}
			lastLogActivityAt = now
			if dbErr := e.db.TouchStepActivity(sr.ID, activity); dbErr != nil {
				slog.Warn("failed to touch step activity in db", "step", stepName, "error", dbErr)
			}
		}
	}
	writeLog := func(text string) {
		if text != "" {
			prefix := ""
			if !lastChunkNewline {
				prefix = "\n"
			}
			text = prefix + strings.TrimRight(text, "\n") + "\n\n"
			lastChunkNewline = true
		}
		e.emitLogChunk(run, repo, stepName, text)
		fmt.Fprint(logFile, text)
		touchLogActivity(text, true)
	}
	writeLogChunk := func(text string) {
		if text != "" {
			lastChunkNewline = strings.HasSuffix(text, "\n")
		}
		e.emitLogChunk(run, repo, stepName, text)
		fmt.Fprint(logFile, text)
		touchLogActivity(text, strings.Contains(text, "\n"))
	}
	onAgentLifecycle := func(event agent.LifecycleEvent) {
		text := event.Message
		if text == "" {
			text = fmt.Sprintf("%s %s", event.Agent, event.Phase)
		}
		switch event.Phase {
		case agent.LifecyclePhaseStart:
			pid := event.PID
			if dbErr := e.db.SetStepAgentActivity(sr.ID, text, &pid); dbErr != nil {
				slog.Warn("failed to set step agent activity in db", "step", stepName, "error", dbErr)
			}
		case agent.LifecyclePhaseExit:
			if dbErr := e.db.SetStepAgentActivity(sr.ID, truncateActivity(text), nil); dbErr != nil {
				slog.Warn("failed to set step agent activity in db", "step", stepName, "error", dbErr)
			}
		case agent.LifecyclePhaseActivity:
			// Subprocess liveness, not narrative: record that the agent is still
			// producing bytes so `axi status` can distinguish a working fix round
			// from a wedged one, but never write it to the step log. A long turn
			// emits these every few seconds and the log is what an operator reads.
			if dbErr := e.db.TouchStepActivity(sr.ID, text); dbErr != nil {
				slog.Warn("failed to touch step activity in db", "step", stepName, "error", dbErr)
			}
			return
		case agent.LifecyclePhaseQuotaSwitch:
			// The quota-aware mid-run switch already happened in the agent
			// chain; amend the run's quota-routing record with it. Any failure
			// here is an observability gap, never a run failure - the switch
			// cannot be un-happened and the run continues on the next agent.
			quotarouting.RecordSwitch(e.db, sr.RunID, quotarouting.SwitchEvent{
				From:   event.Agent,
				To:     event.NextAgent,
				Reason: event.Message,
				At:     time.Now(),
			})
		default:
			if dbErr := e.db.TouchStepActivity(sr.ID, text); dbErr != nil {
				slog.Warn("failed to touch step activity in db", "step", stepName, "error", dbErr)
			}
		}
		writeLog(text)
	}
	// roundNum is shared with the perf wrapper's round closure below: an
	// invocation during execution of round N+1 sees roundNum still at N.
	autoFixAttempts := state.autoFixAttempts
	roundNum := state.roundNum

	// The review step is the one step whose gate decides on an append-only
	// outstanding set rather than on a single round's output: a fix round's
	// rereview cannot be trusted to re-derive a defect it may not have looked
	// for, so a finding the operator selected for a fix stays outstanding until
	// a later round positively verifies it (outcome.ReviewedPaths) or the
	// operator resolves it at a gate. pendingVerificationIDs names the
	// selection that later rounds may verify. auto_fix.review bounds automatic
	// rounds; opt-in review.max_fix_rounds bounds automatic and explicit fix
	// rounds together. Unused by every other step.
	carryFindings := stepName == types.StepReview
	outstandingFindings := ""
	var pendingVerificationIDs []string
	selectedOutstandingIDs := state.selectedOutstandingIDs
	if carryFindings {
		outstandingFindings = excludeFindingsJSON(state.outstandingFindings, reviewBudgetNoticeIDs)
		pendingVerificationIDs = append([]string(nil), state.selectedOutstandingIDs...)
		// An answer round is a round type the append-only set was not written
		// for, and it does NOT earn pending-verification entries. A fix round
		// earns those when a selection is DISPATCHED to the fixer, because the
		// code then changed and a rereview that covers the file and stops
		// reporting the defect is evidence the change worked. An answer changes
		// nothing but what the reviewer knows, so coverage silence proves
		// nothing about a finding - seeding the carried set here let a finalize
		// turn clear any carried finding whose file it happened to cover,
		// including one the answers had no bearing on.
		//
		// Instead the carried set rides the PROMPT, and the turn re-adjudicates
		// it item by item: a finding it does not name in withdrawn_findings is
		// kept. See dropWithdrawnFindingsJSON.
	}

	stepAgent := e.agent
	if stepAgent != nil {
		stepAgent = &invocationFailureAgent{inner: e.withRunTemp(stepAgent)}
		// Default-by-construction invocation deadline so a step that calls
		// Agent.Run directly cannot hang the run.
		stepAgent = &timeoutAgent{inner: stepAgent, timeout: AgentTimeout(e.config), working: AgentWorkingTimeout(e.config)}
		stepAgent = &gateStepBoundaryAgent{inner: stepAgent, phase: stepName}
		stepAgent = &lifecycleAgent{inner: stepAgent, onLifecycle: onAgentLifecycle}
		stepAgent = &perfRecordingAgent{
			inner:    stepAgent,
			db:       e.db,
			runID:    run.ID,
			stepName: stepName,
			round:    func() int { return roundNum + 1 },
		}
		// Outermost: stamp the round on every invocation from the same closure
		// the recorder reads, so an operator-configured later-round review role
		// and the recorded evidence name the same round.
		stepAgent = &roundStampingAgent{inner: stepAgent, round: func() int { return roundNum + 1 }}
	}
	var ciWake <-chan struct{}
	if e.ciWake != nil {
		ciWake = e.ciWake(run.ID)
	}
	ciReady := run.CIReadyAt != nil
	ciReadyNoCI := run.CIReadyNoCI
	ciReadinessChanged := func(ready, declaredNoCI bool) {
		declaredNoCI = ready && declaredNoCI
		if ciReady == ready && ciReadyNoCI == declaredNoCI {
			return
		}
		ciReady = ready
		ciReadyNoCI = declaredNoCI
		e.emitCIReadinessEvent(run, repo, ready, declaredNoCI)
	}
	// A fix round is marked fixing before the step re-executes and only
	// changes status when Execute returns. A step whose fix round ends with
	// ordinary execution (the CI monitor after a published repair) reports
	// that here, so the durable status and every subscriber see running
	// again; step_started is the event the TUI already maps to running.
	markRunning := func() error {
		if err := e.db.UpdateStepStatus(sr.ID, types.StepStatusRunning); err != nil {
			return fmt.Errorf("return step status to running: %w", err)
		}
		e.emitStepEvent(ipc.EventStepStarted, run, repo, stepName, string(types.StepStatusRunning))
		return nil
	}
	sctx := &StepContext{
		Ctx:                   ctx,
		Run:                   run,
		Repo:                  repo,
		WorkDir:               workDir,
		GateDir:               e.paths.RepoDir(repo.ID),
		Agent:                 stepAgent,
		Config:                e.config,
		ForgeContext:          e.forge,
		DB:                    e.db,
		StepResultID:          sr.ID,
		AdoptedRounds:         e.adoptedReviewRounds(sr.ID),
		UserIntent:            userIntent,
		IntentSource:          userIntentSource,
		Sessions:              e.sessions,
		Shared:                e.shared,
		EvidenceDir:           e.runEvidenceDir(run.ID),
		TempDir:               e.tempDir,
		Fixing:                state.fixing,
		SkipFixExecution:      state.skipFixExecution,
		FinalizingAnswers:     state.answering,
		CoverageContinuation:  state.coverageRound,
		CarriedFindings:       answerRoundCarriedFindings(state.answering, outstandingFindings),
		PreviousFindings:      state.previousFindings,
		DeferredFindings:      state.deferredFindings,
		PreviousReviewedPaths: state.previousReviewedPaths,
		Log:                   writeLog,
		LogChunk:              writeLogChunk,
		LogFile: func(text string) {
			fmt.Fprintln(logFile, text)
			touchLogActivity(text, true)
		},
		CIReadinessChanged: ciReadinessChanged,
		CIWake:             ciWake,
		MarkRunning:        markRunning,
		OnPRMerged:         e.onPRMerged,
	}
	sctx.YieldExecutionSlot = func() { e.yieldExecutionSlot(sctx) }
	if stepName == types.StepReview && e.config != nil && e.config.SideBySide && e.stepRecords != nil {
		sctx.SideLaneContext = func(name types.StepName) (*StepContext, bool) {
			return e.sideLaneContext(ctx, run, repo, name)
		}
	}
	if e.handoffPending != nil {
		sctx.HandoffPending = func() bool { return e.handoffPending(run.ID) }
	}
	sctx.SetCIReadiness = func(ready, declaredNoCI bool) error {
		declaredNoCI = ready && declaredNoCI
		persist := func() error {
			if err := e.db.SetRunCIReadyWithReason(run.ID, ready, declaredNoCI); err != nil {
				return err
			}
			if sctx.CIReadinessChanged != nil {
				sctx.CIReadinessChanged(ready, declaredNoCI)
			}
			return nil
		}
		if e.ciObservationTransition != nil {
			reason := ""
			if !ready {
				reason = "CI checks are not green"
			}
			return e.ciObservationTransition(run.ID, !ready, ready, reason, persist)
		}
		return persist()
	}
	sctx.SetPRState = func(state string) error {
		persist := func() error {
			return e.db.UpdateRunPRState(run.ID, state)
		}
		if e.ciObservationTransition != nil {
			reason := ""
			if state != "open" {
				reason = fmt.Sprintf("PR is %s", state)
			}
			return e.ciObservationTransition(run.ID, state != "open", false, reason, persist)
		}
		return persist()
	}
	if stepName == types.StepReview {
		BindUncertifiedPipelineRange(sctx)
		// Must follow BindUncertifiedPipelineRange: it skips a run whose
		// rounds that channel already carries.
		BindPreviousRunReviewRounds(sctx)
	}
	// Every step, not just review: the steps that used to re-apply a declined
	// change were precisely the ones a decision never reached.
	BindBranchDecisions(sctx)

	// The entry trigger has to read BOTH pieces of state, not just Fixing.
	// Resume's ActionAnswer branch sets answering and deliberately leaves
	// fixing false (no code changed), so deriving the label from Fixing alone
	// persisted a finalize turn delivered through daemon-restart recovery as
	// "initial" - claiming the run had two initial review rounds, durably, in
	// the round-history prompt sections and the PR pipeline summary, with no
	// error anywhere. A park lasts tens of minutes to hours, which is exactly
	// the window recovery exists for. The live loop already labels this
	// "answer" when it re-enters the step itself.
	nextTrigger := "initial"
	switch {
	case state.completingCoverage:
		nextTrigger = "coverage"
	// answering is tested FIRST because the two are not exclusive: an answer
	// round that inherits a fix_review gate's context carries fixing too, and
	// labelling it "auto_fix" would persist a human's answer as a pipeline fix
	// round - which IsFixRound then reads as one.
	case state.answering:
		nextTrigger = "answer"
	case state.handingBack:
		nextTrigger = "handback"
	case sctx.Fixing:
		nextTrigger = "auto_fix"
	case state.retrying:
		nextTrigger = "retry"
		writeLog(fmt.Sprintf("restarting %s from the beginning: run %s failed in this step on an agent invocation error", stepName, e.retrySource))
	}
	skipRemaining := false
	stepSkipped := false
	var skipReason string
	currentRoundID := state.currentRoundID
	var reviewApprovedHeadSHA string
	var ciReadyNoCIOnCompletion *bool
	var restartFrom types.StepName

	// Crash retries have a separate per-step budget, never a fix-round credit.
	// It is not replenished by approval/fix rounds in this live execution.
	crashRetriesRemaining := 0
	if e.config != nil && !e.crashRetryRecovered {
		crashRetriesRemaining = min(max(e.config.AgentCrashRetries, 0), 3)
	}
	// Execute with possible fix loop
rounds:
	for {
		var outcome *StepOutcome
		var err error
		// A run that gave up its slot while it waited takes one back before
		// the step works again, and before the checks that guard that work,
		// so they see the state the step works on.
		if e.executionSlot != nil {
			slotWaitStart := time.Now()
			err = e.executionSlot.ReclaimExecutionSlot(ctx, run.ID, func() {
				writeLog("waiting for a max_concurrent_runs slot, ahead of every run not yet started")
			})
			phaseStart = phaseStart.Add(time.Since(slotWaitStart))
		}
		reviewStartingHeadSHA := run.HeadSHA
		sctx.ReviewStartingHeadSHA = reviewStartingHeadSHA
		sctx.PendingVerificationIDs = pendingVerificationIDs
		if err == nil {
			if _, err := validationOnlyAuthority(e.db, run.ID); err != nil {
				return false, "", err
			}
			if e.validationOnly && sctx.Fixing {
				return false, "", fmt.Errorf("validation-only authored admission cannot dispatch a fixer")
			}
			if err := sctx.AssertValidationSource(); err != nil {
				return false, "", err
			}
			if stepName == types.StepCI && e.ciMonitorLifecycle != nil {
				e.ciMonitorLifecycle(run.ID, true)
			}
			if stepName == types.StepPush {
				outcome, err = e.executeWithPublicationSelection(step, sctx)
			} else {
				outcome, err = e.executeWithCrashRetry(step, sctx, &crashRetriesRemaining)
			}
			if stepName == types.StepCI && e.ciMonitorLifecycle != nil {
				e.ciMonitorLifecycle(run.ID, false)
			}
		}
		// A step that gave up its slot while it ran, as the CI monitor does
		// while it waits on checks, is in line for one again as it returns.
		e.returnExecutionSlot(run.ID)
		if sourceErr := sctx.AssertValidationSource(); sourceErr != nil {
			err = errors.Join(err, sourceErr)
		}
		sctx.CoverageContinuation = nil
		if err != nil && e.preserveCIAdoption(run, ctx) {
			return false, "", err
		}
		if refusal := ProtectedPathOutcome(err); refusal != nil {
			outcome, err = refusal, nil
		}
		if cut := RepairBudgetOutcome(err); cut != nil {
			writeLog(safeurl.RedactText(err.Error()))
			outcome, err = cut, nil
		}
		refusal := safetyRefusalOutcome(err)
		if refusal != nil {
			writeLog(safeurl.RedactText(err.Error()))
			if lanes := sctx.Shared.SideLanes(); lanes != nil {
				lanes.Stop(sctx)
			}
			outcome, err = refusal, nil
		}
		roundNum++
		roundDuration := time.Since(phaseStart).Milliseconds()
		if err != nil {
			durationMS := executionMS + roundDuration
			contextCause := context.Cause(ctx)
			handoff := (errors.Is(err, ErrHandoff) || errors.Is(contextCause, ErrHandoff)) && (contextCause == nil || errors.Is(contextCause, ErrHandoff))
			if stepName == types.StepCI && handoff {
				if dbErr := e.db.CompleteStep(sr.ID, 0, durationMS, logPath); dbErr != nil {
					return false, "", dbErr
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusCompleted), "", "", &durationMS)
				return false, "", ErrHandoff
			}
			// Persist the failure reason to the step's own log file. The error
			// often carries the only detail of why the step failed (e.g. git
			// stderr from a rejected push); without this the step log shows the
			// work starting but never why it stopped. Redact defensively so a
			// credentialled upstream URL that slipped into a wrapped error can
			// never land in the log file.
			redactedErr := safeurl.RedactText(err.Error())
			fmt.Fprintf(logFile, "\nerror: %s\n", redactedErr)
			touchLogActivity("error: "+redactedErr, true)
			cause := ""
			switch {
			case errors.Is(err, ErrAgentInvocationFailed):
				cause = db.StepFailureCauseAgentInvocation
			case errors.Is(err, ErrPreparationEnvironment):
				cause = db.StepFailureCausePreparationEnvironment
			}
			if dbErr := e.db.FailStepWithCause(sr.ID, redactedErr, durationMS, cause); dbErr != nil {
				slog.Warn("failed to mark step as failed in db", "step", stepName, "error", dbErr)
			}
			e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusFailed), "", redactedErr, &durationMS)
			return false, "", fmt.Errorf("step %s failed: %s", stepName, redactedErr)
		}
		restartFrom = outcome.RestartFrom
		if e.validationOnly && (outcome.Skipped || outcome.SkipRemaining) {
			return false, "", fmt.Errorf("validation-only authored admission requires fresh stage %s; automatic skipping is refused", stepName)
		}

		if stepName == types.StepReview {
			reviewApprovedHeadSHA = outcome.ReviewApprovedHeadSHA
		}
		outcome.Findings = normalizeFindingsJSON(outcome.Findings, string(stepName), refusal != nil)
		finalExitCode = outcome.ExitCode
		durationOverrideMS += outcome.DurationOverrideMS

		// roundFindings is this round's own output, used for the auto-fix
		// selection and for the verification below. effectiveFindings is what
		// the gate, the persisted findings, and the stats all decide on.
		roundFindings := outcome.Findings
		if carryFindings && outstandingFindings != "" {
			// A finding a person declined stays settled while the code it
			// names is unchanged (issue #499). The review step leaves out a
			// report of it, and this leaves out the copy the outstanding set
			// carries.
			earlierRounds, roundsErr := e.db.GetRoundsByStep(sr.ID)
			if roundsErr != nil {
				return false, "", fmt.Errorf("read earlier Review rounds: %w", roundsErr)
			}
			var dropped []string
			outstandingFindings, dropped = dropSettledFindingsJSON(outstandingFindings, SettledReviewFindings(ctx, workDir, reviewApprovedHeadSHA, earlierRounds))
			if len(dropped) > 0 {
				writeLog(SettledFindingsMessage(dropped))
			}
		}
		effectiveFindings := roundFindings
		if carryFindings {
			// This round is the verification round for the selection the
			// previous round dispatched: a selected item leaves the outstanding
			// set only on a positive coverage record that also no longer reports
			// the defect.
			// A review question is resolved by its answer, not by a coverage
			// record, so it never joins the append-only carry-forward; this
			// round's own output re-emits every question still open.
			//
			// It is dropped from the VERIFICATION INPUT for the same reason and
			// one more: resolveVerifiedFindingsJSON reads this round's findings
			// to decide what the round did and did not still report, and a
			// question is neither. A question's file is optional and the
			// omission marker never has one, so leaving them in makes
			// hasUnanchoredFinding true and refuses to clear ANY selected
			// finding while a question is open; a question that does carry a
			// file instead poisons that path in reportedFiles. Either way an
			// answered-and-verified finding would stay outstanding for a reason
			// that has nothing to do with it.
			verificationFindings := dropReviewQuestionFindingsJSON(roundFindings)
			outstandingFindings = dropReviewQuestionFindingsJSON(outstandingFindings)
			// A budget notice is re-derived, never a code finding whose absent
			// file anchor can prevent positive verification.
			outstandingFindings = excludeFindingsJSON(outstandingFindings, reviewBudgetNoticeIDs)
			// An answer round retracts by naming ids, never by silence - and
			// ONLY an answer round. A fix round is held to the coverage rule,
			// so a retraction it claimed would clear a selected finding no
			// round ever positively verified.
			var withdrawn []types.WithdrawnFinding
			if sctx.FinalizingAnswers {
				outstandingFindings, withdrawn = dropWithdrawnFindingsJSON(outstandingFindings, outcome.WithdrawnFindings)
				for _, w := range withdrawn {
					reason := w.Reason
					if reason == "" {
						reason = "no reason given"
					}
					writeLog(fmt.Sprintf("answers retracted finding %s: %s", w.ID, safeurl.RedactText(reason)))
				}
			}
			outstandingFindings = resolveVerifiedFindingsJSON(outstandingFindings, pendingVerificationIDs, outcome.ReviewedPaths, outcome.ReviewablePaths, verificationFindings)
			pendingVerificationIDs = retainFindingIDs(outstandingFindings, pendingVerificationIDs)
			selectedOutstandingIDs = retainFindingIDs(outstandingFindings, selectedOutstandingIDs)
			effectiveFindings = mergeOutstandingFindingsJSON(outstandingFindings, roundFindings, outcome.ReviewedPaths)
			// A warning or note an earlier round held back while its repair was
			// unverified is carried here. Once this round names every finding
			// awaiting verification closed and none is left, it is a follow-up
			// like this round's own (issue #517).
			if roundRecord, err := types.ParseFindingsJSON(roundFindings); err == nil && len(pendingVerificationIDs) == 0 && !HasUnclosedFindingAwaitingVerification(sctx, roundRecord.ClosedFindings) {
				var moved []string
				effectiveFindings, moved = recordCarriedBelowErrorAsFollowUpsJSON(effectiveFindings, outstandingFindings, selectedOutstandingIDs)
				if len(moved) > 0 {
					writeLog(fmt.Sprintf("recorded %d carried review finding(s) below error severity as follow-ups, not blocking: %s", len(moved), strings.Join(moved, ", ")))
				}
			}
			outstandingFindings = effectiveFindings
			effectiveFindings = recordWithdrawnFindingsJSON(effectiveFindings, withdrawn)
		}

		if stepName == types.StepReview && (nextTrigger == "auto_fix" || nextTrigger == "user_fix") {
			reviewFixRounds++
		}
		reviewBudgetExhausted := maxReviewFixRounds > 0 && reviewFixRounds >= maxReviewFixRounds
		// Only remaining findings carry the notice. A coverage-only park has
		// none, and complete-coverage requires an empty findings list, so the
		// notice there would strand a continuation that spends no fix round.
		if reviewBudgetExhausted && findingsCount(effectiveFindings) > 0 {
			var err error
			effectiveFindings, err = appendReviewFixRoundLimit(effectiveFindings, reviewFixRounds, maxReviewFixRounds)
			if err != nil {
				return false, "", fmt.Errorf("report exhausted Review budget: %w", err)
			}
			outcome.NeedsApproval = true
			writeLog(reviewFixRoundLimitMessage(reviewFixRounds, maxReviewFixRounds))
		}

		if effectiveFindings != "" {
			if dbErr := e.db.SetStepFindings(sr.ID, effectiveFindings); dbErr != nil {
				slog.Warn("failed to set step findings in db", "step", stepName, "error", dbErr)
			}
		} else {
			if dbErr := e.db.ClearStepFindings(sr.ID); dbErr != nil {
				slog.Warn("failed to clear step findings in db", "step", stepName, "error", dbErr)
			}
		}

		// Persist this execution round.
		var findingsPtr *string
		if effectiveFindings != "" {
			findingsPtr = &effectiveFindings
		}
		var fixSummaryPtr *string
		if outcome.FixSummary != "" {
			s := outcome.FixSummary
			fixSummaryPtr = &s
		}
		var inserted *db.StepRound
		var dbErr error
		roundTrigger := nextTrigger
		if stepName == types.StepReview {
			if e.config != nil && e.config.CaptureEvalProvenance {
				inserted, dbErr = e.db.InsertReviewStepRoundWithProvenance(sr.ID, roundNum, roundTrigger, findingsPtr, fixSummaryPtr, reviewApprovedHeadSHA, reviewStartingHeadSHA, e.config.TrustedConfigSHA, e.config.ReplayGlobalYAML, e.config.ReplayRepoYAML, roundDuration)
			} else {
				trustedConfigSHA := ""
				if e.config != nil {
					trustedConfigSHA = e.config.TrustedConfigSHA
				}
				inserted, dbErr = e.db.InsertReviewStepRoundWithProvenance(sr.ID, roundNum, roundTrigger, findingsPtr, fixSummaryPtr, reviewApprovedHeadSHA, "", trustedConfigSHA, nil, nil, roundDuration)
			}
		} else {
			inserted, dbErr = e.db.InsertStepRoundWithRepair(sr.ID, roundNum, roundTrigger, findingsPtr, fixSummaryPtr, outcome.RepairPublished, roundDuration)
		}
		if dbErr != nil {
			if maxReviewFixRounds > 0 {
				return false, "", fmt.Errorf("persist bounded Review round: %w", dbErr)
			}
			currentRoundID = roundInsertID(currentRoundID, inserted, dbErr)
			slog.Warn("failed to insert step round", "step", stepName, "round", roundNum, "error", dbErr)
		} else {
			currentRoundID = roundInsertID(currentRoundID, inserted, nil)
		}

		// If the step produced a PR URL, propagate it to the run and emit an update.
		if outcome.PRURL != "" {
			run.PRURL = &outcome.PRURL
			e.emitRunEvent(ipc.EventRunUpdated, run, repo)
		}

		// Check if auto-fix should be attempted.
		// Only auto-fix findings whose action is "auto-fix".
		// This runs before the NeedsApproval check so that all severity
		// levels (including "info") get a chance at automatic fixing.
		familyRemaining, terminalFamily, budgetErr := e.db.TerminalPhaseRemaining(run.ID, stepName, autoFixLimit)
		if budgetErr != nil {
			return false, "", fmt.Errorf("terminal repair ledger: %w", budgetErr)
		}
		autoFixable := outcome.AutoFixable
		if stepName.IsCustomGate() {
			autoFixable = gateAutoFixEligible(roundFindings, sctx.PreviousFindings, sctx.DeferredFindings, sctx.Fixing)
		}
		if autoFixable && autoFixLimit > 0 && autoFixAttempts < autoFixLimit && !reviewBudgetExhausted && (!terminalFamily || familyRemaining.Remaining > 0) {
			fixableFindings := autoFixableFindingsJSON(roundFindings)
			if carryFindings {
				fixableFindings = remapFindingIDsJSON(effectiveFindings, fixableFindings)
			}
			if fixableFindings != "" {
				autoFixAttempts++
				telemetry.Track("fix", e.fixTelemetryFields("auto", stepName, findingsCount(fixableFindings), autoFixAttempts))
				slog.Info("auto-fixing step", "step", stepName, "attempt", autoFixAttempts, "max", autoFixLimit)
				executionMS += time.Since(phaseStart).Milliseconds()
				fixCount := findingsCount(fixableFindings)
				writeLog(fmt.Sprintf("auto-fix round %d/%d starting after round %d (%d %s)", autoFixAttempts, autoFixLimit, roundNum, fixCount, pluralize(fixCount, "finding", "findings")))
				if dbErr := e.db.StartStepFixRound(sr.ID, autoFixLimit); dbErr != nil {
					slog.Warn("failed to start step fix round in db", "step", stepName, "error", dbErr)
				}
				if currentRoundID != "" {
					if idsJSON := findingIDsJSON(fixableFindings); idsJSON != "" {
						if dbErr := e.db.SetStepRoundSelection(currentRoundID, &idsJSON, db.RoundSelectionSourceAutoFix); dbErr != nil {
							slog.Warn("failed to record selected finding ids", "step", stepName, "round", roundNum, "error", dbErr)
						}
					}
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusFixing), "", "", nil)
				phaseStart = time.Now()
				sctx.Fixing = true
				sctx.AutoFixRound = true
				sctx.FinalizingAnswers = false
				sctx.SkipFixExecution = false
				sctx.PreviousFindings = fixableFindings
				sctx.PreviousReviewedPaths = outcome.ReviewedPaths
				sctx.DeferredFindings = DeferredFindingsJSON(effectiveFindings, fixableFindings)
				if carryFindings {
					pendingVerificationIDs = combineFindingIDLists(pendingVerificationIDs, findingIDList(fixableFindings))
					selectedOutstandingIDs = combineFindingIDLists(selectedOutstandingIDs, findingIDList(fixableFindings))
				}
				nextTrigger = "auto_fix"
				continue rounds
			}
		}

		if !outcome.NeedsApproval && !hasAskUserFindingsJSON(effectiveFindings) && !hasBlockingFindingsJSON(effectiveFindings) && (!carryFindings || !hasSelectedFindingsJSON(effectiveFindings, selectedOutstandingIDs)) {
			// Step completed without needing approval.
			// Any remaining info-only or non-blocking findings
			// are acceptable and don't block the pipeline.
			ciReadyNoCIOnCompletion = outcome.CIReadyNoCI
			skipRemaining = outcome.SkipRemaining
			stepSkipped = outcome.Skipped
			skipReason = safeurl.RedactText(outcome.SkipReason)
			break
		}

		// Freeze execution timer before entering approval wait.
		executionMS += time.Since(phaseStart).Milliseconds()

		for {
			// Determine approval status: fix_review after a fix cycle, awaiting_approval otherwise.
			// The working-tree diff that shows what the agent changed is NOT
			// attached here: it is unbounded, and one frame over the transport
			// limit kills the whole subscription and hides every event after it.
			// Consumers fetch it on demand from the run's worktree instead
			// (ipc.MethodGetStepDiff).
			approvalStatus := types.StepStatusAwaitingApproval
			if sctx.Fixing {
				approvalStatus = types.StepStatusFixReview
			}

			// Mark executor as ready to receive approval before updating DB or
			// emitting events, so that callers who poll the DB status can
			// immediately call Respond once they see it.
			e.mu.Lock()
			e.waiting = true
			e.waitingStep = stepName
			e.waitingApprovalRefusal = approvalRefusal(stepName, effectiveFindings)
			e.waitingSafetyRefusal = HasSafetyRefusal(effectiveFindings)
			e.waitingApprovalVerify = e.approvalVerifier(step, sctx)
			e.waitingFindings = effectiveFindings
			e.waitingStepResultID = sr.ID
			e.waitingRoundID = currentRoundID
			e.mu.Unlock()

			// Parking starts before the gate becomes observable. This includes the
			// small handoff from publishing the gate to receiving a response, and
			// prevents a prompt response from being omitted from the parked total.
			parkStart := time.Now()

			// Surface the park as a pollable, run-level signal so a supervisor can
			// tell in one `axi status` read that the run is waiting for the agent
			// to drive this gate (versus actively running/fixing/ci). Observability
			// only: it does not change the wait below. Cleared once the wait ends.
			if dbErr := e.db.ParkStepForApproval(run.ID, sr.ID, approvalStatus, finalExitCode, executionMS, findingsPtr); dbErr != nil {
				e.mu.Lock()
				e.waiting = false
				e.waitingStep = ""
				e.waitingFindings = ""
				e.waitingStepResultID = ""
				e.mu.Unlock()
				return false, "", fmt.Errorf("persist %s approval gate: %w", stepName, dbErr)
			}
			e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(approvalStatus), effectiveFindings, "", &executionMS)

			response, reconciled, err := e.waitForApprovalOrReconcile(ctx, step, sctx, effectiveFindings, true)
			if errors.Is(err, ErrCIHandbackSuspended) {
				return false, "", err
			}
			if err == nil && ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			if err != nil && e.preserveCIAdoption(run, ctx) {
				return false, "", err
			}
			if errors.Is(err, ErrDaemonShutdown) {
				return false, "", ErrParkedAtShutdown
			}
			if err == nil && response.action == types.ActionRevalidate && response.adoption == nil {
				if err := e.consumePublicationSelection(response, time.Since(parkStart).Milliseconds()); err != nil {
					return false, "", err
				}
			} else if dbErr := e.db.CompleteRunAwaitingAgent(run.ID, time.Since(parkStart).Milliseconds()); dbErr != nil {
				slog.Warn("failed to complete awaiting-agent state in db", "step", stepName, "run", run.ID, "error", dbErr)
			}
			if err != nil {
				if dbErr := e.db.FailStep(sr.ID, err.Error(), executionMS); dbErr != nil {
					slog.Warn("failed to mark step as failed in db", "step", stepName, "error", dbErr)
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusFailed), "", err.Error(), &executionMS)
				return false, "", fmt.Errorf("step %s: waiting for approval: %w", stepName, err)
			}
			if reconciled {
				phaseStart = time.Now()
				goto done
			}
			if response.action == actionCIFollowup {
				return false, types.StepReview, nil
			}
			if response.action == actionStepHandback {
				// The contributor's correction is the run's head now: validate
				// the step again from the beginning, as a new round of the same
				// step that keeps every earlier round and allowance.
				phaseStart = time.Now()
				writeLog(fmt.Sprintf("contributor correction %s accepted; validating %s again after round %d", run.HeadSHA, stepName, roundNum))
				if err := markRunning(); err != nil {
					return false, "", err
				}
				sctx.Fixing = false
				sctx.AutoFixRound = false
				sctx.FinalizingAnswers = false
				sctx.SkipFixExecution = false
				sctx.PreviousFindings = ""
				sctx.DeferredFindings = ""
				sctx.PreviousReviewedPaths = nil
				nextTrigger = "handback"
				continue rounds
			}

			approvalFields := telemetry.Fields{
				"step":       telemetry.StepName(stepName),
				"action":     string(response.action),
				"fix_review": sctx.Fixing,
			}
			if agentName := e.telemetryAgentName(); agentName != "" {
				approvalFields["agent"] = agentName
			}
			if selectedCount := selectedFindingCount(effectiveFindings, response.findingIDs); selectedCount > 0 {
				approvalFields["selected_findings_count"] = selectedCount
			}
			telemetry.Track("approval", approvalFields)

			switch response.action {
			case types.ActionRevalidate:
				if response.adoption != nil && stepName == types.StepCI {
					e.acceptCIAdoption(run, response.adoption, response.publication, response.publicationLogin)
					return false, types.StepReview, nil
				}
				if stepName != types.StepPush || e.adoption == nil {
					return false, "", fmt.Errorf("invalid publication reselection response")
				}
				phaseStart = time.Now()
				if err := markRunning(); err != nil {
					return false, "", err
				}
				nextTrigger = "initial"
				continue rounds
			case types.ActionApprove:
				// Approved - execution already frozen in executionMS, reset phaseStart
				// so the done label computes no additional elapsed.
				e.recordDeclinedRound(currentRoundID, effectiveFindings, stepName, roundNum)
				if err := e.applyApprovalOverride(step, sr.ID, response); err != nil {
					return false, "", err
				}
				phaseStart = time.Now()
				goto done

			case types.ActionSkip:
				// Skip - mark step skipped and return (not an error)
				e.recordDeclinedRound(currentRoundID, effectiveFindings, stepName, roundNum)
				if err := e.refuseSkippedPRWithClosingIssues(run, repo, stepName, sr.ID); err != nil {
					return false, "", err
				}
				if err := e.db.CompleteStepWithStatus(sr.ID, types.StepStatusSkipped, finalExitCode, executionMS, logPath); err != nil {
					return false, "", fmt.Errorf("complete step %s (skip): %w", stepName, err)
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusSkipped), "", "", &executionMS)
				return false, "", nil

			case types.ActionAbort:
				e.recordDeclinedRound(currentRoundID, effectiveFindings, stepName, roundNum)
				abortError := types.UserAbortStepError(response.approvalReason)
				if dbErr := e.db.FailStep(sr.ID, abortError, executionMS); dbErr != nil {
					slog.Warn("failed to mark step as aborted", "step", stepName, "error", dbErr)
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusFailed), "", abortError, &executionMS)
				return false, "", fmt.Errorf("step %s: %s", stepName, abortError)

			case types.ActionFix:
				if err := e.refuseValidationRepair(response.action); err != nil {
					return false, "", err
				}
				telemetry.Track("fix", e.fixTelemetryFields("user", stepName, selectedFindingCount(effectiveFindings, response.findingIDs), 0))
				// Fix - mark step as fixing, resume execution timer, re-execute.
				phaseStart = time.Now()
				selectedCount := selectedFindingCount(effectiveFindings, response.findingIDs)
				writeLog(fmt.Sprintf("user-fix round starting after round %d (%d %s selected)", roundNum, selectedCount, pluralize(selectedCount, "finding", "findings")))
				if dbErr := e.db.StartStepFixRound(sr.ID, autoFixLimit); dbErr != nil {
					slog.Warn("failed to start step fix round in db", "step", stepName, "error", dbErr)
				}
				sctx.Fixing = true
				sctx.AutoFixRound = false
				// A genuine fix round always executes its fixer, even when the
				// round before it was an answer replay that suppressed one.
				sctx.FinalizingAnswers = false
				sctx.SkipFixExecution = false
				selectedFindings, mergedFindings, normalizedOutstanding, selectedForPersistence := normalizeFixSelection(effectiveFindings, response, carryFindings)
				sctx.PreviousFindings = mergedFindings
				sctx.PreviousReviewedPaths = outcome.ReviewedPaths
				sctx.DeferredFindings = DeferredFindingsJSON(effectiveFindings, selectedFindings)
				if carryFindings {
					// APPEND-ONLY: the selection is additionally handed to the fixer
					// but is NOT subtracted from the outstanding set. It leaves only
					// when a later round positively verifies it, or when the operator
					// approves, skips, or aborts this gate. Subtracting it here is the
					// P1 that let a no-op fix complete a run with the defect
					// unresolved.
					outstandingFindings = normalizedOutstanding
					newPendingIDs := combineSelectedFindingIDs(response.findingIDs, selectedForPersistence)
					pendingVerificationIDs = combineFindingIDLists(pendingVerificationIDs, newPendingIDs)
					selectedOutstandingIDs = combineFindingIDLists(selectedOutstandingIDs, newPendingIDs)
				}
				nextTrigger = "auto_fix"
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusFixing), "", "", nil)
				slog.Info("step fix requested, re-executing", "step", stepName)
				continue rounds

			case types.ActionCompleteCoverage:
				phaseStart = time.Now()
				writeLog("continuing static review to complete coverage without a fix or approval")
				if err := markRunning(); err != nil {
					return false, "", err
				}
				sctx.Fixing = false
				sctx.AutoFixRound = false
				sctx.FinalizingAnswers = false
				sctx.SkipFixExecution = false
				sctx.CoverageContinuation = response.coverageRound
				sctx.PreviousFindings = ""
				sctx.DeferredFindings = ""
				sctx.CarriedFindings = ""
				BindUncertifiedPipelineRange(sctx)
				nextTrigger = "coverage"
				continue rounds

			case types.ActionAnswer:
				// Every question the reviewer left open has been answered. This
				// is not a verdict on the round and not a fix: no code changed,
				// and the round is deliberately left without a recorded
				// selection, so it never reads as a human declining its
				// findings. The step goes back to running and re-executes,
				// which resumes the SAME reviewer session with the answers.
				//
				// Only the review step owns a question channel. Any other step
				// receiving this action would re-execute with review semantics
				// it does not implement, so it fails closed instead.
				if stepName != types.StepReview {
					return false, "", fmt.Errorf("step %s: %q is only a review response", stepName, types.ActionAnswer)
				}
				phaseStart = time.Now()
				writeLog(fmt.Sprintf("answers received; resuming the review after round %d", roundNum))
				if dbErr := markRunning(); dbErr != nil {
					slog.Warn("failed to return step status to running", "step", stepName, "error", dbErr)
				}
				sctx.FinalizingAnswers = true
				// The carried set rides the PROMPT so the finalize turn
				// re-adjudicates it, exactly as on the live path; it earns no
				// pending-verification entries, because an answer dispatches no
				// fix and coverage silence therefore proves nothing about a
				// finding. See dropWithdrawnFindingsJSON.
				if carryFindings {
					sctx.CarriedFindings = answerRoundCarriedFindings(true, outstandingFindings)
				}
				// A question can be asked by a rereview inside a fix round too.
				// That round's fixes are already applied and committed, so the
				// re-execution must replay its REVIEW turn only; running the
				// fixer again would re-apply the same findings to already-fixed
				// code.
				sctx.SkipFixExecution = true
				nextTrigger = "answer"
				slog.Info("review answers received, re-executing", "step", stepName)
				continue rounds

			default:
				// RespondWithOverrides already refuses an action outside the
				// vocabulary, so this is only reachable by a producer that
				// bypassed it. Failing the step is deliberate: silently
				// re-parking would loop forever on a response nobody can act on.
				err := fmt.Errorf("unrecognized approval action %q", response.action)
				if dbErr := e.db.FailStep(sr.ID, err.Error(), executionMS); dbErr != nil {
					slog.Warn("failed to mark step as failed in db", "step", stepName, "error", dbErr)
				}
				e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(types.StepStatusFailed), "", err.Error(), &executionMS)
				return false, "", fmt.Errorf("step %s: %w", stepName, err)
			}
		}
	}

done:
	// Mark step completed with execution-only timing.
	durationMS := executionMS + time.Since(phaseStart).Milliseconds()
	if durationOverrideMS > 0 {
		durationMS = durationOverrideMS
	}
	status := types.StepStatusCompleted
	if stepSkipped {
		status = types.StepStatusSkipped
	}
	// A review round's captured head becomes authority only when the review
	// actually completes. Parked outcomes stay in the loop above, failures
	// return earlier, and skipped reviews deliberately leave the binding empty.
	// Completion and authority replacement are one DB transaction.
	if stepName == types.StepReview && status == types.StepStatusCompleted && reviewApprovedHeadSHA != "" {
		if err := e.db.CompleteReviewStep(sr.ID, run.ID, reviewApprovedHeadSHA, finalExitCode, durationMS, logPath); err != nil {
			return false, "", fmt.Errorf("complete step %s: %w", stepName, err)
		}
		reviewedHead := reviewApprovedHeadSHA
		run.ReviewApprovedHeadSHA = &reviewedHead
		ClearUncertifiedPipelineRangeIfCertified(ctx, e.db, repo.ID, run.Branch, reviewedHead, workDir)
	} else if stepName == types.StepCI && !stepSkipped && ciReadyNoCIOnCompletion != nil {
		if err := e.db.CompleteCIStep(sr.ID, run.ID, *ciReadyNoCIOnCompletion, finalExitCode, durationMS, logPath); err != nil {
			return false, "", fmt.Errorf("complete step %s: %w", stepName, err)
		}
	} else if stepSkipped {
		if err := e.db.CompleteSkippedStep(sr.ID, finalExitCode, durationMS, logPath, skipReason); err != nil {
			return false, "", fmt.Errorf("complete skipped step %s: %w", stepName, err)
		}
	} else if err := e.db.CompleteStepWithStatus(sr.ID, status, finalExitCode, durationMS, logPath); err != nil {
		return false, "", fmt.Errorf("complete step %s: %w", stepName, err)
	}
	e.emitStepEventWithFindingsAndError(ipc.EventStepCompleted, run, repo, stepName, string(status), "", "", &durationMS)
	if stepName == types.StepCI && !stepSkipped && ciReadyNoCIOnCompletion != nil {
		ciReadinessChanged(true, *ciReadyNoCIOnCompletion)
	}
	return skipRemaining, restartFrom, nil
}

// applyApprovalOverride is the single place both ActionApprove sites (the
// live wait in executeStep and the daemon-restart recovery path in Resume)
// route through before completing a step on approval. It records the
// unresolved condition RespondWithOverrides verified while the gate was parked
// (db.SetStepOverrideReason), so the completion is an explicit override instead
// of a silent plain pass. ApprovalOverrideVerifier owns the error and refusal
// contract.
//
// Persisting that override marker is itself fail-closed: downstream consumers
// derive each step's override status from its durable override/approval reasons,
// so a swallowed write failure would complete the step as an ordinary clean
// pass - the exact false-green this feature exists to prevent. When the marker
// cannot be written this returns the error so the caller fails the run closed
// instead of recording that plain pass.
func (e *Executor) applyApprovalOverride(step Step, stepResultID string, response approvalResponse) error {
	// Every Test approval keeps its reason; db.StepResult.TestOverrideReason
	// decides from the parked evidence whether it qualifies completion. Keep
	// it separate from the command-waiver enforcement marker.
	if step.Name() == types.StepTest {
		if err := e.db.SetTestApprovalReason(stepResultID, response.approvalReason); err != nil {
			return err
		}
	}
	if response.approvalOverride == "" {
		return nil
	}
	if dbErr := e.db.SetStepOverrideReason(stepResultID, response.approvalOverride); dbErr != nil {
		return fmt.Errorf("record approval override reason for step %s: %w", step.Name(), dbErr)
	}
	return nil
}

// approvalVerifier binds step's ApprovalOverrideVerifier to the parked gate's
// context, bounded by gateReconcileTimeout like the gate's other live reads, or
// returns nil when the step has none.
func (e *Executor) approvalVerifier(step Step, sctx *StepContext) func() (string, error) {
	verifier, ok := step.(ApprovalOverrideVerifier)
	if !ok {
		return nil
	}
	return func() (string, error) {
		timeout := e.gateReconcileTimeout
		if timeout <= 0 {
			timeout = defaultGateReconcileTimeout
		}
		verifyCtx, cancel := context.WithTimeout(sctx.Ctx, timeout)
		defer cancel()
		copyCtx := *sctx
		copyCtx.Ctx = verifyCtx
		return verifier.VerifyApprovalOverride(&copyCtx)
	}
}

// persistResponseDecision writes the durable decision a fix response reports,
// using the same normalized selection the echo will show. It is called with the
// gate still parked, so a failure leaves the gate exactly as it was and the
// response unapplied. A response with no round to record against is refused
// rather than echoed: an unrecorded decision is what the next gate reads as
// "never decided".
func (e *Executor) persistResponseDecision(step types.StepName, response approvalResponse, previous string) error {
	if e.db == nil || e.waitingRoundID == "" {
		return fmt.Errorf("record the response's decision: no round is in flight for step %s", step)
	}
	if isRepairCutRecheck(response.findingIDs, response.ignoreFindingIDs, response.addedFindings) {
		return e.db.SetStepResponseOrigin(e.waitingStepResultID, response.origin)
	}
	_, _, _, persisted := normalizeFixSelection(e.waitingFindings, response, step == types.StepReview)
	if previous != "" {
		current, _ := types.ParseFindingsJSON(persisted)
		prior, _ := types.ParseFindingsJSON(previous)
		kept := types.ExcludeFindings(prior, findingIDList(persisted))
		current.Items = append(current.Items, kept.Items...)
		persisted, _ = types.MarshalFindingsJSON(current)
	}
	idsJSON := marshalFindingIDs(combineSelectedFindingIDs(response.findingIDs, persisted))
	if response.scopeDecision != nil {
		if err := e.db.SetReviewScopeDecision(*response.scopeDecision, idsJSON, persisted, response.origin); err != nil {
			return fmt.Errorf("record accepted Review scope: %w", err)
		}
		return nil
	}
	if idsJSON == "" {
		if len(response.ignoreFindingIDs) > 0 {
			if err := e.db.SetStepRoundDeclined(e.waitingRoundID, response.origin); err != nil {
				return fmt.Errorf("record the response's declines: %w", err)
			}
			return nil
		}
		// A fix response with nothing to select still has caller provenance.
		return e.db.SetStepResponseOrigin(e.waitingStepResultID, response.origin)
	}
	if err := e.db.SetStepRoundUserDecision(e.waitingRoundID, &idsJSON, db.RoundSelectionSourceUser, &persisted, response.origin); err != nil {
		return fmt.Errorf("record the response's selection: %w", err)
	}
	return nil
}

// restorePendingDecision folds the decision a re-parked round already recorded
// into the response that re-decides that round, and reports the gate findings
// it restored so the echo can name them once.
//
// persistResponseDecision makes a fix response's decision durable BEFORE its
// dispatch. A daemon that stops in the window between that write and the fix
// round comes back parked on the same round with the decision recorded and
// never applied, so recovery parks that round again and the response that
// answers it is the one that reaches the fixer. Without this, the accepted
// selection's user-authored findings and per-finding instructions stay in the
// saved record and nothing downstream ever reads them into a dispatch, even
// though the daemon acknowledged them when they were made.
//
// previous is that record's payload filtered to its selection, so every item in
// it was chosen by a response the daemon accepted. An addition the new response
// re-states by content - a driver reissuing the same command after a restart -
// is restored once, under the recorded identity, with the new response's
// instructions for it, so the fixer never sees the same finding twice.
func restorePendingDecision(response approvalResponse, previous, gate string) (approvalResponse, []string) {
	if previous == "" {
		return response, nil
	}
	recorded, err := types.ParseFindingsJSON(previous)
	if err != nil {
		return response, nil
	}
	inGate := make(map[string]bool)
	for _, id := range findingIDsInPayloadOrder(gate) {
		inGate[id] = true
	}
	restated := make(map[types.Finding]types.Finding, len(response.addedFindings))
	for _, item := range response.addedFindings {
		restated[findingKey(item)] = item
	}
	var restoredGateIDs []string
	var restoredAdditions []types.Finding
	var restoredKeys []types.Finding
	instructions := make(map[string]string)
	driverInstructions := make(map[string]string)
	for _, item := range recorded.Items {
		if item.ID == "" {
			continue
		}
		if inGate[item.ID] {
			restoredGateIDs = append(restoredGateIDs, item.ID)
			if item.UserInstructions != "" {
				instructions[item.ID] = item.UserInstructions
			}
			if item.DriverInstructions != "" {
				driverInstructions[item.ID] = item.DriverInstructions
			}
			continue
		}
		// The response supplied this finding again; its identity stays the
		// recorded one, so only instructions are taken from the new item.
		if replacement, ok := restated[findingKey(item)]; ok && replacement.UserInstructions != "" {
			item.UserInstructions = replacement.UserInstructions
		}
		restoredAdditions = append(restoredAdditions, item)
		restoredKeys = append(restoredKeys, findingKey(item))
	}
	if len(restoredGateIDs) == 0 && len(restoredAdditions) == 0 {
		return response, nil
	}
	response.findingIDs = combineFindingIDLists(restoredGateIDs, response.findingIDs)
	// An instruction the response states itself, from either author, is the
	// latest word about that finding and wins over the recorded one.
	statedUser, statedDriver := response.instructions, response.driverInstructions
	response.instructions = restoreRecordedNotes(instructions, statedUser, statedDriver)
	response.driverInstructions = restoreRecordedNotes(driverInstructions, statedDriver, statedUser)
	// A restatement is dropped in favor of the restored item: dispatching both
	// would hand the fixer the same finding twice.
	restored := make(map[types.Finding]bool, len(restoredKeys))
	for _, key := range restoredKeys {
		restored[key] = true
	}
	explicit := make([]types.Finding, 0, len(response.addedFindings))
	for _, item := range response.addedFindings {
		if !restored[findingKey(item)] {
			explicit = append(explicit, item)
		}
	}
	response.addedFindings = append(restoredAdditions, explicit...)
	return response, restoredGateIDs
}

// restoreRecordedNotes returns stated plus every recorded note for a finding
// the response states no instruction about, in either stated or other.
func restoreRecordedNotes(recorded, stated, other map[string]string) map[string]string {
	if len(recorded) == 0 {
		return stated
	}
	merged := make(map[string]string, len(recorded)+len(stated))
	for id, note := range recorded {
		if _, ok := other[id]; !ok {
			merged[id] = note
		}
	}
	for id, note := range stated {
		merged[id] = note
	}
	return merged
}

// recordDeclinedRound persists an approve, skip, or abort resolution as a real
// decision instead of leaving no trace.
//
// Before this existed, those three resolutions wrote no finding-level state at
// all, so a round where the caller read a blocking finding and said "ship it as
// is" was byte-identical to a round with no findings. Nothing downstream could
// tell the two apart, and the only durable statement of what the change must do
// stayed the user-intent prose - which is how a later step could re-derive and
// re-apply the very change the caller had just declined.
//
// The decline is stored the way a partial selection already stores one: as the
// complement of selected_finding_ids. Writing an explicit empty array with the
// user_declined source is what makes "selected nothing" representable, since a
// NULL column means "no decision was recorded".
//
// Best effort by design. This is advisory prompt context for later steps, so a
// failed write degrades to today's behavior and must never fail the run.
func (e *Executor) recordDeclinedRound(roundID, findingsJSON string, stepName types.StepName, roundNum int) {
	if e == nil || e.db == nil || roundID == "" {
		return
	}
	if findingsCount(findingsJSON) == 0 {
		// Nothing was declined, so there is no decision to record.
		return
	}
	if err := e.db.SetStepRoundDeclined(roundID); err != nil {
		slog.Warn("failed to record declined findings", "step", stepName, "round", roundNum, "error", err)
	}
}

func roundInsertID(_ string, inserted *db.StepRound, err error) string {
	if err != nil || inserted == nil {
		return ""
	}
	return inserted.ID
}

type gateStepBoundaryAgent struct {
	inner agent.Agent
	phase types.StepName
}

func (a *gateStepBoundaryAgent) Name() string { return a.inner.Name() }

func (a *gateStepBoundaryAgent) Run(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
	opts.Prompt = gateguidance.PromptBoundary(string(a.phase)) + opts.Prompt
	return a.inner.Run(ctx, opts)
}

func (a *gateStepBoundaryAgent) Close() error { return a.inner.Close() }

func (a *gateStepBoundaryAgent) SupportsSessionResume() bool {
	return agent.SupportsSessionResume(a.inner)
}

func (a *gateStepBoundaryAgent) SupportsSessionProvider(provider string) bool {
	return agent.SupportsSessionProvider(a.inner, provider)
}

func (a *gateStepBoundaryAgent) ReportsAgentAttempts() bool {
	return agent.ReportsAgentAttempts(a.inner)
}

func (a *gateStepBoundaryAgent) NeutralizesGateInstructions() bool {
	return agent.NeutralizesGateInstructions(a.inner)
}

type lifecycleAgent struct {
	inner       agent.Agent
	onLifecycle func(agent.LifecycleEvent)
}

func (a *lifecycleAgent) Name() string {
	return a.inner.Name()
}

func (a *lifecycleAgent) Run(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
	previous := opts.OnLifecycle
	opts.OnLifecycle = func(event agent.LifecycleEvent) {
		if previous != nil {
			previous(event)
		}
		if a.onLifecycle != nil {
			a.onLifecycle(event)
		}
	}
	return a.inner.Run(ctx, opts)
}

func (a *lifecycleAgent) Close() error {
	return a.inner.Close()
}

// SupportsSessionResume forwards the wrapped adapter's session capability so
// wrapping never hides it from the review loop's session manager.
func (a *lifecycleAgent) SupportsSessionResume() bool {
	return agent.SupportsSessionResume(a.inner)
}

func (a *lifecycleAgent) SupportsSessionProvider(provider string) bool {
	return agent.SupportsSessionProvider(a.inner, provider)
}

func (a *lifecycleAgent) ReportsAgentAttempts() bool {
	return agent.ReportsAgentAttempts(a.inner)
}

const (
	maxStepActivityText          = 240
	stepActivityThrottleInterval = time.Second
)

func stepActivityFromLog(text string) string {
	end := len(text)
	for end > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:end])
		if !unicode.IsSpace(r) {
			break
		}
		end -= size
	}
	if end == 0 {
		return ""
	}
	start := strings.LastIndexByte(text[:end], '\n') + 1
	line := strings.TrimSpace(text[start:end])
	return "log: " + truncateActivity(line)
}

func truncateActivity(text string) string {
	if len(text) <= maxStepActivityText {
		return text
	}
	runeCount := 0
	for i := range text {
		if runeCount == maxStepActivityText {
			return text[:i] + "..."
		}
		runeCount++
	}
	return text
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// waitForApprovalOrReconcile blocks until a user action arrives, the parked
// gate's external source of truth makes it obsolete, or the context is
// cancelled. Reconciliation runs synchronously under a bounded child context,
// so no watcher goroutine can outlive approval, cancellation, or shutdown.
// The caller must set e.waiting and e.waitingStep before calling this method.
func (e *Executor) waitForApprovalOrReconcile(ctx context.Context, step Step, sctx *StepContext, findings string, immediate bool) (approvalResponse, bool, error) {
	defer func() {
		e.mu.Lock()
		e.waiting = false
		e.waitingStep = ""
		e.waitingFindings = ""
		e.waitingStepResultID = ""
		e.mu.Unlock()
		// Drain any stale response that arrived after context cancellation or
		// raced with an external reconciliation.
		select {
		case <-e.approvalCh:
		default:
		}
		// Once the gate releases, a run that gave up its slot here is in line
		// for one again before anything the release records.
		e.returnExecutionSlot(sctx.Run.ID)
	}()

	// A parked run waits without working, so it gives up its execution slot
	// once it really waits: a response already in hand, or an immediate first
	// re-check that settles the gate, keeps the slot.
	select {
	case response := <-e.approvalCh:
		return response, false, nil
	default:
	}
	_, reconciles := step.(ApprovalGateReconciler)
	_, resumes := step.(ApprovalGateResumer)
	if !reconciles && !resumes {
		laneRunning := e.yieldExecutionSlot(sctx)
		for {
			select {
			case <-laneRunning:
				laneRunning = e.yieldExecutionSlot(sctx)
			case request := <-e.stepHandbackCh:
				if e.serveStepHandback(ctx, step, sctx, request) {
					return approvalResponse{action: actionStepHandback}, false, nil
				}
			case response := <-e.approvalCh:
				return response, false, nil
			case <-ctx.Done():
				return approvalResponse{}, false, e.approvalWaitError(ctx, sctx.Run.ID, step.Name())
			}
		}
	}

	delay := e.gateReconcileInterval
	if immediate {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	var laneRunning <-chan struct{}
	hasChecked := !immediate
	hasYielded := false
	for {
		if hasChecked && !hasYielded {
			laneRunning = e.yieldExecutionSlot(sctx)
			hasYielded = true
		}
		select {
		case <-laneRunning:
			laneRunning = e.yieldExecutionSlot(sctx)
		case request := <-e.ciHandbackCh:
			handler, ok := step.(CIHandbackStep)
			if !ok || step.Name() != types.StepCI || e.autoFixLimit(types.StepCI) != 0 {
				request.reply <- ciHandbackReply{err: fmt.Errorf("handback requires a published CI gate with automatic CI repair disabled")}
				continue
			}
			// A validation-only run reports zero CI repairs as disabled repair,
			// so the handback precondition alone would release its source.
			if err := e.refuseValidationRepair(actionCIFollowup); err != nil {
				request.reply <- ciHandbackReply{err: err}
				continue
			}
			copyContext := *sctx
			operationContext, cancel := context.WithCancel(request.ctx)
			stop := context.AfterFunc(ctx, cancel)
			copyContext.Ctx = operationContext
			result, err := handler.HandbackCI(&copyContext, request.params)
			stop()
			cancel()
			if err == nil {
				e.mu.Lock()
				e.ciHandbackReleased = !request.params.Resume
				if request.params.Resume {
					e.waiting = false
				}
				e.mu.Unlock()
			}
			request.reply <- ciHandbackReply{result: result, err: err}
			if err == nil && request.params.Resume {
				return approvalResponse{action: actionCIFollowup}, false, nil
			}
		case request := <-e.stepHandbackCh:
			if e.serveStepHandback(ctx, step, sctx, request) {
				return approvalResponse{action: actionStepHandback}, false, nil
			}
		case response := <-e.approvalCh:
			return response, false, nil
		case <-ctx.Done():
			return approvalResponse{}, false, e.approvalWaitError(ctx, sctx.Run.ID, step.Name())
		case <-timer.C:
			hasChecked = true
			e.mu.Lock()
			isReleased := e.ciHandbackReleased
			e.mu.Unlock()
			if isReleased {
				timer.Reset(e.gateReconcileInterval)
				continue
			}
			// A resumer runs first and returns a RESPONSE rather than a
			// completion, so the gate re-enters its step exactly as it would
			// for an operator's own action. Claiming the gate here is the same
			// race guard reconciliation uses: an operator response that landed
			// first wins.
			if action, resume, err := e.resumeApprovalGate(ctx, step, sctx, findings); resume {
				claimed, deferred := e.claimGateReconciliationGuarded()
				if claimed {
					return approvalResponse{action: action}, false, nil
				}
				if deferred {
					timer.Reset(e.gateReconcileInterval)
					continue
				}
				return <-e.approvalCh, false, nil
			} else if err != nil && ctx.Err() == nil {
				if sctx != nil && sctx.Log != nil {
					sctx.Log(fmt.Sprintf("warning: could not re-check parked %s gate; preserving it: %v", step.Name(), err))
				} else {
					slog.Warn("could not re-check parked approval gate; preserving it", "step", step.Name(), "error", err)
				}
			}
			resolved, err := e.reconcileApprovalGate(ctx, step, sctx, findings)
			if resolved {
				claimed, deferred := e.claimGateReconciliationGuarded()
				if claimed {
					return approvalResponse{}, true, nil
				}
				if deferred {
					timer.Reset(e.gateReconcileInterval)
					continue
				}
				return <-e.approvalCh, false, nil
			}
			if errors.Is(err, ErrFatalGateReconciliation) && ctx.Err() == nil {
				return approvalResponse{}, false, err
			}
			if err != nil && ctx.Err() == nil {
				if sctx != nil && sctx.Log != nil {
					sctx.Log(fmt.Sprintf("warning: could not reconcile parked %s gate; preserving it: %v", step.Name(), err))
				} else {
					slog.Warn("could not reconcile parked approval gate; preserving it", "step", step.Name(), "error", err)
				}
			}
			timer.Reset(e.gateReconcileInterval)
		}
	}
}

// claimGateReconciliationGuarded claims the gate unless the gate claim guard
// defers it, in which case the gate stays parked.
func (e *Executor) claimGateReconciliationGuarded() (claimed, deferred bool) {
	if e.gateClaimGuard != nil {
		release, ok := e.gateClaimGuard()
		if !ok {
			return false, true
		}
		defer release()
	}
	return e.claimGateReconciliation(), false
}

func (e *Executor) claimGateReconciliation() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.waiting {
		return false
	}
	e.waiting = false
	e.waitingStep = ""
	e.waitingFindings = ""
	e.waitingStepResultID = ""
	return true
}

// resumeApprovalGate asks a step whether its parked gate is now answerable.
// Bounded and read-only, exactly like reconcileApprovalGate, and it never
// completes a step - the action it returns is delivered as an ordinary gate
// response.
func (e *Executor) resumeApprovalGate(ctx context.Context, step Step, sctx *StepContext, findingsJSON string) (types.ApprovalAction, bool, error) {
	resumer, ok := step.(ApprovalGateResumer)
	if !ok {
		return "", false, nil
	}
	if HasProtectedPathRefusal(findingsJSON) || HasSafetyRefusal(findingsJSON) {
		return "", false, nil
	}
	timeout := e.gateReconcileTimeout
	if timeout <= 0 {
		timeout = defaultGateReconcileTimeout
	}
	resumeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	copyCtx := *sctx
	copyCtx.Ctx = resumeCtx
	return resumer.ResumeApprovalGate(&copyCtx, findingsJSON)
}

func (e *Executor) reconcileApprovalGate(ctx context.Context, step Step, sctx *StepContext, findingsJSON string) (bool, error) {
	if step.Name() == types.StepCI {
		isOpen, err := e.ciHandbackOpen(sctx.Run.ID)
		if err != nil || isOpen {
			return false, err
		}
	}
	reconciler, ok := step.(ApprovalGateReconciler)
	if !ok {
		return false, nil
	}
	if step.Name() == types.StepCI && sctx != nil {
		e.mu.Lock()
		if e.ciAdoptionReserved {
			e.mu.Unlock()
			return false, nil
		}
		// Keep classification inside the adoption reservation: a post-CAS
		// recorded head must never authorize the old CI gate to reconcile.
		stored, err := e.db.GetRun(sctx.Run.ID)
		if err != nil || stored == nil {
			e.mu.Unlock()
			return false, fmt.Errorf("cannot read CI ownership; preserving its gate")
		}
		held, err := RetainedCIHead(ctx, stored, sctx.WorkDir)
		e.mu.Unlock()
		if held || err != nil {
			return false, err
		}
	}
	if HasProtectedPathRefusal(findingsJSON) || HasSafetyRefusal(findingsJSON) {
		return false, nil
	}
	timeout := e.gateReconcileTimeout
	if timeout <= 0 {
		timeout = defaultGateReconcileTimeout
	}
	reconcileCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	copyCtx := *sctx
	copyCtx.Ctx = reconcileCtx
	return reconciler.ReconcileApprovalGate(&copyCtx)
}

func IsUserAbort(ctx context.Context) bool {
	cause := context.Cause(ctx)
	return cause != nil && cause.Error() == types.RunCancelReasonAbortedByUser
}

// failRun marks a run as failed and returns the error.
// It accepts an optional context; if the context was cancelled with a cause,
// the cause message is used as the run's error (more informative than "context canceled").
func (e *Executor) failRun(run *db.Run, repo *db.Repo, err error, ctxs ...context.Context) error {
	if errors.Is(err, ErrCIHandbackSuspended) {
		return err
	}
	if errors.Is(err, ErrParkedAtShutdown) {
		return err
	}
	causesHandoff := errors.Is(err, ErrHandoff)
	for _, ctx := range ctxs {
		if cause := context.Cause(ctx); cause != nil {
			if !errors.Is(cause, ErrHandoff) {
				causesHandoff = false
			}
		}
	}
	if causesHandoff {
		return e.completeRunWithStatus(run, repo, types.RunHandedOff)
	}
	errMsg := err.Error()
	for _, ctx := range ctxs {
		if cause := context.Cause(ctx); cause != nil && cause != context.Canceled {
			errMsg = cause.Error()
			break
		}
	}
	isCIRepairHeld := false
	for _, ctx := range append(ctxs, context.Background()) {
		isCIRepairHeld = e.preserveCIAdoption(run, ctx)
		if IsUserAbort(ctx) {
			break
		}
		if isCIRepairHeld {
			return err
		}
	}
	runStatus := types.RunFailed
	if errMsg == types.RunCancelReasonAbortedByUser || errMsg == types.RunCancelReasonSuperseded {
		runStatus = types.RunCancelled
	}
	terminalHead, verified := e.reconcileTerminalRunHead(run)
	if errMsg == types.RunCancelReasonAbortedByUser {
		if isCIRepairHeld {
			if err := CheckCIRepairCancellation(e.workDir, terminalHead != ""); err != nil {
				return err
			}
		}
		if dbErr := e.db.ClearRunAwaitingAgent(run.ID); dbErr != nil {
			slog.Error("failed to clear cancelled run gate", "run", run.ID, "error", dbErr)
		}
		run.AwaitingAgentSince = nil
	}
	var dbErr error
	switch {
	case verified:
		dbErr = e.db.UpdateRunErrorStatusWithVerifiedHead(run.ID, errMsg, runStatus, terminalHead)
	case terminalHead != "":
		dbErr = e.db.UpdateRunErrorStatusWithHead(run.ID, errMsg, runStatus, terminalHead)
	default:
		dbErr = e.db.UpdateRunErrorStatus(run.ID, errMsg, runStatus)
	}
	if dbErr != nil {
		slog.Error("failed to update run error status", "run", run.ID, "error", dbErr)
		if isCIRepairHeld {
			// The anchored repair stays running in its worktree so a repeated
			// abort settles that exact head; nothing may treat it as finished.
			return fmt.Errorf("record cancelled CI repair: %w", dbErr)
		}
	} else if terminalHead != "" {
		run.HeadSHA = terminalHead
	}
	run.Status = runStatus
	run.Error = &errMsg
	e.emitRunEvent(ipc.EventRunCompleted, run, repo)
	return err
}

func (e *Executor) completeRun(run *db.Run, repo *db.Repo) error {
	status, err := e.terminalRunStatus(run)
	if err != nil {
		return err
	}
	return e.completeRunWithStatus(run, repo, status)
}

func (e *Executor) completeRunWithStatus(run *db.Run, repo *db.Repo, status types.RunStatus) error {
	var err error
	terminalHead, verified := e.reconcileTerminalRunHead(run)
	switch {
	case verified:
		err = e.db.UpdateRunStatusWithVerifiedHead(run.ID, status, terminalHead)
	case terminalHead != "":
		err = e.db.UpdateRunStatusWithHead(run.ID, status, terminalHead)
	default:
		err = e.db.UpdateRunStatus(run.ID, status)
	}
	if err != nil {
		return err
	}
	if terminalHead != "" {
		run.HeadSHA = terminalHead
	}
	run.Status = status
	e.emitRunEvent(ipc.EventRunCompleted, run, repo)
	return nil
}

// terminalRunStatus decides which success status a finished run records.
//
// A run whose CI step took the opt-in release path (ci.release_after_checks_pass)
// did not merely complete: it reached its validation verdict and deliberately
// stopped observing the PR, so it records checks_passed. That keeps the outcome
// honest - a caller can tell "checks passed, waiting on a human merge decision"
// apart from a run that ended because the PR merged or closed - and keeps it
// stable, because the merge decision was never this run's to observe.
//
// The verdict is read from the durable marker the release path stamps when it
// completes the CI step, not inferred from readiness. A run that only monitored
// the PR also records readiness, and can end with an open PR after a timeout
// gate is approved, so readiness alone would claim the opt-in verdict for a run
// whose default behaviour never changed.
func (e *Executor) terminalRunStatus(run *db.Run) (types.RunStatus, error) {
	if run == nil {
		return "", fmt.Errorf("cannot complete a nil run")
	}
	recorded, err := e.db.GetRun(run.ID)
	if err != nil {
		return "", fmt.Errorf("read run before recording terminal status: %w", err)
	}
	if recorded == nil {
		return "", fmt.Errorf("cannot complete missing run %s", run.ID)
	}
	if recorded.CIReleasedAt == nil {
		return types.RunCompleted, nil
	}
	prState := ""
	if recorded.PRState != nil {
		prState = strings.ToLower(strings.TrimSpace(*recorded.PRState))
	}
	if prState != "open" {
		return types.RunCompleted, nil
	}
	steps, err := e.db.GetStepsByRun(recorded.ID)
	if err != nil {
		return "", fmt.Errorf("read steps before recording terminal status: %w", err)
	}
	for _, step := range steps {
		if step.StepName != types.StepCI {
			continue
		}
		if step.Status == types.StepStatusCompleted {
			return types.RunChecksPassed, nil
		}
	}
	return types.RunCompleted, nil
}

// terminalHeadObservationTimeout bounds terminalization's read of the managed
// worktree. A loaded host can exceed it; the head then stays unverified and
// custody recovery observes the retained worktree itself (issue #364).
var terminalHeadObservationTimeout = 5 * time.Second

func (e *Executor) reconcileTerminalRunHead(run *db.Run) (string, bool) {
	if run == nil || strings.TrimSpace(e.workDir) == "" {
		return "", false
	}
	recordedRun, err := e.db.GetRun(run.ID)
	if err != nil || recordedRun == nil {
		slog.Warn("failed to load run head before terminalization", "run", run.ID, "error", err)
		return "", false
	}
	recorded := strings.TrimSpace(recordedRun.HeadSHA)
	if recorded == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalHeadObservationTimeout)
	defer cancel()
	observed, err := git.HeadSHA(ctx, e.workDir)
	if err != nil {
		slog.Warn("failed to resolve worktree head before terminalization", "run", run.ID, "error", err)
		return "", false
	}
	observed = strings.TrimSpace(observed)
	if observed == "" {
		return "", false
	}
	if observed != recorded {
		if _, err := git.Run(ctx, e.workDir, "merge-base", "--is-ancestor", recorded, observed); err != nil {
			slog.Warn("worktree head is not a verified descendant before terminalization", "run", run.ID, "error", err)
			return "", false
		}
	}
	// The anchored head is returned for the caller's terminal write to record,
	// verified or not. Writing it here first left a run that never settled
	// recorded at a head it never validated, which reads as no retained CI
	// repair after a restart.
	if !e.preserveUnpublishedTerminalHead(ctx, recordedRun, observed) {
		return "", false
	}
	isDirty, statusErr := git.HasUncommittedChangesIncludingHidden(ctx, e.workDir)
	sourceState := "clean:" + observed
	if statusErr != nil {
		sourceState = "unreadable"
	} else if isDirty {
		sourceState = "dirty:" + observed
	}
	if err := e.db.RecordTerminalSourceState(run.ID, sourceState); err != nil {
		slog.Warn("failed to record source before terminalization", "run", run.ID, "error", err)
		return observed, false
	}
	if statusErr != nil || isDirty {
		slog.Warn("managed worktree still holds dirty or unreadable source before terminalization", "run", run.ID, "error", statusErr)
		return observed, false
	}
	return observed, true
}

func (e *Executor) preserveUnpublishedTerminalHead(ctx context.Context, run *db.Run, head string) bool {
	if run == nil || head == "" {
		return false
	}
	published, submitted := "", ""
	if run.LastPushedSHA != nil {
		published = *run.LastPushedSHA
	}
	if published == "" {
		custodySubmitted, err := e.db.CustodySubmittedHead(run)
		if err != nil {
			slog.Warn("failed to read custody before anchoring terminal head", "run", run.ID, "error", err)
			return false
		}
		if custodySubmitted != nil {
			published, submitted = *custodySubmitted, *custodySubmitted
		}
	}
	if head == published {
		return true
	}
	if err := custody.PreserveRecoveryHead(ctx, e.workDir, run.ID, head); err != nil {
		slog.Warn("failed to anchor unpublished terminal head", "run", run.ID, "head", head, "error", err)
		return false
	}
	// The private mirror still holds the submitted head a Rebase rewrote; the
	// head is preserved either way, so a missing submitted anchor only leaves
	// a later publication refused as before (issue #475).
	if err := custody.PreserveRewrittenSubmittedHead(ctx, e.workDir, run.ID, submitted, head); err != nil {
		slog.Warn("failed to anchor rewritten submitted head", "run", run.ID, "submitted", submitted, "error", err)
	}
	return true
}

// --- event helpers ---

func (e *Executor) emitRunEvent(eventType ipc.EventType, run *db.Run, repo *db.Repo) {
	status := string(run.Status)
	event := ipc.Event{
		Type:   eventType,
		RunID:  run.ID,
		RepoID: repo.ID,
		Status: &status,
		Branch: &run.Branch,
		Error:  run.Error,
		PRURL:  run.PRURL,
	}
	// A successful terminal run may have a Test exception or CI approval override; the TUI
	// banner reads the reason off the delta (like PRURL) so it never needs a
	// snapshot to distinguish it from a genuinely green run. Derived from step
	// rows so both ActionApprove sites (live wait and Resume) are covered.
	// Gated on the terminal success statuses, not the event type: errorRun emits
	// the same event for failed/cancelled runs, whose banner never reads it.
	if run.Status == types.RunCompleted || run.Status == types.RunChecksPassed || run.Status == types.RunHandedOff {
		if steps, err := e.db.GetStepsByRun(run.ID); err == nil {
			ciReason, testReason := completionOverrideReasons(steps)
			if ciReason != "" {
				event.CIOverrideReason = &ciReason
			}
			if testReason != "" {
				event.TestOverrideReason = &testReason
			}
		}
	}
	e.onEvent(event)
}

// completionOverrideReasons derives the run-level CI override and Test
// exception reasons from one read of the step rows, the same way
// daemon.runToInfo does.
func completionOverrideReasons(steps []*db.StepResult) (ciReason, testReason string) {
	for _, s := range steps {
		if ciReason == "" && s.StepName == types.StepCI && s.OverrideReason != nil && *s.OverrideReason != "" {
			ciReason = *s.OverrideReason
		}
		if reason := s.TestOverrideReason(); reason != "" {
			testReason = reason
		}
	}
	return ciReason, testReason
}

func (e *Executor) emitCIReadinessEvent(run *db.Run, repo *db.Repo, ready, declaredNoCI bool) {
	declaredNoCI = ready && declaredNoCI
	e.onEvent(ipc.Event{
		Type:        ipc.EventCIReadinessChanged,
		RunID:       run.ID,
		RepoID:      repo.ID,
		CIReady:     &ready,
		CIReadyNoCI: &declaredNoCI,
	})
}

func (e *Executor) emitStepEvent(eventType ipc.EventType, run *db.Run, repo *db.Repo, stepName types.StepName, status string) {
	e.emitStepEventWithFindings(eventType, run, repo, stepName, status, "")
}

func (e *Executor) emitStepEventWithFindings(eventType ipc.EventType, run *db.Run, repo *db.Repo, stepName types.StepName, status string, findings string) {
	e.emitStepEventWithFindingsAndError(eventType, run, repo, stepName, status, findings, "", nil)
}

func (e *Executor) emitStepEventWithFindingsAndError(eventType ipc.EventType, run *db.Run, repo *db.Repo, stepName types.StepName, status string, findings string, errMsg string, durationMS *int64) {
	event := ipc.Event{
		Type:       eventType,
		RunID:      run.ID,
		RepoID:     repo.ID,
		StepName:   &stepName,
		Status:     &status,
		DurationMS: durationMS,
	}
	// The combined housekeeping invocation is recorded under Document because
	// that is where it executes. Carry its broader scope on completion so an
	// attached TUI does not temporarily present the shared wall time as
	// documentation-only work while waiting for another snapshot.
	if stepName == types.StepDocument {
		if combined, err := e.db.HasAgentInvocationPurpose(run.ID, string(stepName), "housekeeping"); err == nil && combined {
			event.WorkScope = ipc.WorkScopeDocumentLintHousekeeping
		}
	}
	stats := e.findingStatsForStep(run.ID, stepName)
	if stats.ReportedFindings > 0 || stats.FixedFindings > 0 {
		reported := stats.ReportedFindings
		fixed := stats.FixedFindings
		event.ReportedFindings = &reported
		event.FixedFindings = &fixed
	}
	if errMsg != "" {
		event.Error = &errMsg
	}
	if findings != "" {
		event.Findings = &findings
	}
	e.onEvent(event)
	if !shouldTrackStepTelemetry(eventType, status) {
		return
	}

	fields := telemetry.Fields{
		"event":  string(eventType),
		"step":   telemetry.StepName(stepName),
		"status": status,
	}
	if agentName := e.telemetryAgentName(); agentName != "" {
		fields["agent"] = agentName
	}
	if durationMS != nil {
		fields["duration_ms"] = *durationMS
	}
	if findings != "" {
		fields["findings_count"] = findingsCount(findings)
	}
	telemetry.Track("step", fields)
}

func (e *Executor) findingStatsForStep(runID string, stepName types.StepName) db.StepStats {
	steps, err := e.db.GetStepsByRun(runID)
	if err != nil {
		return db.StepStats{StepName: stepName}
	}
	for _, step := range steps {
		if step.StepName != stepName {
			continue
		}
		stats, err := e.db.StepFindingStats(step)
		if err != nil {
			return db.StepStats{StepName: stepName}
		}
		return stats
	}
	return db.StepStats{StepName: stepName}
}

func shouldTrackStepTelemetry(eventType ipc.EventType, status string) bool {
	if eventType != ipc.EventStepCompleted {
		return false
	}
	switch types.StepStatus(status) {
	case types.StepStatusAwaitingApproval, types.StepStatusFixReview, types.StepStatusFailed:
		return true
	default:
		return false
	}
}

func (e *Executor) emitLogChunk(run *db.Run, repo *db.Repo, stepName types.StepName, content string) {
	for {
		end := min(len(content), 32*1024)
		if end < len(content) {
			for end > 0 && !utf8.RuneStart(content[end]) {
				end--
			}
			if end == 0 {
				end = 32 * 1024
			}
		}
		chunk := content[:end]
		e.onEvent(ipc.Event{
			Type:     ipc.EventLogChunk,
			RunID:    run.ID,
			RepoID:   repo.ID,
			StepName: &stepName,
			Content:  &chunk,
		})
		if end == len(content) {
			break
		}
		content = content[end:]
	}
}

func (e *Executor) telemetryAgentName() string {
	if e.config == nil || e.config.Agent == "" {
		return ""
	}
	return string(e.config.Agent)
}

func (e *Executor) fixTelemetryFields(source string, stepName types.StepName, selectedCount int, attempt int) telemetry.Fields {
	fields := telemetry.Fields{
		"source":                  source,
		"step":                    telemetry.StepName(stepName),
		"selected_findings_count": selectedCount,
	}
	if agentName := e.telemetryAgentName(); agentName != "" {
		fields["agent"] = agentName
	}
	if attempt > 0 {
		fields["attempt"] = attempt
	}
	return fields
}

func findingsCount(raw string) int {
	findings, err := types.ParseFindingsJSON(raw)
	if err != nil {
		return 0
	}
	return len(findings.Items)
}

func selectedFindingCount(raw string, ids []string) int {
	if len(ids) > 0 {
		return len(ids)
	}
	return findingsCount(raw)
}

// ReviewConversationDir is where a run's review conversation files live, or
// empty when this run has no conversation at all.
//
// The executor is the single owner of that answer, for the same reason it owns
// runEvidenceDir: the path depends on the run's EFFECTIVE config
// (review.conversation and test.evidence.local_root), which only the executor
// holds. ReviewConversationAnswerDir below builds on it, and tests in other
// packages resolve a run's conversation through it, rather than re-deriving it
// from global config and drifting from where the reviewer was actually told to
// write, or from whether it was told at all. The daemon's answer handler asks
// ReviewConversationAnswerDir instead, because an answer may also be accepted
// for a conversation already on disk.
func (e *Executor) ReviewConversationDir(runID string) string {
	if !e.ReviewConversationEnabled() {
		return ""
	}
	return reviewqa.Dir(e.runEvidenceDir(runID))
}

// ReviewConversationEnabled reports whether this run's effective config turns
// the review conversation on. The daemon's answer handler asks so it can
// refuse an answer by naming the setting that would accept one, rather than
// reporting a missing directory.
func (e *Executor) ReviewConversationEnabled() bool {
	return e.config != nil && e.config.Review.Conversation
}

// answerRoundCarriedFindings is the outstanding set a finalize turn must
// re-adjudicate, and empty on every other round type.
//
// The reviewer's own question rows are dropped: the carried set is taken before
// the next round's dropReviewQuestionFindingsJSON runs, so it always still
// carries the question-<id> row whose emission is why the gate parked. Asked to
// re-adjudicate one, a turn that complies echoes it back through a findings
// schema with no category field, so the echo is uncategorised, survives every
// later drop, re-parks the gate as an ordinary ask-user warning, and instructs
// an answer that only ever records a duplicate. A question is re-emitted from
// the live conversation by every review turn and is resolved by its answer, so
// nothing is lost by keeping it out of the prompt.
func answerRoundCarriedFindings(answering bool, outstanding string) string {
	if !answering {
		return ""
	}
	return dropReviewQuestionFindingsJSON(outstanding)
}

// ReviewConversationAnswerDir is where an answer for this run may be appended,
// or empty when no answer may be.
//
// It is the executor-side half of steps.reviewConversationReadDir and must stay
// in step with it: one flag was answering two questions, and keying the answer
// path on "may the reviewer ASK" is what stranded a parked run's questions when
// review.conversation was turned off - or when a trusted-config fetch failed,
// which recovery resolves the same way - between the ask and the answer.
//
// Opening this alone is not enough and was tried once: the review step also has
// to READ the conversation, or the answer lands on disk, the gate is released,
// and the finalize turn runs a plain review that never sees it while the CLI
// reports the reviewer resumed. Both sides key on the file for that reason.
//
// The off-state guarantee is untouched: a repository that never enabled the
// conversation has no questions file, so this returns "" and the answer is
// refused by naming the setting exactly as before.
func (e *Executor) ReviewConversationAnswerDir(runID string) string {
	if e.ReviewConversationEnabled() {
		return e.ReviewConversationDir(runID)
	}
	dir := reviewqa.Dir(e.runEvidenceDir(runID))
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, reviewqa.QuestionsFile)); err != nil {
		return ""
	}
	return dir
}

func normalizeFixSelection(gate string, response approvalResponse, review bool) (selected, merged, outstanding, persisted string) {
	selected = filterFindingsJSON(gate, response.findingIDs)
	// User-added findings are merged against the selection for their content but
	// allocated against the COMPLETE gate for their identity, on every step:
	// an added finding must never take an ID that belongs to a gate finding
	// this response declined, or the record and the echo would claim a fix for
	// a concern the operator did not choose and the decline would be dropped.
	merged = mergeUserOverridesJSON(selected, response.instructions, response.driverInstructions, resolveAddedFindingIDs(response.addedFindings, gate))
	outstanding, persisted = gate, merged
	if review {
		outstanding = mergeOutstandingFindingsJSON(gate, merged, nil)
		persisted = remapFindingIDsJSON(outstanding, merged)
	}
	return
}
