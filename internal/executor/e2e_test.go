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

// TestEndToEndUpgradeOldCopyDeleted: a pull request deletes jQuery 2 and
// adds jQuery 3 to package.json, and the code host leaves out the deleted
// file's diff. The real codereview CLI finds the old version only at the
// base commit in the job's checkout (issue #256).
// Enable with CRB_E2E_BIN=/path/to/codereview (0.27.3 or later).
func TestEndToEndUpgradeOldCopyDeleted(t *testing.T) {
	bin := os.Getenv("CRB_E2E_BIN")
	if bin == "" {
		t.Skip("set CRB_E2E_BIN to run")
	}
	const old = "public/bower_components/jquery/dist/jquery.min.js"
	root := t.TempDir()
	work := filepath.Join(root, "work")
	run(t, root, "init", "-q", "-b", "main", work)
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("public/js/grid.js", "$('#grid').size();\n")
	write(old, "/*! jQuery v2.1.4 | (c) 2005, 2015 jQuery Foundation, Inc. */\n!function(){}\n")
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "base")
	base := run(t, work, "rev-parse", "HEAD")
	run(t, work, "rm", "-q", old)
	write("package.json", "{\n  \"jquery\": \"3.7.1\"\n}\n")
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "pr")
	head := run(t, work, "rev-parse", "HEAD")
	bare := filepath.Join(root, "o", "r.git")
	run(t, root, "clone", "-q", "--bare", work, bare)
	run(t, work, "push", "-q", bare, head+":refs/pull/7/head")
	g := serveGit(t, root, head)

	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/o/r/pulls/7":
			_, _ = fmt.Fprintf(w, `{"title":"Upgrade jQuery","state":"open","user":{"login":"dev"},"head":{"ref":"f","sha":%q},"base":{"ref":"main","sha":%q}}`, head, base)
		case "GET /repos/o/r/pulls/7/files":
			_, _ = fmt.Fprintf(w, `[{"filename":%q,"status":"removed","changes":2},{"filename":"package.json","status":"added","additions":3,"changes":3,"patch":"@@ -0,0 +1,3 @@\n+{\n+  \"jquery\": \"3.7.1\"\n+}"}]`, old)
		case "GET /user":
			_, _ = io.WriteString(w, `{"login":"bot"}`)
		case "GET /repos/o/r/issues/7/comments", "GET /repos/o/r/pulls/7/comments", "GET /repos/o/r/pulls/7/reviews":
			_, _ = io.WriteString(w, `[]`)
		case "POST /repos/o/r/pulls/7/reviews", "POST /repos/o/r/issues/7/comments":
			_, _ = io.WriteString(w, `{"id":1}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gh.Close()
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		b, _ := json.Marshal(`{"summary":"Upgrades jQuery.","cohorts":[],"files":[],"comments":[],"libraries":[]}`)
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, b)
	}))
	defer llm.Close()

	for name, c := range map[string]struct {
		base  string
		found bool
	}{"with the base commit": {base, true}, "head only": {"", false}} {
		t.Run(name, func(t *testing.T) {
			res, err := (&Local{Binary: bin}).Run(context.Background(), Task{Kind: "review", URL: "https://github.com/o/r/pull/7", Post: true,
				ConfigYAML: []byte("model: fake\nmodels:\n  fake: {provider: openai-compatible, model: m, base_url: \"" + llm.URL + "\", max_retries: -1}\ngithub: {host: github.com, api_url: \"" + gh.URL + "\"}\n"),
				Env:        map[string]string{"GITHUB_TOKEN": "good"},
				Checkout:   &Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Base: c.base, Username: "x-access-token", Password: "good"}})
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Upgrades []struct {
					From     string `json:"from"`
					FromPath string `json:"from_path"`
				} `json:"upgrades"`
			}
			if err := json.Unmarshal(res.Raw, &out); err != nil {
				t.Fatal(err)
			}
			found := len(out.Upgrades) == 1 && out.Upgrades[0].From == "2.1.4" && out.Upgrades[0].FromPath == old
			if found != c.found {
				t.Errorf("found the old version: %v, want %v\n%s\n%s", found, c.found, res.Raw, res.Logs)
			}
		})
	}
}
