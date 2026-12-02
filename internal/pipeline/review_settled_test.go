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

// settledTestRepo commits a 30-line a.go, b.go and c.go, an empty empty.go and
// a blank.go whose second and last line is blank, then a change that rewrites
// line 20 of a.go and deletes c.go, and returns the two heads.
func settledTestRepo(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	writeTestFile(t, dir, "a.go", settledTestLines(30, nil))
	writeTestFile(t, dir, "b.go", settledTestLines(30, nil))
	writeTestFile(t, dir, "c.go", settledTestLines(30, nil))
	writeTestFile(t, dir, "empty.go", "")
	writeTestFile(t, dir, "blank.go", "line x\n\n")
	execGit(t, dir, "add", ".")
	execGit(t, dir, "commit", "-m", "feature")
	declinedHead := gitOutput(t, dir, "rev-parse", "HEAD")
	writeTestFile(t, dir, "a.go", settledTestLines(30, map[int]string{20: "repaired"}))
	execGit(t, dir, "rm", "-q", "c.go")
	execGit(t, dir, "commit", "-am", "repair")
	return dir, declinedHead, gitOutput(t, dir, "rev-parse", "HEAD")
}

// settledTestHistory commits each version of b.go in turn and returns the
// repository and the head of each commit.
func settledTestHistory(t *testing.T, versions ...[]string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	var heads []string
	for _, lines := range versions {
		writeTestFile(t, dir, "b.go", strings.Join(lines, "\n")+"\n")
		execGit(t, dir, "add", ".")
		execGit(t, dir, "commit", "-m", "version")
		heads = append(heads, gitOutput(t, dir, "rev-parse", "HEAD"))
	}
	return dir, heads
}

func settledTestLineList(count int) []string {
	return strings.Split(strings.TrimSuffix(settledTestLines(count, nil), "\n"), "\n")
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
		{name: "the line just past the end of its file", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 31, Description: "d"}},
		{name: "the first line of an empty file", finding: types.Finding{ID: "d", Severity: "error", File: "empty.go", Line: 1, Description: "d"}},
		{name: "the blank last line of a file", finding: types.Finding{ID: "d", Severity: "error", File: "blank.go", Line: 2, Description: "d"}, want: true},
		{name: "the line just past a blank last line", finding: types.Finding{ID: "d", Severity: "error", File: "blank.go", Line: 3, Description: "d"}},
		{name: "a file deleted since, even past its end", finding: types.Finding{ID: "d", Severity: "error", File: "c.go", Line: 40, Description: "d"}},
		{name: "no file names no code to compare", finding: types.Finding{ID: "d", Severity: "error", Description: "d"}},
		{name: "a step-owned refusal is not a reviewer's finding", finding: types.Finding{ID: protectedPathFindingID, Severity: "error", File: "b.go", Description: "d"}},
		{name: "a question is settled by its answer", finding: types.Finding{ID: "question-q1", Severity: "warning", File: "b.go", Line: 5, Description: "d", Category: types.FindingCategoryReviewQuestion}},
		{name: "the pipeline's own selection decides nothing", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "d"}, source: db.RoundSelectionSourceAutoFix},
		{name: "a head that did not move", finding: types.Finding{ID: "d", Severity: "error", File: "a.go", Line: 20, Description: "d"}, head: declinedHead, want: true},
		{name: "a path that names no file at a head that did not move", finding: types.Finding{ID: "d", Severity: "error", File: "src/b.go", Line: 5, Description: "d"}, head: declinedHead},
		{name: "a line past the end of its file at a head that did not move", finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 40, Description: "d"}, head: declinedHead},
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

			want := []SettledFinding(nil)
			if tc.want {
				want = []SettledFinding{{Finding: tc.finding, Since: declinedHead}}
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

// Two findings may say the same thing at two lines of one file. When one was
// chosen to fix, by the person or by auto-fix, and the person declined the
// other, a report of the chosen one could match the declined one as moved, so
// the declined one settles nothing.
func TestSettledReviewFindingsNeverSettlesATwinOfAChosenFinding(t *testing.T) {
	t.Parallel()
	dir, declinedHead, head := settledTestRepo(t)
	chosen := types.Finding{ID: "c", Severity: "error", File: "b.go", Line: 5, Description: "same words"}
	twin := types.Finding{ID: "t", Severity: "error", File: "b.go", Line: 25, Description: "same words"}
	cases := []struct {
		name   string
		rounds []*db.StepRound
	}{
		{name: "chosen by the person", rounds: []*db.StepRound{declinedRound(t, declinedHead, db.RoundSelectionSourceUser, []string{"c"}, chosen, twin)}},
		{name: "chosen by auto-fix, then both declined", rounds: []*db.StepRound{
			declinedRound(t, declinedHead, db.RoundSelectionSourceAutoFix, []string{"c"}, chosen, twin),
			declinedRound(t, head, db.RoundSelectionSourceUserDeclined, []string{}, chosen, twin),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := SettledReviewFindings(context.Background(), dir, head, tc.rounds)

			if len(got) != 0 {
				t.Fatalf("settled = %+v, want none", got)
			}
		})
	}
}

// A round records the outstanding set, where a carried finding keeps the line
// it was reported at. Its code is compared from the head of the round that
// last reported it: a decline at a later head neither pairs that line with
// the later head nor, once the finding left the set and was reported again,
// reaches back past that report.
func TestSettledReviewFindingsDiffsFromTheRoundThatLastReportedIt(t *testing.T) {
	t.Parallel()
	original := settledTestLineList(60)
	moved := append([]string{}, original[:5]...)
	for line := 1; line <= 10; line++ {
		moved = append(moved, "inserted "+strings.Repeat("y", line))
	}
	moved = append(moved, original[5:]...)
	moved[47] = "reworked beside the declined line"
	rewritten := append([]string{}, moved...)
	rewritten[49] = "the declined line, rewritten"
	edited := append([]string{}, rewritten...)
	edited[0] = "the first line, edited"
	// The declined finding names line 40 of the first head. The second head
	// inserts ten lines above it and reworks line 38, which moves its code to
	// line 50; the third head rewrites that line; the fourth edits line 1.
	dir, heads := settledTestHistory(t, original, moved, rewritten, edited)
	declined := types.Finding{ID: "f", Severity: "error", File: "b.go", Line: 40, Description: "declined"}
	chosen := func(id string) types.Finding {
		return types.Finding{ID: id, Severity: "error", File: "a.go", Line: 1, Description: "chosen " + id}
	}
	cases := []struct {
		name   string
		rounds []*db.StepRound
		head   string
		want   []SettledFinding
	}{
		{
			name: "carried into a later gate with its first head's line, then its code rewritten",
			rounds: []*db.StepRound{
				declinedRound(t, heads[0], db.RoundSelectionSourceUser, []string{"x"}, chosen("x"), declined),
				declinedRound(t, heads[1], db.RoundSelectionSourceUser, []string{"b"}, declined, chosen("b")),
			},
			head: heads[2],
		},
		{
			name: "reported again after it left the outstanding set, then its code left alone",
			rounds: []*db.StepRound{
				declinedRound(t, heads[0], db.RoundSelectionSourceUser, []string{"x"}, chosen("x"), declined),
				declinedRound(t, heads[1], "", nil, chosen("x")),
				declinedRound(t, heads[2], db.RoundSelectionSourceUser, []string{"y"}, declined, chosen("y")),
			},
			head: heads[3],
			want: []SettledFinding{{Finding: declined, Since: heads[2]}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := SettledReviewFindings(context.Background(), dir, tc.head, tc.rounds)

			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("settled = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A report at head of a settled finding is left out only when its own line
// at head lies in code unchanged since the decline. A finding in the same
// words on a line the repair added is a new finding and stays.
func TestWithoutSettledFindings(t *testing.T) {
	t.Parallel()
	original := settledTestLineList(60)
	added := append([]string{}, original[:2]...)
	added = append(added, "added 1", "added 2", "added 3", "added 4")
	added = append(added, original[2:]...)
	// The repair adds lines 3 to 6, which moves the declined finding's code
	// from line 50 to line 54.
	dir, heads := settledTestHistory(t, original, added)
	declined := types.Finding{ID: "t", Severity: "error", File: "b.go", Line: 50, Description: "same words"}
	fix := types.Finding{ID: "x", Severity: "error", File: "a.go", Line: 1, Description: "chosen"}
	settled := SettledReviewFindings(context.Background(), dir, heads[1], []*db.StepRound{declinedRound(t, heads[0], db.RoundSelectionSourceUser, []string{"x"}, fix, declined)})
	if len(settled) != 1 {
		t.Fatalf("settled = %+v, want the declined finding", settled)
	}
	cases := []struct {
		name        string
		item        types.Finding
		wantDropped bool
	}{
		{name: "the declined finding moved with its unchanged code", item: types.Finding{ID: "review-2", Severity: "error", File: "b.go", Line: 54, Description: "same words"}, wantDropped: true},
		{name: "the same words on a line the repair added", item: types.Finding{ID: "review-2", Severity: "error", File: "b.go", Line: 5, Description: "same words"}},
		{name: "the same words past the end of the file", item: types.Finding{ID: "review-2", Severity: "error", File: "b.go", Line: 80, Description: "same words"}},
		{name: "the same words just past the end of the file", item: types.Finding{ID: "review-2", Severity: "error", File: "b.go", Line: 65, Description: "same words"}},
		{name: "other words at the declined finding's code", item: types.Finding{ID: "review-2", Severity: "error", File: "b.go", Line: 54, Description: "other words"}},
		{name: "a question in the same words", item: types.Finding{ID: "question-q1", Severity: "error", File: "b.go", Line: 54, Description: "same words", Category: types.FindingCategoryReviewQuestion}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kept, dropped := WithoutSettledFindings(context.Background(), dir, heads[1], []types.Finding{tc.item}, settled)

			if isDropped := len(dropped) == 1 && len(kept) == 0; isDropped != tc.wantDropped {
				t.Fatalf("kept %+v, dropped %v; want dropped = %v", kept, dropped, tc.wantDropped)
			}
		})
	}
}

func TestDropSettledFindingsJSON(t *testing.T) {
	t.Parallel()
	settled := []SettledFinding{{Finding: types.Finding{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "declined"}, Since: "declined-head"}}
	cases := []struct {
		name        string
		items       []types.Finding
		wantDropped []string
		wantKept    []string
	}{
		{name: "carried under its own id", items: []types.Finding{{ID: "d", Severity: "error", File: "b.go", Line: 5, Description: "declined", Action: types.ActionAskUser}}, wantDropped: []string{"d"}},
		{name: "carried under another id", items: []types.Finding{{ID: "review-4", Severity: "error", File: "b.go", Line: 5, Description: "declined"}}, wantDropped: []string{"review-4"}},
		{name: "the same words at another line is another finding", items: []types.Finding{{ID: "review-4", Severity: "error", File: "b.go", Line: 9, Description: "declined"}}, wantKept: []string{"review-4"}},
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
