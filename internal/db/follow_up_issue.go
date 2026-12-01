package db

import (
	"database/sql"
	"errors"
)

// ClaimRunFollowUpIssue records that a run is about to file its follow-up
// issue and reports whether this call made the claim. A run files at most one:
// a later attempt, including one after a crash between the claim and the
// forge's answer, finds the claim and files nothing.
func (d *DB) ClaimRunFollowUpIssue(runID string) (bool, error) {
	result, err := d.sql.Exec(`INSERT INTO run_follow_up_issues (run_id, created_at) VALUES (?, ?) ON CONFLICT(run_id) DO NOTHING`, runID, now())
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

// SetRunFollowUpIssueURL records the URL of the issue a run filed.
func (d *DB) SetRunFollowUpIssueURL(runID, url string) error {
	_, err := d.sql.Exec(`UPDATE run_follow_up_issues SET url = ? WHERE run_id = ?`, url, runID)
	return err
}

// GetRunFollowUpIssueURL returns the URL of the issue a run filed, or "" when
// it filed none or the forge's answer was never recorded.
func (d *DB) GetRunFollowUpIssueURL(runID string) (string, error) {
	var url sql.NullString
	err := d.sql.QueryRow(`SELECT url FROM run_follow_up_issues WHERE run_id = ?`, runID).Scan(&url)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return url.String, nil
}
