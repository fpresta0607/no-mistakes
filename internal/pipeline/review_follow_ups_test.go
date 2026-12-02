package pipeline

import (
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

func TestHasUnclosedFindingAwaitingVerification(t *testing.T) {
	t.Parallel()
	selected := `{"findings":[{"id":"f-1","severity":"error","file":"a.go","line":1,"description":"selected"}]}`
	deferred := `{"findings":[{"id":"f-2","severity":"error","file":"b.go","line":1,"description":"earlier selection"}]}`
	carried := `{"findings":[{"id":"q-1","severity":"warning","description":"a question","category":"review-question"}]}`
	cases := []struct {
		name    string
		pending []string
		closed  []string
		want    bool
	}{
		{name: "nothing awaits verification"},
		{name: "the selection awaits its verdict", pending: []string{"f-1", "f-2"}, closed: []string{"f-1"}, want: true},
		{name: "every finding named closed is verified", pending: []string{"f-1", "f-2"}, closed: []string{"f-2", "f-1"}},
		{name: "an id with no finding keeps its doubt", pending: []string{"gone"}, want: true},
		{name: "a question is left to its answer", pending: []string{"q-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sctx := &StepContext{PreviousFindings: selected, DeferredFindings: deferred, CarriedFindings: carried, PendingVerificationIDs: tc.pending}

			got := HasUnclosedFindingAwaitingVerification(sctx, tc.closed)

			if got != tc.want {
				t.Fatalf("has unclosed = %v, want %v", got, tc.want)
			}
		})
	}
}

// A reviewer's warning or note the outstanding set carried in from an earlier
// round moves to the round's follow-ups, each once. Everything else stays
// where it is: an error, this round's own finding, a selected finding, a
// review question, a pipeline notice and a person's own finding.
func TestRecordCarriedBelowErrorAsFollowUpsJSON(t *testing.T) {
	t.Parallel()
	warning := types.Finding{ID: "review-2", Severity: "warning", File: "a.go", Line: 14, Description: "a design note", Action: types.ActionAskUser}
	cases := []struct {
		name               string
		item               types.Finding
		isCarried          bool
		isAlreadyAFollowUp bool
		selected           []string
		wantFollowUp       bool
	}{
		{name: "a carried warning", item: warning, isCarried: true, wantFollowUp: true},
		{name: "a carried note", item: types.Finding{ID: "review-3", Severity: "info", File: "a.go", Line: 2, Description: "a small cleanup", Action: types.ActionAutoFix}, isCarried: true, wantFollowUp: true},
		{name: "a carried warning this round also recorded", item: warning, isCarried: true, isAlreadyAFollowUp: true, wantFollowUp: true},
		{name: "a carried error", item: types.Finding{ID: "review-1", Severity: "error", File: "a.go", Line: 10, Description: "a bug"}, isCarried: true},
		{name: "this round's own warning", item: warning},
		{name: "a selected warning", item: warning, isCarried: true, selected: []string{"review-2"}},
		{name: "a review question", item: types.Finding{ID: "question-q1", Severity: "warning", Description: "keep the route?", Action: types.ActionAskUser, Category: types.FindingCategoryReviewQuestion}, isCarried: true},
		{name: "a pipeline notice", item: types.Finding{ID: ReviewQuestionsUnreadableFindingID, Severity: "warning", Description: "the question history is unreadable", Action: types.ActionAskUser}, isCarried: true},
		{name: "a person's own finding", item: types.Finding{ID: "user-1", Severity: "warning", File: "a.go", Line: 5, Description: "rename this", Source: types.FindingSourceUser}, isCarried: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merged := types.Findings{Items: []types.Finding{tc.item}}
			if tc.isAlreadyAFollowUp {
				merged.FollowUps = []types.Finding{tc.item}
			}
			carried := types.Findings{Items: []types.Finding{}}
			if tc.isCarried {
				carried.Items = []types.Finding{tc.item}
			}
			mergedRaw, err := types.MarshalFindingsJSON(merged)
			if err != nil {
				t.Fatal(err)
			}
			carriedRaw, err := types.MarshalFindingsJSON(carried)
			if err != nil {
				t.Fatal(err)
			}

			got, moved := recordCarriedBelowErrorAsFollowUpsJSON(mergedRaw, carriedRaw, tc.selected)

			record, err := types.ParseFindingsJSON(got)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantFollowUp {
				if len(moved) != 1 || len(record.Items) != 0 || len(record.FollowUps) != 1 {
					t.Fatalf("moved %v, record %+v, want one follow-up and nothing blocking", moved, record)
				}
				return
			}
			if len(moved) != 0 || got != mergedRaw {
				t.Fatalf("moved %v, record %s, want it left where it was", moved, got)
			}
		})
	}
}

// A payload that cannot be read moves nothing, so the gate still sees it.
func TestRecordCarriedBelowErrorAsFollowUpsJSONMovesNothingFromAnUnreadablePayload(t *testing.T) {
	t.Parallel()
	carried := `{"findings":[{"id":"review-2","severity":"warning","file":"a.go","line":14,"description":"a design note"}]}`

	for _, tc := range []struct{ merged, carried string }{{merged: "not json", carried: carried}, {merged: carried, carried: "not json"}} {
		got, moved := recordCarriedBelowErrorAsFollowUpsJSON(tc.merged, tc.carried, nil)

		if got != tc.merged || len(moved) != 0 {
			t.Fatalf("got %q moved %v, want %q left as it was", got, moved, tc.merged)
		}
	}
}
