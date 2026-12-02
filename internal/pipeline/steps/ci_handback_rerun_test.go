package steps

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// setHandbackRerunScenario parks the fixture's CI finding, in the step and in
// its durable round, on recordedID (empty for a finding that predates attempt
// ids) and makes the head report checks.
func setHandbackRerunScenario(t *testing.T, fixture *ordinaryCIHandbackFixture, recordedID, checks string) {
	t.Helper()
	checkID := ""
	if recordedID != "" {
		checkID = fmt.Sprintf(`,"check_id":%q`, recordedID)
	}
	findings := `{"findings":[{"id":"ci-1","category":"ci-check","severity":"error","action":"auto-fix","check":"tests"` + checkID + `,"description":"tests failed"}]}`
	if err := fixture.context.DB.SetStepFindings(fixture.gate.ID, findings); err != nil {
		t.Fatal(err)
	}
	connection, err := sql.Open("sqlite", fixture.databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if _, err := connection.Exec(`UPDATE step_rounds SET findings_json = ? WHERE step_result_id = ?`, findings, fixture.gate.ID); err != nil {
		t.Fatal(err)
	}
	for index, environment := range fixture.context.Env {
		if strings.HasPrefix(environment, "FAKE_CLI_CHECKS=") {
			fixture.context.Env[index] = "FAKE_CLI_CHECKS=" + checks
		}
	}
}

func TestCIHandbackOrdinaryMatchesFindingToItsLatestAttempt(t *testing.T) {
	tests := []struct {
		name       string
		recordedID string
		checks     string
		wantLog    string
		wantErr    string
	}{
		{
			name:       "no rerun keeps the recorded attempt",
			recordedID: "github-check-run:101",
			checks:     `[{"id":101,"name":"tests","state":"FAILURE","bucket":"fail"}]`,
			wantLog:    "CI handback matched finding tests to attempt github-check-run:101",
		},
		{
			name:       "rerun that failed again matches the latest attempt",
			recordedID: "github-check-run:101",
			checks:     `[{"id":202,"name":"tests","state":"FAILURE","bucket":"fail"}]`,
			wantLog:    "CI handback matched finding tests to its latest attempt github-check-run:202 (recorded github-check-run:101)",
		},
		{
			name:       "rerun that passed is not failing",
			recordedID: "github-check-run:101",
			checks:     `[{"id":202,"name":"tests","state":"SUCCESS","bucket":"pass"}]`,
			wantErr:    "requires a genuine structured failed check for tests: its latest attempt github-check-run:202 does not fail (pass)",
		},
		{
			name:       "recorded attempt still on the head and passing is not failing",
			recordedID: "github-check-run:101",
			checks:     `[{"id":101,"name":"tests","state":"SUCCESS","bucket":"pass"},{"id":202,"name":"tests","state":"FAILURE","bucket":"fail"}]`,
			wantErr:    "requires a genuine structured failed check for tests: its recorded attempt github-check-run:101 is still on the head and does not fail (pass)",
		},
		{
			name:       "two same-name checks without the recorded attempt are ambiguous",
			recordedID: "github-check-run:101",
			checks:     `[{"id":202,"name":"tests","state":"FAILURE","bucket":"fail"},{"id":303,"name":"tests","state":"FAILURE","bucket":"fail"}]`,
			wantErr:    "requires a genuine structured failed check for tests: 2 checks of that name are on the head and none is its recorded attempt github-check-run:101, so its latest attempt is ambiguous",
		},
		{
			name:       "head without the named check is refused",
			recordedID: "github-check-run:101",
			checks:     `[{"id":202,"name":"lint","state":"FAILURE","bucket":"fail"}]`,
			wantErr:    "requires a genuine structured failed check for tests: the head reports no check of that name",
		},
		{
			name:    "finding without a recorded attempt keeps the name rule",
			checks:  `[{"id":202,"name":"tests","state":"SUCCESS","bucket":"pass"}]`,
			wantErr: "requires a genuine structured failed check for tests: no failing check of that name on the head",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newOrdinaryCIHandbackFixture(t)
			setHandbackRerunScenario(t, fixture, test.recordedID, test.checks)
			var logs []string
			fixture.context.Log = func(line string) { logs = append(logs, line) }

			result, err := (&CIStep{}).HandbackCI(fixture.context, fixture.request)

			if test.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), "ordinary CI handback "+test.wantErr) {
					t.Fatalf("handback error = %v, want %q", err, test.wantErr)
				}
				if len(logs) != 0 {
					t.Fatalf("refused handback logged a match: %q", logs)
				}
				return
			}
			if err != nil || result.ReleasedHead != fixture.context.Run.HeadSHA {
				t.Fatalf("handback = %#v, %v", result, err)
			}
			if len(logs) != 1 || logs[0] != test.wantLog {
				t.Fatalf("step log = %q, want %q", logs, test.wantLog)
			}
			receipt, err := fixture.context.DB.LatestCIHandback(fixture.context.Run.ID)
			if err != nil || receipt == nil || receipt.Source == nil || !strings.Contains(receipt.Source.Findings, `"check_id":"`+test.recordedID+`"`) {
				t.Fatalf("receipt must keep the findings as parked: %#v, %v", receipt, err)
			}
		})
	}
}
