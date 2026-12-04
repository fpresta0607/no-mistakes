package pipeline

import (
	"unicode/utf8"

	"github.com/kunchenguid/no-mistakes/internal/agent"
	"github.com/kunchenguid/no-mistakes/internal/safeurl"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

const safetyRefusalFindingID = types.FindingIDAgentSafetyRefusal

// rebaseSafetyRefusalSkipRefusal is why skip is rejected at a Rebase safety
// refusal: the refused resolver's rebase or merge may still be in progress in
// the run worktree, and the steps after Rebase would commit and publish it
// without the proof only a fix applies.
const rebaseSafetyRefusalSkipRefusal = "cannot skip rebase at a native agent safety refusal: the refused conflict resolution may still be in progress in the run worktree, and the steps after rebase would commit and publish it unproven; use fix to finish it, or abort the run"

// HasSafetyRefusal identifies a native refusal requiring an explicit decision.
func HasSafetyRefusal(findingsJSON string) bool {
	return hasFindingID(findingsJSON, safetyRefusalFindingID)
}

// boundedDiagnostic is err's redacted text cut to 4096 runes, so a finding that
// carries it stays a bounded IPC frame.
func boundedDiagnostic(err error) string {
	text := safeurl.RedactText(err.Error())
	for i, count := 0, 0; i < len(text); count++ {
		if count == 4096 {
			return text[:i] + "... (truncated; full diagnostic in step log)"
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
	}
	return text
}

func safetyRefusalOutcome(err error) *StepOutcome {
	if !agent.IsSafetyRefusal(err) {
		return nil
	}
	description := boundedDiagnostic(err)
	findings, _ := types.MarshalFindingsJSON(types.Findings{
		Summary: "Native agent safety refusal; automatic execution stopped",
		Items: []types.Finding{{
			ID:          safetyRefusalFindingID,
			Severity:    "error",
			Description: description,
			Action:      types.ActionAskUser,
		}},
	})
	return &StepOutcome{NeedsApproval: true, Findings: findings}
}
