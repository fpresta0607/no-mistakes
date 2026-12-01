package pipeline

import (
	"fmt"
	"unicode/utf8"

	"github.com/kunchenguid/no-mistakes/internal/safeurl"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// ForgeUnavailableOutcome turns a forge outage at the PR step into the park it
// asks for. The branch head is already pushed and nothing about the change
// failed, so its one finding is a notice to decide on, never a failed run.
func ForgeUnavailableOutcome(err error) *StepOutcome {
	cause := safeurl.RedactText(err.Error())
	for i, count := 0, 0; i < len(cause); count++ {
		if count == 4096 {
			cause = cause[:i] + "... (truncated; full diagnostic in step log)"
			break
		}
		_, size := utf8.DecodeRuneInString(cause[i:])
		i += size
	}
	findings, _ := types.MarshalFindingsJSON(types.Findings{
		Summary: "Pull request not published: the forge is unavailable",
		Items: []types.Finding{{
			ID:       types.FindingIDPRForgeUnavailable,
			Severity: types.FindingSeverityWarning,
			Action:   types.ActionAskUser,
			Description: fmt.Sprintf("The PR step could not create or update the pull request because the forge could not be reached or could not serve the call: %s. "+
				"The branch head is already pushed and unchanged. "+
				"Once the forge answers again, respond with fix selecting this notice to run only the PR step again, with no earlier step repeated. Or abort.", cause),
		}},
	})
	return &StepOutcome{NeedsApproval: true, Findings: findings}
}

// HasForgeUnavailable identifies a gate parked on a forge outage at the PR step.
func HasForgeUnavailable(findingsJSON string) bool {
	return hasFindingID(findingsJSON, types.FindingIDPRForgeUnavailable)
}
