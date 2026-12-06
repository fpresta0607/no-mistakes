package daemon

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/kunchenguid/no-mistakes/internal/agentcfg"
	"github.com/kunchenguid/no-mistakes/internal/authoredvalidation"
	"github.com/kunchenguid/no-mistakes/internal/branchsync"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/custody"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/launchassert"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps"
	"github.com/kunchenguid/no-mistakes/internal/realpath"
	"github.com/kunchenguid/no-mistakes/internal/telemetry"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

type authoredFixtureStep struct {
	name  types.StepName
	calls *atomic.Int32
	err   error
}

func TestAuthoredPublicationProofChecksLiveProviderFactsAndRefusesRaces(t *testing.T) {
	_, database, repo, request, gate := authoredAdmissionFixture(t, nil)
	parent, err := database.GetRun(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo.WorkingPath, "config", "url."+filepath.ToSlash(gate)+".insteadOf", repo.UpstreamURL)
	prURL := "https://github.com/test/repo/pull/17"
	publicHead, ref, fingerprint, kind, state := parent.HeadSHA, "refs/heads/feature", branchsync.TargetFingerprint(repo.PushURL()), "upstream", "open"
	generation, publishedAt := int64(1), int64(1)
	parent.PRURL, parent.PRState, parent.LastPushedSHA, parent.PushRef, parent.PushTargetFingerprint, parent.PushTargetKind, parent.PushGeneration, parent.LastPushedAt = &prURL, &state, &publicHead, &ref, &fingerprint, &kind, &generation, &publishedAt
	originalOutput := authoredPRCommandOutput
	t.Cleanup(func() { authoredPRCommandOutput = originalOutput })
	for _, change := range []string{"matching", "mixed-case registration", "generation", "fingerprint", "kind", "ref", "closed PR", "repository", "head", "branch", "branch case", "base", "provider failure", "head racing PR"} {
		t.Run(change, func(t *testing.T) {
			candidate := *parent
			candidateRepo := *repo
			providerTarget := "repos/test/repo/pulls/17"
			provider := fmt.Sprintf(`{"html_url":%q,"state":"open","head":{"sha":%q,"ref":"feature","repo":{"full_name":"test/repo"}},"base":{"ref":"main","repo":{"full_name":"test/repo"}}}`, prURL, publicHead)
			switch change {
			case "mixed-case registration":
				candidateRepo.UpstreamURL = "https://github.com/Test/Repo.git"
				fingerprint := branchsync.TargetFingerprint(candidateRepo.PushURL())
				candidate.PushTargetFingerprint = &fingerprint
				gitCmd(t, repo.WorkingPath, "config", "url."+filepath.ToSlash(gate)+".insteadOf", candidateRepo.UpstreamURL)
				t.Cleanup(func() {
					gitCmd(t, repo.WorkingPath, "config", "url."+filepath.ToSlash(gate)+".insteadOf", repo.UpstreamURL)
				})
				providerTarget = "repos/Test/Repo/pulls/17"
			case "generation":
				value := int64(0)
				candidate.PushGeneration = &value
			case "fingerprint":
				value := "other"
				candidate.PushTargetFingerprint = &value
			case "kind":
				value := "fork"
				candidate.PushTargetKind = &value
			case "ref":
				value := "refs/heads/other"
				candidate.PushRef = &value
			case "closed PR":
				provider = strings.Replace(provider, `"state":"open"`, `"state":"closed"`, 1)
			case "repository":
				provider = strings.ReplaceAll(provider, `"full_name":"test/repo"`, `"full_name":"other/repo"`)
			case "head":
				provider = strings.Replace(provider, publicHead, request.Request.CandidateSHA, 1)
			case "branch":
				provider = strings.Replace(provider, `"ref":"feature"`, `"ref":"other"`, 1)
			case "branch case":
				provider = strings.Replace(provider, `"ref":"feature"`, `"ref":"Feature"`, 1)
			case "base":
				provider = strings.Replace(provider, `"ref":"main"`, `"ref":"other"`, 1)
			}
			authoredPRCommandOutput = func(command *exec.Cmd) ([]byte, error) {
				if !strings.Contains(strings.Join(command.Args, " "), providerTarget) {
					t.Fatalf("queried an unrelated provider target: %v", command.Args)
				}
				if change == "provider failure" {
					return nil, errors.New("fixture provider refused")
				}
				if change == "head racing PR" {
					gitCmd(t, gate, "fetch", "--no-tags", repo.WorkingPath, request.Request.CandidateSHA)
					gitCmd(t, gate, "update-ref", ref, request.Request.CandidateSHA)
					t.Cleanup(func() { gitCmd(t, gate, "update-ref", ref, publicHead) })
				}
				return []byte(provider), nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := proveAuthoredPublication(ctx, &candidate, "", &candidateRepo, repo.WorkingPath, &config.Config{}, nil)
			if (change == "matching" || change == "mixed-case registration") != (err == nil) {
				t.Fatalf("publication proof %s: %v", change, err)
			}
		})
	}
}

func TestAuthoredAdmissionTracksItsOwnTelemetryTrigger(t *testing.T) {
	recorder := &telemetryRecorder{}
	restore := telemetry.SetDefaultForTesting(recorder)
	defer restore()
	manager, database, _, request, _ := authoredAdmissionFixture(t, func() []pipeline.Step {
		return []pipeline.Step{&mockPassStep{name: types.StepReview}}
	})

	result, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted {
		t.Fatalf("child status = %s", child.Status)
	}
	finished := waitForTelemetryEvent(t, recorder, "run", "action", "finished")
	if finished == nil || finished.fields["trigger"] != "authored" {
		t.Fatalf("authored finished telemetry = %+v", finished)
	}
	started := recorder.find("run", "action", "started")
	if started == nil || started.fields["trigger"] != "authored" {
		t.Fatalf("authored started telemetry = %+v", started)
	}
}

// An admission whose deadline passes while it waits for its branch lock used to
// fail with only the next call's error ("git rev-parse --show-toplevel: context
// deadline exceeded"), which pointed at a cheap git call instead of the wait
// that spent the time (#167). The error names the stage the deadline passed in.
// The wait itself ignored the deadline, so on a busy daemon whose branch lock
// or run manager lock was held the admission stayed blocked long after its
// client gave up (#337). It now gives up when the wait's own stage budget passes.
func TestAuthoredAdmissionDeadlineNamesTheStageThatSpentIt(t *testing.T) {
	for _, test := range []struct {
		name string
		lock func(manager *RunManager, request ipc.ValidateAuthoredParams) *sync.Mutex
	}{
		{"branch lock", func(manager *RunManager, request ipc.ValidateAuthoredParams) *sync.Mutex {
			return manager.branchMutex(request.Request.RepoID, request.Request.Branch)
		}},
		{"run manager lock", func(manager *RunManager, _ ipc.ValidateAuthoredParams) *sync.Mutex { return &manager.mu }},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			manager, database, repo, request, _ := authoredAdmissionFixture(t, nil)
			for index := range 800 {
				if _, err := database.InsertRun(repo.ID, fmt.Sprintf("history-%d", index), request.Request.CandidateSHA, request.Request.CandidateSHA); err != nil {
					t.Fatal(err)
				}
			}
			originalTimeout := authoredStageTimeout
			authoredStageTimeout = 200 * time.Millisecond
			t.Cleanup(func() { authoredStageTimeout = originalTimeout })
			before, err := database.GetRunsByRepo(repo.ID)
			if err != nil {
				t.Fatal(err)
			}
			held := test.lock(manager, request)
			held.Lock()
			released := make(chan struct{})
			go func() {
				time.Sleep(20 * authoredStageTimeout)
				held.Unlock()
				close(released)
			}()
			t.Cleanup(func() { <-released })

			// Act
			started := time.Now()
			_, err = manager.validateAuthored(context.Background(), request, os.Getpid())
			elapsed := time.Since(started)

			// Assert
			if elapsed >= 10*authoredStageTimeout {
				t.Fatalf("admission waited %s behind the held %s, far past its %s deadline", elapsed.Round(time.Millisecond), test.name, authoredStageTimeout)
			}
			if err == nil || !strings.Contains(err.Error(), "ran out of its 200ms stage budget while waiting for the branch lock") || !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "deadline exceeded") {
				t.Fatalf("admission deadline error = %v, want it to name the lock wait", err)
			}
			<-released
			isFree := false
			for wait := time.Now().Add(5 * time.Second); time.Now().Before(wait); time.Sleep(10 * time.Millisecond) {
				if held.TryLock() {
					held.Unlock()
					isFree = true
					break
				}
			}
			if !isFree {
				t.Fatalf("the %s stayed held after the admission stopped waiting for it", test.name)
			}
			after, err := database.GetRunsByRepo(repo.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("a timed-out admission changed runs: %v", err)
			}
		})
	}
}

// On a daemon serving several runs, waiting for the branch and the git work of
// each stage are all slower, and one deadline for the whole admission was spent
// before its last stages ran, so no admission there could finish (#509). Each
// stage now has its own budget: an admission whose stages each finish within
// theirs completes, however long they take together.
func TestAuthoredAdmissionOnABusyDaemonCompletesWhenEachStageFitsItsBudget(t *testing.T) {
	// Arrange
	manager, database, _, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		return []pipeline.Step{&mockPassStep{name: types.StepReview}}
	})
	originalTimeout := authoredStageTimeout
	authoredStageTimeout = 6 * time.Second
	t.Cleanup(func() { authoredStageTimeout = originalTimeout })
	busy := 4 * time.Second
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	slowCheckout := fmt.Sprintf("#!/bin/sh\nsleep %d\n", int(busy.Seconds()))
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(slowCheckout), 0o755); err != nil {
		t.Fatal(err)
	}
	slowAnchor := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = prepared ]; then\n  while read old new ref; do\n    case \"$ref\" in refs/no-mistakes/authored-candidate/*) sleep %d;; esac\n  done\nfi\n", int(busy.Seconds()))
	if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(slowAnchor), 0o755); err != nil {
		t.Fatal(err)
	}
	branchLock := manager.branchMutex(request.Request.RepoID, request.Request.Branch)
	branchLock.Lock()
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(busy)
		branchLock.Unlock()
	}()
	t.Cleanup(func() { <-released })

	// Act
	started := time.Now()
	result, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	elapsed := time.Since(started)

	// Assert
	if err != nil || result == nil || !result.Started {
		t.Fatalf("busy-daemon admission was refused after %s: %+v %v", elapsed.Round(time.Millisecond), result, err)
	}
	if elapsed <= authoredStageTimeout {
		t.Fatalf("admission took %s, within one %s budget, so it did not exercise a busy daemon", elapsed.Round(time.Millisecond), authoredStageTimeout)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted {
		t.Fatalf("busy-daemon admission's child status = %s", child.Status)
	}
}

// A git child can hang outright on a loaded host (#509). Its stage's budget
// ends it, so it holds the admission for that one stage and the refusal names
// the stage, with no caller deadline needed.
func TestAuthoredAdmissionHungGitHoldsItOnlyForItsStageBudget(t *testing.T) {
	// Arrange
	manager, database, repo, request, gate := authoredAdmissionFixture(t, nil)
	originalTimeout := authoredStageTimeout
	authoredStageTimeout = 5 * time.Second
	t.Cleanup(func() { authoredStageTimeout = originalTimeout })
	markers := t.TempDir()
	entered, block := filepath.Join(markers, "entered"), filepath.Join(markers, "block")
	if err := os.WriteFile(block, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(block) })
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	hang := "#!/bin/sh\n: > '" + filepath.ToSlash(entered) + "'\nwhile [ -e '" + filepath.ToSlash(block) + "' ]; do sleep 0.05; done\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(hang), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	started := time.Now()
	_, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	elapsed := time.Since(started)

	// Assert
	if _, statErr := os.Stat(entered); statErr != nil {
		t.Fatalf("the gate's post-checkout hook never ran, so no git call hung: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "ran out of its 5s stage budget while accepting the admission and preparing its worktree") {
		t.Fatalf("admission error = %v, want the hung stage's budget named", err)
	}
	if elapsed >= 4*authoredStageTimeout {
		t.Fatalf("a hung git held the admission for %s, past its %s stage budget", elapsed.Round(time.Millisecond), authoredStageTimeout)
	}
	runs, err := database.GetRunsByRepo(repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.Status == types.RunPending {
			t.Fatalf("run %s stayed pending after its worktree setup hung (#250)", run.ID)
		}
	}
}

// A failed read of either URL that binds the trusted source used to be reported
// as "trusted source repository differs from the registered repository", so a
// deadline that ran out inside the read sent the operator looking for a
// registration change that never happened (#509). The read's own error is
// reported instead, naming the read, its stage and how long that stage ran.
func TestAuthoredAdmissionReportsATrustedSourceReadFailureAsItself(t *testing.T) {
	for _, test := range []struct {
		name string
		read string
	}{
		{name: "gate origin URL", read: "read the gate's origin URL"},
		{name: "registered repository URL", read: "resolve the registered repository URL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			manager, database, repo, request, _ := authoredAdmissionFixture(t, nil)
			ctx := newExpirableContext()
			readGateOrigin, readRegisteredSource := authoredGateOriginURLs, authoredRegisteredSourceURL
			t.Cleanup(func() { authoredGateOriginURLs, authoredRegisteredSourceURL = readGateOrigin, readRegisteredSource })
			runOutOfTime := func(readCtx context.Context) error {
				ctx.expire()
				<-readCtx.Done()
				return fmt.Errorf("git read: %w", readCtx.Err())
			}
			if test.name == "gate origin URL" {
				authoredGateOriginURLs = func(readCtx context.Context, _, _ string) ([]string, error) { return nil, runOutOfTime(readCtx) }
			} else {
				authoredRegisteredSourceURL = func(readCtx context.Context, _, _ string) (string, error) { return "", runOutOfTime(readCtx) }
			}

			// Act
			_, err := manager.validateAuthored(ctx, request, os.Getpid())

			// Assert
			if err == nil {
				t.Fatal("admission succeeded although its trusted source could not be read")
			}
			message := err.Error()
			if strings.Contains(message, "differs from the registered repository") {
				t.Fatalf("admission error = %q, want the read's own error, not a repository mismatch", message)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("admission error = %q, want it to wrap the deadline the read ran out of", message)
			}
			for _, want := range []string{test.read, "while fetching the trusted default branch", "into that stage"} {
				if !strings.Contains(message, want) {
					t.Fatalf("admission error = %q, want it to name %q", message, want)
				}
			}
			runs, err := database.GetRunsByRepo(repo.ID)
			if err != nil || len(runs) != 1 {
				t.Fatalf("a refused admission created runs: %d %v", len(runs), err)
			}
		})
	}
}

// expirableContext is a parent context whose deadline passes when the test
// says so. Its first deadline is earlier than authoredStageTimeout, so each
// stage's own WithTimeout keeps this deadline and its expiry.
type expirableContext struct {
	context.Context
	deadline atomic.Pointer[time.Time]
	done     chan struct{}
}

func newExpirableContext() *expirableContext {
	ctx := &expirableContext{Context: context.Background(), done: make(chan struct{})}
	first := time.Now().Add(time.Minute)
	ctx.deadline.Store(&first)
	return ctx
}

func (c *expirableContext) Deadline() (time.Time, bool) { return *c.deadline.Load(), true }

func (c *expirableContext) Done() <-chan struct{} { return c.done }

func (c *expirableContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *expirableContext) expire() {
	now := time.Now()
	c.deadline.Store(&now)
	close(c.done)
}

func TestAuthoredAdmissionDeadlineAfterAcceptanceIsNotBlamedOnTheChecksBeforeIt(t *testing.T) {
	// Arrange
	manager, database, repo, request, gate := authoredAdmissionFixture(t, nil)
	markers := t.TempDir()
	entered := filepath.Join(markers, "entered")
	block := filepath.Join(markers, "block")
	exited := filepath.Join(markers, "exited")
	if err := os.WriteFile(block, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash
	hook := "#!/bin/sh\n: > '" + slash(entered) + "'\nwhile [ -e '" + slash(block) + "' ]; do sleep 0.05; done\n: > '" + slash(exited) + "'\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	isPresent := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	t.Cleanup(func() {
		_ = os.Remove(block)
		if !isPresent(entered) {
			return
		}
		for wait := time.Now().Add(10 * time.Second); time.Now().Before(wait) && !isPresent(exited); {
			time.Sleep(20 * time.Millisecond)
		}
	})
	ctx := newExpirableContext()
	go func() {
		for wait := time.Now().Add(30 * time.Second); time.Now().Before(wait) && !isPresent(entered); {
			time.Sleep(10 * time.Millisecond)
		}
		ctx.expire()
	}()

	// Act
	_, err := manager.validateAuthored(ctx, request, os.Getpid())

	// Assert
	if !isPresent(entered) {
		t.Fatalf("the gate's post-checkout hook never ran, so the deadline did not pass inside git worktree add: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "deadline while accepting the admission and preparing its worktree") {
		t.Fatalf("admission deadline error = %v, want it to name the accepted admission's worktree preparation", err)
	}
	runs, listErr := database.GetRunsByRepo(repo.ID)
	if listErr != nil {
		t.Fatal(listErr)
	}
	isAccepted := false
	for _, run := range runs {
		if run.ID != request.Request.PredecessorID {
			isAccepted = true
		}
	}
	if !isAccepted {
		t.Fatal("the admission was not accepted before the deadline, so this does not exercise the stage after acceptance")
	}
	for _, run := range runs {
		if run.Status == types.RunPending {
			t.Fatalf("run %s stayed pending after its worktree setup ran out of time (#250)", run.ID)
		}
	}
}

// An accepted child whose `git worktree add` failed used to stay pending with no
// step ever started, holding its branch with nothing marking it recoverable
// (#250). It now fails with the reason, and terminal validation of its
// unchanged head starts it again.
func TestAuthoredAdmissionWorktreeFailureFailsTheChildRecoverably(t *testing.T) {
	// Arrange
	var calls atomic.Int32
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	})
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(hooks, "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'checkout refused by fixture' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := manager.validateAuthored(context.Background(), params, os.Getpid())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "validate-terminal") {
		t.Fatalf("admission error = %v, want it to name the failed child's recovery", err)
	}
	runs, err := database.GetRunsByRepo(repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	var child *db.Run
	for _, run := range runs {
		if run.ID != params.Request.PredecessorID {
			child = run
		}
	}
	if child == nil {
		t.Fatal("the admission was not accepted before git worktree add, so this does not exercise the stage after acceptance")
	}
	if child.Status != types.RunFailed || child.Error == nil || !strings.Contains(*child.Error, "authored admission setup failed before the child started") || calls.Load() != 0 {
		t.Fatalf("child after a failed git worktree add = %+v calls=%d, want it failed with the setup reason and never started", child, calls.Load())
	}
	replayed, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || replayed.Started || replayed.Receipt.RunID != child.ID {
		t.Fatalf("exact replay restarted the failed child: %+v %v", replayed, err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.ReadTerminalSnapshot(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	params.Request.PredecessorID, params.Request.SnapshotDigest, params.Request.LaunchNonce = child.ID, snapshot.Digest(), *child.LaunchNonce
	params.Request.TerminalGeneration, params.Request.AcceptUnknownSource = "after-worktree-failure", true
	params.Request.LaunchAssertion.Apply = true
	params.Request.SourceAnchors, err = branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || !recovered.Started {
		t.Fatalf("terminal validation of the failed child: %+v %v", recovered, err)
	}
	successor := waitForRunTerminalState(t, database, recovered.Receipt.RunID)
	manager.wg.Wait()
	if successor.Status != types.RunCompleted || successor.HeadSHA != child.HeadSHA || calls.Load() != int32(len(steps.AllSteps())) {
		t.Fatalf("terminal validation did not validate the failed child's head: %+v calls=%d", successor, calls.Load())
	}
}

// A run that inherited an open PR at launch and failed before its push step
// records the PR but no push binding. Admission used to read that as an
// incomplete binding and refuse it even while the PR's head was still exactly
// the run's submitted head (#336). It now reads the PR live and continues only
// at that head, refusing with both heads named once the PR has moved, and
// refusing a PR whose head repository is no longer the push target (#342).
func TestAuthoredAdmissionContinuesAnInheritedPROnlyAtItsSubmittedHead(t *testing.T) {
	for _, test := range []struct {
		name       string
		isPRMoved  bool
		prHeadRepo string
		refusal    string
	}{
		{"PR still at the submitted head", false, "test/repo", ""},
		{"PR head moved", true, "test/repo", "is not the head the run's recorded lineage was submitted at"},
		{"PR head repository changed", false, "someone/repo", "terminal PR repository, branch, state or public head changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			manager, database, repo, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
				return []pipeline.Step{&mockPassStep{name: types.StepReview}}
			})
			prURL := "https://github.com/test/repo/pull/17"
			if err := database.UpdateRunPRURL(request.Request.PredecessorID, prURL); err != nil {
				t.Fatal(err)
			}
			parent, err := database.GetRun(request.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			submitted := *parent.SubmittedHeadSHA
			public := t.TempDir()
			gitCmd(t, public, "init", "--bare")
			gitCmd(t, repo.WorkingPath, "push", public, submitted+":refs/heads/feature")
			livePRHead := submitted
			if test.isPRMoved {
				livePRHead = request.Request.CandidateSHA
				gitCmd(t, repo.WorkingPath, "push", public, livePRHead+":refs/heads/feature")
			}
			gitCmd(t, repo.WorkingPath, "config", "url."+filepath.ToSlash(public)+".insteadOf", repo.UpstreamURL)
			originalOutput := authoredPRCommandOutput
			t.Cleanup(func() { authoredPRCommandOutput = originalOutput })
			authoredPRCommandOutput = func(command *exec.Cmd) ([]byte, error) {
				return []byte(fmt.Sprintf(`{"html_url":%q,"state":"open","head":{"sha":%q,"ref":"feature","repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":"test/repo"}}}`, prURL, livePRHead, test.prHeadRepo)), nil
			}
			snapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			request.Request.SnapshotDigest = snapshot.Digest()
			gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
			before, err := database.GetRunsByRepo(repo.ID)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			result, err := manager.validateAuthored(context.Background(), request, os.Getpid())

			// Assert
			if test.refusal == "" {
				if err != nil || !result.Started {
					t.Fatalf("admission of a run bound to an inherited PR at its submitted head: %+v %v", result, err)
				}
				child := waitForRunTerminalState(t, database, result.Receipt.RunID)
				if child.Status != types.RunCompleted || child.PRURL == nil || *child.PRURL != prURL || child.LastPushedSHA != nil {
					t.Fatalf("child = %+v, want it completed and still bound to the inherited PR", child)
				}
				return
			}
			refusal := test.refusal
			if test.isPRMoved {
				refusal = "inherited PR live head " + livePRHead + " is not the head the run's recorded lineage was submitted at, " + submitted
			}
			if err == nil || !strings.Contains(err.Error(), refusal) {
				t.Fatalf("admission over a changed inherited PR = %v, want %q", err, refusal)
			}
			after, err := database.GetRunsByRepo(repo.ID)
			if err != nil || !reflect.DeepEqual(before, after) || gitOutput(t, gate, "rev-parse", "refs/heads/feature") != gateHead {
				t.Fatalf("refusal changed runs or the gate: %v", err)
			}
		})
	}
}

// A child created by admission copies its parent's inherited PR but records
// its own candidate as its submitted head, a commit the PR branch never held,
// so a further admission from that child was refused though the PR never moved
// (#448). The child is now bound, through its recorded admission only, to the
// head its lineage root was submitted at.
func TestAuthoredAdmissionContinuesAChildOfAnInheritedPRAtItsLineageHead(t *testing.T) {
	for _, test := range []struct {
		name          string
		isPRMoved     bool
		isLinkMissing bool
	}{
		{"grandchild while the PR head is unchanged", false, false},
		{"PR head moved after the child", true, false},
		{"child whose recorded link is missing", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			manager, database, repo, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
				return []pipeline.Step{&mockPassStep{name: types.StepReview}}
			})
			prURL := "https://github.com/test/repo/pull/17"
			if err := database.UpdateRunPRURL(request.Request.PredecessorID, prURL); err != nil {
				t.Fatal(err)
			}
			root, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			rootHead := *root.Run.SubmittedHeadSHA
			request.Request.SnapshotDigest = root.Digest()
			proof, err := request.Request.LaunchAssertion.Verify(request.Request.LaunchAssertion.TrustedSHA, request.Request.LaunchAssertion.Profiles)
			if err != nil {
				t.Fatal(err)
			}
			event, _, err := database.AcceptValidationAdmission(context.Background(), db.ValidationAdmission{Request: request.Request, Snapshot: *root, AssertionProof: proof, WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Gates: "[]", Steps: []types.StepName{types.StepReview}, Operator: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			gitCmd(t, gate, "fetch", "--no-tags", "--no-write-fetch-head", repo.WorkingPath, request.Request.CandidateSHA)
			gitCmd(t, gate, "update-ref", "refs/no-mistakes/authored-candidate/"+event.ID, request.Request.CandidateSHA)
			if err := database.UpdateRunStatus(event.ChildID, types.RunFailed); err != nil {
				t.Fatal(err)
			}
			if test.isLinkMissing {
				connection, err := sql.Open("sqlite", manager.paths.DB())
				if err != nil {
					t.Fatal(err)
				}
				defer connection.Close()
				if _, err := connection.Exec(`DELETE FROM validation_admissions WHERE child_id = ?`, event.ChildID); err != nil {
					t.Fatal(err)
				}
			}
			child, err := database.ReadTerminalSnapshot(event.ChildID)
			if err != nil {
				t.Fatal(err)
			}
			if child.Run.PRURL == nil || *child.Run.PRURL != prURL || child.Run.LastPushedSHA != nil || *child.Run.SubmittedHeadSHA == rootHead {
				t.Fatalf("fixture did not leave an unpublished child bound to the inherited PR: %+v", child.Run)
			}
			lineageHead, err := database.InheritedPRLineageHead(&child.Run)
			if err != nil {
				t.Fatal(err)
			}
			wantHead := rootHead
			if test.isLinkMissing {
				wantHead = *child.Run.SubmittedHeadSHA
			}
			if lineageHead != wantHead {
				t.Fatalf("lineage head = %s, want %s", lineageHead, wantHead)
			}
			if test.isLinkMissing {
				gitCmd(t, gate, "update-ref", "refs/heads/feature", *child.Run.SubmittedHeadSHA)
			}
			public := t.TempDir()
			gitCmd(t, public, "init", "--bare")
			gitCmd(t, repo.WorkingPath, "push", public, rootHead+":refs/heads/feature")
			livePRHead := rootHead
			if test.isPRMoved {
				livePRHead = gitOutput(t, repo.WorkingPath, "commit-tree", rootHead+"^{tree}", "-p", rootHead, "-m", "pushed outside the lineage")
				gitCmd(t, repo.WorkingPath, "push", "--force", public, livePRHead+":refs/heads/feature")
			}
			gitCmd(t, repo.WorkingPath, "config", "url."+filepath.ToSlash(public)+".insteadOf", repo.UpstreamURL)
			originalOutput := authoredPRCommandOutput
			t.Cleanup(func() { authoredPRCommandOutput = originalOutput })
			authoredPRCommandOutput = func(command *exec.Cmd) ([]byte, error) {
				return []byte(fmt.Sprintf(`{"html_url":%q,"state":"open","head":{"sha":%q,"ref":"feature","repo":{"full_name":"test/repo"}},"base":{"ref":"main","repo":{"full_name":"test/repo"}}}`, prURL, livePRHead)), nil
			}
			if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("grandchild candidate\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitCmd(t, repo.WorkingPath, "commit", "-am", "author grandchild candidate")
			request.Request.PredecessorID, request.Request.SnapshotDigest, request.Request.LaunchNonce = event.ChildID, child.Digest(), *child.Run.LaunchNonce
			request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
			request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
			before, err := database.GetRunsByRepo(repo.ID)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			result, err := manager.validateAuthored(context.Background(), request, os.Getpid())

			// Assert
			if !test.isPRMoved && !test.isLinkMissing {
				if err != nil || !result.Started {
					t.Fatalf("admission of a grandchild while the inherited PR is at its lineage head: %+v %v", result, err)
				}
				grandchild := waitForRunTerminalState(t, database, result.Receipt.RunID)
				if grandchild.Status != types.RunCompleted || grandchild.PRURL == nil || *grandchild.PRURL != prURL || grandchild.LastPushedSHA != nil {
					t.Fatalf("grandchild = %+v, want it completed and still bound to the inherited PR", grandchild)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "inherited PR live head "+livePRHead+" is not the head the run's recorded lineage was submitted at, "+wantHead) {
				t.Fatalf("admission from the child = %v, want a refusal naming the live head and the lineage head", err)
			}
			after, err := database.GetRunsByRepo(repo.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal changed runs: %v", err)
			}
		})
	}
}

func TestAuthoredInfrastructureFailureRetriesOnlyThroughFreshTerminalValidation(t *testing.T) {
	for _, status := range []types.RunStatus{types.RunFailed, types.RunCancelled} {
		t.Run(string(status), func(t *testing.T) {
			var calls atomic.Int32
			manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
				var result []pipeline.Step
				for _, step := range steps.AllSteps() {
					result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
				}
				return result
			})
			root, err := database.ReadTerminalSnapshot(params.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			proof, err := params.Request.LaunchAssertion.Verify(params.Request.LaunchAssertion.TrustedSHA, params.Request.LaunchAssertion.Profiles)
			if err != nil {
				t.Fatal(err)
			}
			first, _, err := database.AcceptValidationAdmission(context.Background(), db.ValidationAdmission{Request: params.Request, Snapshot: *root, AssertionProof: proof, WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Gates: "[]", Steps: types.AllSteps(), Operator: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			gitCmd(t, gate, "fetch", "--no-tags", "--no-write-fetch-head", repo.WorkingPath, params.Request.CandidateSHA)
			gitCmd(t, gate, "update-ref", "refs/no-mistakes/authored-candidate/"+first.ID, params.Request.CandidateSHA)
			if err := database.UpdateRunErrorStatus(first.ChildID, "infrastructure interrupted validation", status); err != nil {
				t.Fatal(err)
			}
			child, err := database.ReadTerminalSnapshot(first.ChildID)
			if err != nil {
				t.Fatal(err)
			}
			params.Request.PredecessorID, params.Request.SnapshotDigest = child.Run.ID, child.Digest()
			params.Request.LaunchNonce = *child.Run.LaunchNonce
			if _, err := manager.validateAuthored(context.Background(), params, os.Getpid()); err == nil {
				t.Fatal("unchanged authored request implicitly retried the candidate")
			}
			params.Request.TerminalGeneration, params.Request.AcceptUnknownSource = "explicit-infrastructure-retry", true
			params.Request.LaunchAssertion.Apply = true
			params.Request.SourceAnchors, err = branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, child.Run.ID)
			if err != nil {
				t.Fatal(err)
			}

			result, err := manager.validateAuthored(context.Background(), params, os.Getpid())

			if err != nil || !result.Started {
				t.Fatalf("explicit terminal retry: %+v %v", result, err)
			}
			retried := waitForRunTerminalState(t, database, result.Receipt.RunID)
			manager.wg.Wait()
			if retried.Status != types.RunCompleted || retried.HeadSHA != child.Run.HeadSHA || calls.Load() != int32(len(steps.AllSteps())) || result.Family.HasChildRepairs {
				t.Fatalf("retry did not validate unchanged source fresh with zero repairs: %+v calls=%d family=%+v", retried, calls.Load(), result.Family)
			}
			after, err := database.ReadTerminalSnapshot(child.Run.ID)
			if err != nil || !reflect.DeepEqual(child, after) {
				t.Fatalf("retry changed its terminal predecessor: %v", err)
			}
		})
	}
}

func TestAuthoredAdmissionRunsNewTrustedCustomGates(t *testing.T) {
	var calls atomic.Int32
	factory := func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	}
	manager, database, repo, request, _ := authoredAdmissionFixture(t, factory)
	newTrusted := commitDefaultBranchConfig(t, repo.WorkingPath, strings.Replace(oneGateYAML, `command: "true"`, `command: "exit 0"`, 1))
	request.Request.LaunchAssertion.TrustedSHA = newTrusted
	request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
	request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
	result, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted {
		t.Fatalf("fresh trusted gate did not pass: %+v", child)
	}
	rows, err := database.GetStepsByRun(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	var hasFreshGate bool
	for _, step := range rows {
		if step.StepName == "gate.review.arch-fitness" {
			hasFreshGate = step.Status == types.StepStatusCompleted
		}
	}
	if !hasFreshGate || len(rows) != len(steps.AllSteps())+1 {
		t.Fatalf("new trusted gate was dropped: %+v", rows)
	}
}

func TestAuthoredPendingAdmissionStaysIdleAcrossStartupAndCanBeCancelled(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		return []pipeline.Step{&authoredFixtureStep{name: types.StepReview, calls: &calls}}
	})
	gitCmd(t, gate, "fetch", "--no-tags", "--no-write-fetch-head", repo.WorkingPath, request.Request.CandidateSHA)
	snapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := request.Request.LaunchAssertion.Verify(request.Request.LaunchAssertion.TrustedSHA, request.Request.LaunchAssertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := database.AcceptValidationAdmission(context.Background(), db.ValidationAdmission{Request: request.Request, Snapshot: *snapshot, AssertionProof: proof, WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Gates: "[]", Steps: []types.StepName{types.StepReview}, Operator: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	global, err := config.LoadGlobal(manager.paths.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	layout, err := validatedWorktreeLayout(database, manager.paths, global)
	if err != nil {
		t.Fatal(err)
	}
	recoverOnStartup(database, manager.paths, manager, layout)
	child, err := database.GetRun(event.ChildID)
	if err != nil || child.Status != types.RunPending || calls.Load() != 0 {
		t.Fatalf("startup ran or terminalized untouched acceptance: %+v calls=%d error=%v", child, calls.Load(), err)
	}
	gitCmd(t, gate, "update-ref", "refs/heads/"+repo.DefaultBranch, request.Request.CandidateSHA)
	if _, err := manager.validateAuthored(t.Context(), request, os.Getpid()); err == nil || !strings.Contains(err.Error(), "trusted") {
		t.Fatalf("old admission could still launch after its trusted source moved: %v", err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	lockFile := filepath.Join(gate, filepath.FromSlash(ref)+".lock")
	if err := os.MkdirAll(filepath.Dir(lockFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.HandleCancel(t.Context(), child.ID); err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("cancel with a locked missing candidate anchor = %v", err)
	}
	if err := database.ValidatePendingAdmission(event); err != nil {
		t.Fatalf("failed cancellation changed the pending acceptance: %v", err)
	}
	if err := os.Remove(lockFile); err != nil {
		t.Fatal(err)
	}
	subscription, err := manager.Subscribe(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	eventContext, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	subscription.Next(eventContext)
	if err := manager.HandleCancel(t.Context(), child.ID); err != nil {
		t.Fatalf("cancel pending authored acceptance: %v", err)
	}
	if head, exists, err := git.DirectRefTarget(t.Context(), gate, ref); err != nil || !exists || head != request.Request.CandidateSHA {
		t.Fatalf("cancelled candidate anchor = %q, exists=%v, err=%v", head, exists, err)
	}
	cancelEvent, ok := subscription.Next(eventContext)
	if !ok || cancelEvent.Type != ipc.EventRunCompleted || cancelEvent.Status == nil || *cancelEvent.Status != string(types.RunCancelled) || cancelEvent.Error == nil || *cancelEvent.Error != types.RunCancelReasonAbortedByUser {
		t.Fatalf("pending cancel event = %#v, open = %v", cancelEvent, ok)
	}
	if _, ok := subscription.Next(eventContext); ok {
		t.Fatal("cancelled pending acceptance left its subscription open")
	}
	repeated, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	if err != nil || repeated.Started || repeated.Receipt.RunID != child.ID || calls.Load() != 0 {
		t.Fatalf("cancelled child restarted: %+v %v", repeated, err)
	}
	childSnapshot, err := database.ReadTerminalSnapshot(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	request.Request.PredecessorID, request.Request.SnapshotDigest, request.Request.LaunchNonce = child.ID, childSnapshot.Digest(), *child.LaunchNonce
	request.Request.TerminalGeneration, request.Request.AcceptUnknownSource = "after-trusted-source-move", true
	request.Request.LaunchAssertion.Apply = true
	request.Request.LaunchAssertion.TrustedSHA = request.Request.CandidateSHA
	request.Request.SourceAnchors, err = branchsync.TerminalValidationAnchors(t.Context(), database, gate, repo.WorkingPath, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	successor, err := manager.validateAuthored(t.Context(), request, os.Getpid())
	if err != nil || successor == nil || !successor.Started || successor.Receipt.RunID == child.ID {
		t.Fatalf("fresh terminal validation after cancellation = %+v, %v", successor, err)
	}
	if run := waitForRunTerminalState(t, database, successor.Receipt.RunID); run.Status != types.RunCompleted || run.HeadSHA != request.Request.CandidateSHA || calls.Load() != 1 {
		t.Fatalf("terminal successor = %s at %s, review calls=%d", run.Status, run.HeadSHA, calls.Load())
	}
}

func pendingAuthoredCancellationFixture(t *testing.T, shouldImportCandidate bool) (*RunManager, *db.DB, *db.Repo, *db.ValidationAdmission, string) {
	t.Helper()
	review := &mockPassStep{name: types.StepReview}
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step { return []pipeline.Step{review} })
	if shouldImportCandidate {
		gitCmd(t, gate, "fetch", "--no-tags", "--no-write-fetch-head", repo.WorkingPath, params.Request.CandidateSHA)
	}
	snapshot, err := database.ReadTerminalSnapshot(params.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	selection := params.Request.LaunchAssertion
	proof, err := selection.Verify(selection.TrustedSHA, selection.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := database.AcceptValidationAdmission(t.Context(), db.ValidationAdmission{
		Request: params.Request, Snapshot: *snapshot, AssertionProof: proof,
		WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Operator: "fixture", Steps: []types.StepName{types.StepReview},
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager, database, repo, event, gate
}

func TestAuthoredPendingCancellationRefusesAnIncompleteGateInsideACheckout(t *testing.T) {
	manager, database, repo, event, gate := pendingAuthoredCancellationFixture(t, true)
	gatePaths := manager.paths
	manager.paths = paths.WithRoot(filepath.Join(repo.WorkingPath, "nested-nm-home"))
	if err := os.MkdirAll(manager.paths.RepoDir(repo.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + event.ID

	if err := manager.HandleCancel(t.Context(), event.ChildID); err == nil {
		t.Fatal("cancelled the pending child without a usable gate")
	}
	if _, exists, err := git.DirectRefTarget(t.Context(), repo.WorkingPath, ref); err != nil || exists {
		t.Fatalf("the enclosing checkout's candidate ref changed: exists=%v, err=%v", exists, err)
	}
	if err := database.ValidatePendingAdmission(event); err != nil {
		t.Fatalf("the refused cancellation changed the pending child: %v", err)
	}

	manager.paths = gatePaths
	if err := manager.HandleCancel(t.Context(), event.ChildID); err != nil {
		t.Fatalf("cancellation with the managed bare gate: %v", err)
	}
	child, err := database.GetRun(event.ChildID)
	if err != nil || child == nil || child.Status != types.RunCancelled {
		t.Fatalf("child after retrying cancellation = %+v, %v", child, err)
	}
	if head, exists, err := git.DirectRefTarget(t.Context(), gate, ref); err != nil || !exists || head != event.Request.CandidateSHA {
		t.Fatalf("managed gate candidate anchor = %q, exists=%v, err=%v", head, exists, err)
	}
}

func TestAuthoredPendingCancellationRefusesARedirectedCommonDirectory(t *testing.T) {
	manager, database, repo, event, gate := pendingAuthoredCancellationFixture(t, true)
	backup := filepath.Join(t.TempDir(), "backup.git")
	gitCmd(t, "", "init", "--bare", backup)
	gitCmd(t, backup, "fetch", "--no-tags", "--no-write-fetch-head", repo.WorkingPath, event.Request.CandidateSHA)
	ref := "refs/no-mistakes/authored-candidate/" + event.ID

	t.Run("redirected", func(t *testing.T) {
		t.Setenv("GIT_COMMON_DIR", backup)
		if err := manager.HandleCancel(t.Context(), event.ChildID); err == nil || !strings.Contains(err.Error(), "common directory differs") {
			t.Fatalf("cancel with a foreign Git common directory = %v", err)
		}
	})
	for _, directory := range []string{backup, gate} {
		if _, exists, err := git.DirectRefTarget(t.Context(), directory, ref); err != nil || exists {
			t.Fatalf("ref changed in %s: exists=%v, err=%v", directory, exists, err)
		}
	}
	if err := database.ValidatePendingAdmission(event); err != nil {
		t.Fatalf("redirected request changed the pending child: %v", err)
	}
	if err := manager.HandleCancel(t.Context(), event.ChildID); err != nil {
		t.Fatalf("retry with the registered common directory: %v", err)
	}
	if head, exists, err := git.DirectRefTarget(t.Context(), gate, ref); err != nil || !exists || head != event.Request.CandidateSHA {
		t.Fatalf("registered gate anchor = %q, exists=%v, err=%v", head, exists, err)
	}
}

func TestAuthoredPendingCancellationAndReplayUseTheGateObjectStore(t *testing.T) {
	for _, variable := range []string{"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		t.Run(variable, func(t *testing.T) {
			manager, database, repo, event, gate := pendingAuthoredCancellationFixture(t, false)
			candidate := event.Request.CandidateSHA
			ref := "refs/no-mistakes/authored-candidate/" + event.ID
			if _, err := git.Run(t.Context(), gate, "cat-file", "-t", candidate); err == nil {
				t.Fatal("fixture candidate was already in the gate")
			}
			t.Run("with override", func(t *testing.T) {
				t.Setenv(variable, filepath.Join(repo.WorkingPath, ".git", "objects"))
				if err := manager.HandleCancel(t.Context(), event.ChildID); err == nil || !strings.Contains(err.Error(), "verify candidate commit") {
					t.Fatalf("cancel with candidate only in the override store = %v", err)
				}
				if err := database.ValidatePendingAdmission(event); err != nil {
					t.Fatalf("refused cancellation changed the pending child: %v", err)
				}
				if _, exists, err := git.DirectRefTarget(t.Context(), gate, ref); err != nil || exists {
					t.Fatalf("cancel wrote an anchor: exists=%v, err=%v", exists, err)
				}
				params := ipc.ValidateAuthoredParams{Request: event.Request, CallerDir: event.Request.CallerDir}
				result, err := manager.validateAuthored(t.Context(), params, os.Getpid())
				if err != nil || result == nil || !result.Started || result.Receipt.RunID != event.ChildID {
					t.Fatalf("exact replay with the override = %+v, %v", result, err)
				}
				if child := waitForRunTerminalState(t, database, event.ChildID); child.Status != types.RunCompleted {
					t.Fatalf("replayed child status = %s", child.Status)
				}
				manager.wg.Wait()
			})
			if head, err := git.ResolveRef(t.Context(), gate, ref); err != nil || head != candidate {
				t.Fatalf("gate anchor after removing the override = %q, %v", head, err)
			}
		})
	}
}

func TestAuthoredPendingReplayRunsValidationWithAnEmptyObjectOverride(t *testing.T) {
	manager, database, _, event, gate := pendingAuthoredCancellationFixture(t, false)
	candidate := event.Request.CandidateSHA
	if _, err := git.Run(t.Context(), gate, "cat-file", "-t", candidate); err == nil {
		t.Fatal("fixture candidate was already in the gate")
	}
	t.Run("override lacks the candidate", func(t *testing.T) {
		t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
		params := ipc.ValidateAuthoredParams{Request: event.Request, CallerDir: event.Request.CallerDir}
		result, err := manager.validateAuthored(t.Context(), params, os.Getpid())
		if err != nil || result == nil || !result.Started || result.Receipt.RunID != event.ChildID {
			t.Fatalf("exact replay = %+v, %v", result, err)
		}
		child := waitForRunTerminalState(t, database, event.ChildID)
		manager.wg.Wait()
		if child.Status != types.RunCompleted || child.TerminalHeadVerifiedAt == nil {
			t.Fatalf("replay status = %s, terminal head verified = %v", child.Status, child.TerminalHeadVerifiedAt != nil)
		}
		recorded, err := database.GetStepsByRun(child.ID)
		if err != nil || len(recorded) != 1 || recorded[0].StepName != types.StepReview || recorded[0].Status != types.StepStatusCompleted {
			t.Fatalf("replay did not complete Review: %+v, %v", recorded, err)
		}
	})
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	if head, err := git.ResolveRef(t.Context(), gate, ref); err != nil || head != candidate {
		t.Fatalf("gate anchor after removing the override = %q, %v", head, err)
	}
}

func TestFailedAuthoredReplayClearsCleanWorktreeWithAnEmptyObjectOverride(t *testing.T) {
	manager, database, _, event, _ := pendingAuthoredCancellationFixture(t, false)
	var calls atomic.Int32
	reviewErr := errors.New("fixture Review failed")
	manager.steps = func() []pipeline.Step {
		return []pipeline.Step{&authoredFixtureStep{name: types.StepReview, calls: &calls, err: reviewErr}}
	}
	t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
	params := ipc.ValidateAuthoredParams{Request: event.Request, CallerDir: event.Request.CallerDir}
	result, err := manager.validateAuthored(t.Context(), params, os.Getpid())
	if err != nil || result == nil || !result.Started || result.Receipt.RunID != event.ChildID {
		t.Fatalf("exact replay = %+v, %v", result, err)
	}
	if child := waitForRunTerminalState(t, database, event.ChildID); child.Status != types.RunFailed || calls.Load() != 1 {
		t.Fatalf("replay status = %s, Review calls = %d", child.Status, calls.Load())
	}
	manager.wg.Wait()
	child, err := database.GetRun(event.ChildID)
	if err != nil || child == nil || child.TerminalSourceState == nil || *child.TerminalSourceState != "clean:"+event.Request.CandidateSHA {
		t.Fatalf("failed replay did not retain the clean candidate observation: %+v, %v", child, err)
	}
	if _, err := os.Stat(event.InitialChild.WorktreePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clean failed worktree was not removed: %v", err)
	}
}

func TestAuthoredCrashRecoveryAnchorsCandidateWithAnEmptyObjectOverride(t *testing.T) {
	manager, database, repo, event, gate := pendingAuthoredCancellationFixture(t, true)
	candidate := event.Request.CandidateSHA
	workDir := event.InitialChild.WorktreePath()
	if err := git.WorktreeAdd(t.Context(), gate, workDir, candidate); err != nil {
		t.Fatal(err)
	}
	published := db.PushBinding{
		HeadSHA: event.Snapshot.Run.HeadSHA, TargetKind: "upstream",
		TargetFingerprint: branchsync.TargetFingerprint(repo.PushURL()), Ref: "refs/heads/feature",
	}
	if err := database.UpdateRunPushBinding(event.ChildID, published); err != nil {
		t.Fatal(err)
	}
	t.Run("restart under object override", func(t *testing.T) {
		t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
		verifiedHeads := preserveStaleRunHeads(database, manager.paths, nil)
		if head := verifiedHeads[event.ChildID]; head != candidate {
			t.Fatalf("verified crash head = %q, want %s", head, candidate)
		}
		if _, err := database.RecoverStaleRunsExcept("daemon crashed during execution", nil, verifiedHeads); err != nil {
			t.Fatal(err)
		}
		if skip, reason := skipWorktreeCleanup(t.Context(), database, event.ChildID, workDir); skip {
			t.Fatalf("startup kept the clean anchored checkout: %s", reason)
		}
		child, err := database.GetRun(event.ChildID)
		if err != nil || child == nil || child.Status != types.RunFailed || child.HeadSHA != candidate || child.TerminalHeadVerifiedAt == nil || child.TerminalSourceState == nil || *child.TerminalSourceState != "clean:"+candidate {
			t.Fatalf("crash-terminalized child = %+v, %v", child, err)
		}
	})
	if head, err := git.ResolveRef(t.Context(), gate, custody.RecoveryRef(event.ChildID)); err != nil || head != candidate {
		t.Fatalf("gate recovery anchor after removing the override = %q, %v", head, err)
	}
}

func blockPendingCancellationAnchor(t *testing.T, event *db.ValidationAdmission, gate string) (entered, blocked string) {
	t.Helper()
	markers := t.TempDir()
	entered, blocked = filepath.Join(markers, "entered"), filepath.Join(markers, "blocked")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	script := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n  while read old new ref; do\n    if [ \"$ref\" = " + shellQuoteForTest(ref) + " ]; then\n      : > " + shellQuoteForTest(filepath.ToSlash(entered)) + "\n      while [ -e " + shellQuoteForTest(filepath.ToSlash(blocked)) + " ]; do sleep 0.05; done\n    fi\n  done\nfi\n"
	if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return entered, blocked
}

func TestAuthoredPendingCancellationHonorsTheIPCDeadlineDuringAnchorWrite(t *testing.T) {
	manager, database, _, event, gate := pendingAuthoredCancellationFixture(t, true)
	entered, blocked := blockPendingCancellationAnchor(t, event, gate)
	server := ipc.NewServer()
	registerHandlers(server, manager, database, func() {})
	client, err := ipc.Dial(serveTestIPC(t, server))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer os.Remove(blocked)

	err = client.CallWithTimeout(ipc.MethodCancelRun, ipc.CancelRunParams{RunID: event.ChildID}, nil, 12*time.Second)

	if _, err := os.Stat(entered); err != nil {
		t.Fatalf("deadline did not interrupt the candidate anchor write: %v", err)
	}
	var refusal *ipc.RPCError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "context deadline exceeded") {
		t.Fatalf("cancel RPC = %v, want a deadline refusal from the daemon", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	waitContext, stopWaiting := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopWaiting()
	branchLock := manager.branchMutex(event.Request.RepoID, event.Request.Branch)
	if err := lockContext(waitContext, branchLock); err != nil {
		t.Fatalf("expired cancellation kept the branch locked: %v", err)
	}
	defer branchLock.Unlock()
	if err := database.ValidatePendingAdmission(event); err != nil {
		t.Fatalf("the expired cancellation changed the pending child: %v", err)
	}
}

func TestAuthoredPendingCancellationLeavesTheChildPendingAfterClientDisconnect(t *testing.T) {
	manager, database, _, event, gate := pendingAuthoredCancellationFixture(t, true)
	entered, blocked := blockPendingCancellationAnchor(t, event, gate)
	server := ipc.NewServer()
	requestContext := make(chan context.Context, 1)
	serverResult := make(chan error, 1)
	server.Handle(ipc.MethodCancelRun, func(ctx context.Context, _ json.RawMessage) (interface{}, error) {
		requestContext <- ctx
		err := manager.HandleCancel(ctx, event.ChildID)
		serverResult <- err
		return nil, err
	})
	client, err := ipc.Dial(serveTestIPC(t, server))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer os.Remove(blocked)
	clientResult := make(chan error, 1)
	go func() {
		clientResult <- client.CallWithTimeout(ipc.MethodCancelRun, ipc.CancelRunParams{RunID: event.ChildID}, nil, time.Minute)
	}()
	select {
	case ctx := <-requestContext:
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(entered); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("cancel did not enter the candidate anchor write")
			}
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); !ipc.ClientGone(ctx); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the server did not observe the closed connection")
			}
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel request did not reach the server")
	}
	if err := <-clientResult; err == nil {
		t.Fatal("the caller received success after closing its connection")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serverResult:
		if err == nil || !strings.Contains(err.Error(), "client disconnected") {
			t.Fatalf("server cancellation after disconnect = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server did not finish cancellation after releasing the anchor write")
	}
	if err := database.ValidatePendingAdmission(event); err != nil {
		t.Fatalf("the disconnected cancellation changed the pending child: %v", err)
	}
}

func TestAuthoredReplayLeavesAScheduledPendingChildToItsExecutor(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, request, _ := authoredAdmissionFixture(t, func() []pipeline.Step {
		return []pipeline.Step{&authoredFixtureStep{name: types.StepReview, calls: &calls}}
	})
	snapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := request.Request.LaunchAssertion.Verify(request.Request.LaunchAssertion.TrustedSHA, request.Request.LaunchAssertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	global, err := config.LoadGlobal(manager.paths.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	layout, err := validatedWorktreeLayout(database, manager.paths, global)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := database.AcceptValidationAdmission(context.Background(), db.ValidationAdmission{Request: request.Request, Snapshot: *snapshot, AssertionProof: proof, WorktreeRoot: filepath.Dir(layout.Dir(repo.ID, repo.WorkingPath, "pending")), Steps: []types.StepName{types.StepReview}, Operator: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	// resumeRecoveredRun registers the child's executor before Execute moves
	// the row past pending, so a replay in that window sees a pending child.
	scheduled := &pipeline.Executor{}
	manager.mu.Lock()
	manager.executors[event.ChildID] = scheduled
	manager.mu.Unlock()
	defer func() {
		manager.mu.Lock()
		delete(manager.executors, event.ChildID)
		manager.mu.Unlock()
	}()

	repeated, err := manager.validateAuthored(context.Background(), request, os.Getpid())

	manager.mu.Lock()
	current := manager.executors[event.ChildID]
	manager.mu.Unlock()
	if err != nil || repeated.Started || repeated.Receipt.RunID != event.ChildID || current != scheduled || calls.Load() != 0 {
		t.Fatalf("replay scheduled a second executor for a scheduled child: %+v %v calls=%d", repeated, err, calls.Load())
	}
}

func TestAuthoredAdmissionContinuesAnUnpublishedTerminalChild(t *testing.T) {
	for _, status := range []types.RunStatus{types.RunCancelled, types.RunCompleted} {
		t.Run(string(status), func(t *testing.T) {
			var calls atomic.Int32
			manager, database, repo, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
				return []pipeline.Step{&authoredFixtureStep{name: types.StepReview, calls: &calls}}
			})
			gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
			if err := database.UpdateRunHeadSHA(request.Request.PredecessorID, request.Request.CandidateSHA); err != nil {
				t.Fatal(err)
			}
			step, err := database.InsertStepResult(request.Request.PredecessorID, types.StepReview)
			if err != nil {
				t.Fatal(err)
			}
			findings, selected := `{"findings":[{"id":"r1","description":"repair"}]}`, `["r1"]`
			for index, source := range []string{db.RoundSelectionSourceAutoFix, db.RoundSelectionSourceUser} {
				round, err := database.InsertStepRound(step.ID, index*2+1, "initial", &findings, nil, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := database.SetStepRoundSelection(round.ID, &selected, source); err != nil {
					t.Fatal(err)
				}
				if _, err := database.InsertStepRound(step.ID, index*2+2, "auto_fix", nil, nil, 1); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("first new authored candidate\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitCmd(t, repo.WorkingPath, "commit", "-am", "author next candidate")
			request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
			request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
			rootSnapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			request.Request.SnapshotDigest = rootSnapshot.Digest()
			proof, err := request.Request.LaunchAssertion.Verify(request.Request.LaunchAssertion.TrustedSHA, request.Request.LaunchAssertion.Profiles)
			if err != nil {
				t.Fatal(err)
			}
			event, _, err := database.AcceptValidationAdmission(context.Background(), db.ValidationAdmission{Request: request.Request, Snapshot: *rootSnapshot, AssertionProof: proof, WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Gates: "[]", Steps: []types.StepName{types.StepReview}, Operator: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			gitCmd(t, gate, "fetch", "--no-tags", "--no-write-fetch-head", repo.WorkingPath, request.Request.CandidateSHA)
			gitCmd(t, gate, "update-ref", "refs/no-mistakes/authored-candidate/"+event.ID, request.Request.CandidateSHA)
			if status == types.RunCancelled {
				err = manager.HandleCancel(t.Context(), event.ChildID)
			} else {
				err = database.UpdateRunStatus(event.ChildID, status)
			}
			if err != nil {
				t.Fatal(err)
			}
			childSnapshot, err := database.ReadTerminalSnapshot(event.ChildID)
			if err != nil {
				t.Fatal(err)
			}
			if childSnapshot.Run.Status != status || childSnapshot.Run.LastPushedSHA != nil || childSnapshot.Run.HeadSHA == gateHead {
				t.Fatalf("fixture did not leave an unpublished %s child", status)
			}
			if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("second new authored candidate\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitCmd(t, repo.WorkingPath, "commit", "-am", "author descendant candidate")
			request.Request.PredecessorID, request.Request.SnapshotDigest, request.Request.LaunchNonce = event.ChildID, childSnapshot.Digest(), *childSnapshot.Run.LaunchNonce
			request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
			request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")

			result, err := manager.validateAuthored(context.Background(), request, os.Getpid())

			if err != nil || !result.Started {
				t.Fatalf("unchanged historical gate rejected an unpublished predecessor: %+v %v", result, err)
			}
			child := waitForRunTerminalState(t, database, result.Receipt.RunID)
			if child.Status != types.RunCompleted || calls.Load() != 1 {
				t.Fatalf("descendant was not freshly validated: %+v calls=%d", child, calls.Load())
			}
			spending := result.Family.Spending[types.StepReview]
			if spending.Automatic != 1 || spending.Manual != 1 || result.Family.HasChildRepairs || result.Family.PolicyOrigin != "controller_assertion" || result.Family.HistoricalSourceCompleteness != "unknown" {
				t.Fatalf("descendant renewed spending or provenance: %+v", result.Family)
			}
			for _, before := range []*db.TerminalSnapshot{rootSnapshot, childSnapshot} {
				after, err := database.ReadTerminalSnapshot(before.Run.ID)
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Fatalf("immutable predecessor changed: %v", err)
				}
			}
			if gitOutput(t, gate, "rev-parse", "refs/heads/feature") != gateHead || gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD") != request.Request.CandidateSHA {
				t.Fatal("continuation overwrote gate or author source")
			}
		})
	}
}

func TestAuthoredAdmissionAcceptsTheSubmittedHeadAfterUnpublishedPredecessorChanges(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		return []pipeline.Step{&authoredFixtureStep{name: types.StepReview, calls: &calls}}
	})
	gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
	if err := database.UpdateRunHeadSHA(request.Request.PredecessorID, request.Request.CandidateSHA); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("authored after unpublished repair\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo.WorkingPath, "commit", "-am", "author fresh candidate")
	request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
	request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
	snapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	request.Request.SnapshotDigest = snapshot.Digest()

	result, err := manager.validateAuthored(context.Background(), request, os.Getpid())

	if err != nil || !result.Started {
		t.Fatalf("ledger-bound submitted gate head was rejected: %+v %v", result, err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted || gitOutput(t, gate, "rev-parse", "refs/heads/feature") != gateHead {
		t.Fatal("validation failed or moved the unchanged gate")
	}
}

func TestAuthoredAdmissionRefusesGateMovementDuringAdmission(t *testing.T) {
	var gate, candidate string
	manager, database, repo, request, gateDir := authoredAdmissionFixture(t, func() []pipeline.Step {
		gitCmd(t, gate, "update-ref", "refs/heads/feature", candidate)
		return []pipeline.Step{&mockPassStep{name: types.StepReview}}
	})
	gate, candidate = gateDir, request.Request.CandidateSHA

	_, err := manager.validateAuthored(context.Background(), request, os.Getpid())

	if err == nil || !strings.Contains(err.Error(), "gate branch changed during authored admission") {
		t.Fatalf("gate race was accepted: %v", err)
	}
	runs, err := database.GetRunsByRepo(repo.ID)
	if err != nil || len(runs) != 1 || gitOutput(t, gate, "rev-parse", "refs/heads/feature") != candidate {
		t.Fatalf("gate race rewrote history or discarded its owner's head: %+v %v", runs, err)
	}
}

func TestAuthoredAdmissionAcceptsATerminalAdoptionsOriginalSubmittedHead(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, request, gate, adoption := authoredTerminalAdoptionFixture(t, func() []pipeline.Step {
		var sequence []pipeline.Step
		for _, name := range types.AllSteps() {
			sequence = append(sequence, &authoredFixtureStep{name: name, calls: &calls})
		}
		return sequence
	})
	before, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
	if gateHead != *adoption.Snapshot.Run.SubmittedHeadSHA || gateHead == before.Run.HeadSHA {
		t.Fatal("fixture must leave the gate at the original submitted head")
	}

	result, err := manager.validateAuthored(t.Context(), request, os.Getpid())

	if err != nil || !result.Started {
		t.Fatalf("recorded terminal-adoption lineage was rejected: %+v %v", result, err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted || calls.Load() != int32(len(types.AllSteps())) {
		t.Fatalf("fresh stages: status=%s calls=%d", child.Status, calls.Load())
	}
	manager.wg.Wait()
	if result.Family.HistoricalSourceCompleteness != "unknown" || result.Family.HasChildRepairs {
		t.Fatalf("admission changed uncertainty or repair authority: %+v", result.Family)
	}
	if spending := result.Family.Spending[types.StepReview]; spending.Automatic != 0 || spending.Manual != 1 {
		t.Fatalf("admission lost or duplicated the linked root repair: %+v", spending)
	}
	after, err := database.ReadTerminalSnapshot(before.Run.ID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("admission changed its predecessor: %v", err)
	}
	root, err := database.ReadContinuationSnapshot(adoption.Snapshot.Run.ID)
	if err != nil || !reflect.DeepEqual(root, &adoption.Snapshot) {
		t.Fatalf("admission changed the adopted root: %v", err)
	}
	if gitOutput(t, gate, "rev-parse", "refs/heads/feature") != gateHead || gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD") != request.Request.CandidateSHA {
		t.Fatal("admission moved the gate or authored source")
	}
	replay, err := manager.validateAuthored(t.Context(), request, os.Getpid())
	if err != nil || replay.Started || replay.Receipt.RunID != child.ID || calls.Load() != int32(len(types.AllSteps())) {
		t.Fatalf("replay restarted fresh validation: %+v %v", replay, err)
	}
	if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("another additive authored correction\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo.WorkingPath, "commit", "-am", "correct validated source")
	validated, err := database.ReadTerminalSnapshot(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	request.Request.PredecessorID, request.Request.SnapshotDigest = child.ID, validated.Digest()
	request.Request.LaunchNonce = *child.LaunchNonce
	request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
	request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
	descendant, err := manager.validateAuthored(t.Context(), request, os.Getpid())
	if err != nil || !descendant.Started {
		t.Fatalf("mixed admission/adoption lineage was rejected: %+v %v", descendant, err)
	}
	if terminal := waitForRunTerminalState(t, database, descendant.Receipt.RunID); terminal.Status != types.RunCompleted || calls.Load() != 2*int32(len(types.AllSteps())) {
		t.Fatalf("descendant skipped fresh validation: %+v calls=%d", terminal, calls.Load())
	}
}

func TestAuthoredAdmissionRefusesBrokenTerminalAdoptionLineageWithoutMutation(t *testing.T) {
	for _, change := range []string{"unrecorded gate head", "moved source anchor", "missing source anchor", "symbolic source anchor", "wrong source identity", "wrong candidate tree", "missing link", "unreadable link", "contradictory link", "cycle", "changed predecessor", "changed successor", "native safety refusal", "unreadable findings", "ancestral safety refusal", "ancestral unreadable findings"} {
		t.Run(change, func(t *testing.T) {
			manager, database, repo, request, gate, adoption := authoredTerminalAdoptionFixture(t, nil)
			connection, err := sql.Open("sqlite", manager.paths.DB())
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			if _, err := connection.Exec(`DROP TRIGGER terminal_adoptions_immutable`); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "unrecorded gate head":
				gitCmd(t, gate, "fetch", "--no-tags", repo.WorkingPath, request.Request.CandidateSHA)
				gitCmd(t, gate, "update-ref", "refs/heads/feature", request.Request.CandidateSHA)
			case "moved source anchor":
				gitCmd(t, gate, "update-ref", adoption.SourceRef, adoption.GateHead)
			case "missing source anchor":
				gitCmd(t, gate, "update-ref", "-d", adoption.SourceRef)
			case "symbolic source anchor":
				gitCmd(t, gate, "symbolic-ref", adoption.SourceRef, "refs/heads/main")
			case "wrong source identity":
				adoption.SourceRef = "refs/heads/feature"
			case "wrong candidate tree":
				adoption.CandidateTree = strings.Repeat("b", 40)
			case "missing link":
				if _, err := connection.Exec(`DROP TRIGGER terminal_adoptions_no_delete`); err != nil {
					t.Fatal(err)
				}
				if _, err := connection.Exec(`DELETE FROM terminal_adoptions`); err != nil {
					t.Fatal(err)
				}
			case "unreadable link":
				if _, err := connection.Exec(`UPDATE terminal_adoptions SET event_json = '{'`); err != nil {
					t.Fatal(err)
				}
			case "contradictory link":
				adoption.SuccessorID = adoption.Snapshot.Run.ID
			case "cycle":
				adoption.Snapshot.Run.ID = adoption.SuccessorID
			case "changed predecessor":
				adoption.Snapshot.Run.HeadSHA = adoption.GateHead
			case "changed successor":
				if _, err := connection.Exec(`UPDATE runs SET launch_nonce = 'changed' WHERE id = ?`, adoption.SuccessorID); err != nil {
					t.Fatal(err)
				}
			case "native safety refusal", "unreadable findings", "ancestral safety refusal", "ancestral unreadable findings":
				stepID := adoption.Snapshot.Steps[0].ID
				if strings.HasPrefix(change, "ancestral") {
					if _, err := connection.Exec(`DROP TRIGGER terminal_predecessor_step_update`); err != nil {
						t.Fatal(err)
					}
				} else {
					step, err := database.InsertStepResult(adoption.SuccessorID, types.StepTest)
					if err != nil {
						t.Fatal(err)
					}
					stepID = step.ID
				}
				findings := `{"findings":[{"id":"agent-safety-refusal","description":"native safety refusal"}]}`
				if strings.Contains(change, "unreadable") {
					findings = `{`
				}
				if err := database.SetStepFindings(stepID, findings); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(change, "ancestral") {
					snapshot, err := database.ReadContinuationSnapshot(adoption.Snapshot.Run.ID)
					if err != nil {
						t.Fatal(err)
					}
					adoption.Snapshot = *snapshot
				}
			}
			if change != "missing link" && change != "unreadable link" {
				payload, err := json.Marshal(adoption)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := connection.Exec(`UPDATE terminal_adoptions SET event_json = ?`, string(payload)); err != nil {
					t.Fatal(err)
				}
			}
			snapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
			if err != nil {
				t.Fatal(err)
			}
			request.Request.SnapshotDigest = snapshot.Digest()
			request.Request.LaunchNonce = *snapshot.Run.LaunchNonce
			before, err := database.GetRunsByRepo(repo.ID)
			if err != nil {
				t.Fatal(err)
			}
			refs := gitOutput(t, gate, "for-each-ref", "--format=%(refname) %(objectname) %(symref)")

			result, err := manager.validateAuthored(t.Context(), request, os.Getpid())

			if err == nil {
				t.Fatalf("broken terminal adoption admitted: %+v", result)
			}
			after, readErr := database.GetRunsByRepo(repo.ID)
			if readErr != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal changed run history: %v", readErr)
			}
			status, statusErr := git.Run(t.Context(), repo.WorkingPath, "status", "--porcelain=v1")
			if gitOutput(t, gate, "for-each-ref", "--format=%(refname) %(objectname) %(symref)") != refs || gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD") != request.Request.CandidateSHA || statusErr != nil || status != "" {
				t.Fatal("refusal changed refs or authored source")
			}
			if event, err := database.GetValidationAdmission(request.Request.PredecessorID); err != nil || event != nil {
				t.Fatalf("refusal recorded admission/accounting: %+v %v", event, err)
			}
		})
	}
}

func TestAuthoredAdmissionRefusesAnAdoptionAnchorChangedDuringAdmission(t *testing.T) {
	var gate, sourceRef, originalHead string
	manager, database, repo, request, gateDir, adoption := authoredTerminalAdoptionFixture(t, func() []pipeline.Step {
		gitCmd(t, gate, "update-ref", sourceRef, originalHead)
		return []pipeline.Step{&mockPassStep{name: types.StepReview}}
	})
	gate, sourceRef, originalHead = gateDir, adoption.SourceRef, adoption.GateHead
	before, err := database.GetRunsByRepo(repo.ID)
	if err != nil {
		t.Fatal(err)
	}

	_, err = manager.validateAuthored(t.Context(), request, os.Getpid())

	if err == nil || !strings.Contains(err.Error(), "terminal adoption anchor") {
		t.Fatalf("changed source anchor was accepted: %v", err)
	}
	after, err := database.GetRunsByRepo(repo.ID)
	if err != nil || !reflect.DeepEqual(before, after) || gitOutput(t, gate, "rev-parse", "refs/heads/feature") != originalHead {
		t.Fatalf("anchor race changed run history or gate head: %v", err)
	}
}

func authoredTerminalAdoptionFixture(t *testing.T, factory StepFactory) (*RunManager, *db.DB, *db.Repo, ipc.ValidateAuthoredParams, string, *db.TerminalAdoption) {
	t.Helper()
	manager, database, repo, request, gate := authoredAdmissionFixture(t, factory)
	if err := database.UpdateRunHeadSHA(request.Request.PredecessorID, request.Request.CandidateSHA); err != nil {
		t.Fatal(err)
	}
	step, err := database.InsertStepResult(request.Request.PredecessorID, types.StepReview)
	if err != nil {
		t.Fatal(err)
	}
	findings, selected := `{"findings":[{"id":"old-repair","description":"old native repair"}]}`, `["old-repair"]`
	round, err := database.InsertStepRound(step.ID, 1, "initial", &findings, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetStepRoundSelection(round.ID, &selected, db.RoundSelectionSourceUser); err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.ReadContinuationSnapshot(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := request.Request.LaunchAssertion.Verify(request.Request.LaunchAssertion.TrustedSHA, request.Request.LaunchAssertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	successorID := ulid.Make().String()
	gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
	sourceRef := "refs/no-mistakes/terminal-candidate/" + successorID
	gitCmd(t, gate, "fetch", "--no-tags", repo.WorkingPath, request.Request.CandidateSHA)
	gitCmd(t, gate, "update-ref", sourceRef, request.Request.CandidateSHA)
	adoption, err := database.AdoptTerminalCandidate(t.Context(), db.TerminalAdoption{
		Snapshot: *snapshot, SuccessorID: successorID, CandidateSHA: request.Request.CandidateSHA, CandidateTree: request.Request.CandidateTree,
		SourceRef: sourceRef, GateHead: gateHead, CallerDir: request.CallerDir, CallerHead: gateHead,
		Reason: "validate the retained terminal source", Operator: "fixture", Assertion: request.Request.LaunchAssertion, Proof: proof,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateRunStatus(successorID, types.RunCancelled); err != nil {
		t.Fatal(err)
	}
	if err := database.SetRunCustodyReturned(successorID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("additive correction after returned adoption custody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo.WorkingPath, "commit", "-am", "correct adopted source")
	predecessor, err := database.ReadTerminalSnapshot(successorID)
	if err != nil {
		t.Fatal(err)
	}
	request.Request.PredecessorID, request.Request.SnapshotDigest = successorID, predecessor.Digest()
	request.Request.LaunchNonce = *predecessor.Run.LaunchNonce
	request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
	request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
	return manager, database, repo, request, gate, adoption
}

func (step *authoredFixtureStep) Name() types.StepName { return step.name }
func (step *authoredFixtureStep) Execute(*pipeline.StepContext) (*pipeline.StepOutcome, error) {
	step.calls.Add(1)
	if step.err != nil {
		return nil, step.err
	}
	return &pipeline.StepOutcome{}, nil
}

func authoredAdmissionFixture(t *testing.T, factory StepFactory) (*RunManager, *db.DB, *db.Repo, ipc.ValidateAuthoredParams, string) {
	t.Helper()
	return authoredAdmissionFixtureFor(t, factory, assertedLaunch)
}

func authoredAdmissionFixtureFor(t *testing.T, factory StepFactory, configure launchConfigurer) (*RunManager, *db.DB, *db.Repo, ipc.ValidateAuthoredParams, string) {
	t.Helper()
	return authoredAdmissionFixtureWithEnv(t, factory, configure, nil)
}

// authoredAdmissionFixtureWithEnv is the fixture whose parent run recorded
// agentEnv at its start.
func authoredAdmissionFixtureWithEnv(t *testing.T, factory StepFactory, configure launchConfigurer, agentEnv map[string]string) (*RunManager, *db.DB, *db.Repo, ipc.ValidateAuthoredParams, string) {
	t.Helper()
	manager, root, database, repo, head, _, global := launchAssertionFixture(t, factory)
	gitCmd(t, root.RepoDir(repo.ID), "config", "url."+filepath.ToSlash(root.RepoDir(repo.ID))+".insteadOf", repo.UpstreamURL)
	gitCmd(t, root.RepoDir(repo.ID), "remote", "set-url", "origin", repo.UpstreamURL)
	assertion, trustedSHA := configure(t, root, repo, head, global)
	proof, err := assertion.Verify(head, assertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	intent := db.RunIntent{Summary: "Validate the declared authored source", Source: db.RunIntentSourceAgent, Score: 1}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(intent.Summary)))
	parent, err := database.InsertLaunchedRun(repo.ID, "feature", head, head, &intent, "original-launch", "original-generation", digest, "", true, nil, db.RunPRText{}, nil, agentEnv, assertion, proof)
	if err != nil {
		t.Fatal(err)
	}
	pinIntentCheck(t, database, parent.ID)
	if err := database.UpdateRunErrorStatus(parent.ID, types.RunCancelReasonAbortedByUser, types.RunCancelled); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo.WorkingPath, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("declared candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo.WorkingPath, "add", "authored.txt")
	gitCmd(t, repo.WorkingPath, "commit", "-m", "author correction")
	snapshot, err := database.ReadTerminalSnapshot(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	caller, err := realpath.Resolve(repo.WorkingPath)
	if err != nil {
		t.Fatal(err)
	}
	fresh := *assertion
	fresh.TrustedSHA = trustedSHA
	request := authoredvalidation.Request{PredecessorID: parent.ID, SnapshotDigest: snapshot.Digest(), RepoID: repo.ID, Branch: "feature", CallerDir: caller,
		CandidateSHA: gitOutput(t, caller, "rev-parse", "HEAD"), CandidateTree: gitOutput(t, caller, "rev-parse", "HEAD^{tree}"), LaunchNonce: "original-launch", ValidationGeneration: "original-generation", IntentDigest: digest,
		ControllerPolicy: authoredvalidation.ControllerPolicy{SHA256: strings.Repeat("a", 64), Class: "ordinary", ReviewCycles: 2}, LaunchAssertion: &fresh, HistoricalSourceCompleteness: "unknown", Reason: "Validate this authored candidate without certifying historical lost source"}
	return manager, database, repo, ipc.ValidateAuthoredParams{Request: request, CallerDir: caller}, root.RepoDir(repo.ID)
}

func TestAuthoredAdmissionSchedulesEveryStageFreshWithoutMovingSourceOrPredecessor(t *testing.T) {
	var calls atomic.Int32
	factory := func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	}
	manager, database, repo, request, gate := authoredAdmissionFixture(t, factory)
	before, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
	result, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	if err != nil || !result.Started {
		t.Fatalf("admission: %+v %v", result, err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted || calls.Load() != int32(len(steps.AllSteps())) {
		t.Fatalf("fresh stages: status=%s calls=%d", child.Status, calls.Load())
	}
	after, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("predecessor was changed: %v", err)
	}
	if gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD") != request.Request.CandidateSHA || gitOutput(t, gate, "rev-parse", "refs/heads/feature") != gateHead {
		t.Fatal("admission overwrote an author or gate branch")
	}
	status, err := git.Run(context.Background(), repo.WorkingPath, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil || status != "" {
		t.Fatal("admission dirtied the author source")
	}
	replay, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	if err != nil || replay.Started || replay.Receipt.RunID != child.ID || calls.Load() != int32(len(steps.AllSteps())) {
		t.Fatalf("repeat restarted completed validation: %+v %v", replay, err)
	}
	if _, err := manager.startRun(context.Background(), repo, request.Request.Branch, child.HeadSHA, child.BaseSHA, "fresh", nil, "fresh budget", "", true, "", nil); err == nil {
		t.Fatal("ordinary fresh launch escaped validation-only lineage")
	}
}

// TestAuthoredAdmissionRunsANewSelectionWithThePredecessorProof pins issue
// #492 through the daemon: once the model a predecessor launched on is gone,
// its authored successor proves that original selection and is applied, proven
// against the current trusted commit, recorded and run on its own.
func TestAuthoredAdmissionRunsANewSelectionWithThePredecessorProof(t *testing.T) {
	var calls atomic.Int32
	factory := func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	}
	manager, database, _, request, _ := authoredAdmissionFixture(t, factory)
	parent, err := database.GetRun(request.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	original := *parent.LaunchAssertion
	request.Request.PredecessorLaunchAssertion = &original
	selection := agentcfg.Selection{Harness: types.AgentCodex, Model: "successor", Effort: agentcfg.EffortXHigh, ServiceTier: "default"}
	request.Request.LaunchAssertion = &launchassert.Expectation{TrustedSHA: request.Request.LaunchAssertion.TrustedSHA, Profiles: map[string][]agentcfg.Selection{"primary": {selection}, "reviewer": {selection}, "fixer": {selection}}, Apply: true}

	result, err := manager.validateAuthored(context.Background(), request, os.Getpid())

	if err != nil || !result.Started {
		t.Fatalf("admission with the predecessor proof: %+v %v", result, err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted || calls.Load() != int32(len(steps.AllSteps())) {
		t.Fatalf("successor: status=%s calls=%d", child.Status, calls.Load())
	}
	if !child.LaunchAssertion.Matches(request.Request.LaunchAssertion) || child.LaunchAssertionProof == nil {
		t.Fatalf("successor selection = %+v, want the proven new selection", child.LaunchAssertion)
	}
	replay, err := manager.validateAuthored(context.Background(), request, os.Getpid())
	if err != nil || replay.Started || replay.Receipt.RunID != child.ID {
		t.Fatalf("exact replay = %+v %v, want the same child", replay, err)
	}
}

func TestAuthoredAdmissionRefusesSourceAndLaunchMismatchesWithoutMutation(t *testing.T) {
	for _, change := range []string{"dirty", "untracked hidden by config", "wrong tree", "wrong branch", "wrong repository", "wrong trusted repository", "unrelated gate head", "stale snapshot", "wrong generation", "wrong launch", "unauthenticated", "native safety refusal", "unreadable findings"} {
		t.Run(change, func(t *testing.T) {
			manager, database, repo, request, gate := authoredAdmissionFixture(t, nil)
			operator := os.Getpid()
			switch change {
			case "dirty":
				if err := os.WriteFile(filepath.Join(repo.WorkingPath, "test.txt"), []byte("dirty"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "untracked hidden by config":
				gitCmd(t, repo.WorkingPath, "config", "status.showUntrackedFiles", "no")
				if err := os.WriteFile(filepath.Join(repo.WorkingPath, "untracked.txt"), []byte("untracked"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "wrong tree":
				request.Request.CandidateTree = strings.Repeat("b", 40)
			case "wrong branch":
				request.Request.Branch = "other"
			case "wrong repository":
				request.Request.RepoID = "other"
			case "wrong trusted repository":
				gitCmd(t, gate, "remote", "set-url", "origin", "https://example.invalid/wrong.git")
			case "unrelated gate head":
				gitCmd(t, gate, "fetch", "--no-tags", repo.WorkingPath, request.Request.CandidateSHA)
				gitCmd(t, gate, "update-ref", "refs/heads/feature", request.Request.CandidateSHA)
			case "stale snapshot":
				request.Request.SnapshotDigest = strings.Repeat("b", 64)
			case "wrong generation":
				request.Request.ValidationGeneration = "other"
			case "wrong launch":
				request.Request.LaunchAssertion.Profiles["primary"][0].Model = "other"
			case "unauthenticated":
				operator = 0
			case "native safety refusal", "unreadable findings":
				step, err := database.InsertStepResult(request.Request.PredecessorID, types.StepTest)
				if err != nil {
					t.Fatal(err)
				}
				findings := `{"findings":[{"id":"agent-safety-refusal","severity":"error","description":"native provider refused execution","action":"ask-user"}]}`
				if change == "unreadable findings" {
					findings = `{"findings":`
				}
				if err := database.SetStepFindings(step.ID, findings); err != nil {
					t.Fatal(err)
				}
				snapshot, err := database.ReadTerminalSnapshot(request.Request.PredecessorID)
				if err != nil {
					t.Fatal(err)
				}
				request.Request.SnapshotDigest = snapshot.Digest()
			}
			before, err := database.GetRunsByRepo(repo.ID)
			if err != nil {
				t.Fatal(err)
			}
			gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := manager.validateAuthored(ctx, request, operator); err == nil {
				t.Fatal("accepted mismatched admission")
			}
			after, err := database.GetRunsByRepo(repo.ID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal changed run history: %v", err)
			}
			if gitOutput(t, gate, "rev-parse", "refs/heads/feature") != gateHead {
				t.Fatal("refusal moved the gate branch")
			}
		})
	}
}

// Init records the gate's origin as git resolves it through url.*.insteadOf,
// while the registry keeps the clone's literal origin; both name one repository.
func TestAuthoredAdmissionAcceptsAnOriginRewrittenAtInit(t *testing.T) {
	for _, test := range []struct {
		name           string
		scope          string
		isOtherOrigin  bool
		shouldAdmitRun bool
	}{
		{name: "global rewrite", scope: "--global", shouldAdmitRun: true},
		{name: "clone rewrite", scope: "--local", shouldAdmitRun: true},
		{name: "rewrite with an unrelated gate origin", scope: "--global", isOtherOrigin: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
			var calls atomic.Int32
			factory := func() []pipeline.Step {
				var result []pipeline.Step
				for _, step := range steps.AllSteps() {
					result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
				}
				return result
			}
			manager, database, repo, request, gate := authoredAdmissionFixture(t, factory)
			gitCmd(t, repo.WorkingPath, "remote", "add", "origin", repo.UpstreamURL)
			gitCmd(t, repo.WorkingPath, "config", test.scope, "url."+filepath.ToSlash(gate)+".insteadOf", repo.UpstreamURL)
			initOrigin := gitOutput(t, repo.WorkingPath, "remote", "get-url", "origin")
			if initOrigin == repo.UpstreamURL {
				t.Fatal("fixture rewrite did not apply")
			}
			if test.isOtherOrigin {
				initOrigin = filepath.ToSlash(filepath.Join(t.TempDir(), "other.git"))
				gitCmd(t, "", "init", "--bare", initOrigin)
			}
			gitCmd(t, gate, "remote", "set-url", "origin", initOrigin)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			result, err := manager.validateAuthored(ctx, request, os.Getpid())
			if !test.shouldAdmitRun {
				if err == nil || !strings.Contains(err.Error(), "trusted source repository differs from the registered repository") {
					t.Fatalf("admitted an unrelated trusted source: %v", err)
				}
				return
			}
			if err != nil || !result.Started {
				t.Fatalf("admission: %+v %v", result, err)
			}
			child := waitForRunTerminalState(t, database, result.Receipt.RunID)
			if child.Status != types.RunCompleted || calls.Load() != int32(len(steps.AllSteps())) {
				t.Fatalf("fresh stages: status=%s calls=%d", child.Status, calls.Load())
			}
		})
	}
}

// A published authored child must bind the registered push target, the one a
// later admission proves, whichever origin form init stored on the gate.
func TestAuthoredAdmissionContinuesAChildPublishedThroughEitherInitOrigin(t *testing.T) {
	for _, test := range []struct {
		name              string
		isRewrittenAtInit bool
	}{
		{name: "literal gate origin"},
		{name: "gate origin rewritten at init", isRewrittenAtInit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
			t.Setenv("PATH", writeMockGHNoPR(t, t.TempDir())+string(os.PathListSeparator)+os.Getenv("PATH"))
			const prURL = "https://github.com/test/repo/pull/17"
			var calls atomic.Int32
			manager, database, repo, request, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
				return []pipeline.Step{&authoredFixtureStep{name: types.StepReview, calls: &calls}, &authoredPublishStep{prURL: prURL}}
			})
			published := filepath.ToSlash(filepath.Join(shortTempDir(t), "published.git"))
			gitCmd(t, "", "init", "--bare", published)
			gitCmd(t, gate, "push", published, "refs/heads/main")
			gitCmd(t, gate, "config", "--unset", "url."+filepath.ToSlash(gate)+".insteadOf")
			gitCmd(t, repo.WorkingPath, "config", "--global", "url."+published+".insteadOf", repo.UpstreamURL)
			gitCmd(t, repo.WorkingPath, "remote", "add", "origin", repo.UpstreamURL)
			if test.isRewrittenAtInit {
				gitCmd(t, gate, "remote", "set-url", "origin", gitOutput(t, repo.WorkingPath, "remote", "get-url", "origin"))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			first, err := manager.validateAuthored(ctx, request, os.Getpid())
			if err != nil || !first.Started {
				t.Fatalf("first admission: %+v %v", first, err)
			}
			child := waitForRunTerminalState(t, database, first.Receipt.RunID)
			if child.Status != types.RunCompleted || child.LastPushedSHA == nil || *child.LastPushedSHA != request.Request.CandidateSHA {
				t.Fatalf("authored child did not publish its candidate: status=%s error=%v", child.Status, deref(child.Error))
			}
			// The terminal row lands before the manager releases the child's
			// executor, and admission refuses a predecessor with a live executor.
			manager.wg.Wait()
			childSnapshot, err := database.ReadTerminalSnapshot(child.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo.WorkingPath, "authored.txt"), []byte("follow-up after PR review\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitCmd(t, repo.WorkingPath, "commit", "-am", "author follow-up")
			request.Request.PredecessorID, request.Request.SnapshotDigest, request.Request.LaunchNonce = child.ID, childSnapshot.Digest(), *childSnapshot.Run.LaunchNonce
			request.Request.PublishedHeadSHA, request.Request.PushGeneration, request.Request.PushTargetFingerprint = *child.LastPushedSHA, *child.PushGeneration, *child.PushTargetFingerprint
			request.Request.CandidateSHA = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD")
			request.Request.CandidateTree = gitOutput(t, repo.WorkingPath, "rev-parse", "HEAD^{tree}")
			originalOutput := authoredPRCommandOutput
			t.Cleanup(func() { authoredPRCommandOutput = originalOutput })
			authoredPRCommandOutput = func(*exec.Cmd) ([]byte, error) {
				return []byte(fmt.Sprintf(`{"html_url":%q,"state":"open","head":{"sha":%q,"ref":"feature","repo":{"full_name":"test/repo"}},"base":{"ref":"main","repo":{"full_name":"test/repo"}}}`, prURL, *child.LastPushedSHA)), nil
			}

			continuation, err := manager.validateAuthored(ctx, request, os.Getpid())

			if err != nil || !continuation.Started || continuation.Receipt.RunID == child.ID {
				t.Fatalf("continuation from the published authored child: %+v %v", continuation, err)
			}
			waitForRunTerminalState(t, database, continuation.Receipt.RunID)
		})
	}
}

// authoredPublishStep stands in for Review's approval and the PR step's open
// PR around the real Push step.
type authoredPublishStep struct{ prURL string }

func (step *authoredPublishStep) Name() types.StepName { return types.StepPush }
func (step *authoredPublishStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	if err := sctx.DB.UpdateRunReviewApprovedHeadSHA(sctx.Run.ID, sctx.Run.HeadSHA); err != nil {
		return nil, err
	}
	outcome, err := (&steps.PushStep{}).Execute(sctx)
	if err != nil {
		return nil, err
	}
	if err := sctx.DB.UpdateRunPRURL(sctx.Run.ID, step.prURL); err != nil {
		return nil, err
	}
	return outcome, sctx.DB.UpdateRunPRState(sctx.Run.ID, "open")
}

func TestAuthoredAnchorFailureBeforeAcceptanceAllowsExactRetry(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	})
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(hooks, "reference-transaction")
	script := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n  while read old new ref; do\n    case \"$ref\" in refs/no-mistakes/authored-candidate/*) exit 1;; esac\n  done\nfi\nexit 0\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.validateAuthored(context.Background(), params, os.Getpid()); err == nil {
		t.Fatal("anchor refusal accepted the admission")
	}
	runs, err := database.GetRunsByRepo(repo.ID)
	if err != nil || len(runs) != 1 || calls.Load() != 0 {
		t.Fatalf("anchor failure left child or ran steps: %d runs, %d calls, %v", len(runs), calls.Load(), err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	result, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || result == nil || !result.Started {
		t.Fatalf("exact retry after anchor failure = %+v, %v", result, err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted {
		t.Fatalf("retried child status = %s", child.Status)
	}
}

func TestAuthoredPendingReplayCanRetryAfterCandidateAnchorLock(t *testing.T) {
	review := &mockPassStep{name: types.StepReview}
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		return []pipeline.Step{review}
	})
	snapshot, err := database.ReadTerminalSnapshot(params.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := params.Request.LaunchAssertion.Verify(params.Request.LaunchAssertion.TrustedSHA, params.Request.LaunchAssertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := database.AcceptValidationAdmission(context.Background(), db.ValidationAdmission{
		Request: params.Request, Snapshot: *snapshot, AssertionProof: proof, Operator: "fixture",
		WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Steps: []types.StepName{types.StepReview},
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	lock := filepath.Join(gate, filepath.FromSlash(ref)+".lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := manager.validateAuthored(context.Background(), params, os.Getpid()); err == nil || !strings.Contains(err.Error(), ref) {
		t.Fatalf("pending replay with locked candidate ref = %v", err)
	}
	if err := database.ValidatePendingAdmission(event); err != nil || review.execCnt.Load() != 0 {
		t.Fatalf("anchor refusal changed or ran the pending child: %v", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	result, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || result == nil || !result.Started || result.Receipt.RunID != event.ChildID {
		t.Fatalf("exact retry of the pending child = %+v, %v", result, err)
	}
	child := waitForRunTerminalState(t, database, event.ChildID)
	if child.Status != types.RunCompleted || review.execCnt.Load() != 1 || gitOutput(t, gate, "rev-parse", ref) != params.Request.CandidateSHA {
		t.Fatalf("retried child status = %s, review calls = %d", child.Status, review.execCnt.Load())
	}
}

func TestConcurrentAuthoredAdmissionSharesOnePreanchoredChild(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	})
	type outcome struct {
		result *ipc.ValidateAuthoredResult
		err    error
	}
	ready := make(chan struct{})
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			<-ready
			result, err := manager.validateAuthored(context.Background(), params, os.Getpid())
			results <- outcome{result, err}
		}()
	}
	close(ready)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.result == nil || second.result == nil || first.result.Receipt.RunID != second.result.Receipt.RunID {
		t.Fatalf("concurrent results = %+v / %+v", first, second)
	}
	event, err := database.GetValidationAdmission(params.Request.PredecessorID)
	if err != nil || event == nil || event.ID != params.Request.Digest() {
		t.Fatalf("admission = %+v, %v", event, err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	got, err := git.Run(context.Background(), gate, "rev-parse", ref+"^{commit}")
	if err != nil || got != params.Request.CandidateSHA {
		t.Fatalf("anchor = %q, %v, want %q", got, err, params.Request.CandidateSHA)
	}
	runs, err := database.GetRunsByRepo(repo.ID)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs = %d, %v", len(runs), err)
	}
	child := waitForRunTerminalState(t, database, first.result.Receipt.RunID)
	if child.Status != types.RunCompleted {
		t.Fatalf("child status = %s", child.Status)
	}
}

type authoredStageExecution struct {
	runID string
	stage types.StepName
}

type authoredRecordingStep struct {
	name       types.StepName
	executions *[]authoredStageExecution
}

func (step *authoredRecordingStep) Name() types.StepName { return step.name }

func (step *authoredRecordingStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	*step.executions = append(*step.executions, authoredStageExecution{runID: sctx.Run.ID, stage: step.name})
	return &pipeline.StepOutcome{}, nil
}

func TestTerminalValidationReattestsOnlyUnstartedMissingAdmissionAnchor(t *testing.T) {
	var executions []authoredStageExecution
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredRecordingStep{name: step.Name(), executions: &executions})
		}
		return result
	})
	snapshot, err := database.ReadTerminalSnapshot(params.Request.PredecessorID)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := params.Request.LaunchAssertion.Verify(params.Request.LaunchAssertion.TrustedSHA, params.Request.LaunchAssertion.Profiles)
	if err != nil {
		t.Fatal(err)
	}
	proposal := db.ValidationAdmission{Request: params.Request, Snapshot: *snapshot, AssertionProof: proof, WorktreeRoot: filepath.Join(t.TempDir(), "worktrees"), Operator: "fixture"}
	event, _, err := database.AcceptValidationAdmission(context.Background(), proposal)
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + event.ID
	reason := "authored admission setup failed before the child started: recovery anchor " + ref + " exists but is not the verified commit " + params.Request.CandidateSHA + ": context deadline exceeded"
	if err := database.FailPendingValidationAdmission(event.ChildID, reason); err != nil {
		t.Fatal(err)
	}
	child, err := database.GetRun(event.ChildID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, child.ID); err == nil {
		t.Fatal("strict inspection accepted a missing anchor")
	}
	loss := &authoredvalidation.MissingAnchorAttestation{Ref: ref, CandidateSHA: params.Request.CandidateSHA, PriorVerification: "unknown", Reason: "operator accepts the missing anchor and unknown prior verification"}
	anchors, err := branchsync.TerminalValidationAnchorsWithAttestation(context.Background(), database, gate, repo.WorkingPath, child.ID, loss, nil)
	if err != nil {
		t.Fatal(err)
	}
	childSnapshot, err := database.ReadTerminalSnapshot(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	params.Request.PredecessorID, params.Request.SnapshotDigest, params.Request.LaunchNonce = child.ID, childSnapshot.Digest(), *child.LaunchNonce
	params.Request.ValidationGeneration = *child.LaunchValidationGeneration
	params.Request.TerminalGeneration, params.Request.AcceptUnknownSource = "explicit-missing-anchor-loss", true
	params.Request.LaunchAssertion.Apply = true
	params.Request.SourceAnchors, params.Request.MissingAnchorAttestation = anchors, loss
	result, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || result == nil || !result.Started {
		t.Fatalf("reattested validation = %+v, %v", result, err)
	}
	successor := waitForRunTerminalState(t, database, result.Receipt.RunID)
	manager.wg.Wait()
	var expected []authoredStageExecution
	for _, stage := range []types.StepName{"intent", "rebase", "review", "test", "document", "lint", "push", "pr", "ci"} {
		expected = append(expected, authoredStageExecution{runID: successor.ID, stage: stage})
	}
	if successor.Status != types.RunCompleted || !reflect.DeepEqual(executions, expected) {
		t.Fatalf("successor status = %s, stages = %v, want %v", successor.Status, executions, expected)
	}
	family, err := database.ValidationFamily(successor.ID)
	if err != nil || family == nil || len(family.MissingAnchorAttestations) != 1 || family.MissingAnchorAttestations[0] != *loss {
		t.Fatalf("loss receipt not visible in validation family: %+v, %v", family, err)
	}
	if _, exists, err := git.DirectRefTarget(context.Background(), gate, ref); err != nil || exists {
		t.Fatalf("historical missing ref was changed: exists=%v err=%v", exists, err)
	}
	if _, err := branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, successor.ID); err != nil {
		t.Fatalf("loss receipt not carried forward: %v", err)
	}
	gateHead := gitOutput(t, gate, "rev-parse", "refs/heads/feature")
	gitCmd(t, gate, "update-ref", ref, gateHead)
	if _, err := branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, successor.ID); err == nil {
		t.Fatal("accepted an attested ref restored to a different commit")
	}
	gitCmd(t, gate, "update-ref", "refs/no-mistakes/restore-target", params.Request.CandidateSHA)
	gitCmd(t, gate, "symbolic-ref", ref, "refs/no-mistakes/restore-target")
	if _, err := branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, successor.ID); err == nil {
		t.Fatal("accepted an attested ref restored as a symbolic ref to the candidate")
	}
	gitCmd(t, gate, "update-ref", "--no-deref", "-d", ref)
	looseRef := filepath.Join(gate, filepath.FromSlash(ref))
	if err := os.MkdirAll(filepath.Dir(looseRef), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(looseRef, []byte("corrupt ref\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, successor.ID); err == nil {
		t.Fatal("accepted an unreadable attested ref as missing")
	}
	if err := os.Remove(looseRef); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, gate, "update-ref", ref, params.Request.CandidateSHA)
	restored, err := branchsync.TerminalValidationAnchors(context.Background(), database, gate, repo.WorkingPath, successor.ID)
	if err != nil || restored["gate/"+ref] != params.Request.CandidateSHA {
		t.Fatalf("exact restored anchor = %v, %v", restored, err)
	}
	if _, err := branchsync.TerminalValidationAnchorsWithAttestation(context.Background(), database, gate, repo.WorkingPath, child.ID, loss, nil); err == nil {
		t.Fatal("accepted a new attestation for the restored anchor")
	}
	replay, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || replay == nil || replay.Started || replay.Receipt.RunID != successor.ID || replay.Family == nil || !reflect.DeepEqual(replay.Family.MissingAnchorAttestations, []authoredvalidation.MissingAnchorAttestation{*loss}) {
		t.Fatalf("restoring the ref changed or invalidated the recorded admission: %+v, %v", replay, err)
	}
}

func TestTerminalValidationReplaysPendingDescendantAfterAttestedAnchorReturns(t *testing.T) {
	review := &mockPassStep{name: types.StepReview}
	manager, database, repo, params, gate := terminalValidationFixture(t, func() []pipeline.Step {
		return []pipeline.Step{review}
	})
	acceptPending := func() *db.ValidationAdmission {
		t.Helper()
		snapshot, err := database.ReadTerminalSnapshot(params.Request.PredecessorID)
		if err != nil {
			t.Fatal(err)
		}
		selection := params.Request.LaunchAssertion
		proof, err := selection.Verify(selection.TrustedSHA, selection.Profiles)
		if err != nil {
			t.Fatal(err)
		}
		event, _, err := database.AcceptValidationAdmission(t.Context(), db.ValidationAdmission{
			Request: params.Request, Snapshot: *snapshot, AssertionProof: proof, Operator: "fixture",
			WorktreeRoot: filepath.Dir(manager.paths.WorktreeDir(repo.ID, "pending")), Steps: []types.StepName{types.StepReview},
		})
		if err != nil {
			t.Fatal(err)
		}
		return event
	}
	rebind := func(predecessorID, generation string, loss *authoredvalidation.MissingAnchorAttestation) {
		t.Helper()
		snapshot, err := database.ReadTerminalSnapshot(predecessorID)
		if err != nil {
			t.Fatal(err)
		}
		params.Request.PredecessorID, params.Request.SnapshotDigest = predecessorID, snapshot.Digest()
		params.Request.LaunchNonce, params.Request.ValidationGeneration = *snapshot.Run.LaunchNonce, *snapshot.Run.LaunchValidationGeneration
		params.Request.TerminalGeneration, params.Request.MissingAnchorAttestation = generation, loss
		params.Request.SourceAnchors, err = branchsync.TerminalValidationAnchorsWithAttestation(t.Context(), database, gate, repo.WorkingPath, predecessorID, loss, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	interrupted := acceptPending()
	ref := "refs/no-mistakes/authored-candidate/" + interrupted.ID
	loss := &authoredvalidation.MissingAnchorAttestation{Ref: ref, CandidateSHA: params.Request.CandidateSHA, PriorVerification: "unknown", Reason: "operator accepts prior verification as unknown"}
	reason := fmt.Sprintf("authored admission setup failed before the child started: recovery anchor %s exists but is not the verified commit %s: context deadline exceeded", ref, loss.CandidateSHA)
	if err := database.FailPendingValidationAdmission(interrupted.ChildID, reason); err != nil {
		t.Fatal(err)
	}
	rebind(interrupted.ChildID, "attested-loss", loss)
	attested := acceptPending()
	boundRef := "refs/no-mistakes/authored-candidate/" + attested.ID
	gitCmd(t, gate, "update-ref", boundRef, loss.CandidateSHA)
	if err := database.FailPendingValidationAdmission(attested.ChildID, "authored admission setup failed before the child started: worktree setup interrupted"); err != nil {
		t.Fatal(err)
	}
	rebind(attested.ChildID, "pending-descendant", nil)
	pending := acceptPending()

	gitCmd(t, gate, "update-ref", ref, loss.CandidateSHA)
	extraRef := custody.RecoverySubmittedRef(attested.ChildID)
	gitCmd(t, gate, "update-ref", extraRef, loss.CandidateSHA)
	if _, err := manager.validateAuthored(t.Context(), params, os.Getpid()); err == nil {
		t.Fatal("replay accepted a new anchor without a loss attestation")
	}
	gitCmd(t, gate, "update-ref", "-d", extraRef)
	gitCmd(t, gate, "update-ref", "-d", boundRef)
	if _, err := manager.validateAuthored(t.Context(), params, os.Getpid()); err == nil {
		t.Fatal("replay accepted a missing bound anchor")
	}
	gitCmd(t, gate, "update-ref", boundRef, loss.CandidateSHA)

	result, err := manager.validateAuthored(t.Context(), params, os.Getpid())
	if err != nil || result == nil || !result.Started || result.Receipt.RunID != pending.ChildID || result.Family == nil || !reflect.DeepEqual(result.Family.MissingAnchorAttestations, []authoredvalidation.MissingAnchorAttestation{*loss}) {
		t.Fatalf("exact replay of pending descendant = %+v, %v", result, err)
	}
	child := waitForRunTerminalState(t, database, pending.ChildID)
	if child.Status != types.RunCompleted || review.execCnt.Load() != 1 {
		t.Fatalf("pending descendant = %s, review calls=%d", child.Status, review.execCnt.Load())
	}
}

func TestAuthoredPreanchorSurvivesRefusedAcceptanceForExactRetry(t *testing.T) {
	var calls atomic.Int32
	manager, database, repo, params, gate := authoredAdmissionFixture(t, func() []pipeline.Step {
		var result []pipeline.Step
		for _, step := range steps.AllSteps() {
			result = append(result, &authoredFixtureStep{name: step.Name(), calls: &calls})
		}
		return result
	})
	hooks := filepath.Join(gate, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	hook, dirty := filepath.Join(hooks, "reference-transaction"), filepath.Join(repo.WorkingPath, "interference.txt")
	script := "#!/bin/sh\nif [ \"$1\" = committed ]; then\n  while read old new ref; do\n    case \"$ref\" in refs/no-mistakes/authored-candidate/*) : > '" + filepath.ToSlash(dirty) + "';; esac\n  done\nfi\nexit 0\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.validateAuthored(context.Background(), params, os.Getpid()); err == nil || !strings.Contains(err.Error(), "clean") {
		t.Fatalf("post-anchor source change = %v", err)
	}
	runs, err := database.GetRunsByRepo(repo.ID)
	if err != nil || len(runs) != 1 || calls.Load() != 0 {
		t.Fatalf("refused admission left %d runs, %d calls, %v", len(runs), calls.Load(), err)
	}
	ref := "refs/no-mistakes/authored-candidate/" + params.Request.Digest()
	if got, err := git.Run(context.Background(), gate, "rev-parse", ref+"^{commit}"); err != nil || got != params.Request.CandidateSHA {
		t.Fatalf("preanchor = %q, %v", got, err)
	}
	if err := os.Remove(dirty); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	result, err := manager.validateAuthored(context.Background(), params, os.Getpid())
	if err != nil || result == nil || !result.Started {
		t.Fatalf("exact retry = %+v, %v", result, err)
	}
	child := waitForRunTerminalState(t, database, result.Receipt.RunID)
	if child.Status != types.RunCompleted {
		t.Fatalf("retried child status = %s", child.Status)
	}
}
