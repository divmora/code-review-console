package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEndToEndUnusedDeletions: the real codereview CLI finds in the job's
// checkout whether something still names a deleted image, and approves only
// when nothing does and the setting is on (else it leaves the approval as
// it was) (code-review-bot issue #149).
// Enable with CRB_E2E_BIN=/path/to/codereview (0.27.0 or later).
func TestEndToEndUnusedDeletions(t *testing.T) {
	bin := os.Getenv("CRB_E2E_BIN")
	if bin == "" {
		t.Skip("set CRB_E2E_BIN to run")
	}
	for name, c := range map[string]struct {
		page               string // what is left in the repository
		on, checkout       bool
		approval, reasonIs string
	}{
		"unused":      {"<p>hello</p>\n", true, true, "approved", "nothing left in the repository names"},
		"still named": {"<img src=\"img/logo.png\">\n", true, true, "unchanged", "weren't reviewed"},
		"off":         {"<p>hello</p>\n", false, true, "unchanged", "weren't reviewed"},
		"no checkout": {"<p>hello</p>\n", true, false, "unchanged", "weren't reviewed"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newDeletionServer(t, c.page)
			approved := false
			gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/o/r/pulls/7":
					_, _ = fmt.Fprintf(w, `{"title":"Remove the logo","state":"open","user":{"login":"dev"},"head":{"ref":"f","sha":%q},"base":{"ref":"main","sha":"base1"}}`, g.Head)
				case "GET /repos/o/r/pulls/7/files":
					_, _ = io.WriteString(w, `[{"filename":"img/logo.png","status":"removed","changes":0}]`)
				case "GET /user":
					_, _ = io.WriteString(w, `{"login":"bot"}`)
				case "GET /repos/o/r/issues/7/comments", "GET /repos/o/r/pulls/7/comments", "GET /repos/o/r/pulls/7/reviews":
					_, _ = io.WriteString(w, `[]`)
				case "POST /repos/o/r/pulls/7/reviews":
					approved = approved || strings.Contains(string(body), "APPROVE")
					_, _ = io.WriteString(w, `{"id":1}`)
				case "POST /repos/o/r/issues/7/comments":
					_, _ = io.WriteString(w, `{"id":1}`)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer gh.Close()
			llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				b, _ := json.Marshal(`{"summary":"Removes the logo.","cohorts":[],"files":[],"comments":[]}`)
				_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, b)
			}))
			defer llm.Close()

			task := Task{Kind: "review", URL: "https://github.com/o/r/pull/7", Post: true,
				Approval:   &Approval{Block: "major", MinSecurityScore: 50, UnusedDeletions: c.on},
				ConfigYAML: []byte("model: fake\nmodels:\n  fake: {provider: openai-compatible, model: m, base_url: \"" + llm.URL + "\", max_retries: -1}\ngithub: {host: github.com, api_url: \"" + gh.URL + "\"}\n"),
				Env:        map[string]string{"GITHUB_TOKEN": "good"}}
			if c.checkout {
				task.Checkout = &Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "good"}
			}
			res, err := (&Local{Binary: bin}).Run(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			if res.Approval != c.approval || !strings.Contains(res.ApprovalReason, c.reasonIs) || approved != (c.approval == "approved") {
				t.Errorf("approval %q (%s), sent %v; want %q (%s)\n%s\n%s", res.Approval, res.ApprovalReason, approved, c.approval, c.reasonIs, res.Raw, res.Logs)
			}
		})
	}
}

// newDeletionServer has a pull request that deletes img/logo.png and leaves
// index.html with the content page.
func newDeletionServer(t *testing.T, page string) *gitServer {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	run(t, root, "init", "-q", "-b", "main", work)
	if err := os.Mkdir(filepath.Join(work, "img"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"index.html": page, "img/logo.png": "\x89PNG\x00"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "base")
	run(t, work, "rm", "-q", "img/logo.png")
	run(t, work, "commit", "-q", "-m", "pr")
	head := run(t, work, "rev-parse", "HEAD")
	bare := filepath.Join(root, "o", "r.git")
	run(t, root, "clone", "-q", "--bare", work, bare)
	run(t, work, "push", "-q", bare, head+":refs/pull/7/head")
	return serveGit(t, root, head)
}
