package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/authoredvalidation"
	"github.com/kunchenguid/no-mistakes/internal/branchsync"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/custody"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/forgecontext"
	"github.com/kunchenguid/no-mistakes/internal/gate"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps"
	"github.com/kunchenguid/no-mistakes/internal/realpath"
	"github.com/kunchenguid/no-mistakes/internal/safeurl"
	"github.com/kunchenguid/no-mistakes/internal/scm"
	"github.com/kunchenguid/no-mistakes/internal/scm/github"
	"github.com/kunchenguid/no-mistakes/internal/types"
	"github.com/kunchenguid/no-mistakes/internal/verificationplan"
	"github.com/kunchenguid/no-mistakes/internal/winproc"
)

var authoredPRCommandOutput = (*exec.Cmd).Output

// authoredGateOriginURLs and authoredRegisteredSourceURL read the two URLs that
// bind an admission's trusted source. They are variables so a test can fail
// either read.
var authoredGateOriginURLs = git.GetConfiguredRemoteURLs

var authoredRegisteredSourceURL = func(ctx context.Context, workingPath, upstreamURL string) (string, error) {
	return git.Run(ctx, workingPath, "ls-remote", "--get-url", upstreamURL)
}

// authoredStageTimeout bounds each stage of an authored admission, the wait for
// the branch lock and the run manager included. Each stage has its own budget
// because on a daemon serving several runs every git call it starts is slower,
// and one deadline for the whole admission was spent before its last stages
// ran (#509). It is a variable so a test can spend it without waiting minutes.
var authoredStageTimeout = 2 * time.Minute

func (m *RunManager) validateAuthored(ctx context.Context, params ipc.ValidateAuthoredParams, operator int) (*ipc.ValidateAuthoredResult, error) {
	request := params.Request
	if len(request.SourceAnchors) == 0 {
		request.SourceAnchors = nil
	}
	if operator <= 0 {
		return nil, fmt.Errorf("authored admission requires an authenticated local operator")
	}
	if err := request.Validate(); err != nil {
		return nil, err
	}
	// The caller's deadline bounds the admission as a whole, and
	// authoredStageTimeout bounds each stage. Each stage is named as it starts,
	// so an admission that runs out of time reports where the time went instead
	// of naming whichever call happened to check the deadline next.
	admissionCtx, cancelAdmission := admissionContext(git.WithRepositoryObjects(ctx))
	defer cancelAdmission()
	endUnderWay := m.underWay.begin(authoredUnderWayKey(request.PredecessorID))
	admissionStart := time.Now()
	var stageNames []string
	var stageStarts []time.Time
	cancelStage := context.CancelFunc(func() {})
	defer func() { cancelStage() }()
	// enterStage replaces ctx with the new stage's own bounded context, so every
	// call after it, in this function and in the closure below, runs under the
	// budget of the stage it belongs to.
	enterStage := func(name string) {
		cancelStage()
		stageNames = append(stageNames, name)
		stageStarts = append(stageStarts, time.Now())
		ctx, cancelStage = context.WithTimeout(admissionCtx, authoredStageTimeout)
	}
	stageTimes := func() string {
		now := time.Now()
		times := make([]string, len(stageNames))
		for index, name := range stageNames {
			end := now
			if index+1 < len(stageStarts) {
				end = stageStarts[index+1]
			}
			times[index] = name + " " + end.Sub(stageStarts[index]).Round(time.Millisecond).String()
		}
		return strings.Join(times, ", ")
	}
	// stageFailure names a failed call with its stage and how long that stage
	// had run, so the refusal reports the call itself rather than a conclusion
	// drawn from its failure (#509).
	stageFailure := func(call string, err error) error {
		last := len(stageNames) - 1
		return fmt.Errorf("could not %s while %s (%s into that stage): %w", call, stageNames[last], time.Since(stageStarts[last]).Round(time.Millisecond), err)
	}
	enterStage("waiting for the branch lock and the run manager")
	var result *ipc.ValidateAuthoredResult
	_, err := m.withBranchLockContext(ctx, request.RepoID, request.Branch, func() (_ string, err error) {
		defer endUnderWay()
		enterStage("reading the predecessor")
		if m.shuttingDown.Load() {
			return "", fmt.Errorf("daemon is shutting down")
		}
		snapshot, err := m.db.ReadTerminalSnapshot(request.PredecessorID)
		if err != nil {
			return "", fmt.Errorf("read terminal predecessor: %w", err)
		}
		if err := snapshot.ValidateAuthoredRequest(request); err != nil {
			return "", err
		}
		repo, err := m.db.GetRepo(snapshot.Run.RepoID)
		if err != nil {
			return "", err
		}
		if repo == nil {
			return "", fmt.Errorf("predecessor repository is no longer registered")
		}
		event, err := m.db.GetValidationAdmission(snapshot.Run.ID)
		if err != nil {
			return "", err
		}
		isNewAdmission := event == nil
		var acceptedRequest *authoredvalidation.Request
		if !isNewAdmission {
			if !reflect.DeepEqual(event.Request, request) {
				return "", fmt.Errorf("predecessor already has a different authored candidate, controller policy assertion or launch binding")
			}
			acceptedRequest = &event.Request
		}
		enterStage("proving the caller's checkout")
		if err := proveAuthoredCheckout(ctx, params.CallerDir, &request, repo); err != nil {
			return "", err
		}
		enterStage("reading the recovery anchors")
		gateDir := m.paths.RepoDir(repo.ID)
		anchors, err := branchsync.TerminalValidationAnchorsWithAttestation(ctx, m.db, gateDir, request.CallerDir, snapshot.Run.ID, request.MissingAnchorAttestation, acceptedRequest)
		if err != nil {
			return "", err
		}
		if isNewAdmission && request.TerminalGeneration != "" && !maps.Equal(anchors, request.SourceAnchors) {
			return "", fmt.Errorf("terminal recovery anchors changed; inspect and bind every known anchor")
		}
		enterStage("checking for competing runs")
		if err := lockContext(ctx, &m.mu); err != nil {
			return "", err
		}
		isPredecessorScheduled := m.runScheduledLocked(snapshot.Run.ID)
		m.mu.Unlock()
		if isPredecessorScheduled || !snapshot.Run.Status.Terminal() || snapshot.Run.PushActive {
			return "", fmt.Errorf("predecessor must be terminal with no executor or publisher; it will never be restarted")
		}
		for _, step := range snapshot.Steps {
			if step.AgentPID != nil && *step.AgentPID != 0 {
				isRunning, err := processRunning(*step.AgentPID)
				if err != nil || isRunning {
					return "", fmt.Errorf("predecessor agent %d is still running or cannot be inspected", *step.AgentPID)
				}
			}
		}
		runs, err := m.db.GetRunsByRepo(repo.ID)
		if err != nil {
			return "", err
		}
		if err := lockContext(ctx, &m.mu); err != nil {
			return "", err
		}
		isBranchOwned := false
		for _, run := range runs {
			if run.Branch != request.Branch || run.ID == snapshot.Run.ID || event != nil && run.ID == event.ChildID {
				continue
			}
			if !run.Status.Terminal() || run.ID > snapshot.Run.ID || m.runScheduledLocked(run.ID) {
				isBranchOwned = true
				break
			}
		}
		m.mu.Unlock()
		if isBranchOwned {
			return "", fmt.Errorf("a newer or active run owns this branch; authored admission cannot replace it")
		}
		if event != nil {
			child, err := m.db.GetRun(event.ChildID)
			if err != nil || child == nil {
				return "", fmt.Errorf("accepted authored child is unavailable")
			}
			family, err := m.db.ValidationFamily(child.ID)
			if err != nil {
				return "", err
			}
			if family == nil || family.HasChildRepairs {
				return "", fmt.Errorf("validation-only child has conflicting repair history")
			}
			receipt, err := receiptForRun(child, false)
			if err != nil {
				return "", err
			}
			result = &ipc.ValidateAuthoredResult{Receipt: receipt, Family: family}
			// A scheduled child stays pending until its executor starts, so a
			// child that holds a slot or is queued for one is already owned and
			// a replay only observes.
			if err := lockContext(ctx, &m.mu); err != nil {
				return "", err
			}
			isChildScheduled := m.runScheduledLocked(child.ID)
			m.mu.Unlock()
			if child.Status != types.RunPending || isChildScheduled {
				return child.ID, nil
			}
			if err := m.db.ValidatePendingAdmission(event); err != nil {
				return "", err
			}
		}
		if m.restartPending() {
			return "", errRestartPending
		}
		global, err := config.LoadGlobal(m.paths.ConfigFile())
		if err != nil {
			return "", err
		}
		layout, err := validatedWorktreeLayout(m.db, m.paths, global)
		if err != nil {
			return "", err
		}
		enterStage("checking the gate branch")
		if symbolic, err := git.Run(ctx, gateDir, "symbolic-ref", "-q", "refs/heads/"+request.Branch); err == nil && symbolic != "" {
			return "", fmt.Errorf("gate branch is symbolic")
		}
		gateHead, err := git.Run(ctx, gateDir, "rev-parse", "refs/heads/"+request.Branch+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("read existing gate branch: %w", err)
		}
		if _, err := m.db.ValidationFamily(snapshot.Run.ID); err != nil {
			return "", err
		}
		if err := m.proveAuthoredGateLineage(ctx, snapshot, gateDir, gateHead); err != nil {
			return "", err
		}
		enterStage("importing the authored commit")
		// Import only the exact object, without changing a branch, tracking ref or FETCH_HEAD.
		if _, err := git.RunBare(ctx, gateDir, "fetch", "--no-tags", "--no-write-fetch-head", "--refmap=", request.CallerDir, request.CandidateSHA); err != nil {
			return "", fmt.Errorf("read exact authored commit from caller: %w", err)
		}
		candidateConfig := &config.RepoConfig{}
		entry, err := git.Run(ctx, gateDir, "ls-tree", request.CandidateSHA, "--", ".no-mistakes.yaml")
		if err != nil {
			return "", err
		}
		if entry != "" {
			content, err := git.ShowFile(ctx, gateDir, request.CandidateSHA, ".no-mistakes.yaml")
			if err != nil {
				return "", err
			}
			candidateConfig, err = config.LoadRepoFromBytes([]byte(content))
			if err != nil {
				return "", err
			}
		}
		// Like an ordinary launch, publish to the registration verified against the
		// working clone, so the child binds the target a later admission proves.
		enterStage("refreshing the registered repository URLs")
		if refreshed, _, refreshErr := gate.RefreshRepoURLs(ctx, m.db, repo); refreshErr != nil {
			slog.Warn("repository URL refresh skipped; continuing with existing registration", "repo_id", repo.ID, "reason", gate.ReasonForRefreshFailure(refreshErr))
		} else {
			repo = refreshed
		}
		// Init records the gate's origin as the clone resolves it through
		// url.*.insteadOf, while the registry keeps the clone's literal origin.
		enterStage("fetching the trusted default branch")
		sourceURLs, err := authoredGateOriginURLs(ctx, gateDir, "origin")
		if err != nil {
			return "", stageFailure("read the gate's origin URL", err)
		}
		if len(sourceURLs) != 1 {
			return "", fmt.Errorf("trusted source repository differs from the registered repository")
		}
		registeredSource, err := authoredRegisteredSourceURL(ctx, repo.WorkingPath, repo.UpstreamURL)
		if err != nil {
			return "", stageFailure("resolve the registered repository URL", err)
		}
		if safeurl.Redact(sourceURLs[0]) != repo.UpstreamURL && safeurl.Redact(sourceURLs[0]) != safeurl.Redact(registeredSource) {
			return "", fmt.Errorf("trusted source repository differs from the registered repository")
		}
		trustedRef := git.PrivateRef("refs/no-mistakes/authored-trusted")
		defer func() {
			cleanupContext, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cleanupCancel()
			_, _ = git.Run(cleanupContext, gateDir, "update-ref", "--no-deref", "-d", trustedRef)
		}()
		if err := git.FetchRemoteBranchToPrivateRef(ctx, gateDir, sourceURLs[0], repo.DefaultBranch, trustedRef); err != nil {
			return "", fmt.Errorf("fetch bound trusted source: %w", err)
		}
		trustedSHA, err := git.ResolveRef(ctx, gateDir, trustedRef)
		if err != nil {
			return "", err
		}
		pin := snapshot.Run.PiProfile
		storedQuota := snapshot.Run.QuotaRouting
		if request.NamesNewSelection() {
			pin, storedQuota = nil, ""
		}
		enterStage("loading the run configuration and preparing the launch")
		cfg, _, _, err := m.loadRunConfig(ctx, repo, global, candidateConfig, gateDir, trustedSHA, "", request.Branch, pin)
		if err != nil {
			return "", err
		}
		cfg.AutoFix, cfg.SideBySide = config.AutoFix{}, false
		if err := applyLaunchSelection(cfg, request.LaunchAssertion); err != nil {
			return "", err
		}
		roles, proof, err := prepareLaunchAssertion(ctx, request.LaunchAssertion, cfg, exec.LookPath)
		if err != nil {
			return "", err
		}
		executionSteps := steps.WithCustomGates(m.steps(), cfg.Gates)
		stepNames := make([]types.StepName, len(executionSteps))
		for index, step := range executionSteps {
			stepNames[index] = step.Name()
		}
		gates, err := config.MarshalGates(cfg.Gates)
		if err != nil {
			return "", err
		}
		enterStage("proving the publication")
		forge, err := forgecontext.Resolve(ctx, cfg.ForgeProfiles, repo.UpstreamURL, repo.ForkURL)
		if err != nil {
			return "", err
		}
		inheritedHead, err := m.db.InheritedPRLineageHead(&snapshot.Run)
		if err != nil {
			return "", err
		}
		if err := proveAuthoredPublication(ctx, &snapshot.Run, inheritedHead, repo, request.CallerDir, cfg, forge); err != nil {
			return "", err
		}
		quotaRecord, err := replayQuotaRouting(cfg, storedQuota)
		if err != nil {
			return "", err
		}
		// Agent construction holds fail-closed launch checks, so it comes before
		// acceptance and a refused launch records nothing. A new child has no
		// directory yet, so its agent is steered to the root it will go under.
		enterStage("constructing the agent")
		var evidenceRoot string
		if event != nil {
			evidenceRoot = pipelineEvidenceRoot(m.paths, cfg, &event.InitialChild)
		} else if evidenceRoot, err = m.newRunEvidenceRoot(global); err != nil {
			return "", err
		}
		environment := git.RepositoryObjectsOverlay(runEnvironment(forge, &snapshot.Run))
		ag, _, err := newResolvedPipelineAgent(ctx, cfg, roles, evidenceRoot, environment, quotaRecord)
		if err != nil {
			return "", err
		}
		isScheduled := false
		defer func() {
			if !isScheduled {
				_ = ag.Close()
			}
		}()
		admissionID := request.Digest()
		if event != nil {
			if event.Gates != gates || !reflect.DeepEqual(event.Steps, stepNames) || !samePath(event.WorktreeRoot, filepath.Dir(layout.Dir(repo.ID, repo.WorkingPath, event.ChildID))) {
				return "", fmt.Errorf("accepted authored stage sequence or worktree placement changed")
			}
			admissionID = event.ID
		}
		enterStage("preserving the candidate anchor")
		if err := preserveAuthoredCandidateAnchor(ctx, gateDir, admissionID, request.CandidateSHA); err != nil {
			return "", err
		}
		enterStage("confirming the caller's checkout")
		if err := proveAuthoredCheckout(ctx, params.CallerDir, &request, repo); err != nil {
			return "", err
		}
		enterStage("confirming the gate branch")
		confirmedGateHead, err := git.Run(ctx, gateDir, "rev-parse", "refs/heads/"+request.Branch+"^{commit}")
		if err != nil || confirmedGateHead != gateHead {
			return "", fmt.Errorf("gate branch changed during authored admission")
		}
		if err := m.proveAuthoredGateLineage(ctx, snapshot, gateDir, gateHead); err != nil {
			return "", err
		}
		enterStage("confirming the publication")
		if err := proveAuthoredPublication(ctx, &snapshot.Run, inheritedHead, repo, request.CallerDir, cfg, forge); err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		enterStage("confirming the recovery anchors")
		confirmedAnchors, err := branchsync.TerminalValidationAnchorsWithAttestation(ctx, m.db, gateDir, request.CallerDir, snapshot.Run.ID, request.MissingAnchorAttestation, acceptedRequest)
		if err != nil || !maps.Equal(anchors, confirmedAnchors) {
			return "", fmt.Errorf("terminal recovery anchors changed before acceptance: %v", err)
		}
		// A new admission's last point to stop with nothing recorded: past it the
		// accepted child is what a repeated request observes.
		if event == nil && ipc.ClientGone(ctx) {
			return "", errAdmissionClientGone
		}
		enterStage("accepting the admission and preparing its worktree")
		if event == nil {
			var plan *verificationplan.Snapshot
			if snapshot.Run.VerificationPlan != nil {
				if _, err := snapshot.Run.VerificationPlan.Read(); err != nil {
					return "", err
				}
				plan, err = verificationplan.Capture(m.paths.RunInputsDir(), snapshot.Run.VerificationPlan.Path, repo.ID, request.Branch, request.CandidateSHA)
				if err != nil {
					return "", err
				}
			}
			worktreeRoot := filepath.Dir(layout.Dir(repo.ID, repo.WorkingPath, "pending"))
			event, _, err = m.db.AcceptValidationAdmission(ctx, db.ValidationAdmission{Request: request, Snapshot: *snapshot, AssertionProof: proof, WorktreeRoot: worktreeRoot, EvidenceRoot: evidenceRoot, Plan: plan, Gates: gates, Steps: stepNames, Operator: strconv.Itoa(operator)})
			if err != nil {
				return "", err
			}
		}
		// From here the child is accepted and unscheduled: a setup failure, such
		// as a worktree that cannot be created, fails it rather than leaving a
		// pending run that never starts and holds the branch (#250).
		defer func() {
			if err != nil && !isScheduled {
				err = m.failUnstartedAuthoredChild(event.ChildID, err)
			}
		}()
		child, err := m.db.GetRun(event.ChildID)
		if err != nil || child == nil || child.WorktreeDir == nil {
			return "", fmt.Errorf("accepted authored child has no registered worktree")
		}
		if err := m.db.ValidatePendingAdmission(event); err != nil {
			return "", err
		}
		workDir := *child.WorktreeDir
		if _, err := os.Stat(workDir); os.IsNotExist(err) {
			if err := git.WorktreeAdd(ctx, gateDir, workDir, request.CandidateSHA); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", err
		}
		if err := git.CopyLocalUserIdentity(ctx, repo.WorkingPath, workDir); err != nil {
			return "", err
		}
		if err := pipeline.ValidateAuthoredCandidate(ctx, m.db, child, workDir, executionSteps, event); err != nil {
			return "", err
		}
		family, err := m.db.ValidationFamily(child.ID)
		if err != nil {
			return "", err
		}
		receipt, err := receiptForRun(child, isNewAdmission)
		if err != nil {
			return "", err
		}
		result = &ipc.ValidateAuthoredResult{Receipt: receipt, Family: family}
		if ctx.Err() != nil {
			return child.ID, nil
		}
		m.resumeRecoveredRun(recoveredRunPlan{run: child, repo: repo, workDir: workDir, gateDir: gateDir, cfg: cfg, agent: ag, steps: executionSteps, forge: forge, admission: event})
		isScheduled, result.Started = true, true
		return child.ID, nil
	})
	endUnderWay()
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		limit, stage, ranOut := fmt.Sprintf("its %s stage budget", authoredStageTimeout), len(stageStarts)-1, time.Now()
		if deadline, hasDeadline := admissionCtx.Deadline(); hasDeadline && admissionCtx.Err() != nil {
			// A call that swallowed the caller's deadline lets a later stage
			// report it, so the stage it passed in is named instead.
			limit, ranOut = "its caller's deadline", deadline
			for stage > 0 && stageStarts[stage].After(deadline) {
				stage--
			}
		}
		// The deadline alone does not say whether the child was accepted, so the
		// refusal says it, and the caller need not poll status to learn (#563).
		outcome := "no run exists for this admission, and repeating the same admission never creates a second run"
		if event, lookupErr := m.db.GetValidationAdmission(request.PredecessorID); lookupErr != nil {
			outcome = fmt.Sprintf("whether it created a run is unknown: %v", lookupErr)
		} else if event != nil {
			outcome = fmt.Sprintf("its run %s exists", event.ChildID)
		} else if m.underWay.count(authoredUnderWayKey(request.PredecessorID)) > 0 {
			outcome = "no run exists for this admission yet, but another admission of the same predecessor is still under way and may create it"
		}
		return nil, fmt.Errorf("authored admission ran out of %s while %s (%s into that stage, %s into the admission; stages: %s): %w; %s", limit, stageNames[stage], ranOut.Sub(stageStarts[stage]).Round(time.Millisecond), ranOut.Sub(admissionStart).Round(time.Millisecond), stageTimes(), err, outcome)
	}
	if err == nil {
		slog.Info("authored admission", "predecessor_id", request.PredecessorID, "run_id", result.Receipt.RunID, "started", result.Started, "elapsed", time.Since(admissionStart).Round(time.Millisecond), "stages", stageTimes())
	}
	return result, err
}

func preserveAuthoredCandidateAnchor(ctx context.Context, gateDir, admissionID, candidateSHA string) error {
	ref := "refs/no-mistakes/authored-candidate/" + admissionID
	if err := git.ValidateBareRepository(ctx, gateDir); err != nil {
		return fmt.Errorf("validate gate for candidate anchor %s: %w", ref, err)
	}
	commit, err := git.RunBare(ctx, gateDir, "rev-parse", "--verify", candidateSHA+"^{commit}")
	if err != nil {
		return fmt.Errorf("verify candidate commit for anchor %s: %w", ref, err)
	}
	if commit != candidateSHA {
		return fmt.Errorf("candidate for anchor %s is not the exact commit %s", ref, candidateSHA)
	}
	if err := custody.PreserveBareRecoveryAnchor(ctx, gateDir, ref, candidateSHA); err != nil {
		return err
	}
	head, exists, err := git.DirectBareRefTarget(ctx, gateDir, ref)
	if err != nil {
		return fmt.Errorf("read candidate anchor %s: %w", ref, err)
	}
	if !exists || head != candidateSHA {
		return fmt.Errorf("candidate anchor %s does not directly name commit %s", ref, candidateSHA)
	}
	return nil
}

func (m *RunManager) cancelPendingAuthoredChild(ctx context.Context, run *db.Run) error {
	event, err := m.db.ReadPendingValidationAdmission(ctx, run.ID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, authoredStageTimeout)
	defer cancel()
	if err := preserveAuthoredCandidateAnchor(ctx, m.paths.RepoDir(run.RepoID), event.ID, event.Request.CandidateSHA); err != nil {
		return fmt.Errorf("cannot cancel pending authored child without its candidate anchor: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.db.CancelPendingValidationAdmission(ctx, run.ID, func() error {
		if ipc.ClientGone(ctx) {
			return fmt.Errorf("client disconnected before pending authored cancellation committed")
		}
		return nil
	})
}

// failUnstartedAuthoredChild records setupErr on an accepted child that was
// never scheduled and returns the error its admission reports. Only an
// untouched pending child is failed, so the child stays recoverable through
// terminal validation of its unchanged head.
func (m *RunManager) failUnstartedAuthoredChild(childID string, setupErr error) error {
	reason := fmt.Sprintf("authored admission setup failed before the child started: %v", setupErr)
	if err := m.db.FailPendingValidationAdmission(childID, reason); err != nil {
		slog.Warn("authored child left as it was after its setup failed", "run_id", childID, "setup_error", setupErr, "error", err)
		return setupErr
	}
	if child, err := m.db.GetRun(childID); err == nil && child != nil {
		status := string(types.RunFailed)
		m.broadcast(ipc.Event{Type: ipc.EventRunCompleted, RunID: childID, RepoID: child.RepoID, Branch: &child.Branch, Status: &status, Error: &reason, PRURL: child.PRURL})
	}
	m.closeSubscribers(childID)
	return fmt.Errorf("%w; accepted child %s failed before it started, validate its unchanged head with no-mistakes axi validate-terminal", setupErr, childID)
}

func (m *RunManager) proveAuthoredGateLineage(ctx context.Context, snapshot *db.TerminalSnapshot, gateDir, gateHead string) error {
	history, err := m.db.ValidationHistory(snapshot.Run.ID)
	if err != nil {
		return err
	}
	isBoundGateHead := false
	for _, entry := range history {
		historical := entry.Snapshot
		heads := []*string{&historical.Run.HeadSHA, historical.Run.SubmittedHeadSHA, historical.Run.LastPushedSHA}
		if entry.Adoption != nil {
			heads = append(heads, &entry.Adoption.GateHead)
		}
		for _, rounds := range historical.Rounds {
			for _, round := range rounds {
				heads = append(heads, round.StartingHeadSHA, round.ReviewedHeadSHA)
			}
		}
		for _, head := range heads {
			if head != nil && gateHead == *head {
				isBoundGateHead = true
			}
		}
		if adoption := entry.Adoption; adoption != nil {
			if adoption.Successor.HeadSHA != adoption.CandidateSHA || !reflect.DeepEqual(historical.Run.SubmittedHeadSHA, adoption.Successor.SubmittedHeadSHA) {
				return fmt.Errorf("terminal adoption successor source binding changed")
			}
			if adoption.SourceRef != "refs/no-mistakes/terminal-candidate/"+historical.Run.ID {
				return fmt.Errorf("terminal adoption source anchor identity changed")
			}
			anchors := []struct{ ref, head string }{{adoption.SourceRef, adoption.CandidateSHA}}
			if adoption.RecoveryHead != "" {
				anchors = append(anchors, struct{ ref, head string }{custody.RecoveryRef(adoption.Snapshot.Run.ID), adoption.RecoveryHead})
			}
			for _, anchor := range anchors {
				head, exists, err := git.DirectRefTarget(ctx, gateDir, anchor.ref)
				if err != nil || !exists || head != anchor.head {
					return fmt.Errorf("terminal adoption anchor %s changed or is unreadable", anchor.ref)
				}
			}
			tree, err := git.Run(ctx, gateDir, "rev-parse", adoption.CandidateSHA+"^{tree}")
			if err != nil || tree != adoption.CandidateTree {
				return fmt.Errorf("terminal adoption candidate tree changed or is unreadable")
			}
		}
	}
	if !isBoundGateHead {
		return fmt.Errorf("gate branch moved outside the immutable predecessor lineage; reconcile its owner before admission")
	}
	return nil
}

func proveAuthoredCheckout(ctx context.Context, actualDir string, request *authoredvalidation.Request, repo *db.Repo) error {
	if !filepath.IsAbs(actualDir) || !filepath.IsAbs(request.CallerDir) {
		return fmt.Errorf("authored caller must identify an absolute canonical checkout")
	}
	canonical, err := realpath.Resolve(actualDir)
	if err != nil || !samePath(canonical, request.CallerDir) {
		return fmt.Errorf("invoking checkout differs from the declared authored source")
	}
	if filepath.Clean(request.CallerDir) != canonical {
		return fmt.Errorf("declared caller_dir must be the canonical authored checkout path")
	}
	top, err := git.Run(ctx, canonical, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	top, err = realpath.Resolve(top)
	if err != nil || !samePath(top, canonical) {
		return fmt.Errorf("authored caller must be its canonical repository root")
	}
	common, err := git.Run(ctx, canonical, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	registered, err := git.Run(ctx, repo.WorkingPath, "rev-parse", "--git-common-dir")
	if err != nil {
		return err
	}
	common, err = realpath.Resolve(resolveGitPath(canonical, common))
	if err != nil {
		return err
	}
	registered, err = realpath.Resolve(resolveGitPath(repo.WorkingPath, registered))
	if err != nil || !samePath(common, registered) {
		return fmt.Errorf("authored checkout does not belong to the registered repository")
	}
	branch, err := git.CurrentBranch(ctx, canonical)
	if err != nil || branch != request.Branch {
		return fmt.Errorf("authored checkout branch changed or is detached")
	}
	head, err := git.HeadSHA(ctx, canonical)
	if err != nil || head != request.CandidateSHA {
		return fmt.Errorf("authored checkout HEAD differs from the declared exact commit")
	}
	tree, err := git.Run(ctx, canonical, "rev-parse", "HEAD^{tree}")
	if err != nil || tree != request.CandidateTree {
		return fmt.Errorf("authored checkout tree differs from the declared exact tree")
	}
	status, err := git.Run(ctx, canonical, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil || status != "" {
		return fmt.Errorf("authored checkout must be clean, including staged, tracked, untracked and submodule changes")
	}
	return nil
}

// proveAuthoredPublication proves run's publication binding live. inheritedHead
// is db.InheritedPRLineageHead of run: the head its inherited PR must hold, or
// "" when run is not bound to an inherited PR.
func proveAuthoredPublication(ctx context.Context, run *db.Run, inheritedHead string, repo *db.Repo, caller string, cfg *config.Config, forge *forgecontext.Context) error {
	boundHead, isInheritedPR := inheritedHead, inheritedHead != ""
	if run.LastPushedSHA == nil && !isInheritedPR {
		if run.PRURL != nil || run.PushGeneration != nil {
			return fmt.Errorf("terminal publication binding is incomplete")
		}
		return nil
	}
	pushRef := "refs/heads/" + run.Branch
	if !isInheritedPR {
		kind := "upstream"
		if repo.ForkURL != "" {
			kind = "fork"
		}
		if run.PushGeneration == nil || *run.PushGeneration <= 0 || run.PushTargetKind == nil || *run.PushTargetKind != kind || run.PushTargetFingerprint == nil || *run.PushTargetFingerprint != branchsync.TargetFingerprint(repo.PushURL()) || run.PushRef == nil || *run.PushRef != pushRef || run.LastPushedAt == nil || run.PRURL == nil || run.PRState == nil || *run.PRState != "open" {
			return fmt.Errorf("terminal publication repository, target, ref or generation is incomplete or changed")
		}
		boundHead = *run.LastPushedSHA
	}
	ctx = git.WithEnvironment(ctx, forgeEnvironment(forge))
	head, err := git.LsRemote(ctx, caller, repo.PushURL(), pushRef)
	if err == nil && head != boundHead && isInheritedPR {
		return inheritedPRHeadDiffers(boundHead, head)
	}
	if err != nil || head != boundHead {
		return fmt.Errorf("bound public head moved or cannot be read")
	}
	if _, err := git.Run(ctx, caller, "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
		return fmt.Errorf("authored candidate must retain the bound published history")
	}
	if scm.DetectProviderStaticContext(ctx, repo.UpstreamURL) != scm.ProviderGitHub {
		return fmt.Errorf("published authored admission requires verifiable GitHub PR identity")
	}
	number, err := scm.ExtractPRNumber(*run.PRURL)
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, "gh", "api", "--hostname", scm.ResolveHost(ctx, repo.UpstreamURL), "repos/"+github.RepoSlug(repo.UpstreamURL)+"/pulls/"+number)
	command.Dir, command.Env = caller, git.RepositoryObjectsEnv(ctx, forgeEnvironment(forge).Apply(nil))
	winproc.Harden(command)
	output, err := authoredPRCommandOutput(command)
	if err != nil {
		return fmt.Errorf("cannot verify the bound terminal PR")
	}
	var pr struct {
		URL   string `json:"html_url"`
		State string `json:"state"`
		Head  struct {
			SHA, Ref string
			Repo     struct {
				FullName string `json:"full_name"`
			}
		}
		Base struct {
			Ref  string
			Repo struct {
				FullName string `json:"full_name"`
			}
		}
	}
	if json.Unmarshal(output, &pr) != nil || pr.URL != *run.PRURL || pr.State != "open" || pr.Head.SHA != head || pr.Head.Ref != run.Branch || !strings.EqualFold(pr.Head.Repo.FullName, github.RepoSlug(repo.PushURL())) || !strings.EqualFold(pr.Base.Repo.FullName, github.RepoSlug(repo.UpstreamURL)) {
		return fmt.Errorf("terminal PR repository, branch, state or public head changed")
	}
	base := strings.TrimSpace(repo.DefaultBranch)
	if cfg.PR.BaseBranch != "" {
		base = cfg.PR.BaseBranch
	}
	if run.PRBaseBranch != nil && *run.PRBaseBranch != "" {
		base = *run.PRBaseBranch
	}
	if pr.Base.Ref != base {
		return fmt.Errorf("live terminal PR base differs from the fresh validation base")
	}
	confirmed, err := git.LsRemote(ctx, caller, repo.PushURL(), pushRef)
	if err != nil || confirmed != head {
		return fmt.Errorf("bound public head changed during PR verification")
	}
	return nil
}
