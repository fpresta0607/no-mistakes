package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/ipc"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/pipeline/steps"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// serveTestIPC serves server on a short socket path for the rest of the test.
func serveTestIPC(t *testing.T, server *ipc.Server) string {
	t.Helper()
	socketRoot, err := os.MkdirTemp("", "nm-hangup-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketRoot) })
	socket := paths.WithRoot(socketRoot).Socket()
	if err := server.Listen(socket); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.ServeReady() }()
	t.Cleanup(func() { server.Close(); <-served })
	return socket
}

type admissionOutcome struct {
	runID string
	err   error
}

// admitAfterClientHangsUp serves admit as method, holds the branch lock while
// a real IPC client calls it and gives up, releases the lock only once the
// server has seen the hang-up, and returns what the admission then did.
func admitAfterClientHangsUp(t *testing.T, manager *RunManager, repoID, method string, admit func(context.Context) (string, error)) admissionOutcome {
	t.Helper()
	admitted := make(chan context.Context, 1)
	outcomes := make(chan admissionOutcome, 1)
	server := ipc.NewServer()
	server.Handle(method, func(ctx context.Context, _ json.RawMessage) (interface{}, error) {
		admitted <- ctx
		runID, err := admit(ctx)
		outcomes <- admissionOutcome{runID: runID, err: err}
		return map[string]string{"run_id": runID}, err
	})
	socket := serveTestIPC(t, server)
	branchLock := manager.branchMutex(repoID, "feature")
	branchLock.Lock()
	isLocked := true
	t.Cleanup(func() {
		if isLocked {
			branchLock.Unlock()
		}
	})
	client, err := ipc.Dial(socket)
	if err != nil {
		t.Fatal(err)
	}
	// The client hangs up well before its own deadline, as an interrupted
	// caller does, so the admission meets the hang-up and not that deadline.
	hangUp, cancel := context.WithCancel(context.Background())
	defer time.AfterFunc(200*time.Millisecond, cancel).Stop()
	gaveUp := client.CallWithContext(hangUp, method, struct{}{}, nil, time.Minute)
	_ = client.Close()
	if !errors.Is(gaveUp, context.Canceled) {
		t.Fatalf("client call = %v, want it to give up waiting", gaveUp)
	}
	admission := <-admitted
	for wait := time.Now().Add(10 * time.Second); !ipc.ClientGone(admission) && time.Now().Before(wait); {
		time.Sleep(5 * time.Millisecond)
	}
	if !ipc.ClientGone(admission) {
		t.Fatal("the server never saw the client hang up")
	}
	branchLock.Unlock()
	isLocked = false
	return <-outcomes
}

// An admission whose client gave up while it waited for its branch lock used to
// create its run anyway once the lock came free, then fail writing the reply, so
// the client could not tell whether it had happened and a retry superseded the
// run it never heard of (#249). It now stops before it supersedes or creates
// anything, and a retry with the same launch nonce creates the one run.
func TestAdmissionWhoseClientHungUpCreatesNoRunAndARetryCreatesOne(t *testing.T) {
	for _, method := range []string{ipc.MethodStartFreshRun, ipc.MethodPushReceived} {
		t.Run(method, func(t *testing.T) {
			// Arrange
			step := &mockPassStep{name: types.StepReview}
			manager, root, database, repository, head, _, _ := launchAssertionFixture(t, func() []pipeline.Step { return []pipeline.Step{step} })
			const nonce, generation, intent = "hung-up", "generation", "admitted after its client left"
			admit := func(ctx context.Context) (string, error) {
				if method == ipc.MethodStartFreshRun {
					receipt, err := manager.HandleStartFreshRun(ctx, &ipc.StartFreshRunParams{
						RepoID: repository.ID, Branch: "feature", HeadSHA: head, Intent: intent,
						LaunchNonce: nonce, ValidationGeneration: generation,
					})
					return receipt.RunID, err
				}
				return manager.HandlePushReceived(ctx, &ipc.PushReceivedParams{
					Gate: root.RepoDir(repository.ID), Ref: "refs/heads/feature", Old: head, New: head, Intent: intent,
					LaunchNonce: nonce, ValidationGeneration: generation,
				})
			}
			before, err := database.GetRunsByRepo(repository.ID)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			stopped := admitAfterClientHangsUp(t, manager, repository.ID, method, admit)

			// Assert
			if !errors.Is(stopped.err, errAdmissionClientGone) || stopped.runID != "" {
				t.Fatalf("admission after the client left = (%q, %v), want a stop with no run", stopped.runID, stopped.err)
			}
			after, err := database.GetRunsByRepo(repository.ID)
			if err != nil || len(after) != len(before) {
				t.Fatalf("an admission whose client left created a run: %d runs before, %d after, err=%v", len(before), len(after), err)
			}
			if run, err := database.GetRunByLaunchNonce(repository.ID, "feature", nonce); err != nil || run != nil {
				t.Fatalf("an admission whose client left bound its nonce: %+v, err=%v", run, err)
			}
			retryRunID, err := admit(context.Background())
			if err != nil || retryRunID == "" {
				t.Fatalf("retry with the same nonce = (%q, %v), want the run created", retryRunID, err)
			}
			if run := waitForRunTerminalState(t, database, retryRunID); run.Status != types.RunCompleted || step.execCnt.Load() != 1 {
				t.Fatalf("retried run = %+v after %d step executions", run, step.execCnt.Load())
			}
		})
	}
}

// A plain push carries no launch nonce and its post-receive hook never
// retries, so its run is still created after the hook gave up waiting:
// stopping it would leave a moved gate ref that no run ever validates.
func TestPlainPushWhoseHookHungUpStillCreatesItsRun(t *testing.T) {
	// Arrange
	step := &mockPassStep{name: types.StepReview}
	manager, root, database, repository, head, _, _ := launchAssertionFixture(t, func() []pipeline.Step { return []pipeline.Step{step} })
	admit := func(ctx context.Context) (string, error) {
		return manager.HandlePushReceived(ctx, &ipc.PushReceivedParams{
			Gate: root.RepoDir(repository.ID), Ref: "refs/heads/feature", Old: head, New: head,
			Intent: "pushed while the hook gave up",
		})
	}

	// Act
	admitted := admitAfterClientHangsUp(t, manager, repository.ID, ipc.MethodPushReceived, admit)

	// Assert
	if admitted.err != nil || admitted.runID == "" {
		t.Fatalf("plain push after its hook left = (%q, %v), want its run created", admitted.runID, admitted.err)
	}
	if run := waitForRunTerminalState(t, database, admitted.runID); run.Status != types.RunCompleted || step.execCnt.Load() != 1 {
		t.Fatalf("plain push run = %+v after %d step executions", run, step.execCnt.Load())
	}
}

// An authored admission used to bound itself with its own two minutes, started
// after its client's, so a slow stage outlived the client and the refusal that
// names the stage reached nobody (#249). It now gives up before its client does.
func TestAuthoredAdmissionRefusalReachesAClientWithAShorterDeadline(t *testing.T) {
	// Arrange
	manager, _, _, request, gate := authoredAdmissionFixture(t, nil)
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
	server := ipc.NewServer()
	server.Handle(ipc.MethodValidateAuthored, func(ctx context.Context, _ json.RawMessage) (interface{}, error) {
		return manager.validateAuthored(ctx, request, os.Getpid())
	})
	client, err := ipc.Dial(serveTestIPC(t, server))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// Act
	err = client.CallWithTimeout(ipc.MethodValidateAuthored, struct{}{}, nil, 8*time.Second)

	// Assert
	if !isPresent(entered) {
		t.Fatalf("the gate's post-checkout hook never ran, so no stage outlived the client: %v", err)
	}
	var refusal *ipc.RPCError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "deadline while accepting the admission and preparing its worktree") {
		t.Fatalf("client received %v, want the admission's own refusal naming the stage", err)
	}
}

// A start held past its caller's 30-second read used to keep waiting after
// the caller gave up and was then dropped, so the caller had no reply and no
// run and could not tell a lost start from a late one (#563). It now stops at
// its caller's deadline with a refusal the caller reads and that says no run
// exists, and retries with the same launch nonce make exactly one run.
func TestStartHeldPastItsCallersDeadlineSaysNoRunExistsAndRetriesMakeOne(t *testing.T) {
	// Arrange
	step := &mockPassStep{name: types.StepReview}
	manager, _, database, repository, head, _, _ := launchAssertionFixture(t, func() []pipeline.Step { return []pipeline.Step{step} })
	params := &ipc.StartFreshRunParams{
		RepoID: repository.ID, Branch: "feature", HeadSHA: head, Intent: "held past its caller",
		LaunchNonce: "held", ValidationGeneration: "generation",
	}
	server := ipc.NewServer()
	server.Handle(ipc.MethodStartFreshRun, func(ctx context.Context, raw json.RawMessage) (interface{}, error) {
		var request ipc.StartFreshRunParams
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		receipt, err := manager.HandleStartFreshRun(ctx, &request)
		if err != nil {
			return nil, err
		}
		return &ipc.StartFreshRunResult{Receipt: receipt}, nil
	})
	client, err := ipc.Dial(serveTestIPC(t, server))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	// The start waits behind slow work on its branch, as it did behind a push
	// admission whose fetch was slow.
	branchLock := manager.branchMutex(repository.ID, "feature")
	branchLock.Lock()
	isLocked := true
	t.Cleanup(func() {
		if isLocked {
			branchLock.Unlock()
		}
	})
	before, err := database.GetRunsByRepo(repository.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	held := client.CallWithTimeout(ipc.MethodStartFreshRun, params, nil, 3*time.Second)
	branchLock.Unlock()
	isLocked = false
	first, firstErr := manager.HandleStartFreshRun(context.Background(), params)
	second, secondErr := manager.HandleStartFreshRun(context.Background(), params)

	// Assert
	var refusal *ipc.RPCError
	if !errors.As(held, &refusal) || !strings.Contains(refusal.Error(), `no run exists for launch nonce "held"`) {
		t.Fatalf("held start answered %v, want a refusal that says no run exists", held)
	}
	after, err := database.GetRunsByRepo(repository.ID)
	if err != nil {
		t.Fatal(err)
	}
	if firstErr != nil || secondErr != nil || first.Disposition != "created" || second.RunID != first.RunID {
		t.Fatalf("retries = (%+v, %v), (%+v, %v), want one run created and then reused", first, firstErr, second, secondErr)
	}
	if len(after) != len(before)+1 {
		t.Fatalf("%d runs before the held start and its retries, %d after, want exactly one more", len(before), len(after))
	}
	if run := waitForRunTerminalState(t, database, first.RunID); run.Status != types.RunCompleted || step.execCnt.Load() != 1 {
		t.Fatalf("retried run = %+v after %d step executions", run, step.execCnt.Load())
	}
}

// An authored or terminal admission held past its caller's deadline used to
// end on an elapsed wait that never said whether its child existed, so the
// caller polled status for minutes to find out (#563). Its refusal now says no
// run exists, and repeating the admission makes exactly one child.
func TestAdmissionHeldPastItsCallersDeadlineSaysNoRunExistsAndRepeatsMakeOne(t *testing.T) {
	for _, kind := range []string{"authored", "terminal"} {
		t.Run(kind, func(t *testing.T) {
			// Arrange
			fixture := authoredAdmissionFixture
			if kind == "terminal" {
				fixture = terminalValidationFixture
			}
			var calls atomic.Int32
			manager, database, repository, params, _ := fixture(t, func() []pipeline.Step {
				var fixtureSteps []pipeline.Step
				for _, step := range steps.AllSteps() {
					fixtureSteps = append(fixtureSteps, &authoredFixtureStep{name: step.Name(), calls: &calls})
				}
				return fixtureSteps
			})
			server := ipc.NewServer()
			server.Handle(ipc.MethodValidateAuthored, func(ctx context.Context, _ json.RawMessage) (interface{}, error) {
				return manager.validateAuthored(ctx, params, os.Getpid())
			})
			client, err := ipc.Dial(serveTestIPC(t, server))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			branchLock := manager.branchMutex(repository.ID, params.Request.Branch)
			branchLock.Lock()
			isLocked := true
			t.Cleanup(func() {
				if isLocked {
					branchLock.Unlock()
				}
			})
			before, err := database.GetRunsByRepo(repository.ID)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			held := client.CallWithTimeout(ipc.MethodValidateAuthored, struct{}{}, nil, 3*time.Second)
			branchLock.Unlock()
			isLocked = false
			first, firstErr := manager.validateAuthored(context.Background(), params, os.Getpid())
			second, secondErr := manager.validateAuthored(context.Background(), params, os.Getpid())

			// Assert
			var refusal *ipc.RPCError
			if !errors.As(held, &refusal) || !strings.Contains(refusal.Error(), "no run exists for this admission") {
				t.Fatalf("held admission answered %v, want a refusal that says no run exists", held)
			}
			if firstErr != nil || secondErr != nil || first.Receipt.RunID == "" || second.Receipt.RunID != first.Receipt.RunID {
				t.Fatalf("repeated admissions = (%+v, %v), (%+v, %v), want one child observed twice", first, firstErr, second, secondErr)
			}
			waitForRunTerminalState(t, database, first.Receipt.RunID)
			manager.wg.Wait()
			after, err := database.GetRunsByRepo(repository.ID)
			if err != nil || len(after) != len(before)+1 {
				t.Fatalf("%d runs before the held admission and its repeats, %d after (err=%v), want exactly one more", len(before), len(after), err)
			}
		})
	}
}

// A rerun or retry queued behind slow work on its branch used to wait for the
// branch with no bound, past the 30 seconds its caller reads the reply for,
// and then reached a caller that had already gone (#563). The wait now ends at
// its caller's deadline with a refusal that caller reads, and nothing starts.
func TestRerunAndRetryHeldPastTheirCallersDeadlineAnswerAndStartNothing(t *testing.T) {
	for _, method := range []string{ipc.MethodRerun, ipc.MethodRetryRun} {
		t.Run(method, func(t *testing.T) {
			// Arrange
			step := &mockPassStep{name: types.StepReview}
			manager, _, database, repository, head, _, _ := launchAssertionFixture(t, func() []pipeline.Step { return []pipeline.Step{step} })
			previous, err := database.InsertRun(repository.ID, "feature", head, head)
			if err != nil {
				t.Fatal(err)
			}
			if err := database.UpdateRunStatus(previous.ID, types.RunFailed); err != nil {
				t.Fatal(err)
			}
			admit := func(ctx context.Context) (string, error) {
				if method == ipc.MethodRerun {
					return manager.HandleRerun(ctx, repository.ID, "feature", "", nil, "rerun held past its caller", "", false, "", "", nil, nil, nil, db.RunPRText{})
				}
				link, err := manager.HandleRetry(ctx, repository.ID, "feature", previous.ID, head)
				if err != nil {
					return "", err
				}
				return link.RunID, nil
			}
			server := ipc.NewServer()
			server.Handle(method, func(ctx context.Context, _ json.RawMessage) (interface{}, error) {
				runID, err := admit(ctx)
				return map[string]string{"run_id": runID}, err
			})
			client, err := ipc.Dial(serveTestIPC(t, server))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			branchLock := manager.branchMutex(repository.ID, "feature")
			branchLock.Lock()
			isLocked := true
			t.Cleanup(func() {
				if isLocked {
					branchLock.Unlock()
				}
			})
			before, err := database.GetRunsByRepo(repository.ID)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			held := client.CallWithTimeout(method, struct{}{}, nil, 3*time.Second)
			branchLock.Unlock()
			isLocked = false

			// Assert
			var refusal *ipc.RPCError
			if !errors.As(held, &refusal) || !strings.Contains(refusal.Error(), context.DeadlineExceeded.Error()) {
				t.Fatalf("held %s answered %v, want a refusal at its caller's deadline that the caller reads", method, held)
			}
			after, err := database.GetRunsByRepo(repository.ID)
			if err != nil || len(after) != len(before) {
				t.Fatalf("a %s refused at its caller's deadline changed the runs: %d before, %d after, err=%v", method, len(before), len(after), err)
			}
			if method != ipc.MethodRerun {
				return
			}
			rerunID, err := admit(context.Background())
			if err != nil || rerunID == "" {
				t.Fatalf("rerun once the branch is free = (%q, %v), want its run", rerunID, err)
			}
			if run := waitForRunTerminalState(t, database, rerunID); run.Status != types.RunCompleted || step.execCnt.Load() != 1 {
				t.Fatalf("rerun = %+v after %d step executions", run, step.execCnt.Load())
			}
		})
	}
}

// A claim made after a start lost its reply used to read the nonce's run
// while that start could still be creating it, and so could report no run for
// a start about to make one (#563). It now waits for the admission holding the
// branch, so it finds the run that admission made, and it refuses to call a
// run absent while another admission of the nonce is still under way.
func TestClaimAfterALostReplyWaitsForTheAdmissionOnItsBranch(t *testing.T) {
	for _, test := range []struct {
		name            string
		isOtherUnder    bool
		wantRun         bool
		wantRefusal     string
		createWhileHeld bool
	}{
		{name: "the holder creates the run", createWhileHeld: true, wantRun: true},
		{name: "the holder creates nothing"},
		{name: "another admission of the nonce is under way", isOtherUnder: true, wantRefusal: "still under way"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			step := &mockPassStep{name: types.StepReview}
			manager, _, database, repository, head, _, _ := launchAssertionFixture(t, func() []pipeline.Step { return []pipeline.Step{step} })
			const nonce, generation, intent = "lost-reply", "generation", "claimed after a lost reply"
			server := ipc.NewServer()
			registerHandlers(server, manager, database, func() {})
			client, err := ipc.Dial(serveTestIPC(t, server))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			if test.isOtherUnder {
				t.Cleanup(manager.underWay.begin(launchUnderWayKey(repository.ID, "feature", nonce)))
			}
			branchLock := manager.branchMutex(repository.ID, "feature")
			branchLock.Lock()
			released := make(chan struct{})
			go func() {
				defer close(released)
				time.Sleep(300 * time.Millisecond)
				if test.createWhileHeld {
					if _, err := manager.startRunWithIntentSourceLocked(context.Background(), repository, "feature", head, head, "fresh", nil, intent, db.RunIntentSourceAgent, nonce, generation, digestIntent(intent), "", false, "", "", nil, nil, nil, db.RunPRText{}, nil, nil); err != nil {
						t.Error(err)
					}
				}
				branchLock.Unlock()
			}()
			t.Cleanup(func() { <-released })

			// Act
			var result ipc.ClaimLaunchReceiptResult
			claimErr := client.Call(ipc.MethodClaimLaunchReceipt, &ipc.ClaimLaunchReceiptParams{
				RepoID: repository.ID, Branch: "feature", LaunchNonce: nonce, SubmittedHeadSHA: head,
				ValidationGeneration: generation, IntentDigest: digestIntent(intent), AfterBranchAdmissions: true,
			}, &result)

			// Assert
			switch {
			case test.wantRun:
				if claimErr != nil || result.Receipt == nil || result.Receipt.RunID == "" {
					t.Fatalf("claim after the holder created the run = (%+v, %v), want its receipt", result.Receipt, claimErr)
				}
				waitForRunTerminalState(t, database, result.Receipt.RunID)
			case test.wantRefusal != "":
				if claimErr == nil || !strings.Contains(claimErr.Error(), test.wantRefusal) {
					t.Fatalf("claim while another admission of the nonce is under way = (%+v, %v), want a refusal naming it", result.Receipt, claimErr)
				}
			default:
				if claimErr != nil || result.Receipt != nil {
					t.Fatalf("claim after the holder created nothing = (%+v, %v), want no run", result.Receipt, claimErr)
				}
			}
		})
	}
}
