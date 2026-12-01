package github

import (
	"context"
	"strings"
	"testing"
)

func TestCreateIssueStreamsBodyThroughStdin(t *testing.T) {
	t.Parallel()
	const body = "- [ ] `a.go:3` (warning) name the constant"
	host := New(githubTestCmdFactory(map[string]githubTestResponse{
		"gh issue create --repo test/repo --title Review follow-ups --body-file -": {
			stdout:    "https://github.com/test/repo/issues/9\n",
			wantStdin: body,
		},
	}), nil, "", "test/repo")

	url, err := host.CreateIssue(context.Background(), "Review follow-ups", body)

	if err != nil || url != "https://github.com/test/repo/issues/9" {
		t.Fatalf("CreateIssue() = %q, %v", url, err)
	}
}

func TestCreateIssueFailures(t *testing.T) {
	t.Parallel()
	const command = "gh issue create --repo test/repo --title t --body-file -"
	cases := []struct {
		name      string
		repo      string
		responses map[string]githubTestResponse
		want      string
	}{
		{name: "no known repository", repo: "", want: "repository is unknown"},
		{name: "gh fails", repo: "test/repo", responses: map[string]githubTestResponse{command: {stderr: "issues are disabled", code: 1}}, want: "issues are disabled"},
		{name: "no URL", repo: "test/repo", responses: map[string]githubTestResponse{command: {stdout: "\n"}}, want: "no issue URL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := New(githubTestCmdFactory(tc.responses), nil, "", tc.repo)

			url, err := host.CreateIssue(context.Background(), "t", "b")

			if err == nil || url != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("CreateIssue() = %q, %v, want an error naming %q", url, err, tc.want)
			}
		})
	}
}
