package github

import (
	"context"
	"fmt"
	"strings"
)

// CreateIssue files an issue in the run's repository and returns its URL. The
// body goes through stdin, as a PR body does. It fails closed without a known
// repository, since gh would otherwise file the issue wherever the working
// directory's remote points, and the daemon runs from the gate repository.
func (h *Host) CreateIssue(ctx context.Context, title, body string) (string, error) {
	if h.repoSlug() == "" {
		return "", fmt.Errorf("gh issue create: the repository is unknown")
	}
	args := append([]string{"issue", "create"}, h.repoArgs()...)
	args = append(args, "--title", title, "--body-file", "-")
	cmd := h.cmd(ctx, "gh", args...)
	cmd.Stdin = strings.NewReader(body)
	out, detail, err := stdoutOnly(cmd)
	if err != nil {
		return "", ghFailure("gh issue create", detail, err)
	}
	url := strings.TrimSpace(string(out))
	if url == "" {
		return "", fmt.Errorf("gh issue create returned no issue URL")
	}
	return url, nil
}
