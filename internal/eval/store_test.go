package eval

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/db"
)

// registryBeforeCacheColumns returns a registry an older binary migrated
// before the cache-token columns existed, so the next Open must write.
func registryBeforeCacheColumns(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`ALTER TABLE evaluations DROP COLUMN cache_read_tokens; ALTER TABLE evaluations DROP COLUMN cache_write_tokens`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func migratedRegistry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

// holdRegistryWriteLock takes the registry's write lock on another connection
// until the returned release function runs.
func holdRegistryWriteLock(t *testing.T, root string) (release func()) {
	t.Helper()
	locker, err := sql.Open("sqlite", filepath.Join(root, "registry.sqlite")+"?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := locker.Conn(context.Background())
	if err != nil {
		_ = locker.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		_ = locker.Close()
		t.Fatal(err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Errorf("release registry write lock: %v", err)
		}
		_ = conn.Close()
		_ = locker.Close()
	}
	t.Cleanup(release)
	return release
}

func requireCacheTokenColumns(t *testing.T, root string) {
	t.Helper()
	check, err := sql.Open("sqlite", filepath.Join(root, "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var columns int
	if err := check.QueryRow(`SELECT count(*) FROM pragma_table_info('evaluations') WHERE name IN ('cache_read_tokens', 'cache_write_tokens')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 2 {
		t.Fatalf("registry has %d of the 2 cache token columns after Open", columns)
	}
}

// TestOpenConcurrentlyNeverFailsBusy releases several openers of one registry
// together, as the daemon's AutoCapture and an eval CLI command do (issue
// #462). An opener whose migration meets another's write used to fail with
// SQLITE_BUSY at once, far short of busy_timeout.
func TestOpenConcurrentlyNeverFailsBusy(t *testing.T) {
	const OPENERS = 8
	const ROUNDS = 10
	for _, tc := range []struct {
		name     string
		registry func(t *testing.T) string
	}{
		{"fresh", func(t *testing.T) string { return t.TempDir() }},
		{"before cache token columns", registryBeforeCacheColumns},
		{"migrated", migratedRegistry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for round := 1; round <= ROUNDS; round++ {
				root := tc.registry(t)
				start := make(chan struct{})
				errs := make(chan error, OPENERS)
				var wg sync.WaitGroup
				for range OPENERS {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						store, err := Open(root)
						if err == nil {
							err = store.Close()
						}
						errs <- err
					}()
				}

				close(start)
				wg.Wait()
				close(errs)

				for err := range errs {
					if err != nil {
						t.Fatalf("round %d: concurrent Open of a %s registry: %v", round, tc.name, err)
					}
				}
				requireCacheTokenColumns(t, root)
			}
		})
	}
}

func TestOpenReplacesAParkPassRegistryInItsMigration(t *testing.T) {
	root := t.TempDir()
	legacy, err := sql.Open("sqlite", filepath.Join(root, "registry.sqlite")+"?_pragma=foreign_keys(on)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`
CREATE TABLE cases (id TEXT PRIMARY KEY, verdict_should_park INTEGER NOT NULL);
CREATE TABLE evaluations (id TEXT PRIMARY KEY, case_id TEXT NOT NULL REFERENCES cases(id));
INSERT INTO cases VALUES ('park-pass-case', 1);
INSERT INTO evaluations VALUES ('park-pass-evaluation', 'park-pass-case');
`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(root)

	if err != nil {
		t.Fatalf("Open of a park/pass registry: %v", err)
	}
	defer store.Close()
	var parkColumns, cases int
	if err := store.db.QueryRow(`SELECT count(*) FROM pragma_table_info('cases') WHERE name = 'verdict_should_park'`).Scan(&parkColumns); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT count(*) FROM cases`).Scan(&cases); err != nil {
		t.Fatal(err)
	}
	if parkColumns != 0 || cases != 0 {
		t.Fatalf("park/pass registry survived Open: %d park columns, %d cases", parkColumns, cases)
	}
	requireCacheTokenColumns(t, root)
}

func TestOpenRetriesAMigrationThatMeetsALockUntilItIsReleased(t *testing.T) {
	root := registryBeforeCacheColumns(t)
	release := holdRegistryWriteLock(t, root)
	done := make(chan error, 1)

	go func() {
		store, err := Open(root)
		if err == nil {
			err = store.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Open returned while the write lock was held: %v", err)
	case <-time.After(3 * migrationRetryWait):
	}
	release()

	if err := <-done; err != nil {
		t.Fatalf("Open after the write lock was released: %v", err)
	}
	requireCacheTokenColumns(t, root)
}

func TestOpenOfAMigratedRegistryTakesNoWriteLock(t *testing.T) {
	root := migratedRegistry(t)
	holdRegistryWriteLock(t, root)
	started := time.Now()

	store, err := Open(root)

	if err != nil {
		t.Fatalf("Open of a migrated registry while another connection holds the write lock: %v", err)
	}
	_ = store.Close()
	if elapsed := time.Since(started); elapsed >= migrationRetryWait {
		t.Fatalf("Open of a migrated registry waited %v for a write lock it never needs", elapsed)
	}
}

func TestOpenReturnsBusyWhenTheLockOutlastsTheMigrationRetries(t *testing.T) {
	root := registryBeforeCacheColumns(t)
	holdRegistryWriteLock(t, root)
	started := time.Now()

	store, err := Open(root)

	if err == nil {
		_ = store.Close()
		t.Fatal("Open migrated a registry whose write lock was never released")
	}
	if !db.IsBusyErr(err) {
		t.Fatalf("Open error = %v, want SQLITE_BUSY", err)
	}
	if elapsed, retried := time.Since(started), (migrationAttempts-1)*migrationRetryWait; elapsed < retried {
		t.Fatalf("Open gave up after %v, before retrying for %v", elapsed, retried)
	}
}
