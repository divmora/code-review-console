package expiry

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/ee/license/licensetest"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/secrets"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/store/storetest"
)

// TestRenewalWarnings: the expiry warning says why a renewal failed or
// that renewal is on, and a renewal that may have revoked the token is a
// warning of its own, until a new token is saved (issue #214).
func TestRenewalWarnings(t *testing.T) {
	box, _ := secrets.New("a test passphrase that is long enough for a key")
	lic := licensetest.Full(t)
	reg := hosts.New(&config.Config{}, storetest.New(), box, nil)
	reg.Lic = lic
	ctx := context.Background()
	if _, err := reg.Init(ctx); err != nil {
		t.Fatal(err)
	}
	h, err := reg.Save(ctx, hosts.Host{Platform: hosts.GitLab, BaseURL: "https://gitlab.example.com", Name: "GitLab", Enabled: true,
		Settings: hosts.Settings{Renew: hosts.Renewal{Auto: true}}, Secrets: hosts.Secrets{Token: "glpat-a"}}, "a@x")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	reg.RecordTokenExpiry(h, hosts.TokenExpiry{Known: true, Expires: now.Add(5 * 24 * time.Hour)})
	key, fp := hosts.TokenKey(h), hosts.Fingerprint("glpat-a")
	message := func(rs ...store.TokenRenewal) (string, string) {
		ws := hostWarnings(Renewals(All(lic.Status(), reg, now), reg, rs, now))
		if len(ws) != 1 {
			t.Fatalf("warnings: %+v", ws)
		}
		return ws[0].Severity, ws[0].Message
	}
	if sev, m := message(); sev != Warn || !strings.Contains(m, "Automatic renewal is on") {
		t.Errorf("planned: %s %s", sev, m)
	}
	if _, m := message(store.TokenRenewal{Token: key, Fingerprint: fp, Error: "GitLab refused the renewal (400)", ErrorAt: now}); !strings.Contains(m, "Automatic renewal failed: GitLab refused") {
		t.Errorf("failed try: %s", m)
	}
	broken := store.TokenRenewal{Token: key, Fingerprint: fp, State: store.RenewFailed, Error: "GitLab issued a new token but the console could not save it", ErrorAt: now}
	if sev, m := message(broken); sev != Bad || !strings.Contains(m, "could not save it") {
		t.Errorf("broken: %s %s", sev, m)
	}
	// Far from its end date, a broken renewal still warns.
	reg.RecordTokenExpiry(h, hosts.TokenExpiry{Known: true, Expires: now.Add(60 * 24 * time.Hour)})
	if sev, _ := message(broken); sev != Bad {
		t.Errorf("broken, far from the end date: %s", sev)
	}
	// A token saved by hand since: the failure was of the old one.
	broken.Fingerprint = hosts.Fingerprint("glpat-older")
	if ws := hostWarnings(Renewals(All(lic.Status(), reg, now), reg, []store.TokenRenewal{broken}, now)); len(ws) != 0 {
		t.Errorf("old token's failure: %+v", ws)
	}
}

func hostWarnings(ws []Warning) []Warning {
	var out []Warning
	for _, w := range ws {
		if w.Kind == "host" {
			out = append(out, w)
		}
	}
	return out
}
