package hosterr

import (
	"strings"
	"testing"
)

func TestExplain(t *testing.T) {
	for _, c := range []struct {
		name, platform, msg string
		kind, op            string
		in                  string // text the summary or fix must contain
	}{
		{"gitlab 401 on approve", "gitlab",
			`could not approve: approve: gitlab POST /projects/g%2Fapi/merge_requests/94/approve: HTTP 401: {"message":"401 Unauthorized"}`,
			ApproveDenied, OpApprove, "Developer"},
		{"github 403 on approve", "github",
			`approve: github POST /repos/o/r/pulls/3/reviews: HTTP 403: {"message":"Resource not accessible by integration"}`,
			ApproveDenied, OpApprove, "Pull requests: write"},
		{"gitlab 409 sha mismatch", "gitlab",
			`approve: gitlab POST /projects/1/merge_requests/9/approve: HTTP 409: {"message":"SHA does not match HEAD of source branch"}`,
			Superseded, OpApprove, "newer push"},
		{"github 401 posting", "github",
			`post review: github POST /repos/o/r/pulls/3/comments: HTTP 401: {"message":"Bad credentials"}`,
			TokenRejected, OpPost, "Code hosts"},
		{"gitlab 403 posting", "gitlab",
			`gitlab POST /projects/1/merge_requests/9/discussions: HTTP 403: {"message":"403 Forbidden"}`,
			Forbidden, OpPost, "api scope"},
		{"gitlab 404 reading", "gitlab",
			`gitlab GET /projects/g%2Fapi/merge_requests/9: HTTP 404: {"message":"404 Project Not Found"}`,
			NotVisible, OpRead, "group credential"},
		{"github dismiss 403", "github",
			`dismiss approval: github PUT /repos/o/r/pulls/3/reviews/7/dismissals: HTTP 403: {}`,
			Forbidden, OpWithdraw, "dismiss"},
		{"gitlab unapprove 401", "gitlab",
			`unapprove: gitlab POST /projects/1/merge_requests/9/unapprove: HTTP 401: {}`,
			TokenRejected, OpWithdraw, "token"},
		{"github own PR", "github",
			`approve: github POST /repos/o/r/pulls/3/reviews: HTTP 422: {"message":"Unprocessable Entity","errors":["Can not approve your own pull request"]}`,
			OwnPR, OpApprove, "opened"},
		{"rate limited", "github", `github GET /repos/o/r/pulls/3/files: HTTP 429: slow down`, RateLimited, OpRead, "rate-limited"},
		{"5xx", "bitbucket", `bitbucket POST /repositories/w/r/pullrequests/2/comments: HTTP 502: bad gateway`, HostError, OpPost, "502"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := Explain(c.platform, "g/api", c.msg)
			if e == nil {
				t.Fatal("not explained")
			}
			if e.Kind != c.kind || e.Op != c.op {
				t.Fatalf("kind/op = %s/%s, want %s/%s", e.Kind, e.Op, c.kind, c.op)
			}
			if e.Title == "" || e.Summary == "" {
				t.Fatalf("empty title or summary: %+v", e)
			}
			if !strings.Contains(e.Summary+" "+e.Fix, c.in) {
				t.Fatalf("%q not in %q / %q", c.in, e.Summary, e.Fix)
			}
		})
	}
}

func TestExplainLeavesOthers(t *testing.T) {
	for _, msg := range []string{
		"",
		"boom",
		"partial review",
		`openai: HTTP 401: {"error":"invalid api key"}`, // a model provider, not a code host
		`github POST /repos/o/r/pulls/3/reviews: HTTP 422: {"message":"Validation Failed"}`,
		`github GET /repos/o/r: HTTP 400: bad`,
	} {
		if e := Explain("github", "o/r", msg); e != nil {
			t.Errorf("Explain(%q) = %+v, want nil", msg, e)
		}
	}
}

func TestExplainNamesRepo(t *testing.T) {
	e := Explain("gitlab", "grp/svc", `approve: gitlab POST /projects/5/merge_requests/1/approve: HTTP 401: {}`)
	if e == nil || !strings.Contains(e.Summary, "grp/svc") {
		t.Fatalf("summary should name the project: %+v", e)
	}
}
