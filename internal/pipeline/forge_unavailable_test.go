package pipeline

import (
	"errors"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/types"
)

func TestForgeUnavailableOutcomeParksOnAReservedNoticeApprovalRefuses(t *testing.T) {
	// Arrange
	cause := errors.New("gh pr create: " + strings.Repeat("x", 5000))

	// Act
	outcome := ForgeUnavailableOutcome(cause)

	// Assert
	if !outcome.NeedsApproval || !HasForgeUnavailable(outcome.Findings) {
		t.Fatalf("outcome = %+v, want an approval park on %s", outcome, types.FindingIDPRForgeUnavailable)
	}
	findings, err := types.ParseFindingsJSON(outcome.Findings)
	if err != nil || len(findings.Items) != 1 || findings.Items[0].Action != types.ActionAskUser {
		t.Fatalf("findings = %+v, %v, want one ask-user notice", findings, err)
	}
	if !strings.Contains(findings.Items[0].Description, "truncated") {
		t.Fatalf("description was not bounded: %d bytes", len(findings.Items[0].Description))
	}
	if !IsReservedFindingID(types.FindingIDPRForgeUnavailable) {
		t.Fatal("a gate report could claim the forge-unavailable notice")
	}
	if refusal := approvalRefusal(types.StepPR, outcome.Findings); !strings.Contains(refusal, "forge is unavailable") {
		t.Fatalf("approvalRefusal() = %q, want a refusal naming the forge outage", refusal)
	}
	if HasForgeUnavailable(`{"items":[{"id":"f-1"}]}`) {
		t.Fatal("HasForgeUnavailable() = true for an ordinary finding")
	}
}
