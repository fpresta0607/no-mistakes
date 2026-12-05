package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/authoredvalidation"
	"github.com/kunchenguid/no-mistakes/internal/buildinfo"
	"github.com/kunchenguid/no-mistakes/internal/launchassert"
	"github.com/kunchenguid/no-mistakes/internal/types"
	"github.com/kunchenguid/no-mistakes/internal/verificationplan"
)

type ValidationAdmission struct {
	ID             string
	CreatedAt      int64
	ChildID        string
	Request        authoredvalidation.Request
	Snapshot       TerminalSnapshot
	InitialChild   Run
	AssertionProof *launchassert.Proof
	WorktreeRoot   string
	EvidenceRoot   string
	Plan           *verificationplan.Snapshot
	Gates          string
	Steps          []types.StepName
	Operator       string
}

func (snapshot TerminalSnapshot) ValidateAuthoredRequest(request authoredvalidation.Request) error {
	return snapshot.validateAuthoredRequest(request, snapshot.Digest())
}

// validateAuthoredRequest binds request to the snapshot whose digest is
// snapshotDigest. A stored admission passes the digest of the snapshot bytes it
// was stored with, because re-encoding the decoded snapshot adds every field a
// later build gave Run, StepResult or StepRound.
func (snapshot TerminalSnapshot) validateAuthoredRequest(request authoredvalidation.Request, snapshotDigest string) error {
	parent := &snapshot.Run
	if err := request.Validate(); err != nil {
		return err
	}
	if request.SnapshotDigest != snapshotDigest || request.PredecessorID != parent.ID || request.RepoID != parent.RepoID || request.Branch != parent.Branch {
		return fmt.Errorf("authored admission predecessor snapshot or repository binding changed")
	}
	if !parent.Status.Terminal() || (parent.Status == types.RunCompleted && !snapshot.IsAuthoredChild) || parent.PushActive || parent.LaunchNonce == nil || parent.LaunchValidationGeneration == nil || parent.LaunchIntentDigest == nil || parent.LaunchAssertion == nil {
		return fmt.Errorf("authored admission requires a terminal predecessor that did not complete, or a completed authored child, with its original launch receipt and no active publisher")
	}
	if err := snapshot.ValidateMissingAnchor(request.MissingAnchorAttestation); err != nil {
		return err
	}
	if err := snapshot.validateNativeRefusals(); err != nil {
		return err
	}
	if request.TerminalGeneration != "" {
		if request.CandidateSHA != parent.HeadSHA || parent.Status == types.RunCompleted {
			return fmt.Errorf("terminal validation requires the exact uncompleted predecessor head")
		}
	} else if request.CandidateSHA == parent.HeadSHA || parent.SubmittedHeadSHA != nil && request.CandidateSHA == *parent.SubmittedHeadSHA || parent.LastPushedSHA != nil && request.CandidateSHA == *parent.LastPushedSHA {
		return fmt.Errorf("authored admission requires a newly authored candidate, not a submitted, terminal or published predecessor head")
	}
	if request.LaunchNonce != *parent.LaunchNonce || request.ValidationGeneration != *parent.LaunchValidationGeneration || request.IntentDigest != *parent.LaunchIntentDigest {
		return fmt.Errorf("authored admission original launch binding changed")
	}
	if parent.Intent == nil || fmt.Sprintf("%x", sha256.Sum256([]byte(*parent.Intent))) != request.IntentDigest {
		return fmt.Errorf("terminal intent no longer matches its original launch receipt")
	}
	if err := parent.LaunchAssertionProof.Check(parent.LaunchAssertion); err != nil {
		return err
	}
	if request.TerminalGeneration == "" {
		if request.PredecessorLaunchAssertion != nil {
			if !request.PredecessorLaunchAssertion.Matches(parent.LaunchAssertion) {
				return fmt.Errorf("authored admission predecessor_launch_assertion does not match the predecessor's original agent selection")
			}
		} else {
			expected := *request.LaunchAssertion
			expected.TrustedSHA = parent.LaunchAssertion.TrustedSHA
			if !expected.Matches(parent.LaunchAssertion) {
				return fmt.Errorf("authored admission without predecessor_launch_assertion cannot change the original agent selection")
			}
		}
	}
	if parent.LastPushedSHA == nil {
		_, isInheritedPR := parent.InheritedPRHead()
		if request.PublishedHeadSHA != "" || request.PushGeneration != 0 || request.PushTargetFingerprint != "" || (parent.PRURL != nil && !isInheritedPR) || parent.PushGeneration != nil {
			return fmt.Errorf("authored admission publication binding is incomplete")
		}
	} else if parent.PushGeneration == nil || parent.PushTargetFingerprint == nil || request.PublishedHeadSHA != *parent.LastPushedSHA || request.PushGeneration != *parent.PushGeneration || request.PushTargetFingerprint != *parent.PushTargetFingerprint {
		return fmt.Errorf("authored admission publication head, target or generation changed")
	}
	return nil
}

// ValidateMissingAnchor restricts an explicit loss acknowledgement to an
// unchanged authored child that failed before any validation step started.
func (snapshot TerminalSnapshot) ValidateMissingAnchor(loss *authoredvalidation.MissingAnchorAttestation) error {
	if loss == nil {
		return nil
	}
	parent := &snapshot.Run
	prefix := "authored admission setup failed before the child started: recovery anchor " + loss.Ref + " exists but is not the verified commit " + loss.CandidateSHA + ": "
	if !snapshot.IsAuthoredChild || parent.Status != types.RunFailed || parent.Error == nil || !strings.HasPrefix(*parent.Error, prefix) || !strings.Contains(*parent.Error, "context deadline exceeded") || len(snapshot.Steps) != 0 || parent.HeadSHA != loss.CandidateSHA || parent.SubmittedHeadSHA == nil || *parent.SubmittedHeadSHA != loss.CandidateSHA || parent.LastPushedSHA != nil || parent.PRURL != nil || parent.ReviewApprovedHeadSHA != nil || parent.TerminalHeadVerifiedAt != nil {
		return fmt.Errorf("missing anchor re-attestation is limited to the unchanged, unstarted child whose anchor setup timed out")
	}
	return nil
}

func (snapshot TerminalSnapshot) validateNativeRefusals() error {
	for _, step := range snapshot.Steps {
		if step.FindingsJSON == nil {
			continue
		}
		findings, err := types.ParseFindingsJSON(*step.FindingsJSON)
		if err != nil {
			return fmt.Errorf("authored admission cannot inspect predecessor %s findings: %w", step.StepName, err)
		}
		for _, finding := range findings.Items {
			if finding.ID == types.FindingIDAgentSafetyRefusal {
				return fmt.Errorf("authored admission refuses a predecessor with an unresolved native agent safety refusal in %s", step.StepName)
			}
		}
	}
	return nil
}

func validateAdmissionBinding(event *ValidationAdmission, snapshotDigest string) error {
	if err := event.Snapshot.validateAuthoredRequest(event.Request, snapshotDigest); err != nil {
		return err
	}
	if err := event.AssertionProof.Check(event.Request.LaunchAssertion); err != nil {
		return err
	}
	if !filepath.IsAbs(event.WorktreeRoot) || event.Operator == "" {
		return fmt.Errorf("authored admission needs a registered worktree placement and authenticated operator")
	}
	return nil
}

func readValidationAdmission(row *sql.Row) (*ValidationAdmission, error) {
	var id, parentID, childID, digest, payload string
	if err := row.Scan(&id, &parentID, &childID, &digest, &payload); err == sql.ErrNoRows {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var event ValidationAdmission
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		return nil, err
	}
	var stored struct{ Snapshot json.RawMessage }
	if err := json.Unmarshal([]byte(payload), &stored); err != nil {
		return nil, err
	}
	if event.ID != id || event.Request.PredecessorID != parentID || event.ChildID != childID || event.InitialChild.ID != childID || parentID == childID || event.Request.Digest() != digest {
		return nil, fmt.Errorf("authored admission identity is inconsistent")
	}
	if err := validateAdmissionBinding(&event, snapshotDigest(stored.Snapshot)); err != nil {
		return nil, err
	}
	return &event, nil
}

const validationAdmissionColumns = `id, predecessor_id, child_id, request_digest, event_json`
const reserveValidationAdmissionWriter = `INSERT INTO validation_admissions (predecessor_id, id, child_id, request_digest, event_json) SELECT '', '', '', '', '' WHERE 0`

func (d *DB) GetValidationAdmission(predecessorID string) (*ValidationAdmission, error) {
	return readValidationAdmission(d.sql.QueryRow(`SELECT `+validationAdmissionColumns+` FROM validation_admissions WHERE predecessor_id = ?`, predecessorID))
}

func (d *DB) GetValidationPredecessor(childID string) (*ValidationAdmission, error) {
	return readValidationAdmission(d.sql.QueryRow(`SELECT `+validationAdmissionColumns+` FROM validation_admissions WHERE child_id = ?`, childID))
}

// AcceptValidationAdmission records new launch authority only on a fresh child.
// The write transaction compares the entire predecessor before making either row.
func (d *DB) AcceptValidationAdmission(ctx context.Context, proposal ValidationAdmission) (*ValidationAdmission, bool, error) {
	if len(proposal.Request.SourceAnchors) == 0 {
		proposal.Request.SourceAnchors = nil
	}
	if err := validateAdmissionBinding(&proposal, proposal.Snapshot.Digest()); err != nil {
		return nil, false, err
	}
	if proposal.ID != "" || proposal.ChildID != "" || proposal.CreatedAt != 0 || !reflect.DeepEqual(proposal.InitialChild, Run{}) {
		return nil, false, fmt.Errorf("authored admission cannot supply historical event identity")
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	// Acquire SQLite's write reservation before checking for a competing launch.
	if _, err := tx.ExecContext(ctx, reserveValidationAdmissionWriter); err != nil {
		return nil, false, err
	}
	current, err := readTerminalSnapshot(ctx, tx, proposal.Request.PredecessorID)
	if err != nil || !reflect.DeepEqual(current, &proposal.Snapshot) {
		return nil, false, fmt.Errorf("terminal predecessor history changed before authored admission")
	}
	var competing bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE repo_id = ? AND branch = ? AND id <> ? AND (status IN ('pending','running') OR id > ?))`, current.Run.RepoID, current.Run.Branch, current.Run.ID, current.Run.ID).Scan(&competing); err != nil {
		return nil, false, err
	}
	if competing {
		return nil, false, fmt.Errorf("a newer or active run owns this branch")
	}
	family, err := readValidationFamily(ctx, tx, current.Run.ID)
	if err != nil {
		return nil, false, err
	}
	if family != nil && (family.HasChildRepairs || !reflect.DeepEqual(family.ControllerPolicy, proposal.Request.ControllerPolicy) || family.HistoricalSourceCompleteness != proposal.Request.HistoricalSourceCompleteness) {
		return nil, false, fmt.Errorf("authored descendants cannot renew repairs, change the frozen controller assertion or certify missing source")
	}
	if proposal.Request.TerminalGeneration == "" {
		history, err := readValidationHistory(ctx, tx, current.Run.ID)
		if err != nil {
			return nil, false, err
		}
		for _, entry := range history {
			run := entry.Snapshot.Run
			heads := []*string{&run.HeadSHA, run.SubmittedHeadSHA, run.LastPushedSHA, run.ReviewApprovedHeadSHA}
			if entry.Admission != nil {
				for _, head := range entry.Admission.Request.SourceAnchors {
					heads = append(heads, &head)
				}
			}
			if entry.Adoption != nil {
				adoption := entry.Adoption
				heads = append(heads, &adoption.CandidateSHA, &adoption.RetainedSHA, &adoption.GateHead, &adoption.RecoveryHead, &adoption.CallerHead)
			}
			for _, rounds := range entry.Snapshot.Rounds {
				for _, round := range rounds {
					heads = append(heads, round.StartingHeadSHA, round.ReviewedHeadSHA)
				}
			}
			for _, head := range heads {
				if head != nil && proposal.Request.CandidateSHA == *head {
					return nil, false, fmt.Errorf("authored admission requires a newly authored candidate, not a head bound in the validation family; use terminal validation for an unchanged terminal candidate")
				}
			}
		}
	}
	childID, timestamp := newID(), now()
	if proposal.Plan != nil {
		if current.Run.VerificationPlan == nil || proposal.Plan.SHA256 != current.Run.VerificationPlan.SHA256 {
			return nil, false, fmt.Errorf("authored admission verification input changed")
		}
		if _, err := proposal.Plan.Read(); err != nil {
			return nil, false, err
		}
		childID = proposal.Plan.ID
	} else if current.Run.VerificationPlan != nil {
		return nil, false, fmt.Errorf("authored admission cannot drop the original verification input")
	}
	workDir, nonce := filepath.Join(proposal.WorktreeRoot, childID), "authored-"+childID
	generation := proposal.Request.SuccessorGeneration()
	piProfile, quotaRouting := current.Run.PiProfile, current.Run.QuotaRouting
	if proposal.Request.NamesNewSelection() {
		piProfile, quotaRouting = nil, ""
	}
	var evidenceDir *string
	if proposal.EvidenceRoot != "" {
		resolved := filepath.Join(proposal.EvidenceRoot, childID)
		evidenceDir = &resolved
	}
	if _, err := tx.Exec(`INSERT INTO runs
		(id, repo_id, branch, head_sha, base_sha, submitted_head_sha, worktree_dir, no_mistakes_version, no_mistakes_build_sha, status,
		intent, intent_source, intent_session_id, intent_score, intent_check_json, launch_nonce, launch_validation_generation, launch_intent_digest,
		launch_assertion, launch_assertion_proof, pr_base_branch, omit_intent, pi_profile, quota_routing, pr_title, pr_body, verification_plan, gates_json,
		pr_url, pr_state, pr_state_observed_at, last_pushed_sha, push_target_kind, push_target_fingerprint, push_ref, last_pushed_at, push_generation,
		closing_issue_refs, closing_issue_refs_locked_at, test_output_dirs, agent_env, evidence_dir, created_at, updated_at)
		SELECT ?, repo_id, branch, ?, base_sha, ?, ?, ?, ?, 'pending',
		intent, intent_source, intent_session_id, intent_score, intent_check_json, ?, ?, launch_intent_digest,
		?, ?, pr_base_branch, omit_intent, ?, ?, pr_title, pr_body, ?, ?,
		pr_url, pr_state, pr_state_observed_at, last_pushed_sha, push_target_kind, push_target_fingerprint, push_ref, last_pushed_at, push_generation,
		closing_issue_refs, closing_issue_refs_locked_at, test_output_dirs, agent_env, ?, ?, ? FROM runs WHERE id = ?`,
		childID, proposal.Request.CandidateSHA, proposal.Request.CandidateSHA, workDir, buildinfo.CurrentVersion(), buildinfo.Commit, nonce, generation,
		proposal.Request.LaunchAssertion, proposal.AssertionProof, piProfile, quotaRouting, proposal.Plan, proposal.Gates, evidenceDir, timestamp, timestamp, current.Run.ID); err != nil {
		return nil, false, err
	}
	proposal.ID, proposal.CreatedAt, proposal.ChildID = proposal.Request.Digest(), timestamp, childID
	child, err := readTerminalSnapshot(ctx, tx, childID)
	if err != nil {
		return nil, false, err
	}
	proposal.InitialChild = child.Run
	payload, err := json.Marshal(proposal)
	if err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(`INSERT INTO validation_admissions (id, predecessor_id, child_id, request_digest, event_json) VALUES (?, ?, ?, ?, ?)`, proposal.ID, current.Run.ID, childID, proposal.Request.Digest(), string(payload)); err != nil {
		return nil, false, err
	}
	family, err = readValidationFamily(ctx, tx, childID)
	if err != nil {
		return nil, false, err
	}
	if family == nil || family.HasChildRepairs {
		return nil, false, fmt.Errorf("validation-only admission has conflicting inherited repair history")
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &proposal, true, nil
}

// ValidatePendingAdmission permits replay only in the untouched acceptance window.
func (d *DB) ValidatePendingAdmission(event *ValidationAdmission) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return validatePendingAdmission(context.Background(), tx, event)
}

func validatePendingAdmission(ctx context.Context, tx *sql.Tx, event *ValidationAdmission) error {
	snapshot, err := readTerminalSnapshot(ctx, tx, event.ChildID)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(snapshot.Run, event.InitialChild) || len(snapshot.Steps) != 0 || snapshot.Gates != event.Gates {
		return fmt.Errorf("authored child progressed or was cancelled; it cannot be started again")
	}
	_, err = readValidationFamily(ctx, tx, event.ChildID)
	return err
}

func (d *DB) ReadPendingValidationAdmission(ctx context.Context, runID string) (*ValidationAdmission, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return readPendingValidationAdmission(ctx, tx, runID)
}

func readPendingValidationAdmission(ctx context.Context, tx *sql.Tx, runID string) (*ValidationAdmission, error) {
	event, err := readValidationAdmission(tx.QueryRowContext(ctx, `SELECT `+validationAdmissionColumns+` FROM validation_admissions WHERE child_id = ?`, runID))
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, fmt.Errorf("no active run %s", runID)
	}
	if err := validatePendingAdmission(ctx, tx, event); err != nil {
		return nil, err
	}
	return event, nil
}

const newestAuthoredChildQuery = ` FROM validation_admissions a JOIN runs r ON r.id = a.child_id WHERE r.repo_id = ? AND r.branch = ? ORDER BY r.id DESC LIMIT 1`

// RefuseUnlinkedValidation prevents ordinary run/rerun from dropping family authority.
// The lineage ends once its newest authored child is terminal with a merged or
// closed PR: authored admission requires an open PR, so nothing can continue it.
// It decides on the recorded PR state only; see TerminalAuthoredChildWithOpenPR.
func (d *DB) RefuseUnlinkedValidation(repoID, branch string) error {
	var status, prState string
	err := d.sql.QueryRow(`SELECT r.status, COALESCE(r.pr_state, '')`+newestAuthoredChildQuery, repoID, branch).Scan(&status, &prState)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if types.RunStatus(status).Terminal() && terminalPRState(prState) {
		return nil
	}
	return fmt.Errorf("this branch has validation-only authored lineage; reattach its active child or use explicit authored admission for a terminal child")
}

// TerminalAuthoredChildWithOpenPR returns the branch's newest validation-only
// authored child when it is terminal with its PR still recorded open, and nil
// otherwise. Only an active CI step records a PR merged or closed, so a child
// that ended with its PR open keeps that record after a later merge or close
// on the forge; the caller reads the live state outside this package.
func (d *DB) TerminalAuthoredChildWithOpenPR(repoID, branch string) (*Run, error) {
	var id string
	err := d.sql.QueryRow(`SELECT r.id`+newestAuthoredChildQuery, repoID, branch).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run, err := d.GetRun(id)
	if err != nil || run == nil {
		return nil, err
	}
	if !run.Status.Terminal() || run.PRState == nil || *run.PRState != "open" || run.PRURL == nil || strings.TrimSpace(*run.PRURL) == "" {
		return nil, nil
	}
	return run, nil
}

func (d *DB) PendingValidationAdmissions() ([]*ValidationAdmission, error) {
	rows, err := d.sql.Query(`SELECT a.child_id FROM validation_admissions a JOIN runs r ON r.id = a.child_id WHERE r.status = 'pending' ORDER BY a.child_id`)
	if err != nil {
		return nil, err
	}
	var identifiers []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		identifiers = append(identifiers, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	events := make([]*ValidationAdmission, 0, len(identifiers))
	for _, id := range identifiers {
		event, err := d.GetValidationPredecessor(id)
		if err != nil {
			return nil, err
		}
		if event == nil {
			return nil, fmt.Errorf("pending authored admission disappeared")
		}
		events = append(events, event)
	}
	return events, nil
}

func (d *DB) CancelPendingValidationAdmission(ctx context.Context, runID string, beforeCommit func() error) error {
	return d.endPendingValidationAdmission(ctx, runID, types.RunCancelled, types.RunCancelReasonAbortedByUser, beforeCommit)
}

// FailPendingValidationAdmission ends an untouched pending acceptance whose
// setup failed before it was scheduled, so it never stays pending (#250).
func (d *DB) FailPendingValidationAdmission(runID, reason string) error {
	return d.endPendingValidationAdmission(context.Background(), runID, types.RunFailed, reason, nil)
}

func (d *DB) endPendingValidationAdmission(ctx context.Context, runID string, status types.RunStatus, reason string, beforeCommit func() error) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, reserveValidationAdmissionWriter); err != nil {
		return err
	}
	if _, err := readPendingValidationAdmission(ctx, tx, runID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE runs SET status = ?, error = ?, updated_at = ? WHERE id = ? AND status = 'pending' AND NOT EXISTS(SELECT 1 FROM step_results WHERE run_id = runs.id)`, status, reason, now(), runID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("pending authored admission changed before it could be marked %s", status)
	}
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return err
		}
	}
	return tx.Commit()
}
