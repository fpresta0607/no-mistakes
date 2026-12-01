package pipeline

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func settledTestLines(count int, replace map[int]string) string {
	var b strings.Builder
	for line := 1; line <= count; line++ {
		if text, ok := replace[line]; ok {
			b.WriteString(text + "\n")
			continue
		}
		b.WriteString("line " + strings.Repeat("x", line) + "\n")
	}
	return b.String()
}

// settledTestRepo commits a 30-line a.go, b.go and c.go, then a change that
// rewrites line 20 of a.go and deletes c.go, and returns the two heads.
func settledTestRepo(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	writeTestFile(t, dir, "a.go", settledTestLines(30, nil))
	writeTestFile(t, dir, "b.go", settledTestLines(30, nil))
	writeTestFile(t, dir, "c.go", settledTestLines(30, nil))
	execGit(t, dir, "add", ".")
	execGit(t, dir, "commit", "-m", "feature")
	declinedHead := gitOutput(t, dir, "rev-parse", "HEAD")
	writeTestFile(t, dir, "a.go", settledTestLines(30, map[int]string{20: "repaired"}))
	execGit(t, dir, "rm", "-q", "c.go")
	execGit(t, dir, "commit", "-am", "repair")
	return dir, declinedHead, gitOutput(t, dir, "rev-parse", "HEAD")
}

func declinedRound(t *testing.T, head, source string, selected []string, items ...types.Finding) *db.StepRound {
	t.Helper()
	findings, err := types.MarshalFindingsJSON(types.Findings{Items: items})
	if err != nil {
		t.Fatal(err)
	}
	round := &db.StepRound{ID: "round-1", Round: 1, FindingsJSON: &findings, ReviewedHeadSHA: &head, SelectionSource: &source}
	if len(selected) > 0 {
		ids := `["` + strings.Join(selected, `","`) + `"]`
		round.SelectedFindingIDs = &ids
	}
	return round
}

func TestSettledReviewFindings(t *testing.T) {
	t.Parallel()
	dir, declinedHead, head := settledTestRepo(t)
	fix := types.Finding{ID: "fix", Severity: "error", File: "a.go", Line: 20, Description: "the repaired line"}
	cases := []struct {
		name     string
		finding  types.Finding
		source   string
		head     string
		selected []string
		want     bool
	}{
		{name: "declined in a file the repair left alone", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "d"}, want: true},
		{name: "declined well away from the repair's lines", finding: types.Finding{ID: "d", Severity: "error", File: "a.go", Line: 5, Description: "d"}, want: true},
		{name: "declined within three lines of the repair", finding: types.Finding{ID: "d", Severity: "error", File: "a.go", Line: 17, Description: "d"}},
		{name: "declined on the repaired line", finding: types.Finding{ID: "d", Severity: "error", File: "a.go", Line: 20, Description: "d"}},
		{name: "declined about a whole file the repair changed", finding: types.Finding{ID: "d", Severity: "error", File: "a.go", Description: "d"}},
		{name: "declined about a whole file the repair left alone", finding: types.Finding{ID: "d", Severity: "error", File: "./b.go", Description: "d"}, want: true},
		{name: "declined by approving past it", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "d"}, source: db.RoundSelectionSourceUserDeclined, selected: []string{}, want: true},
		{name: "a path that names no file", finding: types.Finding{ID: "d", Severity: "error", File: "src/b.go", Line: 5, Description: "d"}},
		{name: "a line past the end of its file", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 40, Description: "d"}},
		{name: "a file deleted since, even past its end", finding: types.Finding{ID: "d", Severity: "error", File: "c.go", Line: 40, Description: "d"}},
		{name: "no file names no code to compare", finding: types.Finding{ID: "d", Severity: "error", Description: "d"}},
		{name: "a step-owned refusal is not a reviewer's finding", finding: types.Finding{ID: protectedPathFindingID, Severity: "error", File: "b.go", Description: "d"}},
		{name: "a question is settled by its answer", finding: types.Finding{ID: "question-q1", Severity: "warning", File: "b.go", Line: 5, Description: "d", Category: types.FindingCategoryReviewQuestion}},
		{name: "the pipeline's own selection decides nothing", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "d"}, source: db.RoundSelectionSourceAutoFix},
		{name: "a head that did not move", finding: types.Finding{ID: "d", Severity: "error", File: "a.go", Line: 20, Description: "d"}, head: declinedHead, want: true},
		{name: "an unknown head leaves it outstanding", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "d"}, head: "0123456789abcdef0123456789abcdef01234567"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := tc.source
			if source == "" {
				source = db.RoundSelectionSourceUser
			}
			selected := tc.selected
			if selected == nil {
				selected = []string{"fix"}
			}
			current := tc.head
			if current == "" {
				current = head
			}
			rounds := []*db.StepRound{declinedRound(t, declinedHead, source, selected, fix, tc.finding)}

			got := SettledReviewFindings(context.Background(), dir, current, rounds)

			want := []types.Finding(nil)
			if tc.want {
				want = []types.Finding{tc.finding}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("settled = %+v, want %+v", got, want)
			}
		})
	}
}

// A finding a person chose to fix is held to verification, never settled,
// even when a later gate's response omits or declines it.
func TestSettledReviewFindingsNeverSettlesAFindingChosenToFix(t *testing.T) {
	t.Parallel()
	dir, declinedHead, head := settledTestRepo(t)
	chosen := types.Finding{ID: "c", Severity: "error", File: "b.go", Line: 5, Description: "chosen"}
	rounds := []*db.StepRound{
		declinedRound(t, declinedHead, db.RoundSelectionSourceUser, []string{"c"}, chosen),
		declinedRound(t, head, db.RoundSelectionSourceUserDeclined, []string{}, chosen),
	}

	if got := SettledReviewFindings(context.Background(), dir, head, rounds); len(got) != 0 {
		t.Fatalf("settled = %+v, want none", got)
	}
}

// Two findings may say the same thing at two lines of one file. When the
// person chose one and declined the other, a report of the chosen one could
// match the declined one as moved, so the declined one settles nothing.
func TestSettledReviewFindingsNeverSettlesATwinOfAChosenFinding(t *testing.T) {
	t.Parallel()
	dir, declinedHead, head := settledTestRepo(t)
	chosen := types.Finding{ID: "c", Severity: "error", File: "b.go", Line: 5, Description: "same words"}
	twin := types.Finding{ID: "t", Severity: "error", File: "b.go", Line: 25, Description: "same words"}
	rounds := []*db.StepRound{declinedRound(t, declinedHead, db.RoundSelectionSourceUser, []string{"c"}, chosen, twin)}

	if got := SettledReviewFindings(context.Background(), dir, head, rounds); len(got) != 0 {
		t.Fatalf("settled = %+v, want none", got)
	}
}

func TestDropSettledFindingsJSON(t *testing.T) {
	t.Parallel()
	settled := []types.Finding{{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "declined"}}
	cases := []struct {
		name        string
		items       []types.Finding
		wantDropped []string
		wantKept    []string
	}{
		{name: "carried under its own id", items: []types.Finding{{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "declined", Action: types.ActionAskUser}}, wantDropped: []string{"d"}},
		{name: "reported again under another id and line", items: []types.Finding{{ID: "review-4", Severity: "error", File: "b.go", Line: 9, Description: "declined"}}, wantDropped: []string{"review-4"}},
		{name: "another finding in the same file", items: []types.Finding{{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "a new defect"}}, wantKept: []string{"d"}},
		{name: "a question is never dropped", items: []types.Finding{{ID: "question-q1", Severity: "error", File: "b.go", Line: 5, Description: "declined", Category: types.FindingCategoryReviewQuestion}}, wantKept: []string{"question-q1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := types.MarshalFindingsJSON(types.Findings{Items: tc.items, ReviewedPaths: []string{"b.go"}})
			if err != nil {
				t.Fatal(err)
			}

			got, dropped := dropSettledFindingsJSON(raw, settled)

			if !reflect.DeepEqual(dropped, tc.wantDropped) {
				t.Fatalf("dropped = %v, want %v", dropped, tc.wantDropped)
			}
			parsed, err := types.ParseFindingsJSON(got)
			if err != nil {
				t.Fatal(err)
			}
			var kept []string
			for _, item := range parsed.Items {
				kept = append(kept, item.ID)
			}
			if !reflect.DeepEqual(kept, tc.wantKept) || !reflect.DeepEqual(parsed.ReviewedPaths, []string{"b.go"}) {
				t.Fatalf("kept = %v with reviewed paths %v, want %v and the record kept", kept, parsed.ReviewedPaths, tc.wantKept)
			}
		})
	}
}
