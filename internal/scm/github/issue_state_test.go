package github

import (
	"context"
	"strings"
	"testing"

	"github.com/kunchenguid/no-mistakes/internal/scm"
)

var _ scm.IssueStateReader = (*Host)(nil)

func TestIssueOpenReadsTheStateOfTheNamedIssue(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		ref    string
		stdout string
		want   bool
	}{
		{"hash number open", "#12", `{"state":"OPEN","url":"https://github.com/test/repo/issues/12"}`, true},
		{"bare number open", "12", `{"state":"OPEN","url":"https://github.com/test/repo/issues/12"}`, true},
		{"url open", "https://github.com/test/repo/issues/12", `{"state":"OPEN","url":"https://github.com/test/repo/issues/12"}`, true},
		{"url with trailing slash and fragment", "https://github.com/test/repo/issues/12/#issuecomment-5", `{"state":"OPEN","url":"https://github.com/test/repo/issues/12"}`, true},
		{"repository match ignores case", "https://github.com/Test/Repo/issues/12", `{"state":"OPEN","url":"https://github.com/test/repo/issues/12"}`, true},
		{"closed", "#12", `{"state":"CLOSED","url":"https://github.com/test/repo/issues/12"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var recorded [][]string
			host := New(recordingCmdFactory(tc.stdout, &recorded), nil, "", "test/repo")

			got, err := host.IssueOpen(context.Background(), tc.ref)

			if err != nil {
				t.Fatalf("IssueOpen() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("IssueOpen(%q) = %v, want %v", tc.ref, got, tc.want)
			}
			if len(recorded) != 1 {
				t.Fatalf("expected one gh invocation, got %v", recorded)
			}
			wantArgv := "gh issue view 12 --repo test/repo --json state,url"
			if gotArgv := strings.Join(recorded[0], " "); gotArgv != wantArgv {
				t.Fatalf("argv = %q, want %q", gotArgv, wantArgv)
			}
		})
	}
}

func TestIssueOpenUsesTheHostPrefixedRepositoryOnGitHubEnterprise(t *testing.T) {
	t.Parallel()

	var recorded [][]string
	host := New(recordingCmdFactory(`{"state":"OPEN","url":"https://ghe.example.com/test/repo/issues/9"}`, &recorded), nil, "ghe.example.com", "ghe.example.com/test/repo")

	open, err := host.IssueOpen(context.Background(), "https://ghe.example.com/test/repo/issues/9")

	if err != nil || !open {
		t.Fatalf("IssueOpen() = %v, %v, want open", open, err)
	}
	if got, want := strings.Join(recorded[0], " "), "gh issue view 9 --repo ghe.example.com/test/repo --json state,url"; got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestIssueOpenFailsClosedOnARefItCannotPlace(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		repo string
		ref  string
	}{
		{"another repository's issue", "test/repo", "https://github.com/other/repo/issues/12"},
		{"another host's issue", "test/repo", "https://gitlab.com/test/repo/issues/12"},
		{"a pull request url", "test/repo", "https://github.com/test/repo/pull/12"},
		{"a plain http url", "test/repo", "http://github.com/test/repo/issues/12"},
		{"free text", "test/repo", "the flaky one"},
		{"empty", "test/repo", ""},
		{"zero", "test/repo", "#0"},
		{"negative", "test/repo", "-3"},
		{"non numeric url tail", "test/repo", "https://github.com/test/repo/issues/abc"},
		{"missing number", "test/repo", "https://github.com/test/repo/issues/"},
		{"unknown repository", "", "#12"},
		{"unknown repository with url", "", "https://github.com/test/repo/issues/12"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := New(failIfInvokedCmdFactory(t), nil, "", tc.repo)

			open, err := host.IssueOpen(context.Background(), tc.ref)

			if err == nil || open {
				t.Fatalf("IssueOpen(%q) = %v, %v, want a fail-closed error", tc.ref, open, err)
			}
		})
	}
}

func TestIssueOpenSurfacesProviderAndParseFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		responses map[string]githubTestResponse
	}{
		{"gh failure", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stderr: "issue not found", code: 1},
		}},
		{"unparseable output", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stdout: "not json"},
		}},
		{"missing state", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stdout: `{}`},
		}},
		{"a number that resolves to a pull request", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stdout: `{"state":"OPEN","url":"https://github.com/test/repo/pull/12"}`},
		}},
		{"a url of another repository", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stdout: `{"state":"OPEN","url":"https://github.com/other/repo/issues/12"}`},
		}},
		{"a url for another issue number", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stdout: `{"state":"OPEN","url":"https://github.com/test/repo/issues/13"}`},
		}},
		{"no url", map[string]githubTestResponse{
			"gh issue view 12 --repo test/repo --json state,url": {stdout: `{"state":"OPEN"}`},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := New(githubTestCmdFactory(tc.responses), nil, "", "test/repo")

			open, err := host.IssueOpen(context.Background(), "#12")

			if err == nil || open {
				t.Fatalf("IssueOpen() = %v, %v, want an error", open, err)
			}
		})
	}
}
