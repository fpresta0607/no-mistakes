package custody

import (
	"context"
	"fmt"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/git"
)

// RecoveryRef keeps a terminal run's unpublished pipeline head reachable in
// the local gate until custody is explicitly returned.
func RecoveryRef(runID string) string {
	return "refs/no-mistakes/recover/" + runID
}

// PreserveRecoveryHead creates a run-specific recovery anchor without ever
// replacing existing evidence. A matching commit is idempotent; a conflicting
// or non-commit ref fails closed so reconciliation can inspect the original
// object.
func PreserveRecoveryHead(ctx context.Context, dir, runID, head string) error {
	return PreserveRecoveryAnchor(ctx, dir, RecoveryRef(runID), head)
}

func PreserveRecoveryAnchor(ctx context.Context, dir, ref, head string) error {
	return preserveRecoveryAnchor(ctx, git.Run, dir, ref, head)
}

func PreserveBareRecoveryAnchor(ctx context.Context, dir, ref, head string) error {
	return preserveRecoveryAnchor(ctx, git.RunBare, dir, ref, head)
}

func preserveRecoveryAnchor(ctx context.Context, run func(context.Context, string, ...string) (string, error), dir, ref, head string) error {
	if symbolic, err := run(ctx, dir, "symbolic-ref", "-q", ref); err == nil {
		return fmt.Errorf("recovery anchor %s is symbolic to %s instead of the verified commit %s", ref, symbolic, head)
	}
	if _, err := run(ctx, dir, "update-ref", "--no-deref", ref, head, strings.Repeat("0", len(head))); err == nil {
		return nil
	}
	if symbolic, err := run(ctx, dir, "symbolic-ref", "-q", ref); err == nil {
		return fmt.Errorf("recovery anchor %s is symbolic to %s instead of the verified commit %s", ref, symbolic, head)
	}
	existing, err := run(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return fmt.Errorf("recovery anchor %s exists but is not the verified commit %s: %w", ref, head, err)
	}
	if existing != strings.TrimSpace(head) {
		return fmt.Errorf("recovery anchor %s conflicts: existing commit %s, verified commit %s", ref, existing, head)
	}
	return nil
}

// RecoverySubmittedRef keeps a terminal run's submitted head reachable when
// the unpublished pipeline head it anchored at RecoveryRef rewrote it, as a
// Rebase onto a newer base does, because the private mirror still holds that
// submitted head and nothing else preserves it.
func RecoverySubmittedRef(runID string) string {
	return "refs/no-mistakes/recover-submitted/" + runID
}

// PreserveRewrittenSubmittedHead anchors a terminal run's submitted head at
// RecoverySubmittedRef when the pipeline head anchored beside it does not
// descend from it. A submitted head the pipeline head still contains is
// already reachable from RecoveryRef, so it gets no second anchor.
func PreserveRewrittenSubmittedHead(ctx context.Context, dir, runID, submitted, head string) error {
	submitted = strings.TrimSpace(submitted)
	if submitted == "" || submitted == head {
		return nil
	}
	if _, err := git.Run(ctx, dir, "merge-base", "--is-ancestor", submitted, head); err == nil {
		return nil
	}
	return PreserveRecoveryAnchor(ctx, dir, RecoverySubmittedRef(runID), submitted)
}

// RecoveryLocalRef keeps the operator's pre-recovery head reachable when a
// guarded recovery adopts an equivalent rewritten pipeline head.
func RecoveryLocalRef(runID string) string {
	return "refs/no-mistakes/recover-local/" + runID
}

// RecoverySourceRef keeps a commit of a terminal run's dirty managed source
// reachable once recovery returns custody and the managed worktree can go.
func RecoverySourceRef(runID string) string {
	return "refs/no-mistakes/recover-source/" + runID
}

// RecoveryGateRef keeps an independently moved gate head reachable before a
// keep-local recovery changes the gate branch.
func RecoveryGateRef(runID string) string {
	return "refs/no-mistakes/recover-gate/" + runID
}
