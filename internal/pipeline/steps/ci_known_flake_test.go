package steps

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/scm"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

func conclusionResult(output string) *agent.Result {
	return &agent.Result{Output: json.RawMessage(output)}
}

func TestExtractCIFixConclusionReadsKnownFlakes(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxKnownFlakeIssueRune+1)
	longCheck := strings.Repeat("c", maxKnownFlakeCheckRune+1)
	var many []string
	for i := 0; i < maxKnownFlakes+5; i++ {
		many = append(many, `{"check":"c`+itoaTest(i)+`","issue":"#1"}`)
	}
	for _, tc := range []struct {
		name   string
		output string
		want   []ciKnownFlake
	}{
		{
			name:   "absent",
			output: `{"summary":"no change","code_change_needed":false}`,
			want:   nil,
		},
		{
			name:   "named and trimmed",
			output: `{"summary":"flake","code_change_needed":false,"known_flakes":[{"check":"  test ","issue":" #12 "},{"check":"lint","issue":"https://github.com/test/repo/issues/9"}]}`,
			want:   []ciKnownFlake{{Check: "test", Issue: "#12"}, {Check: "lint", Issue: "https://github.com/test/repo/issues/9"}},
		},
		{
			name:   "empty check or issue is dropped",
			output: `{"summary":"flake","code_change_needed":false,"known_flakes":[{"check":"","issue":"#12"},{"check":"test","issue":"  "},{"check":"build","issue":"#3"}]}`,
			want:   []ciKnownFlake{{Check: "build", Issue: "#3"}},
		},
		{
			name:   "over-long fields are dropped, never truncated",
			output: `{"summary":"flake","code_change_needed":false,"known_flakes":[{"check":"test","issue":"` + long + `"},{"check":"` + longCheck + `","issue":"#1"},{"check":"ok","issue":"#2"}]}`,
			want:   []ciKnownFlake{{Check: "ok", Issue: "#2"}},
		},
		{
			name:   "control characters are dropped",
			output: `{"summary":"flake","code_change_needed":false,"known_flakes":[{"check":"te\nst","issue":"#12"},{"check":"ok","issue":"#2\u0007"}]}`,
			want:   nil,
		},
		{
			name:   "the count is bounded",
			output: `{"summary":"flake","code_change_needed":false,"known_flakes":[` + strings.Join(many, ",") + `]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			conclusion, err := extractCIFixConclusion(conclusionResult(tc.output))

			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "the count is bounded" {
				if len(conclusion.KnownFlakes) != maxKnownFlakes {
					t.Fatalf("known flakes = %d, want the first %d", len(conclusion.KnownFlakes), maxKnownFlakes)
				}
				return
			}
			if len(conclusion.KnownFlakes) != len(tc.want) {
				t.Fatalf("known flakes = %+v, want %+v", conclusion.KnownFlakes, tc.want)
			}
			for i := range tc.want {
				if conclusion.KnownFlakes[i] != tc.want[i] {
					t.Fatalf("known flakes = %+v, want %+v", conclusion.KnownFlakes, tc.want)
				}
			}
		})
	}
}

func TestCIFixPromptSeparatesAKnownFlakeFromFlakinessTheChangeIntroduced(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		"known_flakes",
		"already records as failing by chance",
		"this change does not touch that test",
		"If a test is flaky because of this change, make it deterministic.",
	} {
		if !strings.Contains(ciFailingCheckFixRules, want) {
			t.Fatalf("failing-check rules lost %q:\n%s", want, ciFailingCheckFixRules)
		}
	}
	if strings.Contains(ciFailingCheckFixRules, "If a test is flaky, make it deterministic.") {
		t.Fatal("the unconditional flaky rule contradicts the known-flake rule")
	}
	if !strings.Contains(string(ciFixConclusionSchema), `"known_flakes"`) {
		t.Fatal("the conclusion schema does not offer known_flakes")
	}
}

func TestRerunBudgetSurvivesARestartWithItsKnownFlakeRecord(t *testing.T) {
	t.Parallel()
	failed := scm.Check{Name: "test", Bucket: scm.CheckBucketFail, State: "FAILURE", CompletedAt: time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC), Link: "https://github.com/test/repo/actions/runs/1/job/10"}
	original := &checkRerunBudget{}
	original.spend(failed, []scm.Check{failed}, "head-1")
	original.recordKnownFlake("test", "#12", "head-1")

	encoded, err := original.marshal()
	if err != nil {
		t.Fatal(err)
	}
	recovered := &checkRerunBudget{}
	if err := recovered.unmarshal(encoded); err != nil {
		t.Fatal(err)
	}

	if issue, ok := recovered.knownFlakeAt("test", "head-1"); !ok || issue != "#12" {
		t.Fatalf("recovered known flake = %q, %v, want #12 at head-1", issue, ok)
	}
	if _, ok := recovered.knownFlakeAt("test", "head-2"); ok {
		t.Fatal("a record made at another head must say nothing about this one")
	}
	if got := recovered.remaining("test", 1); got != 0 {
		t.Fatalf("recovered remaining = %d, want the spend that paid for the rerun kept", got)
	}
}

func TestKnownFlakeRecordAloneIsPersisted(t *testing.T) {
	t.Parallel()
	budget := &checkRerunBudget{}
	budget.recordKnownFlake("test", "#12", "head-1")

	encoded, err := budget.marshal()
	if err != nil {
		t.Fatal(err)
	}

	if encoded == "" {
		t.Fatal("a known-flake record marshalled to nothing")
	}
}

func TestRetiringAKnownFlakeRerunKeepsTheRecordAndTheSpend(t *testing.T) {
	t.Parallel()
	failed := scm.Check{Name: "test", Bucket: scm.CheckBucketFail, State: "FAILURE", Link: "https://github.com/test/repo/actions/runs/1/job/10"}
	budget := &checkRerunBudget{}
	budget.spend(failed, []scm.Check{failed}, "head-1")
	budget.recordKnownFlake("test", "#12", "head-1")
	var persisted *checkRerunBudget

	retired, err := budget.retireResolvedReruns([]scm.Check{{Name: "test", Bucket: scm.CheckBucketFail, State: "FAILURE", Link: "https://github.com/test/repo/actions/runs/1/job/11"}}, "head-1", func(candidate *checkRerunBudget) error {
		persisted = candidate
		return nil
	})

	if err != nil || !retired {
		t.Fatalf("retired = %v, err = %v, want the answered rerun retired", retired, err)
	}
	if len(persisted.rollup) != 0 {
		t.Fatalf("persisted rollup = %v, want the answered rerun gone", persisted.rollup)
	}
	if issue, ok := persisted.knownFlakeAt("test", "head-1"); !ok || issue != "#12" {
		t.Fatalf("persisted known flake = %q, %v, want it kept so a second failure still names the issue", issue, ok)
	}
	if persisted.remaining("test", 1) != 0 {
		t.Fatal("retiring the rerun handed its budget back")
	}
}

// A rerun of a failed (not cancelled) check leaves a rollup entry. The
// cancellation bookkeeping must read it as neither unresolved nor awaiting
// while the check is still in the fail bucket.
func TestFailBucketKnownFlakeRerunIsNotReadAsACancellation(t *testing.T) {
	t.Parallel()
	failed := scm.Check{Name: "test", Bucket: scm.CheckBucketFail, State: "FAILURE", Link: "https://github.com/test/repo/actions/runs/1/job/10"}
	budget := &checkRerunBudget{}
	budget.spend(failed, []scm.Check{failed}, "head-1")
	budget.recordKnownFlake("test", "#12", "head-1")

	unresolved, awaiting := budget.cancelledAfterRerun([]scm.Check{failed})

	if len(unresolved) != 0 || len(awaiting) != 0 {
		t.Fatalf("unresolved = %v, awaiting = %v, want a fail-bucket rerun left to the failure path", unresolved, awaiting)
	}
	if got := budget.cancelledWithoutRerun([]scm.Check{failed}); len(got) != 0 {
		t.Fatalf("cancelledWithoutRerun = %v, want none for a fail-bucket check", got)
	}
}

func TestCIObservationFindingsAsksAboutACheckThatFailedAgainAfterItsKnownFlakeRerun(t *testing.T) {
	t.Parallel()
	checks := []scm.Check{
		{Name: "test", ProviderID: "id:1", Bucket: scm.CheckBucketFail, State: "FAILURE"},
		{Name: "lint", ProviderID: "id:2", Bucket: scm.CheckBucketFail, State: "FAILURE"},
	}

	findings := ciObservationFindings(ciIssues{
		provider: scm.ProviderGitHub,
		checks:   checks,
		failing:  []string{"lint", "test"},
		knownFlakeReruns: func(name string) (string, bool) {
			return "#12", name == "test"
		},
	})

	byCheck := map[string]Finding{}
	for _, item := range findings.Items {
		byCheck[item.Check] = item
	}
	flaky := byCheck["test"]
	if flaky.Action != types.ActionAskUser || flaky.Category != types.FindingCategoryCICheck || flaky.CheckID != "id:1" {
		t.Fatalf("test finding = %+v, want an ask-user ci-check finding that still routes a human fix to the fixer", flaky)
	}
	if !strings.Contains(flaky.Description, "#12") || !strings.Contains(flaky.Description, "failed again") {
		t.Fatalf("description = %q, want the issue and the failed rerun", flaky.Description)
	}
	if other := byCheck["lint"]; other.Action != types.ActionAutoFix {
		t.Fatalf("lint finding = %+v, want today's auto-fix classification for a check without a record", other)
	}
	outcome := ciObservationOutcome(findings)
	if !outcome.AutoFixable {
		t.Fatal("the unrelated failing check must still be auto-fixable")
	}
	only := ciObservationOutcome(ciObservationFindings(ciIssues{
		provider:         scm.ProviderGitHub,
		checks:           checks[:1],
		failing:          []string{"test"},
		knownFlakeReruns: func(string) (string, bool) { return "#12", true },
	}))
	if only.AutoFixable || !only.NeedsApproval {
		t.Fatalf("outcome = %+v, want a park with no auto-fix round for the check that failed its rerun", only)
	}
}

type flakeRerunHost struct {
	scm.Host
	issueStates map[string]bool
	issueErr    error
	rerunCalls  []string
}

func (h *flakeRerunHost) RerunCheck(_ context.Context, _ *scm.PR, check scm.Check) error {
	h.rerunCalls = append(h.rerunCalls, check.Name)
	return nil
}

func (h *flakeRerunHost) IssueOpen(_ context.Context, ref string) (bool, error) {
	if h.issueErr != nil {
		return false, h.issueErr
	}
	return h.issueStates[ref], nil
}

// Hosts that can read issues or re-run checks but not both. The embedded nil
// scm.Host is never called: the policy only type-asserts the two optional
// interfaces before it declines.
type rerunOnlyHost struct {
	scm.Host
	calls int
}

func (h *rerunOnlyHost) RerunCheck(context.Context, *scm.PR, scm.Check) error {
	h.calls++
	return nil
}

type issueOnlyHost struct{ scm.Host }

func (issueOnlyHost) IssueOpen(context.Context, string) (bool, error) { return true, nil }

func TestRerunKnownFlakesDeclinesWhenTheClaimCannotBeActedOn(t *testing.T) {
	t.Parallel()
	failed := []scm.Check{{Name: "test", ProviderID: "id:1", Bucket: scm.CheckBucketFail, State: "FAILURE"}}
	checkFinding := Finding{Category: types.FindingCategoryCICheck, Check: "test", CheckID: "id:1", Action: types.ActionAutoFix}
	claims := []ciKnownFlake{{Check: "test", Issue: "#12"}}
	for _, tc := range []struct {
		name    string
		host    scm.Host
		targets Findings
		claims  []ciKnownFlake
		budget  int
		spent   int
		wantLog string
	}{
		{
			name:    "the provider cannot read issue state",
			host:    &rerunOnlyHost{},
			targets: Findings{Items: []Finding{checkFinding}},
			claims:  claims,
			budget:  1,
			wantLog: "the provider cannot read issue state",
		},
		{
			name:    "the provider cannot re-run checks",
			host:    issueOnlyHost{},
			targets: Findings{Items: []Finding{checkFinding}},
			claims:  claims,
			budget:  1,
			wantLog: "the provider cannot re-run checks",
		},
		{
			name:    "the issue lookup fails",
			host:    &flakeRerunHost{issueErr: errors.New("gh unavailable")},
			targets: Findings{Items: []Finding{checkFinding}},
			claims:  claims,
			budget:  1,
			wantLog: "could not be verified: gh unavailable",
		},
		{
			name:    "the issue is not open",
			host:    &flakeRerunHost{issueStates: map[string]bool{"#12": false}},
			targets: Findings{Items: []Finding{checkFinding}},
			claims:  claims,
			budget:  1,
			wantLog: "issue #12 is not open",
		},
		{
			name:    "a review-bot comment is among the selected findings",
			host:    &flakeRerunHost{issueStates: map[string]bool{"#12": true}},
			targets: Findings{Items: []Finding{checkFinding, {Category: types.FindingCategoryCIReviewBot, Check: "Greptile Review", Action: types.ActionAskUser}}},
			claims:  claims,
			budget:  1,
			wantLog: "not all failing CI checks",
		},
		{
			name:    "a merge conflict is among the selected findings",
			host:    &flakeRerunHost{issueStates: map[string]bool{"#12": true}},
			targets: Findings{Items: []Finding{checkFinding, {Category: types.FindingCategoryCIMergeConflict, Action: types.ActionAutoFix}}},
			claims:  claims,
			budget:  1,
			wantLog: "not all failing CI checks",
		},
		{
			name:    "the check is a transient finding",
			host:    &flakeRerunHost{issueStates: map[string]bool{"#12": true}},
			targets: Findings{Items: []Finding{{Category: types.FindingCategoryCITransient, Check: "test", CheckID: "id:1", Action: types.ActionAskUser}}},
			claims:  claims,
			budget:  1,
			wantLog: "not all failing CI checks",
		},
		{
			name:    "rerun_transient is off",
			host:    &flakeRerunHost{issueStates: map[string]bool{"#12": true}},
			targets: Findings{Items: []Finding{checkFinding}},
			claims:  claims,
			budget:  0,
			wantLog: "ci.rerun_transient allows no reruns",
		},
		{
			name:    "the check spent its budget",
			host:    &flakeRerunHost{issueStates: map[string]bool{"#12": true}},
			targets: Findings{Items: []Finding{checkFinding}},
			claims:  claims,
			budget:  1,
			spent:   1,
			wantLog: "the rerun budget for test is spent",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs []string
			sctx := &pipeline.StepContext{
				Ctx:    context.Background(),
				Config: &config.Config{CI: config.CI{RerunTransient: tc.budget}},
				Run:    &db.Run{HeadSHA: "head-1"},
				Log:    func(line string) { logs = append(logs, line) },
			}
			step := &CIStep{}
			if tc.spent > 0 {
				step.transientReruns.spent = map[string]int{"test": tc.spent}
			}

			rerun, outcome := step.rerunKnownFlakes(sctx, tc.host, &scm.PR{Number: "42"}, ciFixTargetsFromFindings(tc.targets), failed, tc.claims, nil)

			if rerun || outcome != nil {
				t.Fatalf("rerun = %v, outcome = %#v, want the claim declined", rerun, outcome)
			}
			if len(logs) != 1 || !strings.Contains(logs[0], tc.wantLog) || !strings.Contains(logs[0], "#12") {
				t.Fatalf("logs = %q, want one line naming #12 and %q", logs, tc.wantLog)
			}
			if h, ok := tc.host.(*flakeRerunHost); ok && len(h.rerunCalls) != 0 {
				t.Fatalf("rerun calls = %v, want none", h.rerunCalls)
			}
			if h, ok := tc.host.(*rerunOnlyHost); ok && h.calls != 0 {
				t.Fatalf("rerun calls = %d, want none", h.calls)
			}
			if len(step.transientReruns.knownFlakes) != 0 {
				t.Fatalf("known flakes = %v, want nothing recorded for a declined claim", step.transientReruns.knownFlakes)
			}
		})
	}
}

func TestRerunKnownFlakesStaysSilentWhenTheFixerNamedNoIssue(t *testing.T) {
	t.Parallel()
	var logs []string
	sctx := &pipeline.StepContext{
		Ctx:    context.Background(),
		Config: &config.Config{CI: config.CI{RerunTransient: 1}},
		Run:    &db.Run{HeadSHA: "head-1"},
		Log:    func(line string) { logs = append(logs, line) },
	}
	targets := ciFixTargetsFromFindings(Findings{Items: []Finding{{Category: types.FindingCategoryCICheck, Check: "test", Action: types.ActionAutoFix}}})

	rerun, outcome := (&CIStep{}).rerunKnownFlakes(sctx, &flakeRerunHost{}, &scm.PR{Number: "42"}, targets, nil, nil, nil)

	if rerun || outcome != nil || len(logs) != 0 {
		t.Fatalf("rerun = %v, outcome = %#v, logs = %q, want an ordinary no-change park left untouched", rerun, outcome, logs)
	}
}
