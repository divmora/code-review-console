package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
)

// TestNodeGoneCommentsOnce: a review whose node keeps going away posts one
// failure comment, after the last try (issue #268).
func TestNodeGoneCommentsOnce(t *testing.T) {
	var mu sync.Mutex
	var comments []string
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/notes") {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			comments = append(comments, string(b))
			mu.Unlock()
		}
		if strings.HasSuffix(r.URL.Path, "/merge_requests/1") {
			_, _ = io.WriteString(w, `{"title":"x","state":"opened","sha":"aaaa","diff_refs":{"base_sha":"b","head_sha":"aaaa","start_sha":"b"}}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer gl.Close()
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: gl.URL, Token: "t", WebhookSecret: "s"}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	gone := &executor.TransientError{Reason: executor.ReasonNodeGone, Err: errors.New("the node running the review was shut down")}
	s, err := newHooked(t, cfg, &fakeExec{err: gone}, quiet, Deps{License: licensetest.Full(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer stop(s)
	s.queue.SetRetry(2, 10*time.Millisecond, 10*time.Millisecond)
	u, _ := url.Parse(gl.URL)
	ref := vcs.Ref{Platform: "gitlab", Host: u.Host, Repo: "g/app", Number: 1}
	if err := s.enqueueReview(s.gitlabTarget(mustHost(t, s, u.Host), ""), ref, reviewOpts{}, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(s.queue.Snapshot().Recent) == 1 })
	if r := lastRecent(s); r.State != Failed || r.Error != "node shut down: gave up after 3 tries: the node running the review was shut down" {
		t.Errorf("record %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(comments) != 1 || !strings.Contains(comments[0], "The review failed: the node running the review was shut down") {
		t.Errorf("want one comment, after the last try: %q", comments)
	}
}
