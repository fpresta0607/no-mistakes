package daemon

import (
	"log/slog"
	"os"
	"path/filepath"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/paths"
)

// prepareRunTempDir creates the run's own temporary folder (paths.RunTempDir)
// and returns its absolute path for Executor.SetTempDir. Every agent and
// command of the run writes its temporary files there instead of the daemon's
// shared temporary folder, which nothing could bound because nothing in it
// said which run left it (#510): checkouts tools cache by run, Node's compile
// cache, Claude Code's task output, Go test homes. A folder that cannot be
// created leaves the run on the shared folder, as before, rather than failing
// it over cleanup.
func prepareRunTempDir(p *paths.Paths, runID string) string {
	dir, err := filepath.Abs(p.RunTempDir(runID))
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		slog.Warn("run keeps the daemon's temporary folder", "run_id", runID, "error", err)
		return ""
	}
	return dir
}

// reapRunTempDirs removes every run temporary folder whose run is terminal:
// the run's own folder once it finishes, and any a crash, a failed removal or
// a failed setup left. A folder with no run row is a
// leftover too, since a run's row is written before its folder. Nothing of a
// finished run uses its folder any more: its agent is closed and its commands
// have ended before cleanup starts, so unlike evidence and logs there is no
// retention window to wait out. A folder whose run cannot be read is kept.
func reapRunTempDirs(d *db.DB, p *paths.Paths) {
	root := p.RunTempRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return // no run has had a folder yet
	}
	removed := 0
	for _, entry := range entries {
		runID := entry.Name()
		run, err := d.GetRun(runID)
		if err != nil {
			slog.Debug("skipping run temporary folder cleanup", "run_id", runID, "reason", err)
			continue
		}
		if run != nil && !run.Status.Terminal() {
			continue
		}
		path := filepath.Join(root, runID)
		if err := os.RemoveAll(path); err != nil {
			slog.Warn("failed to remove run temporary folder", "path", path, "run_id", runID, "error", err)
			continue
		}
		removed++
	}
	if removed > 0 {
		slog.Info("reaped run temporary folders", "root", root, "removed", removed)
	}
}
