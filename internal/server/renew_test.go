package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/secrets"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/store/storetest"
)

// fakeGitLab answers the token endpoints the renewal uses: the token's
// details and self-rotation, revoking the old token like GitLab does.
type fakeGitLab struct {
	mu      sync.Mutex
	valid   map[string]bool
	expires map[string]string // token -> end date
	scopes  []string
	created string
	rotated []string // the expires_at of each rotation asked for
	next    int
	// fail answers rotations with this status; revoke also revokes the
	// old token before answering (a 5xx after GitLab rotated).
	fail   int
	revoke bool
	srv    *httptest.Server
}

func newFakeGitLab(t *testing.T, token string, expires time.Time) *fakeGitLab {
	f := &fakeGitLab{valid: map[string]bool{token: true}, expires: map[string]string{token: expires.Format("2006-01-02")},
		scopes: []string{"api"}, created: expires.AddDate(0, 0, -90).Format(time.RFC3339)}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok := r.Header.Get("PRIVATE-TOKEN")
	if !f.valid[tok] {
		http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v4/user":
		_, _ = w.Write([]byte(`{"username":"bot"}`))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v4/personal_access_tokens/self":
		_ = json.NewEncoder(w).Encode(map[string]any{"expires_at": f.expires[tok], "scopes": f.scopes, "created_at": f.created})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v4/personal_access_tokens/self/rotate":
		var body struct {
			ExpiresAt string `json:"expires_at"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.rotated = append(f.rotated, body.ExpiresAt)
		if f.revoke {
			delete(f.valid, tok)
		}
		if f.fail != 0 {
			w.WriteHeader(f.fail)
			_, _ = w.Write([]byte(`{"message":{"expires_at":["must be before 2027-01-01"]}}`))
			return
		}
		delete(f.valid, tok)
		f.next++
		nt := "glpat-new-" + string(rune('0'+f.next))
		f.valid[nt] = true
		f.expires[nt] = body.ExpiresAt
		_ = json.NewEncoder(w).Encode(map[string]any{"token": nt, "expires_at": body.ExpiresAt, "active": true})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitLab) rotations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.rotated...)
}

func fastRenewals(t *testing.T) {
	old := renewTimings
	renewTimings.grace, renewTimings.poll, renewTimings.saveWait = 10*time.Millisecond, 10*time.Millisecond, time.Millisecond
	t.Cleanup(func() { renewTimings = old })
}

// renewServer is a server whose hosts live in st (managed in the panel),
// with one GitLab host at gl.
func renewServer(t *testing.T, st *storetest.Memory, gl *fakeGitLab, token string) (*Server, hosts.Host) {
	t.Helper()
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, _ := config.Load("")
	cfg.GitLab = []config.GitLab{{BaseURL: gl.srv.URL, Token: token}}
	cfg.Models = map[string]config.ModelProfile{"m": {"provider": "ollama", "model": "x"}}
	cfg.Model = "m"
	box, err := secrets.New("a test passphrase that is long enough for a key")
	if err != nil {
		t.Fatal(err)
	}
	lic := licensetest.Full(t)
	reg := hosts.New(cfg, st, box, quiet)
	reg.Lic = lic
	if _, err := reg.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, &fakeExec{}, quiet, Deps{Store: st, Hosts: reg, License: lic, Box: box})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(s) })
	waitFor(t, func() bool { return st.OwnerSeen(s.owner) })
	h := s.hosts.Enabled(hosts.GitLab)[0]
	s.hosts.CheckTokenExpiry(context.Background(), h)
	return s, h
}

func renewalOf(t *testing.T, st store.Store, key string) store.TokenRenewal {
	t.Helper()
	rs, err := st.ListTokenRenewals(context.Background(), store.OwnerStale)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Token == key {
			return r
		}
	}
	return store.TokenRenewal{}
}

// TestRenewTokenRotatesAndSaves: the token is rotated with an explicit end
// date as long as the current token lasted, the new one is saved and used
// by jobs, and the audit entry has the dates, never the token.
func TestRenewTokenRotatesAndSaves(t *testing.T) {
	fastRenewals(t)
	end := time.Now().UTC().AddDate(0, 0, 5)
	gl := newFakeGitLab(t, "glpat-old", end)
	st := storetest.New()
	s, h := renewServer(t, st, gl, "glpat-old")
	ctx := context.Background()

	if err := s.renew(ctx, h, "admin@x"); err != nil {
		t.Fatal(err)
	}
	want := time.Now().UTC().AddDate(0, 0, 90).Format("2006-01-02")
	if got := gl.rotations(); len(got) != 1 || got[0] != want {
		t.Fatalf("rotations: %v, want one ending %s", got, want)
	}
	cur, _ := s.hosts.Get(h.ID)
	if cur.Token != "glpat-new-1" {
		t.Fatalf("saved token: %q", cur.Token)
	}
	if e, ok := s.hosts.TokenExpiryOf(h.ID); !ok || e.Expires.Format("2006-01-02") != want {
		t.Errorf("new expiry: %+v", e)
	}
	r := renewalOf(t, st, hosts.TokenKey(h))
	if r.State != store.RenewIdle || r.RenewedAt.IsZero() || r.Error != "" || r.By != "admin@x" {
		t.Errorf("renewal row: %+v", r)
	}
	entries, _ := st.ListAudit(ctx, 50)
	found := false
	for _, e := range entries {
		js, _ := json.Marshal(e.Detail)
		if strings.Contains(string(js), "glpat-") {
			t.Errorf("audit entry %s holds a token: %s", e.Action, js)
		}
		if e.Action == "host.token.renew" {
			found = true
			if !strings.Contains(string(js), end.Format("2006-01-02")) || !strings.Contains(string(js), want) || e.Actor != "admin@x" {
				t.Errorf("renew audit: %s by %s", js, e.Actor)
			}
		}
	}
	if !found {
		t.Error("no host.token.renew audit entry")
	}
	// A job that waited gets the new token.
	tgt := s.gitlabTarget(h, "grp/app")
	env, err := s.current(tgt, "grp/app").secrets(ctx)
	if err != nil || env["GITLAB_TOKEN"] != "glpat-new-1" {
		t.Errorf("job token after renewal: %q %v", env["GITLAB_TOKEN"], err)
	}
}

// TestRenewWaitsForRunningJobs: new jobs with the token are held and the
// rotation waits until running ones (on any replica) have finished.
func TestRenewWaitsForRunningJobs(t *testing.T) {
	fastRenewals(t)
	gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
	st := storetest.New()
	s, h := renewServer(t, st, gl, "glpat-old")
	ctx := context.Background()
	body, _ := json.Marshal(queuedPayload{Kind: "review", Platform: "gitlab", Host: h.Host, Repo: "grp/app", Number: 1, HostID: h.ID})
	if err := st.PutQueued(ctx, store.QueuedJob{ID: "running", Key: "k", Owner: "other-replica", Kind: "review", Payload: body}); err != nil {
		t.Fatal(err)
	}
	_ = st.StartQueued(ctx, "running")
	hold := s.tokenHold("gitlab", h.Host, h.ID, "grp/app")
	if why := hold(ctx); why != "" {
		t.Fatalf("held before a renewal: %q", why)
	}
	done := make(chan error, 1)
	go func() { done <- s.renew(ctx, h, RenewAuto) }()
	waitFor(t, func() bool { return hold(ctx) != "" })
	time.Sleep(100 * time.Millisecond)
	if n := len(gl.rotations()); n != 0 {
		t.Fatalf("rotated while a job ran: %d", n)
	}
	_ = st.DeleteQueued(ctx, "running")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := len(gl.rotations()); n != 1 {
		t.Fatalf("rotations: %d", n)
	}
	if why := hold(ctx); why != "" {
		t.Errorf("still held after the renewal: %q", why)
	}
}

// TestRenewFailures: a refusal leaves the old token in use and allows a
// later try; a rotation that may have revoked the token, or a new token
// that could not be saved, blocks the token for good (never rotated
// again) until a new one is saved by hand.
func TestRenewFailures(t *testing.T) {
	fastRenewals(t)
	ctx := context.Background()

	t.Run("refused", func(t *testing.T) {
		gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
		gl.fail = http.StatusBadRequest
		st := storetest.New()
		s, h := renewServer(t, st, gl, "glpat-old")
		err := s.renew(ctx, h, RenewAuto)
		if err == nil || !strings.Contains(err.Error(), "must be before 2027-01-01") {
			t.Fatalf("error: %v", err)
		}
		r := renewalOf(t, st, hosts.TokenKey(h))
		if r.State != store.RenewIdle || !strings.Contains(r.Error, "400") {
			t.Errorf("row: %+v", r)
		}
		gl.fail = 0
		if err := s.renew(ctx, h, RenewAuto); err != nil {
			t.Fatalf("a later try: %v", err)
		}
	})

	t.Run("unknown outcome", func(t *testing.T) {
		gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
		gl.fail, gl.revoke = http.StatusBadGateway, true
		st := storetest.New()
		s, h := renewServer(t, st, gl, "glpat-old")
		if err := s.renew(ctx, h, RenewAuto); err == nil {
			t.Fatal("no error")
		}
		r := renewalOf(t, st, hosts.TokenKey(h))
		if r.State != store.RenewFailed || !strings.Contains(r.Error, "paste it") {
			t.Errorf("row: %+v", r)
		}
		// Never rotated again with the same token: not automatically, not
		// with Renew now.
		if err := s.renew(ctx, h, RenewAuto); err == nil {
			t.Error("renewed again")
		}
		if err := s.RenewToken(ctx, h.ID, 0, "admin@x"); err == nil || !strings.Contains(err.Error(), "replace the token by hand") {
			t.Errorf("Renew now: %v", err)
		}
		if n := len(gl.rotations()); n != 1 {
			t.Fatalf("rotations: %d", n)
		}
		// A token saved by hand clears it.
		gl.mu.Lock()
		gl.valid["glpat-manual"], gl.expires["glpat-manual"], gl.fail, gl.revoke = true, time.Now().AddDate(0, 0, 3).Format("2006-01-02"), 0, false
		gl.mu.Unlock()
		h.Token = "glpat-manual"
		if _, err := s.hosts.Save(ctx, h, "admin@x"); err != nil {
			t.Fatal(err)
		}
		h, _ = s.hosts.Get(h.ID)
		if err := s.renew(ctx, h, RenewAuto); err != nil {
			t.Fatalf("after a manual token: %v", err)
		}
	})

	t.Run("not saved", func(t *testing.T) {
		gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
		st := storetest.New()
		s, h := renewServer(t, st, gl, "glpat-old")
		st.FailSaveRenewed = 100
		err := s.renew(ctx, h, RenewAuto)
		if err == nil || !strings.Contains(err.Error(), "could not save it") {
			t.Fatalf("error: %v", err)
		}
		if r := renewalOf(t, st, hosts.TokenKey(h)); r.State != store.RenewFailed {
			t.Errorf("row: %+v", r)
		}
		if st.FailSaveRenewed != 100-renewTimings.saves {
			t.Errorf("save tries: %d", 100-st.FailSaveRenewed)
		}
	})

	t.Run("saved on a later try", func(t *testing.T) {
		gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
		st := storetest.New()
		s, h := renewServer(t, st, gl, "glpat-old")
		st.FailSaveRenewed = 2
		if err := s.renew(ctx, h, RenewAuto); err != nil {
			t.Fatal(err)
		}
		if cur, _ := s.hosts.Get(h.ID); cur.Token != "glpat-new-1" {
			t.Errorf("token: %q", cur.Token)
		}
	})

	t.Run("database not writable", func(t *testing.T) {
		gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
		st := storetest.New()
		s, h := renewServer(t, st, gl, "glpat-old")
		st.FailRenewalWrites = true
		if err := s.renew(ctx, h, RenewAuto); err == nil {
			t.Fatal("no error")
		}
		if n := len(gl.rotations()); n != 0 {
			t.Errorf("rotated without a writable database: %d", n)
		}
	})
}

// TestRenewCredential renews a credential's token: saved on the credential,
// the host's own token untouched.
func TestRenewCredential(t *testing.T) {
	fastRenewals(t)
	gl := newFakeGitLab(t, "glpat-host", time.Now().AddDate(0, 0, 60))
	gl.valid["glpat-acme"], gl.expires["glpat-acme"] = true, time.Now().AddDate(0, 0, 4).Format("2006-01-02")
	st := storetest.New()
	s, h := renewServer(t, st, gl, "glpat-host")
	ctx := context.Background()
	c, err := s.hosts.SaveCredential(ctx, hosts.Credential{HostID: h.ID, Pattern: "acme", Enabled: true,
		Settings: hosts.CredentialSettings{Renew: hosts.Renewal{Auto: true, LifetimeDays: 30}}, CredentialSecrets: hosts.CredentialSecrets{Token: "glpat-acme"}}, "a@x")
	if err != nil {
		t.Fatal(err)
	}
	ch := s.hosts.ForRepo(h, "acme/app")
	s.hosts.CheckTokenExpiry(ctx, ch)
	due := s.renewalsDue(time.Now())
	if len(due) != 1 || due[0].Credential != c.ID {
		t.Fatalf("due: %+v", due)
	}
	if err := s.renew(ctx, due[0], RenewAuto); err != nil {
		t.Fatal(err)
	}
	if got := gl.rotations(); len(got) != 1 || got[0] != time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02") {
		t.Errorf("rotations: %v", got)
	}
	saved, _ := s.hosts.Credential(c.ID)
	own, _ := s.hosts.Get(h.ID)
	if saved.Token != "glpat-new-1" || own.Token != "glpat-host" {
		t.Errorf("credential %q host %q", saved.Token, own.Token)
	}
	if len(s.renewalsDue(time.Now())) != 0 {
		t.Error("still due after renewing")
	}
}

// TestRenewalsDue: only tokens with automatic renewal on, inside their
// window, that can rotate themselves.
func TestRenewalsDue(t *testing.T) {
	gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 20))
	st := storetest.New()
	s, h := renewServer(t, st, gl, "glpat-old")
	ctx := context.Background()
	if n := len(s.renewalsDue(time.Now())); n != 0 {
		t.Fatalf("due with renewal off: %d", n)
	}
	h.Renew = hosts.Renewal{Auto: true}
	if _, err := s.hosts.Save(ctx, h, "a@x"); err != nil {
		t.Fatal(err)
	}
	if n := len(s.renewalsDue(time.Now())); n != 0 {
		t.Errorf("due 20 days ahead with a 14-day window: %d", n)
	}
	if n := len(s.renewalsDue(time.Now().AddDate(0, 0, 7))); n != 1 {
		t.Errorf("not due 13 days ahead: %d", n)
	}
	gl.scopes = []string{"read_api"}
	s.hosts.CheckTokenExpiry(ctx, h)
	if n := len(s.renewalsDue(time.Now().AddDate(0, 0, 7))); n != 0 {
		t.Errorf("due without a scope that can rotate: %d", n)
	}
	h, _ = s.hosts.Get(h.ID)
	if why := s.hosts.RenewBlocker(h); !strings.Contains(why, "self_rotate") {
		t.Errorf("blocker: %q", why)
	}
}

// TestQueueHoldsJobs: a held job stays pending with the reason, then runs.
func TestQueueHoldsJobs(t *testing.T) {
	old := holdWait
	holdWait = 20 * time.Millisecond
	t.Cleanup(func() { holdWait = old })
	q := NewQueue(1, 10, time.Minute, 10, quiet)
	defer q.Shutdown(context.Background())
	var mu sync.Mutex
	held, ran := true, false
	err := q.Submit(&Job{Key: "k", Label: "k",
		Hold: func(context.Context) string {
			mu.Lock()
			defer mu.Unlock()
			if held {
				return "waiting for its token"
			}
			return ""
		},
		Run: func(context.Context, *Report) error { mu.Lock(); ran = true; mu.Unlock(); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		snap := q.Snapshot()
		return len(snap.Pending) == 1 && snap.Pending[0].Waiting == "waiting for its token"
	})
	mu.Lock()
	if ran {
		t.Error("ran while held")
	}
	held = false
	mu.Unlock()
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return ran })
}

// TestRenewalRetries: calls a renewal doesn't wait for get the new token
// after a 401 from the old one: a webhook-time GET is tried again at once,
// a short job is handed back to the queue as transient. A 401 with no
// renewal stays an error.
func TestRenewalRetries(t *testing.T) {
	fastRenewals(t)
	gl := newFakeGitLab(t, "glpat-old", time.Now().AddDate(0, 0, 3))
	st := storetest.New()
	s, h := renewServer(t, st, gl, "glpat-old")
	ctx := context.Background()
	old := s.gitlabTarget(h, "grp/app") // built before the renewal: old token
	var me struct {
		Username string `json:"username"`
	}
	run := s.renewSafe("gitlab", h.Host, h.ID, "grp/app", func(ctx context.Context, _ *Report) error {
		var v struct{}
		return s.hostGETOnce(ctx, h, old, "", gl.srv.URL+"/api/v4/user", &v)
	})

	// No renewal yet: nothing to retry. Revoke the token by hand to get a 401.
	gl.mu.Lock()
	delete(gl.valid, "glpat-old")
	gl.mu.Unlock()
	if err := s.hostGET(ctx, h, old, gl.srv.URL+"/api/v4/user", &me); !unauthorized(err) {
		t.Fatalf("hostGET without a renewal: %v", err)
	}
	if err := run(ctx, &Report{}); !unauthorized(err) || executor.Transient(err) != nil {
		t.Fatalf("job without a renewal: %v", err)
	}
	gl.mu.Lock()
	gl.valid["glpat-old"] = true
	gl.mu.Unlock()

	if err := s.renew(ctx, h, RenewAuto); err != nil {
		t.Fatal(err)
	}
	if err := s.hostGET(ctx, h, old, gl.srv.URL+"/api/v4/user", &me); err != nil || me.Username != "bot" {
		t.Fatalf("hostGET after the renewal: %v %+v", err, me)
	}
	err := run(ctx, &Report{})
	if te := executor.Transient(err); te == nil || te.Reason != reasonTokenRenewed || !unauthorized(err) {
		t.Fatalf("job after the renewal: %v", err)
	}
}
