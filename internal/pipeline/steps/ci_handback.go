package steps

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/branchsync"
	"github.com/kunchenguid/no-mistakes/internal/custody"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/realpath"
	"github.com/kunchenguid/no-mistakes/internal/scm"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// HandbackCI runs only inside the executor's serialized, idle CI gate.
// Release preserves source refs and leaves the failed CI round undecided.
func (s *CIStep) HandbackCI(sctx *pipeline.StepContext, request ipc.CIHandbackParams) (_ *ipc.CIHandbackResult, returnErr error) {
	run, err := sctx.DB.GetRun(sctx.Run.ID)
	if err != nil {
		return nil, fmt.Errorf("cannot read handback run: %w", err)
	}
	if run == nil {
		return nil, fmt.Errorf("handback run no longer exists")
	}
	repo, err := sctx.DB.GetRepo(run.RepoID)
	if err != nil {
		return nil, fmt.Errorf("cannot read handback repository: %w", err)
	}
	if repo == nil {
		return nil, fmt.Errorf("handback repository no longer exists")
	}
	if request.RunID != run.ID || request.RepoID != repo.ID || request.Branch != run.Branch || run.Status != types.RunRunning || run.PushActive || run.CustodyReturnedAt != nil || run.HeadSHA != sctx.Run.HeadSHA {
		return nil, fmt.Errorf("handback run ownership changed")
	}
	if repo.UpstreamURL != sctx.Repo.UpstreamURL || repo.ForkURL != sctx.Repo.ForkURL {
		return nil, fmt.Errorf("handback repository targets changed")
	}
	if run.LastPushedSHA == nil || *run.LastPushedSHA != run.HeadSHA || run.PushGeneration == nil || *run.PushGeneration < 1 || run.PushTargetFingerprint == nil || *run.PushTargetFingerprint != branchsync.TargetFingerprint(repo.PushURL()) || run.PushRef == nil || *run.PushRef != "refs/heads/"+run.Branch || run.PRURL == nil || run.PRState == nil || *run.PRState != "open" {
		return nil, fmt.Errorf("handback requires exact published head, PR and push provenance")
	}
	step, err := sctx.DB.GetStepResult(sctx.StepResultID)
	if err != nil || step == nil || step.Status != types.StepStatusAwaitingApproval || step.AutoFixLimit != nil || step.FindingsJSON == nil {
		return nil, fmt.Errorf("handback requires a parked CI gate with automatic repair disabled")
	}
	findings, err := types.ParseFindingsJSON(*step.FindingsJSON)
	if err != nil {
		return nil, err
	}
	if pipeline.HasProtectedPathRefusal(*step.FindingsJSON) {
		return nil, fmt.Errorf("CI handback cannot consume a protected-path refusal")
	}
	hasConflict := false
	for _, finding := range findings.Items {
		hasConflict = hasConflict || finding.Category == types.FindingCategoryCIMergeConflict
	}
	isOrdinary := !hasConflict
	receipt, err := sctx.DB.LatestCIHandback(run.ID)
	if err != nil {
		return nil, err
	}
	isRevalidation := request.RevalidatePublication || (receipt != nil && receipt.Source != nil && receipt.Source.Validation != nil)
	if isRevalidation && !isOrdinary {
		return nil, fmt.Errorf("publication revalidation handback requires ordinary failed checks")
	}
	if isOrdinary {
		if len(findings.Items) == 0 || sctx.Config.AutoFixLimit(types.StepCI) != 0 || run.SubmittedHeadSHA == nil || run.ReviewApprovedHeadSHA == nil || (!isRevalidation && *run.ReviewApprovedHeadSHA != run.HeadSHA) || run.PushTargetKind == nil || run.LastPushedAt == nil || request.PublishedHead != run.HeadSHA || request.PushGeneration != *run.PushGeneration {
			return nil, fmt.Errorf("ordinary CI handback requires exact reviewed publication and request identity with automatic repair disabled")
		}
		for _, finding := range findings.Items {
			if finding.Category != types.FindingCategoryCICheck || finding.Severity != types.FindingSeverityError || finding.Check == "" || finding.ActionOrDefault() != types.ActionAutoFix {
				return nil, fmt.Errorf("ordinary CI handback refuses safety, transient and review-bot findings")
			}
		}
		rounds, err := sctx.DB.GetRoundsByStep(step.ID)
		if err != nil || len(rounds) == 0 || rounds[len(rounds)-1].ID != request.RoundID {
			return nil, fmt.Errorf("ordinary CI handback round changed")
		}
	}
	caller, err := git.FindGitRoot(request.CallerDir)
	if err != nil {
		return nil, err
	}
	caller, err = realpath.Resolve(caller)
	if err != nil {
		return nil, err
	}
	if request.Expect != nil && *request.Expect != (ipc.CIHandbackBinding{RepoID: repo.ID, RunID: run.ID, Branch: run.Branch, CallerDir: caller, CallerHead: request.HeadSHA, CurrentHead: run.HeadSHA, PublishedHead: *run.LastPushedSHA, PushGeneration: *run.PushGeneration}) {
		return nil, fmt.Errorf("handback expectation changed at the daemon boundary")
	}
	service := &branchsync.Service{DB: sctx.DB, Repo: repo, WorkDir: caller, GateDir: sctx.GateDir}
	checkCaller := func() error {
		state := service.InspectCached(sctx.Ctx)
		if state.Pipeline.RunID != run.ID || !state.Local.Clean || state.Local.Branch != request.Branch || state.Local.Head != request.HeadSHA ||
			(state.State != branchsync.StateSynchronized && (!request.Resume || state.State != branchsync.StateLocalAhead) && (!isOrdinary || request.Resume || state.State != branchsync.StateDiverged)) {
			return fmt.Errorf("handback requires the exact clean caller and unambiguous ownership: %s", state.Safety)
		}
		return nil
	}
	if err := checkCaller(); err != nil {
		return nil, err
	}
	if !isOrdinary && !request.Resume && request.HeadSHA != run.HeadSHA {
		return nil, fmt.Errorf("synchronize the caller to the published head before handback")
	}
	results, err := sctx.DB.GetStepsByRun(run.ID)
	if err != nil {
		return nil, err
	}
	for _, result := range results {
		if isOrdinary && result.AgentPID != nil {
			return nil, fmt.Errorf("ordinary CI handback refuses an active writer")
		}
		if result.StepName != types.StepCI && result.Status != types.StepStatusCompleted {
			return nil, fmt.Errorf("handback requires completed validation and no active writers: %s is %s", result.StepName, result.Status)
		}
	}
	var validation *db.CIHandbackValidation
	if isOrdinary {
		expectedKind := "upstream"
		if repo.ForkURL != "" {
			expectedKind = "fork"
		}
		if run.PushTargetKind == nil || *run.PushTargetKind != expectedKind {
			return nil, fmt.Errorf("ordinary CI publication target kind changed")
		}
		sequence := WithCustomGates(AllSteps(), sctx.Config.Gates)
		if len(sequence) != len(results) {
			return nil, fmt.Errorf("ordinary CI handback requires the complete validation sequence")
		}
		for index, result := range results {
			if result.StepName != sequence[index].Name() {
				return nil, fmt.Errorf("ordinary CI handback validation identity changed")
			}
			if result.StepName == types.StepTest {
				if result.FindingsJSON == nil {
					return nil, fmt.Errorf("ordinary CI handback has no completed Test evidence")
				}
				evidence, err := types.ParseFindingsJSON(*result.FindingsJSON)
				if err != nil || evidence.TestedHeadSHA == "" || (!isRevalidation && evidence.TestedHeadSHA != run.HeadSHA) {
					return nil, fmt.Errorf("ordinary CI handback Test evidence does not bind the published head")
				}
			}
		}
		if isRevalidation {
			validation, err = sctx.DB.ReadCIHandbackValidation(run.ID)
			if err != nil {
				return nil, err
			}
			if err := verifyCIHandbackValidationHeads(sctx, run, validation); err != nil {
				return nil, err
			}
		}
	}
	checkManaged := func() error {
		freshRepo, err := sctx.DB.GetRepo(repo.ID)
		if err != nil || freshRepo == nil || freshRepo.UpstreamURL != repo.UpstreamURL || freshRepo.ForkURL != repo.ForkURL {
			return fmt.Errorf("handback repository targets changed")
		}
		freshRun, err := sctx.DB.GetRun(run.ID)
		if err != nil || freshRun == nil || freshRun.Status != types.RunRunning || freshRun.PushActive || freshRun.HeadSHA != run.HeadSHA || freshRun.LastPushedSHA == nil || *freshRun.LastPushedSHA != run.HeadSHA || freshRun.PushGeneration == nil || *freshRun.PushGeneration != *run.PushGeneration || freshRun.PRURL == nil || *freshRun.PRURL != *run.PRURL || freshRun.PushTargetFingerprint == nil || *freshRun.PushTargetFingerprint != *run.PushTargetFingerprint {
			return fmt.Errorf("handback publication binding changed")
		}
		if isOrdinary {
			freshSteps, err := sctx.DB.GetStepsByRun(run.ID)
			if err != nil || !reflect.DeepEqual(freshRun, run) || !reflect.DeepEqual(freshSteps, results) {
				return fmt.Errorf("ordinary CI validation or writer identity changed")
			}
			common, err := git.Run(sctx.Ctx, sctx.WorkDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil {
				return fmt.Errorf("ordinary CI managed repository cannot be verified")
			}
			common, err = realpath.Resolve(common)
			gate, gateErr := realpath.Resolve(sctx.GateDir)
			if err != nil || gateErr != nil || common != gate {
				return fmt.Errorf("ordinary CI managed worktree no longer belongs to its gate")
			}
			if run.WorktreeDir != nil {
				recorded, err := realpath.Resolve(*run.WorktreeDir)
				managed, managedErr := realpath.Resolve(sctx.WorkDir)
				if err != nil || managedErr != nil || recorded != managed {
					return fmt.Errorf("ordinary CI managed directory binding changed")
				}
			}
		}
		head, err := stepGitHeadSHA(sctx)
		if err != nil || head != run.HeadSHA {
			return fmt.Errorf("managed head moved before handback")
		}
		dirty, err := git.HasUncommittedChanges(sctx.Ctx, sctx.WorkDir)
		if err != nil || dirty {
			return fmt.Errorf("managed worktree is not clean")
		}
		if mergeInProgress(sctx.Ctx, sctx.WorkDir) || rebaseInProgress(sctx.Ctx, sctx.WorkDir) {
			return fmt.Errorf("managed worktree has an unfinished integration")
		}
		ref, err := git.Run(sctx.Ctx, sctx.GateDir, "for-each-ref", "--format=%(objectname) %(objecttype) %(symref)", *run.PushRef)
		if err != nil || ref != run.HeadSHA+" commit" {
			return fmt.Errorf("gate lane does not match the published head")
		}
		return nil
	}
	if err := checkManaged(); err != nil {
		return nil, err
	}
	if (request.Resume && request.ReceiptID == "") || (request.ReceiptID != "" && (receipt == nil || receipt.ID != request.ReceiptID || receipt.AcceptedHead != nil)) {
		return nil, fmt.Errorf("handback requires the exact native receipt before resume or replay")
	}
	host, pr, checks, err := ciHandbackPR(sctx, run, run.HeadSHA)
	if err != nil {
		return nil, err
	}
	if !request.Resume && !isOrdinary {
		mergeable, err := host.GetMergeableState(sctx.Ctx, pr)
		if err != nil || mergeable != scm.MergeableConflict {
			return nil, fmt.Errorf("live PR no longer reports the parked merge conflict")
		}
	}
	var matchedChecks []ipc.CIHandbackMatchedCheck
	if isOrdinary && !request.Resume && (receipt == nil || receipt.AcceptedHead != nil) {
		bots := scm.ReviewBotsFor(requiredReviews(sctx))
		for _, check := range checks {
			if _, isReviewBot := scm.ReviewBotForCheck(bots, check); isReviewBot && check.Failing() {
				return nil, fmt.Errorf("ordinary CI handback cannot release a review-bot failure")
			}
		}
		for _, finding := range findings.Items {
			matched, err := matchHandbackFailedCheck(finding, checks, bots)
			if err != nil {
				return nil, err
			}
			// A handback never writes the step row, so the match is reported
			// through the result and the daemon log, never sctx.Log.
			attempt := matched.ProviderID
			if attempt == "" {
				attempt = "(no provider id)"
			}
			matchedCheck := ipc.CIHandbackMatchedCheck{Check: finding.Check, Attempt: attempt}
			if finding.CheckID != "" && finding.CheckID != matched.ProviderID {
				matchedCheck.RecordedAttempt = finding.CheckID
			}
			matchedChecks = append(matchedChecks, matchedCheck)
			slog.Info("ci handback: matched finding to check attempt", "run_id", run.ID, "check", matchedCheck.Check, "attempt", matchedCheck.Attempt, "recorded_attempt", matchedCheck.RecordedAttempt)
		}
	}
	baseRef := "refs/heads/" + pr.BaseBranch
	baseObservation, err := stepGitRun(sctx, "ls-remote", repo.UpstreamURL, baseRef)
	if err != nil {
		return nil, err
	}
	baseFields := strings.Fields(baseObservation)
	if len(baseFields) != 2 || baseFields[1] != baseRef {
		return nil, fmt.Errorf("handback base branch is missing or ambiguous")
	}
	baseHead := baseFields[0]
	if receipt != nil && receipt.AcceptedHead == nil {
		if receipt.CallerDir != caller || receipt.ReleasedHead != run.HeadSHA || receipt.PRURL != pr.URL || receipt.BaseBranch != pr.BaseBranch || receipt.PushGeneration != *run.PushGeneration || receipt.TargetFingerprint != *run.PushTargetFingerprint || receipt.PushRef != *run.PushRef {
			return nil, fmt.Errorf("released CI handback binding changed")
		}
	} else if request.Resume {
		return nil, fmt.Errorf("release the exact published CI head before submitting a follow-up")
	} else {
		rounds, err := sctx.DB.GetRoundsByStep(step.ID)
		if err != nil || len(rounds) == 0 {
			return nil, fmt.Errorf("parked CI has no durable round")
		}
		receipt = &db.CIHandback{RunID: run.ID, RoundID: rounds[len(rounds)-1].ID, CallerDir: caller, ReleasedHead: run.HeadSHA, PRURL: pr.URL, BaseBranch: pr.BaseBranch, BaseHead: baseHead, PushGeneration: *run.PushGeneration, TargetFingerprint: *run.PushTargetFingerprint, PushRef: *run.PushRef}
		if isOrdinary {
			receipt.Source = &db.CIHandbackSource{CallerHead: request.HeadSHA, SubmittedHead: *run.SubmittedHeadSHA, ReviewHead: *run.ReviewApprovedHeadSHA, PushKind: *run.PushTargetKind, PushedAt: *run.LastPushedAt, Findings: *step.FindingsJSON, AutoFixLimits: make(map[types.StepName]int, len(results))}
			receipt.Source.Validation = validation
			for _, result := range results {
				limit := 0
				if result.AutoFixLimit != nil {
					limit = *result.AutoFixLimit
				}
				receipt.Source.AutoFixLimits[result.StepName] = limit
			}
		}
	}
	if isOrdinary && (receipt.Source == nil || receipt.RoundID != request.RoundID || receipt.Source.SubmittedHead != *run.SubmittedHeadSHA || receipt.Source.ReviewHead != *run.ReviewApprovedHeadSHA || receipt.Source.PushKind != *run.PushTargetKind || receipt.Source.PushedAt != *run.LastPushedAt || receipt.Source.Findings != *step.FindingsJSON || (!request.Resume && receipt.Source.CallerHead != request.HeadSHA)) {
		return nil, fmt.Errorf("ordinary CI handback source binding changed")
	}
	if isRevalidation && (receipt.Source == nil || receipt.Source.Validation == nil) {
		return nil, fmt.Errorf("handback receipt does not authorize publication revalidation")
	}
	if receipt.ID != "" && receipt.Source != nil {
		if err := VerifyCIHandbackSource(sctx, receipt); err != nil {
			return nil, err
		}
	}
	callerHead := receipt.ReleasedHead
	if receipt.Source != nil {
		callerHead = receipt.Source.CallerHead
	}
	result := &ipc.CIHandbackResult{RunID: run.ID, PRURL: pr.URL, ReleasedHead: receipt.ReleasedHead, RoundID: receipt.RoundID,
		Binding: ipc.CIHandbackBinding{RepoID: repo.ID, RunID: run.ID, Branch: run.Branch, CallerDir: receipt.CallerDir, CallerHead: callerHead, CurrentHead: receipt.ReleasedHead, PublishedHead: receipt.ReleasedHead, PushGeneration: receipt.PushGeneration}, MatchedChecks: matchedChecks}
	if request.Resume {
		if request.HeadSHA == receipt.ReleasedHead {
			return nil, fmt.Errorf("follow-up head must include a committed correction preserving the released source")
		}
		ancestors := []string{receipt.ReleasedHead, receipt.BaseHead, baseHead}
		if isOrdinary {
			ancestors = []string{receipt.ReleasedHead, receipt.Source.CallerHead}
		}
		for _, ancestor := range ancestors {
			if _, err := git.Run(sctx.Ctx, caller, "merge-base", "--is-ancestor", ancestor, request.HeadSHA); err != nil {
				return nil, fmt.Errorf("follow-up must preserve every required source head through additive integration: %s", ancestor)
			}
		}
		if !isOrdinary {
			merges, err := git.Run(sctx.Ctx, caller, "rev-list", "--min-parents=2", receipt.ReleasedHead+".."+request.HeadSHA)
			if err != nil || merges == "" {
				return nil, fmt.Errorf("follow-up must contain an additive merge, never a replay")
			}
		}
	}
	// Recheck every local assumption after the provider calls, before any write.
	if err := checkCaller(); err != nil {
		return nil, err
	}
	if err := checkManaged(); err != nil {
		return nil, err
	}
	published, err := publishedBranchHead(sctx)
	if err != nil || published != receipt.ReleasedHead {
		return nil, fmt.Errorf("published head changed before handback")
	}
	if err := sctx.Ctx.Err(); err != nil {
		return nil, err
	}
	if !request.Resume {
		if receipt.ID == "" {
			if isOrdinary {
				anchor := fmt.Sprintf("refs/no-mistakes/ci-handback/%s/%d", run.ID, receipt.PushGeneration)
				if _, err := stepGitRun(sctx, "fetch", "--no-tags", "--no-write-fetch-head", caller, request.HeadSHA); err != nil {
					return nil, fmt.Errorf("retain original author objects: %w", err)
				}
				for _, source := range []struct{ ref, head string }{{anchor + "/published", run.HeadSHA}, {anchor + "/author", request.HeadSHA}} {
					if err := custody.PreserveRecoveryAnchor(sctx.Ctx, caller, source.ref, source.head); err != nil {
						return nil, fmt.Errorf("preserve ordinary CI source before release: %w", err)
					}
					if err := custody.PreserveRecoveryAnchor(sctx.Ctx, sctx.GateDir, source.ref, source.head); err != nil {
						return nil, err
					}
				}
				if err := VerifyCIHandbackSource(sctx, receipt); err != nil {
					return nil, err
				}
				if err := checkCaller(); err != nil {
					return nil, err
				}
				if err := checkManaged(); err != nil {
					return nil, err
				}
			}
			if err := sctx.DB.ReleaseCIHandback(receipt, run, repo, *step.FindingsJSON); err != nil {
				return nil, err
			}
		}
		result.ReceiptID = receipt.ID
		return result, nil
	}
	// Import objects without firing the gate's receive hook or changing the caller.
	if _, err := stepGitRun(sctx, "fetch", "--no-tags", "--no-write-fetch-head", caller, request.HeadSHA); err != nil {
		return nil, err
	}
	if err := checkCaller(); err != nil {
		return nil, err
	}
	if err := checkManaged(); err != nil {
		return nil, err
	}
	managedBranch, err := git.CurrentBranch(sctx.Ctx, sctx.WorkDir)
	if err != nil || (managedBranch != "HEAD" && "refs/heads/"+managedBranch != receipt.PushRef) {
		return nil, fmt.Errorf("managed checkout does not match the handback lane")
	}
	if err := sctx.DB.PrepareCIHandback(receipt, request.HeadSHA, baseHead, managedBranch, repo); err != nil {
		return nil, err
	}
	defer func() {
		if returnErr == nil {
			return
		}
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(sctx.Ctx), 30*time.Second)
		defer cancel()
		cleanup := *sctx
		cleanup.Ctx = cleanupContext
		if err := restoreCIHandbackHead(&cleanup, receipt); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("restore released CI head: %w", err))
		}
	}()
	if err := checkCaller(); err != nil {
		return nil, err
	}
	if err := checkManaged(); err != nil {
		return nil, err
	}
	if _, err := stepGitRun(sctx, "merge", "--ff-only", "--no-edit", request.HeadSHA); err != nil {
		return nil, err
	}
	acceptedHead, err := stepGitHeadSHA(sctx)
	if err != nil || acceptedHead != request.HeadSHA {
		return nil, fmt.Errorf("managed follow-up head changed during acceptance")
	}
	if err := sctx.Ctx.Err(); err != nil {
		return nil, err
	}
	if err := sctx.DB.AcceptCIHandback(receipt, request.HeadSHA, repo); err != nil {
		return nil, err
	}
	sctx.Run.HeadSHA = request.HeadSHA
	sctx.Run.ReviewApprovedHeadSHA = nil
	sctx.Run.CIReadyAt = nil
	sctx.Run.CIReadyNoCI = false
	result.AcceptedHead = request.HeadSHA
	result.ReceiptID = receipt.ID
	return result, nil
}

// matchHandbackFailedCheck ties a CI finding to the failing check an ordinary
// handback may release. A finding records the provider id of the attempt it was
// parked from. After a rerun of the failed jobs the head reports only the latest
// attempt under a new id, so a recorded attempt that is gone from the head
// matches the one same-name check that still fails. Every refusal keeps the
// "genuine structured failed check" prefix that callers match on.
func matchHandbackFailedCheck(finding types.Finding, checks []scm.Check, bots []scm.ReviewBot) (scm.Check, error) {
	refuse := func(reason string) (scm.Check, error) {
		return scm.Check{}, fmt.Errorf("ordinary CI handback requires a genuine structured failed check for %s: %s", finding.Check, reason)
	}
	var sameName []scm.Check
	for _, check := range checks {
		if _, isReviewBot := scm.ReviewBotForCheck(bots, check); !isReviewBot && check.Name == finding.Check {
			sameName = append(sameName, check)
		}
	}
	for _, check := range sameName {
		if check.Failing() && (finding.CheckID == "" || finding.CheckID == check.ProviderID) {
			return check, nil
		}
	}
	if finding.CheckID == "" {
		return refuse("no failing check of that name on the head")
	}
	for _, check := range checks {
		if check.ProviderID == finding.CheckID {
			return refuse(fmt.Sprintf("its recorded attempt %s is still on the head and does not fail (%s)", finding.CheckID, check.Bucket))
		}
	}
	switch len(sameName) {
	case 0:
		return refuse("the head reports no check of that name")
	case 1:
		if !sameName[0].Failing() {
			return refuse(fmt.Sprintf("its latest attempt %s does not fail (%s)", sameName[0].ProviderID, sameName[0].Bucket))
		}
		return sameName[0], nil
	default:
		return refuse(fmt.Sprintf("%d checks of that name are on the head and none is its recorded attempt %s, so its latest attempt is ambiguous", len(sameName), finding.CheckID))
	}
}
