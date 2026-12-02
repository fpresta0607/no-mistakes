package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// settledHunkHeader matches the line ranges of a unified diff hunk at the
// starting head and at the ending head.
var settledHunkHeader = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// SettledFinding is a finding a person declined whose code is unchanged at
// head, with Since, the head its line refers to.
type SettledFinding struct {
	Finding types.Finding
	Since   string
}

// SettledReviewFindings returns each finding a person declined at an earlier
// gate of this review step whose code is unchanged at head (issue #499). The
// decision stands for the rest of the step: a later round that reports the
// finding again, or carries it in the outstanding set, does not park on it.
//
// A finding settles only with an anchor to compare: a file and the head its
// line refers to. A round records the outstanding set, where a carried finding
// keeps the line it was reported at, so that head is the one the round that
// last reported it reviewed. A finding with no file names no code to compare,
// and a step-owned notice or refusal is not a reviewer's finding, so neither
// settles. Code is unchanged when the diff from that head to this one leaves
// the finding's line and the three lines on either side alone, or, for a
// finding with no line, the whole file. Any doubt, including a round that
// cannot be read or a failed diff, leaves the finding where it is.
func SettledReviewFindings(ctx context.Context, workDir, head string, rounds []*db.StepRound) []SettledFinding {
	if head == "" {
		return nil
	}
	// A declined finding that matches a chosen one apart from its line settles
	// nothing: a report of the chosen one could match it as moved, drop as
	// settled, and leave the chosen one to clear on silence.
	chosen := make(map[types.Finding]bool)
	for _, round := range rounds {
		for _, item := range selectedFindingIdentities([]*db.StepRound{round}) {
			chosen[findingFingerprint(item)] = true
		}
	}
	recorded := make([][]types.Finding, len(rounds))
	held := make([]map[types.Finding]bool, len(rounds))
	for index, round := range rounds {
		held[index] = make(map[types.Finding]bool)
		if round.FindingsJSON == nil {
			continue
		}
		findings, err := types.ParseFindingsJSON(*round.FindingsJSON)
		if err != nil {
			return nil
		}
		recorded[index] = findings.Items
		for _, item := range findings.Items {
			held[index][findingKey(item)] = true
		}
	}
	var settled []SettledFinding
	for index, round := range rounds {
		if !humanDecidedRound(round) {
			continue
		}
		for _, finding := range recorded[index] {
			if !isSettleableFinding(finding) || chosen[findingFingerprint(finding)] {
				continue
			}
			reported := index
			for reported > 0 && held[reported-1][findingKey(finding)] {
				reported--
			}
			since := rounds[reported].ReviewedHeadSHA
			if since == nil || *since == "" {
				continue
			}
			if lineUnchangedSince(ctx, workDir, *since, head, finding.File, finding.Line, false) {
				settled = append(settled, SettledFinding{Finding: finding, Since: *since})
			}
		}
	}
	return settled
}

func isSettleableFinding(finding types.Finding) bool {
	if finding.Category != "" || strings.TrimSpace(finding.File) == "" {
		return false
	}
	switch finding.ID {
	case safetyRefusalFindingID, protectedPathFindingID, types.FindingIDRepairAgentBudget, types.FindingIDReviewFixRoundsExhausted:
		return false
	}
	return true
}

// lineUnchangedSince reports whether the diff from since to head leaves line
// of file and the three lines on either side alone, or, for no line, the whole
// file. The line is counted at head when isAtHead is set and at since
// otherwise, and must lie inside that head's copy of the file; the file must
// exist at both heads. Any doubt, including a failed diff, counts as changed.
func lineUnchangedSince(ctx context.Context, workDir, since, head, file string, line int, isAtHead bool) bool {
	file = strings.TrimPrefix(strings.TrimSpace(file), "./")
	counted, other := since, head
	start, size := 1, 2
	if isAtHead {
		counted, other = head, since
		start, size = 3, 4
	}
	// A diff of a path that names no file is empty, so the line must lie in a
	// file at the head it is counted at and that file must exist at the other
	// head, or nothing proves its code unchanged.
	// The blob is counted untrimmed: trimming drops a file's blank last lines
	// and counts an empty file as one line.
	content, err := git.RunRaw(ctx, workDir, "cat-file", "-p", counted+":"+file)
	if err != nil {
		return false
	}
	lines := bytes.Count(content, []byte("\n"))
	if len(content) > 0 && content[len(content)-1] != '\n' {
		lines++
	}
	if line > lines {
		return false
	}
	if _, err := git.Run(ctx, workDir, "cat-file", "-e", other+":"+file); err != nil {
		return false
	}
	diff, err := git.Run(ctx, workDir, "diff", "--no-ext-diff", "--no-color", "--no-renames", "-U3", since, head, "--", ":(literal)"+file)
	if err != nil {
		return false
	}
	if strings.TrimSpace(diff) == "" {
		return true
	}
	if line <= 0 {
		return false
	}
	headers := settledHunkHeader.FindAllStringSubmatch(diff, -1)
	if len(headers) == 0 {
		return false
	}
	for _, header := range headers {
		first, err := strconv.Atoi(header[start])
		if err != nil {
			return false
		}
		count := 1
		if header[size] != "" {
			if count, err = strconv.Atoi(header[size]); err != nil {
				return false
			}
		}
		// A hunk's three context lines are counted into its range on each
		// side, so an empty range means that side's copy of the file is empty.
		if count == 0 || line >= first && line <= first+count-1 {
			return false
		}
	}
	return true
}

// WithoutSettledFindings removes every item at head that reports a settled
// finding again: the same finding at the same line or, when each side has
// exactly one, at another line, whose own line at head lies in code the diff
// from the settled finding's head leaves alone. A finding on a line changed
// since the decline is never removed, however it reads. It returns the items
// kept and the ids removed.
func WithoutSettledFindings(ctx context.Context, workDir, head string, items []types.Finding, settled []SettledFinding) ([]types.Finding, []string) {
	if len(settled) == 0 {
		return items, nil
	}
	settledFindings := make([]types.Finding, 0, len(settled))
	for _, entry := range settled {
		settledFindings = append(settledFindings, entry.Finding)
	}
	itemCounts := countFindingFingerprints(items)
	settledCounts := countFindingFingerprints(settledFindings)
	var kept []types.Finding
	var dropped []string
	for _, item := range items {
		if item.Category == "" && isSettledReport(ctx, workDir, head, item, settled, itemCounts, settledCounts) {
			dropped = append(dropped, item.ID)
			continue
		}
		kept = append(kept, item)
	}
	return kept, dropped
}

func isSettledReport(ctx context.Context, workDir, head string, item types.Finding, settled []SettledFinding, itemCounts, settledCounts map[types.Finding]int) bool {
	fingerprint := findingFingerprint(item)
	isMoved := itemCounts[fingerprint] == 1 && settledCounts[fingerprint] == 1
	for _, entry := range settled {
		if findingKey(entry.Finding) == findingKey(item) || isMoved && findingFingerprint(entry.Finding) == fingerprint {
			return lineUnchangedSince(ctx, workDir, entry.Since, head, item.File, item.Line, true)
		}
	}
	return false
}

// dropSettledFindingsJSON removes from the outstanding set each carried copy
// of a settled finding. A carried copy is the very item a person declined, so
// only an exact match is one.
func dropSettledFindingsJSON(raw string, settled []SettledFinding) (string, []string) {
	if raw == "" || len(settled) == 0 {
		return raw, nil
	}
	findings, err := types.ParseFindingsJSON(raw)
	if err != nil {
		return raw, nil
	}
	declined := make(map[types.Finding]bool, len(settled))
	for _, entry := range settled {
		declined[findingKey(entry.Finding)] = true
	}
	var kept []types.Finding
	var dropped []string
	for _, item := range findings.Items {
		if item.Category == "" && declined[findingKey(item)] {
			dropped = append(dropped, item.ID)
			continue
		}
		kept = append(kept, item)
	}
	if len(dropped) == 0 {
		return raw, nil
	}
	findings.Items = kept
	encoded, err := types.MarshalFindingsJSON(findings)
	if err != nil {
		return raw, nil
	}
	return encoded, dropped
}

// SettledFindingsMessage is the log line for the settled findings left out.
func SettledFindingsMessage(ids []string) string {
	return fmt.Sprintf("kept %s settled: declined at an earlier gate, and the code it names is unchanged", strings.Join(ids, ", "))
}
