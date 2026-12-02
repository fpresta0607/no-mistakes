package steps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func TestRecordBelowErrorAsFollowUps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		finding      Finding
		hasUnclosed  bool
		wantFollowUp bool
	}{
		{name: "an error holds the run", finding: Finding{File: "a.go", Line: 1, Severity: "error"}},
		{name: "a warning is a follow-up", finding: Finding{File: "a.go", Line: 1, Severity: "warning", Action: types.ActionAskUser}, wantFollowUp: true},
		{name: "a note is a follow-up", finding: Finding{File: "a.go", Line: 1, Severity: "info", Action: types.ActionAutoFix}, wantFollowUp: true},
		{name: "a warning in another file while a finding awaits its closed verdict", finding: Finding{File: "a.go", Line: 1, Severity: "warning"}, hasUnclosed: true},
		{name: "a note while a finding awaits its closed verdict", finding: Finding{Severity: "info"}, hasUnclosed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			findings := Findings{Items: []Finding{tc.finding}, Summary: "the reviewer's words"}

			recordBelowErrorAsFollowUps(func(string) {}, &findings, tc.hasUnclosed)

			if got := len(findings.FollowUps) == 1; got != tc.wantFollowUp {
				t.Fatalf("recorded as a follow-up = %v, want %v (findings %+v)", got, tc.wantFollowUp, findings)
			}
			if got := len(findings.Items) == 1; got == tc.wantFollowUp {
				t.Fatalf("still holding the run = %v, want %v (findings %+v)", got, !tc.wantFollowUp, findings)
			}
			wantSummary := "the reviewer's words"
			if tc.wantFollowUp {
				wantSummary = "no review findings remain"
			}
			if findings.Summary != wantSummary {
				t.Fatalf("summary = %q, want %q", findings.Summary, wantSummary)
			}
		})
	}
}

// A warning a repair round raised while its repair was still unverified is
// held at that round's gate, and the outstanding set carries it. Once a later
// round names every finding awaiting verification closed, the carried warning
// is a follow-up like that round's own, and the run goes on instead of parking
// a third time on a warning alone (issue #517). The person declines the warning
// at the second gate, but the second repair rewrites its line, so it is not
// settled (#499) and only this rule can release it.
func TestReviewLoop_ACarriedWarningIsAFollowUpOnceTheRepairIsVerified(t *testing.T) {
	const (
		bug  = `{"id":"f-1","severity":"error","file":"feature.txt","line":1,"description":"a bug to fix","action":"ask-user"}`
		note = `{"id":"f-2","severity":"warning","file":"feature.txt","line":1,"description":"a design note on the repair","action":"ask-user"}`
	)
	reviewTurn, fixTurn := 0, 0
	mock := &sessionMockAgent{}
	mock.respond = func(opts agent.RunOpts) *agent.Result {
		switch opts.Purpose {
		case "review":
			reviewTurn++
			switch reviewTurn {
			case 1:
				return &agent.Result{Output: []byte(fmt.Sprintf(`{"findings":[%s],"reviewed_paths":["feature.txt","feature2.txt"],%s}`, bug, cleanRereview))}
			case 2:
				// The repair did not close the bug, and the rereview raises a
				// warning on the line the repair changed.
				return &agent.Result{Output: []byte(fmt.Sprintf(`{"findings":[%s,%s],"reviewed_paths":["feature.txt","feature2.txt"],%s}`, bug, note, cleanRereview))}
			default:
				return &agent.Result{Output: []byte(fmt.Sprintf(`{"findings":[],"closed_findings":["f-1"],"reviewed_paths":["feature.txt","feature2.txt"],%s}`, cleanRereview))}
			}
		case "review-fix":
			fixTurn++
			if err := os.WriteFile(filepath.Join(opts.CWD, "feature.txt"), []byte(fmt.Sprintf("feature code, fix %d\n", fixTurn)), 0o644); err != nil {
				t.Errorf("write fix: %v", err)
			}
			return &agent.Result{Output: []byte(`{"summary":"fix the bug"}`)}
		default:
			t.Errorf("unexpected agent purpose %q", opts.Purpose)
			return &agent.Result{Output: []byte(`{}`)}
		}
	}
	exec, database, run, repo, workDir := fixRoundScopeHarness(t, mock)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- exec.Execute(ctx, run, repo, workDir) }()

	waitForReviewStatus(t, database, run.ID, types.StepStatusAwaitingApproval)
	if err := exec.Respond(types.StepReview, types.ActionFix, []string{"f-1"}); err != nil {
		t.Fatalf("first fix: %v", err)
	}
	waitForReviewStatus(t, database, run.ID, types.StepStatusFixReview)
	steps, err := database.GetStepsByRun(run.ID)
	if err != nil || len(steps) != 1 || steps[0].FindingsJSON == nil {
		t.Fatalf("review step = %+v, %v", steps, err)
	}
	held, err := types.ParseFindingsJSON(*steps[0].FindingsJSON)
	if err != nil {
		t.Fatal(err)
	}
	isHeld := false
	for _, finding := range held.Items {
		isHeld = isHeld || finding.Description == "a design note on the repair"
	}
	if !isHeld {
		t.Fatalf("second gate = %+v, want the warning held while the bug awaits its verdict", held.Items)
	}
	if _, err := exec.RespondWithOverrides(types.StepReview, types.ActionFix, []string{"f-1"}, []string{"f-2"}, nil, nil, ""); err != nil {
		t.Fatalf("second fix: %v", err)
	}

	for isRunning := true; isRunning; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			isRunning = false
		case <-time.After(50 * time.Millisecond):
			steps, _ := database.GetStepsByRun(run.ID)
			if exec.Respond(types.StepReview, types.ActionAbort, nil) == nil {
				<-done
				parked := ""
				if len(steps) == 1 && steps[0].FindingsJSON != nil {
					parked = *steps[0].FindingsJSON
				}
				t.Fatalf("the run parked again on the carried warning: %s", parked)
			}
		}
	}
	if reviews := reviewCalls(mock.snapshot()); len(reviews) != 3 {
		t.Fatalf("review turns = %d, want the review and two rereviews", len(reviews))
	}
	followUps, err := pipeline.RunReviewFollowUps(database, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, finding := range followUps {
		notes = append(notes, finding.Description)
	}
	if !reflect.DeepEqual(notes, []string{"a design note on the repair"}) {
		t.Fatalf("run follow-ups = %v, want the carried warning once", notes)
	}
}

// Only an error can park a run (issue #517): a round whose findings are all
// warnings and notes completes, with each of them on the round's record as a
// follow-up, and a round that parks shows the gate only its errors.
func TestReviewLoop_OnlyAnErrorParksTheRun(t *testing.T) {
	const (
		warning = `{"id":"w-1","severity":"warning","file":"feature.txt","line":1,"description":"a design note","action":"ask-user"}`
		note    = `{"id":"i-1","severity":"info","file":"feature2.txt","line":1,"description":"a small cleanup","action":"auto-fix"}`
		bug     = `{"id":"e-1","severity":"error","file":"feature2.txt","line":1,"description":"a real bug","action":"ask-user"}`
	)
	cases := []struct {
		name      string
		findings  string
		wantGate  []string
		wantNotes []string
	}{
		{name: "warnings and notes alone", findings: warning + "," + note, wantNotes: []string{"a design note", "a small cleanup"}},
		{name: "an error beside them", findings: warning + "," + bug + "," + note, wantGate: []string{"a real bug"}, wantNotes: []string{"a design note", "a small cleanup"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := &sessionMockAgent{}
			mock.respond = func(opts agent.RunOpts) *agent.Result {
				if opts.Purpose != "review" {
					t.Errorf("unexpected agent purpose %q: a follow-up must not spend a fix round", opts.Purpose)
					return &agent.Result{Output: []byte(`{}`)}
				}
				return &agent.Result{Output: []byte(fmt.Sprintf(`{"findings":[%s],"reviewed_paths":["feature.txt","feature2.txt"],%s}`, tc.findings, cleanRereview))}
			}
			exec, database, run, repo, workDir := fixRoundScopeHarness(t, mock)

			var record types.Findings
			if len(tc.wantGate) > 0 {
				record = reviewParkedOn(t, exec, database, run, repo, workDir)
			} else {
				executeWithoutAPark(t, exec, run, repo, workDir)
				steps, err := database.GetStepsByRun(run.ID)
				if err != nil || len(steps) != 1 || steps[0].FindingsJSON == nil {
					t.Fatalf("review step = %+v, %v, want a recorded round", steps, err)
				}
				if record, err = types.ParseFindingsJSON(*steps[0].FindingsJSON); err != nil {
					t.Fatal(err)
				}
			}

			var gate, notes []string
			for _, finding := range record.Items {
				gate = append(gate, finding.Description)
			}
			for _, finding := range record.FollowUps {
				notes = append(notes, finding.Description)
			}
			if !reflect.DeepEqual(gate, tc.wantGate) || !reflect.DeepEqual(notes, tc.wantNotes) {
				t.Fatalf("gate = %v, follow-ups = %v, want %v and %v", gate, notes, tc.wantGate, tc.wantNotes)
			}
		})
	}
}

// A finding a person declined stays settled while its code is unchanged
// (issue #499): round 1 parks on two errors, the response fixes one and
// declines the other. Whether round 2 reports the declined one again or only
// the outstanding set carries it, the run goes on with no second decision when
// the repair left its code alone, and asks about it again when the repair
// changed that code.
func TestReviewLoop_ADeclinedFindingStaysSettledWhileItsCodeIsUnchanged(t *testing.T) {
	const (
		selected = `{"id":"f-1","severity":"error","file":"feature.txt","line":1,"description":"a bug to fix","action":"ask-user"}`
		declined = `{"id":"f-2","severity":"error","file":"feature2.txt","line":1,"description":"a scope note","action":"ask-user"}`
	)
	cases := []struct {
		name                 string
		isReportedAgain      bool
		isDeclinedCodeEdited bool
	}{
		{name: "reported again, its code left alone", isReportedAgain: true},
		{name: "carried, its code left alone"},
		{name: "reported again, its code changed", isReportedAgain: true, isDeclinedCodeEdited: true},
		{name: "carried, its code changed", isDeclinedCodeEdited: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reviewTurn := 0
			mock := &sessionMockAgent{}
			mock.respond = func(opts agent.RunOpts) *agent.Result {
				switch opts.Purpose {
				case "review":
					reviewTurn++
					if reviewTurn == 1 {
						return &agent.Result{Output: []byte(fmt.Sprintf(`{"findings":[%s,%s],"reviewed_paths":["feature.txt","feature2.txt"],%s}`, selected, declined, cleanRereview))}
					}
					reported := ""
					if tc.isReportedAgain {
						reported = declined
					}
					return &agent.Result{Output: []byte(fmt.Sprintf(`{"findings":[%s],"closed_findings":["f-1"],"reviewed_paths":["feature.txt","feature2.txt"],%s}`, reported, cleanRereview))}
				case "review-fix":
					if tc.isDeclinedCodeEdited {
						if err := os.WriteFile(filepath.Join(opts.CWD, "feature2.txt"), []byte("feature two code, reworked\n"), 0o644); err != nil {
							t.Errorf("write fix: %v", err)
						}
					}
					return rewriteFeatureFix(t, opts)
				default:
					t.Errorf("unexpected agent purpose %q", opts.Purpose)
					return &agent.Result{Output: []byte(`{}`)}
				}
			}
			exec, database, run, repo, workDir := fixRoundScopeHarness(t, mock)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- exec.Execute(ctx, run, repo, workDir) }()
			waitForReviewStatus(t, database, run.ID, types.StepStatusAwaitingApproval)

			if _, err := exec.RespondWithOverrides(types.StepReview, types.ActionFix, []string{"f-1"}, []string{"f-2"}, nil, nil, ""); err != nil {
				t.Fatalf("fix: %v", err)
			}

			if !tc.isDeclinedCodeEdited {
				for {
					select {
					case err := <-done:
						if err != nil {
							t.Fatalf("execute: %v", err)
						}
						if reviews := reviewCalls(mock.snapshot()); len(reviews) != 2 {
							t.Fatalf("review turns = %d, want the review and one rereview", len(reviews))
						}
						return
					case <-time.After(50 * time.Millisecond):
						steps, _ := database.GetStepsByRun(run.ID)
						if exec.Respond(types.StepReview, types.ActionAbort, nil) == nil {
							<-done
							parked := ""
							if len(steps) == 1 && steps[0].FindingsJSON != nil {
								parked = *steps[0].FindingsJSON
							}
							t.Fatalf("the run parked again on the finding the person declined: %s", parked)
						}
					}
				}
			}
			waitForReviewStatus(t, database, run.ID, types.StepStatusFixReview)
			steps, err := database.GetStepsByRun(run.ID)
			if err != nil || len(steps) != 1 || steps[0].FindingsJSON == nil {
				t.Fatalf("review step = %+v, %v", steps, err)
			}
			gate, err := types.ParseFindingsJSON(*steps[0].FindingsJSON)
			if err != nil {
				t.Fatal(err)
			}
			if err := exec.Respond(types.StepReview, types.ActionAbort, nil); err != nil {
				t.Fatalf("abort: %v", err)
			}
			<-done
			isAskedAgain := false
			for _, finding := range gate.Items {
				isAskedAgain = isAskedAgain || finding.Description == "a scope note"
			}
			if !isAskedAgain {
				t.Fatalf("gate = %+v, want the declined finding asked about again once its code changed", gate.Items)
			}
		})
	}
}
