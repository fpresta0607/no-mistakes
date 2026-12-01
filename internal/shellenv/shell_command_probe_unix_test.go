//go:build unix

package shellenv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestShellCommandGroupActiveSlowPSStaysWithinWindow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		slowFirst  bool
		wantActive bool
		wantErr    error
		wantCalls  int
	}{
		// No snapshot exists to answer from, so the starved first probe errors.
		{"slow_first=true", true, false, context.DeadlineExceeded, 1},
		// The second probe is starved by the window's end (issue #455), so the
		// first snapshot's live verdict stands instead of an error.
		{"slow_first=false", false, true, nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Use an existing group only for kill(0); ps is injected so no
				// real subprocess or wall-clock scheduling controls this test.
				pgid := syscall.Getpgrp()
				cmd := &exec.Cmd{Process: &os.Process{Pid: pgid}}
				const window = 2 * time.Second
				start := time.Now()
				calls := 0
				active, _, err := shellCommandGroupActive(cmd, window, func(ctx context.Context) ([]byte, error) {
					calls++
					if !tc.slowFirst && calls == 1 {
						time.Sleep(1900 * time.Millisecond)
						return fmt.Appendf(nil, "%d S 123 worker\n", pgid), nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				})
				if active != tc.wantActive || !errors.Is(err, tc.wantErr) {
					t.Fatalf("active=%t err=%v; want active=%t err=%v", active, err, tc.wantActive, tc.wantErr)
				}
				if elapsed := time.Since(start); elapsed != window {
					t.Fatalf("slow ps returned at %v; want settle deadline %v", elapsed, window)
				}
				if calls != tc.wantCalls {
					t.Fatalf("ps calls=%d; want %d", calls, tc.wantCalls)
				}
			})
		})
	}
}

func TestShellCommandGroupActiveInitialProbeBudget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window time.Duration
		budget time.Duration
	}{
		{"zero window", 0, groupSnapshotTimeout},
		{"expired window", -time.Second, groupSnapshotTimeout},
		{"small positive window", time.Millisecond, groupSnapshotTimeout},
		{"window longer than a snapshot", groupSnapshotTimeout + 500*time.Millisecond, groupSnapshotTimeout + 500*time.Millisecond},
		{"long window", 10 * time.Second, defaultWaitDelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cmd := &exec.Cmd{Process: &os.Process{Pid: syscall.Getpgrp()}}
				start := time.Now()
				_, _, err := shellCommandGroupActive(cmd, tc.window, func(ctx context.Context) ([]byte, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				})
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != tc.budget {
					t.Fatalf("elapsed=%v err=%v; want %v and deadline error", time.Since(start), err, tc.budget)
				}
			})
		})
	}
}

// TestShellCommandGroupActiveZeroWindowNamesMemberFromSlowSnapshot is the
// issue #285 regression: on a loaded macOS runner ps took longer than the
// 100ms a zero-window call used to give its one snapshot, so the probe failed
// with a deadline error instead of naming the member.
func TestShellCommandGroupActiveZeroWindowNamesMemberFromSlowSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pgid := syscall.Getpgrp()
		cmd := &exec.Cmd{Process: &os.Process{Pid: pgid}}
		start := time.Now()
		active, detail, err := shellCommandGroupActive(cmd, 0, func(context.Context) ([]byte, error) {
			time.Sleep(500 * time.Millisecond)
			return fmt.Appendf(nil, "%d S 4242 sleep 0.5\n", pgid), nil
		})
		if err != nil || !active || !strings.Contains(detail, "pid 4242 (sleep 0.5)") {
			t.Fatalf("active=%t detail=%q err=%v; want the member from the slow snapshot named", active, detail, err)
		}
		if elapsed := time.Since(start); elapsed != 500*time.Millisecond {
			t.Fatalf("zero-window call returned at %v; want right after its one snapshot", elapsed)
		}
	})
}

func TestShellCommandGroupActiveExpiredPSCannotCertifyEmptyGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cmd := &exec.Cmd{Process: &os.Process{Pid: syscall.Getpgrp()}}
		_, _, err := shellCommandGroupActive(cmd, 2*time.Second, func(ctx context.Context) ([]byte, error) {
			<-ctx.Done()
			// Even apparently successful empty output cannot certify that
			// nothing is active once the probe's deadline has expired.
			return nil, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v; want unverified completion, not an empty-group verdict", err)
		}
	})
}

// TestShellCommandGroupActiveLateProbeStarvedByWindowAnswersFromLastSnapshot
// is the issue #455 regression: a later probe gets only what is left of the
// window, so on a loaded runner ps hit that few-millisecond deadline and the
// call reported a probe error although the previous good snapshot, taken inside
// the window, already showed the live member.
func TestShellCommandGroupActiveLateProbeStarvedByWindowAnswersFromLastSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pgid := syscall.Getpgrp()
		cmd := &exec.Cmd{Process: &os.Process{Pid: pgid}}
		const window = 2 * time.Second
		start := time.Now()
		calls := 0
		active, detail, err := shellCommandGroupActive(cmd, window, func(ctx context.Context) ([]byte, error) {
			calls++
			if calls == 1 {
				return fmt.Appendf(nil, "%d S 4242 sleep 30\n", pgid), nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		if err != nil || !active {
			t.Fatalf("active=%t err=%v; want the last snapshot's live verdict", active, err)
		}
		if !strings.Contains(detail, "pid 4242") || !strings.Contains(detail, "sleep 30") {
			t.Fatalf("detail=%q; want the last observed member named", detail)
		}
		if elapsed := time.Since(start); elapsed != window {
			t.Fatalf("returned at %v; want settle deadline %v", elapsed, window)
		}
	})
}

func TestShellCommandGroupActiveLaterProbeFailureKeepsLastObservedMember(t *testing.T) {
	brokenPS := errors.New("ps: broken")
	for _, tc := range []struct {
		name     string
		window   time.Duration
		secondPS func(context.Context) ([]byte, error)
		wantErr  error
	}{
		{
			name:   "non-deadline error",
			window: 2 * time.Second,
			secondPS: func(context.Context) ([]byte, error) {
				return nil, brokenPS
			},
			wantErr: brokenPS,
		},
		{
			// The second probe is capped at defaultWaitDelay, which ends before
			// the window, so its deadline is a real probe failure.
			name:   "deadline before the window ends",
			window: 10 * time.Second,
			secondPS: func(ctx context.Context) ([]byte, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			wantErr: context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pgid := syscall.Getpgrp()
				cmd := &exec.Cmd{Process: &os.Process{Pid: pgid}}
				calls := 0
				_, detail, err := shellCommandGroupActive(cmd, tc.window, func(ctx context.Context) ([]byte, error) {
					calls++
					if calls == 1 {
						return fmt.Appendf(nil, "%d S 4242 sleep 30\n", pgid), nil
					}
					return tc.secondPS(ctx)
				})
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v; want %v", err, tc.wantErr)
				}
				if !strings.Contains(detail, "pid 4242") || !strings.Contains(detail, "sleep 30") {
					t.Fatalf("detail=%q; want the last observed member named", detail)
				}
			})
		})
	}
}

func TestShellCommandGroupActiveStopsAtDeadlineBetweenProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pgid := syscall.Getpgrp()
		cmd := &exec.Cmd{Process: &os.Process{Pid: pgid}}
		start := time.Now()
		calls := 0
		active, detail, err := shellCommandGroupActive(cmd, 2*time.Second, func(context.Context) ([]byte, error) {
			calls++
			time.Sleep(1990 * time.Millisecond)
			return fmt.Appendf(nil, "%d S 123 worker\n", pgid), nil
		})
		if !active || err != nil || !strings.Contains(detail, "worker") {
			t.Fatalf("active=%t detail=%q err=%v; want live worker", active, detail, err)
		}
		if calls != 1 || time.Since(start) != 2*time.Second {
			t.Fatalf("calls=%d elapsed=%v; want one probe and no cadence overrun", calls, time.Since(start))
		}
	})
}
