package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
)

// TestLostResult: the CLI succeeded but its result couldn't be read (issue
// #261). With the bot's summary covering the reviewed commit the review is
// done, with a note and no failure comment; otherwise it failed.
func TestLostResult(t *testing.T) {
	lost := &executor.LostResultError{Err: errors.New("read job logs: connection refused")}
	summary := func(sha string, author int) string {
		id := "7"
		if author != 7 {
			id = "8"
		}
		return `[{"notes":[{"id":1,"author":{"id":` + id + `},"body":"<!-- codereview:summary -->\n<!-- codereview:reviewed_sha=` + sha + ` -->"}]}]`
	}
	for _, c := range []struct {
		name, notes, head string // head: named by the push; the MR is at aaaa
		err               error
		done              bool
	}{
		{"summary covers the head", summary("aaaa", 7), "", lost, true},
		{"summary covers the pushed commit, newer head since", summary("bbbb", 7), "bbbb", lost, true},
		{"summary of an older commit", summary("cccc", 7), "", lost, false},
		{"someone else's summary", summary("aaaa", 8), "", lost, false},
		{"no summary", `[]`, "", lost, false},
		{"the CLI failed", summary("aaaa", 7), "", errors.New("read job logs: connection refused"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var comments atomic.Int32
			gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/notes"):
					comments.Add(1)
					_, _ = io.WriteString(w, `{}`)
				case strings.HasSuffix(r.URL.Path, "/user"):
					_, _ = io.WriteString(w, `{"id":7,"username":"bot"}`)
				case strings.HasSuffix(r.URL.Path, "/discussions"):
					_, _ = io.WriteString(w, c.notes)
				case strings.Contains(r.URL.Path, "/merge_requests/"):
					_, _ = io.WriteString(w, `{"title":"x","state":"opened","sha":"aaaa","diff_refs":{"base_sha":"b","head_sha":"aaaa","start_sha":"b"}}`)
				default:
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			defer gl.Close()
			t.Setenv("CODEREVIEW_CONFIG", "")
			cfg, _ := config.Load("")
			cfg.GitLab = []config.GitLab{{BaseURL: gl.URL, Token: "t", WebhookSecret: "s"}}
			cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
			cfg.Model = "m"
			s, err := newHooked(t, cfg, &fakeExec{err: c.err}, quiet, Deps{License: licensetest.Full(t)})
			if err != nil {
				t.Fatal(err)
			}
			defer stop(s)
			u, _ := url.Parse(gl.URL)
			ref := vcs.Ref{Platform: "gitlab", Host: u.Host, Repo: "g/app", Number: 1}
			// Auto false: someone asked for it, so a failure is posted.
			if err := s.enqueueReview(s.gitlabTarget(mustHost(t, s, u.Host), ""), ref, reviewOpts{Head: c.head}, false); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
			r := lastRecent(s)
			if (r.State == Done) != c.done || (comments.Load() == 0) != c.done {
				t.Errorf("record %+v, %d comments", r, comments.Load())
			}
			if c.done && !strings.Contains(r.Note, "but its result could not be read (read job logs: connection refused)") {
				t.Errorf("note: %q", r.Note)
			}
		})
	}
}
