package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// IssueOpen reports whether the issue ref names is open in this host's own
// repository. ref is "#12", "12", or an issue URL of this repository
// (https://<host>/<owner>/<repo>/issues/12). Anything else - another
// repository's issue URL, a pull request URL, free text - is an error, as is a
// host whose repository is unknown: the CI step uses the answer to decide to
// re-run a failed check, so a ref this backend cannot place must never read as
// an open issue.
func (h *Host) IssueOpen(ctx context.Context, ref string) (bool, error) {
	number, err := h.issueNumber(ref)
	if err != nil {
		return false, err
	}
	args := append([]string{"issue", "view", number}, h.repoArgs()...)
	args = append(args, "--json", "state,url")
	out, err := h.cmd(ctx, "gh", args...).Output()
	if err != nil {
		return false, fmt.Errorf("gh issue view %s: %w", number, err)
	}
	var issue struct {
		State string `json:"state"`
		URL   string `json:"url"`
	}
	if err := json.Unmarshal(out, &issue); err != nil {
		return false, fmt.Errorf("parse gh issue view %s: %w", number, err)
	}
	if strings.TrimSpace(issue.State) == "" {
		return false, fmt.Errorf("gh issue view %s reported no state", number)
	}
	// gh resolves a pull request number as readily as an issue number, and a
	// pull request is not a flaky-test issue: only a URL under /issues/ proves
	// the number names an issue of this repository.
	resolved, err := h.issueNumber(issue.URL)
	if err != nil || resolved != number {
		return false, fmt.Errorf("gh issue view %s did not resolve to an issue of this repository (url %q)", number, issue.URL)
	}
	return issue.State == "OPEN", nil
}

// issueNumber extracts the issue number from ref, accepting only the forms
// IssueOpen documents.
func (h *Host) issueNumber(ref string) (string, error) {
	repo := strings.Trim(h.repoSlug(), "/")
	if repo == "" {
		return "", errors.New("issue state is unknown: the repository is not known")
	}
	ref = strings.TrimSpace(ref)
	if !strings.Contains(ref, "/") {
		return parseIssueNumber(ref, strings.TrimPrefix(ref, "#"))
	}
	parsed, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("issue reference %q is not a URL: %w", ref, err)
	}
	host := h.host
	if host == "" {
		host = "github.com"
	}
	if parsed.Scheme != "https" || !strings.EqualFold(parsed.Hostname(), host) {
		return "", fmt.Errorf("issue reference %q is not an issue URL on %s", ref, host)
	}
	prefix := "/" + repo + "/issues/"
	path := strings.TrimSuffix(parsed.Path, "/")
	if len(path) <= len(prefix) || !strings.EqualFold(path[:len(prefix)], prefix) {
		return "", fmt.Errorf("issue reference %q is not an issue of %s", ref, repo)
	}
	return parseIssueNumber(ref, path[len(prefix):])
}

func parseIssueNumber(ref, digits string) (string, error) {
	number, err := strconv.ParseUint(digits, 10, 32)
	if err != nil || number == 0 {
		return "", fmt.Errorf("issue reference %q does not name an issue number", ref)
	}
	return strconv.FormatUint(number, 10), nil
}
