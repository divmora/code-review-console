package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
)

type fakeRenewer struct {
	calls []int64
	err   error
}

func (f *fakeRenewer) RenewToken(_ context.Context, hostID, credID int64, _ string) error {
	f.calls = append(f.calls, hostID, credID)
	return f.err
}

// TestRenewSettingsAndNow: the renewal settings are saved with a GitLab
// host (and refused on others), the host list shows where the renewal
// stands, and Renew now goes to the server (issue #214).
func TestRenewSettingsAndNow(t *testing.T) {
	e := setup(t, config.OIDC{AllowedEmails: []string{"admin@example.com"}})
	e.idp.as(map[string]any{"sub": "admin@example.com", "email": "admin@example.com", "email_verified": true})
	_ = e.login(t).Body.Close()
	csrf := e.csrf(t)
	r := &fakeRenewer{}
	e.adm.Renewer = r
	gl := e.addHost(t, hosts.GitLab, "https://gitlab.example.com", true)
	gh := e.addHost(t, hosts.GitHub, "https://api.github.com", true)

	body := map[string]any{"platform": "gitlab", "base_url": "https://gitlab.example.com", "enabled": true, "save_anyway": true,
		"settings": map[string]any{"renew": map[string]any{"auto": true, "days_before": 10, "lifetime_days": 60}}}
	if code, b := e.do(t, "PUT", "/admin/api/hosts/"+strconv.FormatInt(gl.ID, 10), csrf, body); code != http.StatusOK {
		t.Fatalf("save: %d %s", code, b)
	}
	saved, _ := e.adm.Hosts.Get(gl.ID)
	if saved.Renew != (hosts.Renewal{Auto: true, DaysBefore: 10, LifetimeDays: 60}) || saved.Token != "t" {
		t.Errorf("saved: %+v token %q", saved.Renew, saved.Token)
	}
	body = map[string]any{"platform": "github", "base_url": "https://api.github.com", "enabled": true, "save_anyway": true,
		"settings": map[string]any{"renew": map[string]any{"auto": true}}}
	if code, b := e.do(t, "PUT", "/admin/api/hosts/"+strconv.FormatInt(gh.ID, 10), csrf, body); code != http.StatusBadRequest || !strings.Contains(string(b), "GitLab tokens only") {
		t.Errorf("GitHub: %d %s", code, b)
	}

	// A failed renewal of this token shows on the host.
	ctx := context.Background()
	key := hosts.TokenKey(saved)
	if _, ok, _ := e.st.BeginTokenRenewal(ctx, key, "o", hosts.Fingerprint("t"), "auto", store.OwnerStale); !ok {
		t.Fatal("begin")
	}
	_ = e.st.UpdateTokenRenewal(ctx, key, "o", store.RenewRotating, "")
	_ = e.st.UpdateTokenRenewal(ctx, key, "o", store.RenewFailed, "GitLab answered HTTP 502 to the renewal")
	code, b := e.do(t, "GET", "/admin/api/hosts", "", nil)
	var list struct {
		Hosts []struct {
			ID      int64        `json:"id"`
			Renewal *renewalView `json:"renewal"`
		} `json:"hosts"`
	}
	if code != http.StatusOK || json.Unmarshal(b, &list) != nil {
		t.Fatalf("list: %d %s", code, b)
	}
	for _, h := range list.Hosts {
		switch h.ID {
		case gl.ID:
			if h.Renewal == nil || h.Renewal.State != "failed" || !strings.Contains(h.Renewal.Error, "502") {
				t.Errorf("GitLab renewal: %+v", h.Renewal)
			}
		case gh.ID:
			if h.Renewal != nil {
				t.Errorf("GitHub renewal: %+v", h.Renewal)
			}
		}
	}

	if code, b := e.do(t, "POST", "/admin/api/hosts/"+strconv.FormatInt(gl.ID, 10)+"/renew", csrf, nil); code != http.StatusAccepted || len(r.calls) != 2 || r.calls[0] != gl.ID {
		t.Errorf("renew now: %d %s %v", code, b, r.calls)
	}
	r.err = errors.New("the token is being renewed already")
	if code, b := e.do(t, "POST", "/admin/api/hosts/"+strconv.FormatInt(gl.ID, 10)+"/renew", csrf, nil); code != http.StatusConflict || !strings.Contains(string(b), "being renewed") {
		t.Errorf("refused: %d %s", code, b)
	}
}
