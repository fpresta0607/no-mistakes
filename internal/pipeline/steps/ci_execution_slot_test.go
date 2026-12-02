package steps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
)

// The CI step gives up the run's execution slot only while it waits on the
// forge's checks with no agent running: a fix round's repair turn runs with
// the slot held, and here sends the run back to Review without waiting.
func TestCIStep_GivesUpTheSlotOnlyWhileItWaitsOnChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fixing bool
		checks string
		want   []string
	}{
		{
			name:   "monitoring",
			checks: `[{"name":"test","state":"PENDING","bucket":"pending"}]`,
			want:   []string{"yield", "wait"},
		},
		{
			name:   "fix round",
			fixing: true,
			checks: `[{"name":"test","status":"COMPLETED","conclusion":"failure","bucket":"fail"}]`,
			want:   []string{"repair"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := t.TempDir()
			gitCmd(t, upstream, "init", "--bare")
			dir := t.TempDir()
			gitCmd(t, dir, "init")
			gitCmd(t, dir, "config", "user.name", "test")
			gitCmd(t, dir, "config", "user.email", "test@test.com")
			gitCmd(t, dir, "checkout", "-b", "main")
			os.WriteFile(filepath.Join(dir, "init.txt"), []byte("init"), 0o644)
			gitCmd(t, dir, "add", "-A")
			gitCmd(t, dir, "commit", "-m", "initial")
			baseSHA := gitCmd(t, dir, "rev-parse", "HEAD")
			gitCmd(t, dir, "remote", "add", "origin", upstream)
			gitCmd(t, dir, "push", "origin", "main")
			gitCmd(t, dir, "checkout", "-b", "feature")
			os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature"), 0o644)
			gitCmd(t, dir, "add", "-A")
			gitCmd(t, dir, "commit", "-m", "feature")
			headSHA := gitCmd(t, dir, "rev-parse", "HEAD")
			gitCmd(t, dir, "push", "origin", "feature")

			var events []string
			ag := &mockAgent{
				name: "test",
				runFn: func(ctx context.Context, opts agent.RunOpts) (*agent.Result, error) {
					events = append(events, "repair")
					os.WriteFile(filepath.Join(opts.CWD, "ci-fix.txt"), []byte("fixed"), 0o644)
					return &agent.Result{Output: json.RawMessage(`{"summary":"fix failing CI"}`)}, nil
				},
			}
			prURL := "https://github.com/test/repo/pull/42"
			sctx := newTestContext(t, ag, dir, baseSHA, headSHA, config.Commands{})
			sctx.Env = fakeCIGH(t, "OPEN", tc.checks)
			sctx.Run.PRURL = &prURL
			sctx.Repo.UpstreamURL = upstream
			sctx.Run.Branch = "refs/heads/feature"
			sctx.Config.CITimeout = 30 * time.Second
			sctx.YieldExecutionSlot = func() { events = append(events, "yield") }
			if tc.fixing {
				findings, err := json.Marshal(Findings{Summary: "CI failing", Items: []Finding{{ID: "ci-1", Severity: "error", Description: "CI check failing: test"}}})
				if err != nil {
					t.Fatal(err)
				}
				sctx.Fixing = true
				sctx.PreviousFindings = string(findings)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sctx.Ctx = ctx
			step := &CIStep{waitForNextPoll: func(ctx context.Context, interval time.Duration) error {
				events = append(events, "wait")
				cancel()
				return ctx.Err()
			}}

			_, _ = driveCI(t, step, sctx)

			if !slices.Equal(events, tc.want) {
				t.Fatalf("events = %q, want %q", events, tc.want)
			}
		})
	}
}
