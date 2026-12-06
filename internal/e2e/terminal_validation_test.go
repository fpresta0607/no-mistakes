//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	toon "github.com/toon-format/toon-go"

	"github.com/kunchenguid/no-mistakes/internal/agentcfg"
	"github.com/kunchenguid/no-mistakes/internal/authoredvalidation"
	"github.com/kunchenguid/no-mistakes/internal/branchsync"
	"github.com/kunchenguid/no-mistakes/internal/custody"
	"github.com/kunchenguid/no-mistakes/internal/daemon"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/launchassert"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/realpath"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func TestAxiTerminalValidationKeepsTheReturnedCandidateAndProvesTheNewSelection(t *testing.T) {
	h := NewHarness(t, SetupOpts{Agent: "codex", Scenario: branchSyncScenario(t), GlobalConfigExtra: "agent_config:\n  codex: {model: fixture, effort: xhigh}\nagent_args_override:\n  codex: ['-c', 'service_tier=\"default\"']\n"})
	if out, err := h.Run("init"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	branch := "feature/terminal-validation"
	h.CommitChange(branch, "feature.txt", "unsafe\n", "initial terminal candidate")
	caller := h.AddWorktree(branch)
	selection := agentcfg.Selection{Harness: types.AgentCodex, Model: "fixture", Effort: agentcfg.EffortXHigh, ServiceTier: "default"}
	assertion := launchassert.Expectation{TrustedSHA: strings.TrimSpace(h.WorktreeRefSHA("main")), Apply: true, Profiles: map[string][]agentcfg.Selection{"primary": {selection}, "reviewer": {selection}, "fixer": {selection}}}
	assertionFile := filepath.Join(t.TempDir(), "selection.json")
	payload, err := json.Marshal(assertion)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(assertionFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := h.RunInDir(caller, "axi", "run", "--intent", "validate the exact retained candidate", "--launch-nonce", "terminal-original", "--validation-generation", "original-lane", "--launch-assertion", assertionFile); err != nil || !strings.Contains(out, "sync-1") {
		t.Fatalf("launch: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "abort"); err != nil {
		t.Fatalf("abort: %v\n%s", err, out)
	}
	parent := h.WaitForRun(branch, 30*time.Second)
	h.DaemonLifecycleWhenIdle("stop")
	root := paths.WithRoot(h.NMHome)
	database, err := db.Open(root.DB())
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetRunsCustodyReturned([]string{parent.ID}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateRunErrorStatus(parent.ID, "provider quota exhausted", types.RunFailed); err != nil {
		t.Fatal(err)
	}
	before, err := database.GetRun(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.ReadTerminalSnapshot(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if out, err := h.RunInDir(caller, "axi", "terminal-preflight", "--predecessor", parent.ID); err != nil || !strings.Contains(out, "historical_source_completeness: unknown") || !strings.Contains(out, "candidate_is_terminal_head: true") {
		t.Fatalf("read-only preflight: %v\n%s", err, out)
	}
	if isRunning, err := daemon.IsRunning(root); err != nil || isRunning {
		t.Fatalf("preflight started a daemon: %v %v", isRunning, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tree, err := h.runGit(ctx, caller, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := realpath.Resolve(caller)
	if err != nil {
		t.Fatal(err)
	}
	selection.Model = "available-successor"
	fresh := launchassert.Expectation{TrustedSHA: assertion.TrustedSHA, Apply: true, Profiles: map[string][]agentcfg.Selection{"primary": {selection}, "reviewer": {selection}, "fixer": {selection}}}
	request := authoredvalidation.Request{PredecessorID: parent.ID, SnapshotDigest: snapshot.Digest(), RepoID: parent.RepoID, Branch: branch, CallerDir: canonical, CandidateSHA: before.HeadSHA, CandidateTree: strings.TrimSpace(string(tree)), LaunchNonce: *before.LaunchNonce, ValidationGeneration: *before.LaunchValidationGeneration, IntentDigest: *before.LaunchIntentDigest, ControllerPolicy: authoredvalidation.ControllerPolicy{SHA256: strings.Repeat("a", 64), Class: "ordinary", ReviewCycles: 2}, LaunchAssertion: &fresh, HistoricalSourceCompleteness: "unknown", Reason: "accept this committed candidate while old dirty/untracked source remains unknown", TerminalGeneration: "new-independent-lane", AcceptUnknownSource: true}
	admissionFile := filepath.Join(t.TempDir(), "admission.json")
	payload, err = json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(admissionFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := h.RunInDir(caller, "axi", "validate-authored", "--admission-file", admissionFile); err == nil || !strings.Contains(out, "use validate-terminal") {
		t.Fatalf("wrong route accepted terminal request: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "validate-terminal", "--admission-file", admissionFile, "--wait", "30s"); err != nil || !strings.Contains(out, "automatic_repairs_remaining: 0") || !strings.Contains(out, "new-independent-lane") {
		t.Fatalf("terminal validation: %v\n%s", err, out)
	}
	child := waitForStepStatus(t, h, branch, types.StepReview, types.StepStatusAwaitingApproval, 60*time.Second)
	if child.ID == parent.ID || child.HeadSHA != before.HeadSHA {
		t.Fatalf("candidate or predecessor replaced: %+v", child)
	}
	database, err = db.OpenReadOnly(root.DB())
	if err != nil {
		t.Fatal(err)
	}
	after, err := database.GetRun(parent.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("predecessor changed: %v", err)
	}
	childRun, err := database.GetRun(child.ID)
	if err != nil || childRun.LaunchAssertionProof.Check(&fresh) != nil || childRun.ReviewApprovedHeadSHA != nil || childRun.CIReadyAt != nil || *childRun.LaunchNonce == *before.LaunchNonce {
		t.Fatalf("new authority is not independently bound: %+v %v", childRun, err)
	}
	database.Close()
	if out, err := h.RunInDir(caller, "axi", "respond", "--action", "fix", "--findings", "sync-1"); err == nil || !strings.Contains(out, "zero") {
		t.Fatalf("renewed manual repairs: %v\n%s", err, out)
	}
	if out, err := h.Run("daemon", "restart", "--force"); err != nil {
		t.Fatalf("restart: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "validate-terminal", "--admission-file", admissionFile, "--wait", "5s"); err != nil || !strings.Contains(out, child.ID) || !strings.Contains(out, "started: false") {
		t.Fatalf("replay after restart: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "respond", "--action", "fix", "--findings", "sync-1"); err == nil || !strings.Contains(out, "zero") {
		t.Fatalf("restart renewed repair capacity: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "abort"); err != nil {
		t.Fatalf("abort child: %v\n%s", err, out)
	}
}

func TestAxiTerminalValidationReattestsInterruptedAnchor(t *testing.T) {
	fixture := newValidationAnchorFixture(t)
	h, root, database, gate := fixture.harness, fixture.root, fixture.database, fixture.gate
	request, original := fixture.request, fixture.original
	caller, branch, head := request.CallerDir, request.Branch, request.CandidateSHA
	verifiedRef, anchors := fixture.verifiedRef, request.SourceAnchors
	// Seed the receipt left by an older daemon after acceptance and anchor timeout.
	interrupted := seedInterruptedValidation(t, database, root, request, original)
	missingRef := "refs/no-mistakes/authored-candidate/" + interrupted.ID
	unlock := lockValidationAnchor(t, gate, missingRef)
	if out, err := h.Run("daemon", "start"); err != nil {
		t.Fatalf("start daemon with pending child: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "abort", "--run", interrupted.ChildID); err == nil || !strings.Contains(out, "cannot cancel pending authored child without its candidate anchor") {
		t.Fatalf("abort accepted an unproven candidate anchor: %v\n%s", err, out)
	}
	if err := database.ValidatePendingAdmission(interrupted); err != nil {
		t.Fatalf("refused abort altered the pending child: %v", err)
	}
	unlock()
	assertPendingAbortDeadline(t, root, database, gate, interrupted)
	if out, err := h.Run("daemon", "stop", "--force"); err != nil {
		t.Fatalf("stop daemon before injecting the legacy timeout: %v\n%s", err, out)
	}
	// Git can leave its transaction lock after the deadline kills update-ref.
	if err := os.Remove(filepath.Join(gate, filepath.FromSlash(missingRef)+".lock")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	loss := recordValidationAnchorTimeout(t, database, interrupted)
	before := fixture.bindPredecessor(t, &request, interrupted.ChildID, "fresh-lane")
	request.MissingAnchorAttestation = &loss
	admissionFile := filepath.Join(t.TempDir(), "admission.json")
	preflight := func(extra ...string) (string, error) {
		return h.RunInDir(caller, append([]string{"axi", "terminal-preflight", "--predecessor", interrupted.ChildID}, extra...)...)
	}
	if out, err := preflight(); err == nil || !strings.Contains(out, missingRef) {
		t.Fatalf("strict preflight accepted the missing ref: %v\n%s", err, out)
	}
	out, err := preflight("--inspect-missing-anchor", missingRef)
	if err != nil {
		t.Fatalf("inspect the missing ref: %v\n%s", err, out)
	}
	var observed struct {
		ObservedMissingAnchor string            `toon:"observed_missing_anchor"`
		SourceAnchors         map[string]string `toon:"source_anchors"`
	}
	if err := toon.UnmarshalString(out, &observed); err != nil || observed.ObservedMissingAnchor != missingRef || !reflect.DeepEqual(observed.SourceAnchors, anchors) {
		t.Fatalf("preflight lost the exact anchor bindings: %+v, %v", observed, err)
	}
	validate := func(candidate authoredvalidation.Request) (string, error) {
		writeValidationFixtureJSON(t, admissionFile, candidate)
		return h.RunInDir(caller, "axi", "validate-terminal", "--admission-file", admissionFile, "--wait", "45s")
	}
	startedPredecessor := interrupted.Request
	startedPredecessor.MissingAnchorAttestation = &loss
	if out, err := validate(startedPredecessor); err == nil || !strings.Contains(out, "unchanged, unstarted child") {
		t.Fatalf("accepted attestation for a predecessor that ran Review: %v\n%s", err, out)
	}
	wrongLoss := request
	wrongLoss.MissingAnchorAttestation = &authoredvalidation.MissingAnchorAttestation{Ref: missingRef + "-other", CandidateSHA: head, PriorVerification: "unknown", Reason: loss.Reason}
	if out, err := validate(wrongLoss); err == nil || !strings.Contains(out, "unchanged, unstarted child") {
		t.Fatalf("accepted loss of a different anchor: %v\n%s", err, out)
	}
	gitIn(t, h, gate, "symbolic-ref", missingRef, verifiedRef)
	if out, err := validate(request); err == nil || !strings.Contains(out, "changed or is unreadable") {
		t.Fatalf("accepted loss of a symbolic ref: %v\n%s", err, out)
	}
	if event, err := database.GetValidationAdmission(interrupted.ChildID); err != nil || event != nil {
		t.Fatalf("refusal created a new admission: %+v, %v", event, err)
	}
	if target := gitIn(t, h, gate, "symbolic-ref", missingRef); target != verifiedRef {
		t.Fatalf("refusal changed the symbolic ref target: %s", target)
	}
	gitIn(t, h, gate, "update-ref", "--no-deref", "-d", missingRef)
	if out, err := validate(request); err != nil || !strings.Contains(out, "sync-1") {
		t.Fatalf("fresh terminal admission: %v\n%s", err, out)
	}
	successor := waitForStepStatus(t, h, branch, types.StepReview, types.StepStatusAwaitingApproval, time.Minute)
	if successor.ID == interrupted.ChildID || successor.HeadSHA != head {
		t.Fatalf("successor did not validate the exact candidate: id=%s head=%s", successor.ID, successor.HeadSHA)
	}
	assertAnchorLossStatus(t, h, caller, interrupted.ChildID, loss)
	if out, err := h.RunInDir(caller, "axi", "respond", "--action", "fix", "--findings", "sync-1"); err == nil || !strings.Contains(out, "zero") {
		t.Fatalf("successor acquired repair authority: %v\n%s", err, out)
	}
	writeValidationFixtureJSON(t, fixture.forge, struct {
		Checks []json.RawMessage `json:"checks"`
	}{Checks: []json.RawMessage{json.RawMessage(`{"__typename":"CheckRun","databaseId":123,"name":"fixture tests","status":"COMPLETED","conclusion":"SUCCESS","detailsUrl":"https://github.com/example/closes/actions/runs/10/job/123","checkSuite":{"app":{"slug":"github-actions"}}}`)}})
	h.Respond(successor.ID, types.StepReview, types.ActionApprove)
	finished := h.WaitForRun(branch, 90*time.Second)
	if finished.ID != successor.ID || finished.Status != types.RunCompleted || finished.HeadSHA != head || !finished.CIReady {
		t.Fatalf("fresh validation did not finish on the candidate: id=%s status=%s head=%s error=%v", finished.ID, finished.Status, finished.HeadSHA, deref(finished.Error))
	}
	if state := readStatefulGH(t, fixture.forge); state.PRs[branch] == nil || h.UpstreamBranchSHA(branch) != head {
		t.Fatal("fresh Push and PR did not deliver the exact candidate to the fixture")
	}
	after, err := database.ReadTerminalSnapshot(successor.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantStages := validationAnchorCoreStages
	if len(after.Steps) != len(wantStages) {
		t.Fatalf("fresh stage count = %d, want %d", len(after.Steps), len(wantStages))
	}
	for index, step := range after.Steps {
		if step.StepName != wantStages[index] || step.Status != types.StepStatusCompleted || step.StartedAt == nil || step.CompletedAt == nil || len(after.Rounds[index]) != 1 || after.Rounds[index][0].IsFixRound() {
			t.Fatalf("stage %d (%s) did not complete a single fresh validation round: status=%s rounds=%d", index, wantStages[index], step.Status, len(after.Rounds[index]))
		}
	}
	for _, snapshot := range []*db.TerminalSnapshot{original, before} {
		current, err := database.ReadTerminalSnapshot(snapshot.Run.ID)
		if err != nil || !reflect.DeepEqual(current, snapshot) {
			t.Fatalf("predecessor %s or its retained findings changed: %v", snapshot.Run.ID, err)
		}
	}
	if gitIn(t, h, gate, "rev-parse", verifiedRef) != head {
		t.Fatal("verified recovery ref moved")
	}
	if out := gitIn(t, h, gate, "for-each-ref", "--format=%(refname)", missingRef); out != "" {
		t.Fatalf("validation fabricated the missing historical ref: %s", out)
	}
}

func TestAxiTerminalValidationReplaysPendingDescendantAfterAnchorReturns(t *testing.T) {
	fixture := newValidationAnchorFixture(t)
	h, root, database, gate := fixture.harness, fixture.root, fixture.database, fixture.gate
	request := fixture.request
	caller, branch, head := request.CallerDir, request.Branch, request.CandidateSHA
	interrupted := seedInterruptedValidation(t, database, root, request, fixture.original)
	loss := recordValidationAnchorTimeout(t, database, interrupted)
	before := fixture.bindPredecessor(t, &request, interrupted.ChildID, "attested-lane")
	request.MissingAnchorAttestation = &loss
	attested := seedInterruptedValidation(t, database, root, request, before)
	attestedRef := "refs/no-mistakes/authored-candidate/" + attested.ID
	gitIn(t, h, gate, "update-ref", attestedRef, head)
	if err := database.FailPendingValidationAdmission(attested.ChildID, "authored admission setup failed before the child started: worktree setup interrupted"); err != nil {
		t.Fatal(err)
	}
	terminal := fixture.bindPredecessor(t, &request, attested.ChildID, "descendant-lane")
	request.MissingAnchorAttestation = nil
	request.SourceAnchors = map[string]string{"gate/" + fixture.verifiedRef: head, "gate/" + attestedRef: head}
	pending := seedInterruptedValidation(t, database, root, request, terminal)
	gitIn(t, h, gate, "update-ref", loss.Ref, head)
	admissionFile := filepath.Join(t.TempDir(), "admission.json")
	writeValidationFixtureJSON(t, admissionFile, request)
	replay := func() (string, error) {
		return h.RunInDir(caller, "axi", "validate-terminal", "--admission-file", admissionFile, "--wait", "45s")
	}
	pendingRef := "refs/no-mistakes/authored-candidate/" + pending.ID
	unlock := lockValidationAnchor(t, gate, pendingRef)
	if out, err := replay(); err == nil || !strings.Contains(out, pendingRef) {
		t.Fatalf("replay did not fail at the pending child's locked anchor: %v\n%s", err, out)
	}
	if err := database.ValidatePendingAdmission(pending); err != nil {
		t.Fatalf("failed replay changed the pending admission: %v", err)
	}
	unlock()
	if out, err := replay(); err != nil || !strings.Contains(out, "started: true") || !strings.Contains(out, pending.ChildID) {
		t.Fatalf("exact replay did not start the accepted child: %v\n%s", err, out)
	}
	child := waitForStepStatus(t, h, branch, types.StepReview, types.StepStatusAwaitingApproval, time.Minute)
	if child.ID != pending.ChildID || child.HeadSHA != head {
		t.Fatalf("replay ran the wrong child or head: id=%s head=%s", child.ID, child.HeadSHA)
	}
	assertAnchorLossStatus(t, h, caller, attested.ChildID, loss)
	for _, ref := range []string{fixture.verifiedRef, loss.Ref, attestedRef, pendingRef} {
		if actual := gitIn(t, h, gate, "rev-parse", ref); actual != head {
			t.Fatalf("anchor %s = %s, want %s", ref, actual, head)
		}
	}
	if out, err := replay(); err != nil || !strings.Contains(out, "started: false") || !strings.Contains(out, pending.ChildID) {
		t.Fatalf("second replay did not observe the same child: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "abort"); err != nil {
		t.Fatalf("abort replay fixture: %v\n%s", err, out)
	}
}

func TestAxiAuthoredValidationRecoversCrashedChildWithEmptyObjectStore(t *testing.T) {
	fixture := newValidationAnchorFixture(t)
	h, root, database, gate := fixture.harness, fixture.root, fixture.database, fixture.gate
	request := fixture.request
	caller, branch, publishedHead := request.CallerDir, request.Branch, request.CandidateSHA
	if err := os.WriteFile(filepath.Join(caller, "feature.txt"), []byte("clean authored candidate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, h, caller, "add", "feature.txt")
	gitIn(t, h, caller, "commit", "-m", "write a new authored candidate")
	request.CandidateSHA = gitIn(t, h, caller, "rev-parse", "HEAD")
	request.CandidateTree = gitIn(t, h, caller, "rev-parse", "HEAD^{tree}")
	request.TerminalGeneration, request.AcceptUnknownSource, request.SourceAnchors = "", false, nil
	request.LaunchAssertion = fixture.original.Run.LaunchAssertion
	crashed := seedInterruptedValidation(t, database, root, request, fixture.original)
	worktree := crashed.InitialChild.WorktreePath()
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, h, gate, "fetch", "--no-tags", caller, request.CandidateSHA)
	gitIn(t, h, gate, "worktree", "add", "--detach", worktree, request.CandidateSHA)
	// Age the crash fixture past the default one-day leftover retention.
	beforeRetention := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(worktree, beforeRetention, beforeRetention); err != nil {
		t.Fatal(err)
	}
	repo, err := database.GetRepo(request.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateRunPushBinding(crashed.ChildID, db.PushBinding{HeadSHA: publishedHead, TargetKind: "upstream", TargetFingerprint: branchsync.TargetFingerprint(repo.PushURL()), Ref: "refs/heads/" + branch}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateRunStatus(crashed.ChildID, types.RunRunning); err != nil {
		t.Fatal(err)
	}
	// The stopped daemon's database and the managed checkout now describe an interrupted execution.
	emptyObjects := t.TempDir()
	if out, err := h.RunInDirWithEnv(h.WorkDir, map[string]string{"GIT_OBJECT_DIRECTORY": emptyObjects}, "daemon", "start"); err != nil {
		t.Fatalf("start isolated daemon with an empty inherited object store: %v\n%s", err, out)
	}
	run := h.WaitForRun(branch, time.Minute)
	if run.ID != crashed.ChildID || run.Status != types.RunFailed || run.HeadSHA != request.CandidateSHA {
		t.Fatalf("crash recovery reported the wrong child or candidate: id=%s status=%s head=%s", run.ID, run.Status, run.HeadSHA)
	}
	waitForRemoval(t, worktree, h.timeout(30*time.Second))
	h.DaemonLifecycleWhenIdle("stop")
	recovered, err := database.GetRun(crashed.ChildID)
	if err != nil || recovered == nil {
		t.Fatalf("read recovered run: %v", err)
	}
	if recovered.TerminalHeadVerifiedAt == nil || recovered.TerminalSourceState == nil || *recovered.TerminalSourceState != "clean:"+request.CandidateSHA {
		t.Fatalf("recovery did not record a verified clean checkout: %s", deref(recovered.TerminalSourceState))
	}
	if actual := gitIn(t, h, gate, "rev-parse", custody.RecoveryRef(crashed.ChildID)); actual != request.CandidateSHA {
		t.Fatalf("recovery anchor = %s, want %s", actual, request.CandidateSHA)
	}
}

type validationAnchorFixture struct {
	harness     *Harness
	root        *paths.Paths
	database    *db.DB
	gate        string
	forge       string
	verifiedRef string
	original    *db.TerminalSnapshot
	request     authoredvalidation.Request
}

// The documented core pipeline order is the stage oracle.
var validationAnchorCoreStages = []types.StepName{"intent", "rebase", "review", "test", "document", "lint", "push", "pr", "ci"}

func newValidationAnchorFixture(t *testing.T) *validationAnchorFixture {
	t.Helper()
	h := NewHarness(t, SetupOpts{Agent: "codex", Scenario: branchSyncScenario(t), GlobalConfigExtra: "agent_config:\n  codex: {model: fixture, effort: xhigh}\nagent_args_override:\n  codex: ['-c', 'service_tier=\"default\"']\nci_end_at_green: true\n"})
	forge := setupStatefulGitHub(t, h)
	if out, err := h.Run("init"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	const branch = "feature/interrupted-anchor"
	head := h.CommitChange(branch, "feature.txt", "unsafe\n", "candidate with a retained review finding")
	caller, err := realpath.Resolve(h.AddWorktree(branch))
	if err != nil {
		t.Fatal(err)
	}
	selection := agentcfg.Selection{Harness: types.AgentCodex, Model: "fixture", Effort: agentcfg.EffortXHigh, ServiceTier: "default"}
	assertion := launchassert.Expectation{TrustedSHA: h.WorktreeRefSHA("main"), Apply: true, Profiles: map[string][]agentcfg.Selection{"primary": {selection}, "reviewer": {selection}, "fixer": {selection}}}
	selectionFile := filepath.Join(t.TempDir(), "selection.json")
	writeValidationFixtureJSON(t, selectionFile, assertion)
	if out, err := h.RunInDir(caller, "axi", "run", "--intent", "validate an unchanged candidate after interrupted setup", "--launch-nonce", "original", "--validation-generation", "original-lane", "--launch-assertion", selectionFile); err != nil || !strings.Contains(out, "sync-1") {
		t.Fatalf("launch predecessor: %v\n%s", err, out)
	}
	if out, err := h.RunInDir(caller, "axi", "abort"); err != nil {
		t.Fatalf("abort predecessor: %v\n%s", err, out)
	}
	parent := h.WaitForRun(branch, 30*time.Second)
	h.DaemonLifecycleWhenIdle("stop")
	root := paths.WithRoot(h.NMHome)
	gate := root.RepoDir(parent.RepoID)
	verifiedRef := custody.RecoveryRef(parent.ID)
	gitIn(t, h, gate, "update-ref", verifiedRef, head)
	database, err := db.Open(root.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	original, err := database.ReadTerminalSnapshot(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a historical dispatch so resetting the repair ledger would be observable.
	var hasRetainedFinding bool
	for index, step := range original.Steps {
		if step.StepName != types.StepReview {
			continue
		}
		for _, round := range original.Rounds[index] {
			if round.FindingsJSON == nil || !strings.Contains(*round.FindingsJSON, "sync-1") {
				continue
			}
			selected := `["sync-1"]`
			if err := database.SetStepRoundSelection(round.ID, &selected, db.RoundSelectionSourceUser); err != nil {
				t.Fatal(err)
			}
			hasRetainedFinding = true
			break
		}
	}
	if !hasRetainedFinding {
		t.Fatal("fixture never recorded the original Review finding")
	}
	original, err = database.ReadTerminalSnapshot(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := authoredvalidation.Request{
		PredecessorID: parent.ID, SnapshotDigest: original.Digest(), RepoID: parent.RepoID, Branch: branch, CallerDir: caller,
		CandidateSHA: head, CandidateTree: gitIn(t, h, caller, "rev-parse", "HEAD^{tree}"), LaunchNonce: *original.Run.LaunchNonce,
		ValidationGeneration: *original.Run.LaunchValidationGeneration, IntentDigest: *original.Run.LaunchIntentDigest,
		ControllerPolicy: authoredvalidation.ControllerPolicy{SHA256: strings.Repeat("a", 64), Class: "ordinary", ReviewCycles: 2},
		LaunchAssertion:  &assertion, HistoricalSourceCompleteness: "unknown", Reason: "Validate the exact terminal candidate",
		TerminalGeneration: "interrupted-lane", AcceptUnknownSource: true, SourceAnchors: map[string]string{"gate/" + verifiedRef: head},
	}
	return &validationAnchorFixture{harness: h, root: root, database: database, gate: gate, forge: forge, verifiedRef: verifiedRef, original: original, request: request}
}

func (fixture *validationAnchorFixture) bindPredecessor(t *testing.T, request *authoredvalidation.Request, predecessor, generation string) *db.TerminalSnapshot {
	t.Helper()
	snapshot, err := fixture.database.ReadTerminalSnapshot(predecessor)
	if err != nil {
		t.Fatal(err)
	}
	request.PredecessorID, request.SnapshotDigest = predecessor, snapshot.Digest()
	request.LaunchNonce, request.ValidationGeneration = *snapshot.Run.LaunchNonce, *snapshot.Run.LaunchValidationGeneration
	request.TerminalGeneration = generation
	return snapshot
}

func recordValidationAnchorTimeout(t *testing.T, database *db.DB, event *db.ValidationAdmission) authoredvalidation.MissingAnchorAttestation {
	t.Helper()
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	head := event.Request.CandidateSHA
	if err := database.FailPendingValidationAdmission(event.ChildID, "authored admission setup failed before the child started: recovery anchor "+ref+" exists but is not the verified commit "+head+": context deadline exceeded"); err != nil {
		t.Fatal(err)
	}
	return authoredvalidation.MissingAnchorAttestation{Ref: ref, CandidateSHA: head, PriorVerification: "unknown", Reason: "The fixture operator observed the exact anchor missing after the timeout"}
}

func assertPendingAbortDeadline(t *testing.T, root *paths.Paths, database *db.DB, gate string, event *db.ValidationAdmission) {
	t.Helper()
	hook := filepath.Join(gate, "hooks", "reference-transaction")
	script := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n  : > test-anchor-hook-entered\n  sleep 25\nfi\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	client, err := ipc.Dial(root.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	err = client.CallWithTimeout(ipc.MethodCancelRun, ipc.CancelRunParams{RunID: event.ChildID}, nil, 12*time.Second)
	var refusal *ipc.RPCError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "context deadline exceeded") {
		t.Fatalf("expected the daemon to refuse expired cancellation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(gate, "test-anchor-hook-entered")); err != nil {
		t.Fatalf("deadline did not expire inside the anchor write: %v", err)
	}
	if err := database.ValidatePendingAdmission(event); err != nil {
		t.Fatalf("expired abort altered the pending child: %v", err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
}

func seedInterruptedValidation(t *testing.T, database *db.DB, root *paths.Paths, request authoredvalidation.Request, snapshot *db.TerminalSnapshot) *db.ValidationAdmission {
	t.Helper()
	assertion := request.LaunchAssertion
	proof, err := assertion.Verify(assertion.TrustedSHA, assertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	event, accepted, err := database.AcceptValidationAdmission(t.Context(), db.ValidationAdmission{
		Request: request, Snapshot: *snapshot, AssertionProof: proof, Operator: "fixture",
		WorktreeRoot: filepath.Dir(root.WorktreeDir(request.RepoID, "pending")), Steps: validationAnchorCoreStages,
	})
	if err != nil || !accepted {
		t.Fatalf("seed interrupted validation: accepted=%v, %v", accepted, err)
	}
	return event
}

func writeValidationFixtureJSON(t *testing.T, filename string, value any) {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertAnchorLossStatus(t *testing.T, h *Harness, caller, predecessor string, loss authoredvalidation.MissingAnchorAttestation) {
	t.Helper()
	out, err := h.RunInDir(caller, "axi", "status")
	if err != nil {
		t.Fatalf("successor status: %v\n%s", err, out)
	}
	type validationFamily struct {
		PredecessorID      string                                        `toon:"predecessor_id"`
		Attestations       []authoredvalidation.MissingAnchorAttestation `toon:"missing_anchor_attestations"`
		AutomaticRemaining *int                                          `toon:"automatic_repairs_remaining"`
		ManualRemaining    *int                                          `toon:"manual_repairs_remaining"`
		Spending           []struct {
			Step      string `toon:"step"`
			Automatic int    `toon:"automatic_spent"`
			Manual    int    `toon:"manual_spent"`
		} `toon:"spending"`
	}
	var status struct {
		Run struct {
			Family validationFamily `toon:"authored_validation"`
		} `toon:"run"`
	}
	if err := toon.UnmarshalString(out, &status); err != nil {
		t.Fatalf("decode successor status: %v\n%s", err, out)
	}
	family := status.Run.Family
	if family.PredecessorID != predecessor || !reflect.DeepEqual(family.Attestations, []authoredvalidation.MissingAnchorAttestation{loss}) || family.AutomaticRemaining == nil || *family.AutomaticRemaining != 0 || family.ManualRemaining == nil || *family.ManualRemaining != 0 {
		t.Fatalf("wrong attestation or repair authority in successor status:\n%s", out)
	}
	for _, spend := range family.Spending {
		if spend.Step == "review" && spend.Manual == 1 && spend.Automatic == 0 {
			return
		}
	}
	t.Fatalf("successor lost the original Review spend:\n%s", out)
}
