package steps

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/config"
	"github.com/kunchenguid/no-mistakes/internal/pipeline"
	"github.com/kunchenguid/no-mistakes/internal/scm"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// followUpForge is a stand-in forge that records every issue it is asked to
// file. Only CreateIssue is ever called. With maxBodyChars set it refuses a
// longer body, as GitHub refuses an issue body over 65536 characters.
type followUpForge struct {
	scm.Host
	err          error
	maxBodyChars int
	issues       []string
}

func (f *followUpForge) CreateIssue(_ context.Context, title, body string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if f.maxBodyChars > 0 && scm.PRBodyLen(body) > f.maxBodyChars {
		return "", errors.New("body is too long")
	}
	f.issues = append(f.issues, title+"\n"+body)
	return "https://github.com/test/repo/issues/9", nil
}

// issuelessForge is a stand-in forge that cannot file issues.
type issuelessForge struct {
	scm.Host
}

// followUpRunContext is a run whose review recorded a round per entry of
// rounds, each round's follow-ups given by their descriptions, with finding
// text published in pull request bodies when isPublishing is set.
func followUpRunContext(t *testing.T, isPublishing bool, rounds ...[]string) *pipeline.StepContext {
	t.Helper()
	dir, baseSHA, headSHA := setupGitRepo(t)
	sctx := newTestContextWithDBRecords(t, nil, dir, baseSHA, headSHA, config.Commands{})
	sctx.Config.PR.PublishIntent = &isPublishing
	step, err := sctx.DB.InsertStepResult(sctx.Run.ID, types.StepReview)
	if err != nil {
		t.Fatal(err)
	}
	for index, descriptions := range rounds {
		findings := types.Findings{Items: []types.Finding{{ID: "e-1", Severity: "error", File: "a.go", Line: 1, Description: "a blocking defect"}}}
		for _, description := range descriptions {
			findings.FollowUps = append(findings.FollowUps, types.Finding{Severity: "warning", File: "a.go", Line: 3, Description: description, Action: types.ActionAskUser})
		}
		raw, err := types.MarshalFindingsJSON(findings)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sctx.DB.InsertStepRound(step.ID, index+1, "initial", &raw, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	return sctx
}

// The run files one issue holding every round's follow-ups, each once, and a
// later PR step of the same run files nothing more and links the same issue
// (issue #517).
func TestFileReviewFollowUpIssueFilesOncePerRun(t *testing.T) {
	sctx := followUpRunContext(t, true, []string{"name the constant"}, []string{"name the constant", "split the helper"})
	forge := &followUpForge{}

	for attempt := 0; attempt < 2; attempt++ {
		fileReviewFollowUpIssue(sctx, forge, "feature", scm.ProviderGitHub, 0)
	}

	if len(forge.issues) != 1 {
		t.Fatalf("issues filed = %d, want one for the run", len(forge.issues))
	}
	issue := forge.issues[0]
	if strings.Count(issue, "name the constant") != 1 || !strings.Contains(issue, "split the helper") || strings.Contains(issue, "a blocking defect") {
		t.Fatalf("issue = %q, want every follow-up once and no blocking finding", issue)
	}
	section := reviewFollowUpsSection(sctx, true)
	if !strings.Contains(section, "https://github.com/test/repo/issues/9") {
		t.Fatalf("pull request section = %q, want the issue linked", section)
	}
}

// GitHub names no pull request body limit here but refuses an issue body over
// 65536 characters. A run's follow-ups can run past that, so the issue body is
// held to the pull request body's own bound and the run still files its one
// issue (issue #517).
func TestFileReviewFollowUpIssueHoldsALongBodyToTheForgesLimit(t *testing.T) {
	sctx := followUpRunContext(t, true, []string{strings.Repeat("a long follow-up note ", 4000)})
	forge := &followUpForge{maxBodyChars: 65536}

	fileReviewFollowUpIssue(sctx, forge, "feature", scm.ProviderGitHub, 0)

	if len(forge.issues) != 1 {
		t.Fatalf("issues filed = %d, want the run's one issue", len(forge.issues))
	}
	if section := reviewFollowUpsSection(sctx, true); !strings.Contains(section, "https://github.com/test/repo/issues/9") {
		t.Fatalf("pull request section = %q, want the issue linked", section)
	}
}

// A retry that carries the Review step of a run whose PR step already filed
// the follow-up issue files no second issue for the same rounds, and its pull
// request links the issue the source run filed.
func TestFileReviewFollowUpIssueRetryReusesTheSourceRunsIssue(t *testing.T) {
	sctx := followUpRunContext(t, true, []string{"name the constant"})
	forge := &followUpForge{}
	fileReviewFollowUpIssue(sctx, forge, "feature", scm.ProviderGitHub, 0)
	steps, err := sctx.DB.GetStepsByRun(sctx.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := sctx.DB.UpdateStepStatus(steps[0].ID, types.StepStatusCompleted); err != nil {
		t.Fatal(err)
	}
	review, err := sctx.DB.GetStepResult(steps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := sctx.DB.InsertRun(sctx.Repo.ID, sctx.Run.Branch, sctx.Run.HeadSHA, sctx.Run.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sctx.DB.InsertCarriedStepResult(retry.ID, review); err != nil {
		t.Fatal(err)
	}
	sctx.Run = retry

	fileReviewFollowUpIssue(sctx, forge, "feature", scm.ProviderGitHub, 0)

	if len(forge.issues) != 1 {
		t.Fatalf("issues filed = %d, want only the source run's", len(forge.issues))
	}
	section := reviewFollowUpsSection(sctx, true)
	if !strings.Contains(section, "https://github.com/test/repo/issues/9") {
		t.Fatalf("pull request section = %q, want the source run's issue linked", section)
	}
}

func TestFileReviewFollowUpIssueFilesNothing(t *testing.T) {
	cases := []struct {
		name         string
		isPublishing bool
		rounds       [][]string
		forge        scm.Host
		isUnreadable bool
		wantSection  string
	}{
		{name: "a run with no follow-ups", isPublishing: true, rounds: [][]string{nil, nil}, forge: &followUpForge{}},
		{name: "a forge that cannot file issues", isPublishing: true, rounds: [][]string{{"name the constant"}}, forge: &issuelessForge{}},
		{name: "a run with a round it cannot read", isPublishing: true, rounds: [][]string{{"name the constant"}}, forge: &followUpForge{}, isUnreadable: true},
		{name: "a create that fails", isPublishing: true, rounds: [][]string{{"name the constant"}}, forge: &followUpForge{err: errors.New("issues are disabled")}},
		{
			name: "a repository that withholds finding text", rounds: [][]string{{"name the constant"}, {"split the helper"}}, forge: &followUpForge{},
			wantSection: "The review kept 2 non-blocking note(s) in the run record. Read them with `no-mistakes axi logs --step review` on this branch.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sctx := followUpRunContext(t, tc.isPublishing, tc.rounds...)
			if tc.isUnreadable {
				steps, err := sctx.DB.GetStepsByRun(sctx.Run.ID)
				if err != nil {
					t.Fatal(err)
				}
				broken := `{"findings":[`
				if _, err := sctx.DB.InsertStepRound(steps[0].ID, len(tc.rounds)+1, "initial", &broken, nil, 0); err != nil {
					t.Fatal(err)
				}
			}

			for attempt := 0; attempt < 2; attempt++ {
				fileReviewFollowUpIssue(sctx, tc.forge, "feature", scm.ProviderGitHub, 0)
			}

			if forge, ok := tc.forge.(*followUpForge); ok && len(forge.issues) != 0 {
				t.Fatalf("issues filed = %q, want none", forge.issues)
			}
			section := reviewFollowUpsSection(sctx, tc.isPublishing)
			if tc.wantSection == "" && section != "" || tc.wantSection != "" && !strings.HasSuffix(section, tc.wantSection) {
				t.Fatalf("pull request section = %q, want %q", section, tc.wantSection)
			}
			if strings.Contains(section, "name the constant") {
				t.Fatalf("pull request section = %q, want no finding text", section)
			}
		})
	}
}
