//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

// Only an error parks Review, in every round, so a first-round warning no
// longer parks the run. It becomes a follow-up: the run publishes without a
// decision, and the warning lands in the run's one review follow-up issue,
// which the pull request links (issue #517).
func TestFirstRoundWarningLandsInTheRunsOneFollowUpIssue(t *testing.T) {
	scenario := filepath.Join(t.TempDir(), "agent.yaml")
	body := `actions:
  - match: "Review the code changes and return structured findings"
    structured:
      findings:
        - id: naming-note
          severity: warning
          file: service.txt
          line: 1
          description: the service name could say what the service does
          action: auto-fix
          review_scope: source
      summary: "one naming note"
      risk_level: low
      risk_rationale: "naming only"
      risk_scope: source-or-external
  - structured:
      findings: []
      summary: "clean"
      risk_level: low
      risk_rationale: "none"
      risk_scope: source-or-external
      tested: ["fixture"]
      testing_summary: "fixture"
      scenarios:
        - name: "fixture"
          result: pass
          live: true
          evidence: "fixture"
          reason: ""
      verdict: go
      artifacts: []
      title: "feat: add the service"
      body: "Adds the service"
`
	if err := os.WriteFile(scenario, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h := NewHarness(t, SetupOpts{Agent: "claude", Scenario: scenario})
	statePath := setupStatefulGitHub(t, h)
	commitTrustedRepoConfig(t, h, "pr:\n  publish_intent: true\n")
	if out, err := h.Run("init"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	const branch = "feature/follow-up-note"
	h.CommitChange(branch, "service.txt", "service\n", "add the service")
	wt := h.AddWorktree(branch)

	if out, err := h.RunInDir(wt, "axi", "run", "--intent", "add the service", "--skip", "ci"); err != nil {
		t.Fatalf("axi run: %v\n%s", err, out)
	}
	run := waitPublished(t, h, branch, "", "follow-up run")

	review, ok := findStep(run.Steps, types.StepReview)
	if !ok || review.Status != types.StepStatusCompleted {
		t.Fatalf("review step = %+v, want it completed without a decision", review)
	}
	issues := readStatefulGH(t, statePath).Issues
	if len(issues) != 1 {
		t.Fatalf("the run filed %d issue(s), want its one review follow-up issue: %+v", len(issues), issues)
	}
	if !strings.Contains(issues[0].Body, "the service name could say what the service does") {
		t.Errorf("follow-up issue body does not carry the warning:\n%s", issues[0].Body)
	}
	if prBody := livePRBody(t, statePath, branch); !strings.Contains(prBody, issues[0].URL) {
		t.Errorf("pull request body does not link the follow-up issue %s:\n%s", issues[0].URL, prBody)
	}
}
