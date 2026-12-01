package pipeline

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/kunchenguid/no-mistakes/internal/db"
	"github.com/kunchenguid/no-mistakes/internal/git"
	"github.com/kunchenguid/no-mistakes/internal/types"
)

// settledHunkHeader matches the starting-head range of a unified diff hunk.
var settledHunkHeader = regexp.MustCompile(`(?m)^@@ -(\d+)(?:,(\d+))? \+\d+(?:,\d+)? @@`)

// SettledReviewFindings returns each finding a person declined at an earlier
// gate of this review step whose code is unchanged at head (issue #499). The
// decision stands for the rest of the step: a later round that reports the
// finding again, or carries it in the outstanding set, does not park on it.
//
// A finding settles only with an anchor to compare: a file and the head the
// declining round reviewed. A finding with no file names no code to compare,
// and a step-owned notice or refusal is not a reviewer's finding, so neither
// settles. Code is unchanged when the diff from that head to this one leaves
// the finding's line and the three lines on either side alone, or, for a
// finding with no line, the whole file. Any doubt, including a failed diff,
// leaves the finding where it is.
func SettledReviewFindings(ctx context.Context, workDir, head string, rounds []*db.StepRound) []types.Finding {
	if head == "" {
		return nil
	}
	// A declined finding that matches a chosen one apart from its line settles
	// nothing: a report of the chosen one could match it as moved, drop as
	// settled, and leave the chosen one to clear on silence.
	chosen := make(map[types.Finding]bool)
	for _, round := range rounds {
		if !humanDecidedRound(round) {
			continue
		}
		for _, item := range selectedFindingIdentities([]*db.StepRound{round}) {
			chosen[findingFingerprint(item)] = true
		}
	}
	var settled []types.Finding
	for _, round := range rounds {
		if !humanDecidedRound(round) || round.FindingsJSON == nil || round.ReviewedHeadSHA == nil || *round.ReviewedHeadSHA == "" {
			continue
		}
		findings, err := types.ParseFindingsJSON(*round.FindingsJSON)
		if err != nil {
			continue
		}
		for _, finding := range findings.Items {
			if !isSettleableFinding(finding) || chosen[findingFingerprint(finding)] {
				continue
			}
			if codeUnchangedSince(ctx, workDir, *round.ReviewedHeadSHA, head, finding) {
				settled = append(settled, finding)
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

func codeUnchangedSince(ctx context.Context, workDir, declinedHead, head string, finding types.Finding) bool {
	if declinedHead == head {
		return true
	}
	file := strings.TrimPrefix(strings.TrimSpace(finding.File), "./")
	// A diff of a path that names no file is empty, so the finding must name
	// its line in a file at the declining head and that file must still exist,
	// or nothing proves its code unchanged.
	declined, err := git.Run(ctx, workDir, "cat-file", "-p", declinedHead+":"+file)
	if err != nil || finding.Line > strings.Count(declined, "\n")+1 {
		return false
	}
	if _, err := git.Run(ctx, workDir, "cat-file", "-e", head+":"+file); err != nil {
		return false
	}
	diff, err := git.Run(ctx, workDir, "diff", "--no-ext-diff", "--no-color", "--no-renames", "-U3", declinedHead, head, "--", ":(literal)"+file)
	if err != nil {
		return false
	}
	if strings.TrimSpace(diff) == "" {
		return true
	}
	if finding.Line <= 0 {
		return false
	}
	headers := settledHunkHeader.FindAllStringSubmatch(diff, -1)
	if len(headers) == 0 {
		return false
	}
	for _, header := range headers {
		first, err := strconv.Atoi(header[1])
		if err != nil {
			return false
		}
		count := 1
		if header[2] != "" {
			if count, err = strconv.Atoi(header[2]); err != nil {
				return false
			}
		}
		// A hunk of zero starting-head lines adds lines after line first; its
		// three context lines are already counted into a non-empty range, so
		// an empty range means the file did not exist at the declining head.
		if count == 0 || finding.Line >= first && finding.Line <= first+count-1 {
			return false
		}
	}
	return true
}

// WithoutSettledFindings removes every item that is a settled finding
// reported again or carried forward, matched by content: the same finding at
// the same line, or, when each side has exactly one, the same finding moved
// to another line. It returns the items kept and the ids removed.
func WithoutSettledFindings(items, settled []types.Finding) ([]types.Finding, []string) {
	if len(settled) == 0 {
		return items, nil
	}
	exact := make(map[types.Finding]bool, len(settled))
	for _, finding := range settled {
		exact[findingKey(finding)] = true
	}
	itemCounts := countFindingFingerprints(items)
	settledCounts := countFindingFingerprints(settled)
	var kept []types.Finding
	var dropped []string
	for _, item := range items {
		if item.Category == "" && hasFindingMatch(item, exact, itemCounts, settledCounts) {
			dropped = append(dropped, item.ID)
			continue
		}
		kept = append(kept, item)
	}
	return kept, dropped
}

func dropSettledFindingsJSON(raw string, settled []types.Finding) (string, []string) {
	if raw == "" || len(settled) == 0 {
		return raw, nil
	}
	findings, err := types.ParseFindingsJSON(raw)
	if err != nil {
		return raw, nil
	}
	kept, dropped := WithoutSettledFindings(findings.Items, settled)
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
