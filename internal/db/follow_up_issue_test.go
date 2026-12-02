package db

import "testing"

func TestRunFollowUpIssueIsClaimedOnce(t *testing.T) {
	database := openTestDB(t)
	run := insertFollowUpTestRun(t, database)

	first, err := database.ClaimRunFollowUpIssue(run)
	if err != nil || !first {
		t.Fatalf("first claim = %v, %v, want the claim", first, err)
	}
	second, err := database.ClaimRunFollowUpIssue(run)
	if err != nil || second {
		t.Fatalf("second claim = %v, %v, want none", second, err)
	}
	if url, err := database.GetRunFollowUpIssueURL(run); err != nil || url != "" {
		t.Fatalf("url before the forge answered = %q, %v", url, err)
	}
	if err := database.SetRunFollowUpIssueURL(run, "https://github.com/test/repo/issues/9"); err != nil {
		t.Fatal(err)
	}
	if url, err := database.GetRunFollowUpIssueURL(run); err != nil || url != "https://github.com/test/repo/issues/9" {
		t.Fatalf("url = %q, %v", url, err)
	}
}

func TestRunFollowUpIssueURLIsEmptyForARunThatFiledNone(t *testing.T) {
	database := openTestDB(t)
	run := insertFollowUpTestRun(t, database)

	if url, err := database.GetRunFollowUpIssueURL(run); err != nil || url != "" {
		t.Fatalf("url = %q, %v, want none", url, err)
	}
}

func insertFollowUpTestRun(t *testing.T, database *DB) string {
	t.Helper()
	repo, err := database.InsertRepo("/tmp/repo", "https://github.com/test/repo", "main")
	if err != nil {
		t.Fatal(err)
	}
	run, err := database.InsertRun(repo.ID, "refs/heads/feature", "head", "base")
	if err != nil {
		t.Fatal(err)
	}
	return run.ID
}
