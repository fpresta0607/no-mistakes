package ipc

import (
	"time"

	"github.com/kunchenguid/no-mistakes/internal/authoredvalidation"
)

const MethodValidateAuthored = "validate_authored"

// ValidateAuthoredTimeout is the longest a client waits for an authored
// admission. The daemon bounds each stage of an admission on its own, and on a
// daemon whose git calls are slowed by its other runs the stages together have
// taken several minutes (#509), so the client waits for them rather than for one
// stage. The axi commands wait for the earlier of this and their --wait, which
// also bounds driving the accepted child. The daemon gives up one second before
// the client's deadline, so its refusal naming the stage still reaches the
// client.
const ValidateAuthoredTimeout = 15 * time.Minute

type ValidateAuthoredParams struct {
	Request   authoredvalidation.Request `json:"request"`
	CallerDir string                     `json:"caller_dir"`
}

type ValidateAuthoredResult struct {
	Receipt LaunchReceipt              `json:"receipt"`
	Family  *authoredvalidation.Family `json:"family"`
	Started bool                       `json:"started"`
}

// HasAuthoredValidation reports whether the run belongs to an authored
// validation family, including one whose provenance could not be read; no
// automatic gate resolver has standing consent for such a run.
func (r *RunInfo) HasAuthoredValidation() bool {
	return r.AuthoredValidation != nil || r.AuthoredValidationError != ""
}
