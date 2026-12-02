package steps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/custody"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/paths"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// conflictResolvingRebaseStep stands in for a Rebase whose resolver folded a
// concurrent base edit into lines the submitted head added: the head it leaves
// is a rewrite of the submitted head onto newBase, recorded by the real Rebase
// step's head writer.
type conflictResolvingRebaseStep struct{ newBase, file, resolved string }

func (*conflictResolvingRebaseStep) Name() types.StepName { return types.StepRebase }

func (s *conflictResolvingRebaseStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	if _, err := git.Run(sctx.Ctx, sctx.WorkDir, "reset", "--hard", s.newBase); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(sctx.WorkDir, s.file), []byte(s.resolved), 0o644); err != nil {
		return nil, err
	}
	if _, err := git.Run(sctx.Ctx, sctx.WorkDir, "commit", "-qam", "feat: submitted change"); err != nil {
		return nil, err
	}
	return updateHeadSHA(sctx.Ctx, sctx)
}

// reviewFixCommitStep stands in for a Review fix committed on the rebased head.
type reviewFixCommitStep struct{}

func (*reviewFixCommitStep) Name() types.StepName { return types.StepReview }

func (*reviewFixCommitStep) Execute(sctx *pipeline.StepContext) (*pipeline.StepOutcome, error) {
	if err := os.WriteFile(filepath.Join(sctx.WorkDir, "review-fix.txt"), []byte("review fix\n"), 0o644); err != nil {
		return nil, err
	}
	if _, err := git.Run(sctx.Ctx, sctx.WorkDir, "add", "review-fix.txt"); err != nil {
		return nil, err
	}
	if _, err := git.Run(sctx.Ctx, sctx.WorkDir, "commit", "-qm", "fix: review finding"); err != nil {
		return nil, err
	}
	head, err := git.HeadSHA(sctx.Ctx, sctx.WorkDir)
	if err != nil {
		return nil, err
	}
	sctx.Run.HeadSHA = head
	return &pipeline.StepOutcome{}, sctx.DB.UpdateRunHeadSHA(sctx.Run.ID, head)
}

// prePushFailureStep fails the run before it ever pushes.
type prePushFailureStep struct{}

func (*prePushFailureStep) Name() types.StepName { return types.StepTest }

func (*prePushFailureStep) Execute(*pipeline.StepContext) (*pipeline.StepOutcome, error) {
	return nil, errors.New("pre-push failure")
}

// TestPushStep_PublishesOverAnEarlierFailedRunsRebasedSubmittedHead pins issue
// #475. A branch's first run rebased its submitted head S onto a newer main as
// S', folding a concurrent main edit into the lines S added, committed a Review
// fix on S', and failed before Push, so the private mirror still holds S. The
// author went on from that run's pipeline head and a later reviewed commit
// rewrote S's lines again. S is not an ancestor of the live head, no
// tree-survival proof exists because S's own lines are gone on purpose, and S
// is not the publishing run's own head. Terminalization anchors the rewritten
// submitted head beside the pipeline head, so the recovery-anchor credit
// reaches the commit the mirror still holds and the later run publishes.
func TestPushStep_PublishesOverAnEarlierFailedRunsRebasedSubmittedHead(t *testing.T) {
	t.Setenv("NM_HOME", t.TempDir())
	upstream := t.TempDir()
	gitCmd(t, upstream, "init", "--bare")
	dir, _, _ := setupGitRepo(t)
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		gitCmd(t, dir, "commit", "-qam", message)
		return gitCmd(t, dir, "rev-parse", "HEAD")
	}

	gitCmd(t, dir, "checkout", "-q", "main")
	write("original line\n")
	gitCmd(t, dir, "add", "shared.txt")
	base := commit("chore: shared file")
	gitCmd(t, dir, "remote", "add", "origin", upstream)
	gitCmd(t, dir, "push", "-q", "origin", "main")
	gitCmd(t, dir, "checkout", "-q", "-B", "feature", base)
	write("submitted line\n")
	submitted := commit("feat: submitted change")

	// The submission placed S on the private mirror.
	gate := filepath.Join(t.TempDir(), "gate.git")
	gitCmd(t, filepath.Dir(gate), "init", "--bare", filepath.Base(gate))
	gitCmd(t, gate, "config", "user.name", "test")
	gitCmd(t, gate, "config", "user.email", "test@test.com")
	gitCmd(t, gate, "fetch", "-q", dir, submitted+":refs/heads/feature")

	// Main moves on with a concurrent edit of the same line.
	gitCmd(t, dir, "checkout", "-q", "main")
	write("main line\n")
	newBase := commit("chore: concurrent main edit")
	gitCmd(t, dir, "push", "-q", "origin", "main")
	gitCmd(t, gate, "fetch", "-q", dir, "main:refs/heads/main")

	// The first run rebases S onto the newer main, commits a Review fix, and
	// fails before Push.
	managed := filepath.Join(t.TempDir(), "managed")
	gitCmd(t, gate, "worktree", "add", "-q", "--detach", managed, submitted)
	ag := &mockAgent{name: "fixture"}
	first := newTestContext(t, ag, managed, base, submitted, config.Commands{})
	repo, err := first.DB.InsertRepo(dir, upstream, "main")
	if err != nil {
		t.Fatal(err)
	}
	run, err := first.DB.InsertRun(repo.ID, "feature", submitted, base)
	if err != nil {
		t.Fatal(err)
	}
	steps := []pipeline.Step{
		&conflictResolvingRebaseStep{newBase: newBase, file: "shared.txt", resolved: "submitted and main line\n"},
		&reviewFixCommitStep{},
		&prePushFailureStep{},
	}
	executor := pipeline.NewExecutor(first.DB, paths.WithRoot(t.TempDir()), first.Config, ag, steps, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := executor.Execute(ctx, run, repo, managed); err == nil {
		t.Fatal("the first run did not fail before Push")
	}
	pipelineHead := gitCmd(t, managed, "rev-parse", "HEAD")
	if gitCmd(t, gate, "rev-parse", "refs/heads/feature") != submitted {
		t.Fatal("the failed run moved the private mirror off its submitted head")
	}
	if anchored := gitCmd(t, gate, "rev-parse", custody.RecoveryRef(run.ID)); anchored != pipelineHead {
		t.Fatalf("recovery anchor = %s, want the pipeline head %s", anchored, pipelineHead)
	}

	// The author goes on from the pipeline head, and a later reviewed commit
	// rewrites the lines S added.
	gitCmd(t, dir, "fetch", "-q", gate, pipelineHead)
	gitCmd(t, dir, "checkout", "-q", "-B", "feature", pipelineHead)
	write("rewritten by a later reviewed commit\n")
	live := commit("refactor: rewrite the submitted line")

	later := newTestContextWithDBRecords(t, ag, dir, newBase, live, config.Commands{})
	later.Repo.UpstreamURL = upstream
	later.GateDir = gate
	recordReviewApproval(t, later, live)

	if _, err := (&PushStep{}).Execute(later); err != nil {
		t.Fatalf("the later run could not publish over the earlier run's rebased submitted head: %v", err)
	}
	for _, repository := range []string{upstream, gate} {
		if got := gitCmd(t, repository, "rev-parse", "refs/heads/feature"); got != live {
			t.Fatalf("%s feature = %s, want the live head %s", repository, got, live)
		}
	}
	if got := gitCmd(t, gate, "rev-parse", "refs/tags/no-mistakes-abandoned/feature/"+submitted+"^{commit}"); got != submitted {
		t.Fatalf("replaced mirror head archived as %s, want %s", got, submitted)
	}
	if got := gitCmd(t, gate, "rev-parse", custody.RecoverySubmittedRef(run.ID)); got != submitted {
		t.Fatalf("submitted head anchor = %s, want %s", got, submitted)
	}
}
