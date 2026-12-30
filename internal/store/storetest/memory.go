// Package storetest provides an in-memory store.Store for tests.
package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/divmora/code-review-console/internal/clientip"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/store"
)

// Memory is a thread-safe in-memory store.Store.
type Memory struct {
	mu     sync.Mutex
	nextID int64
	// hostsVersion is bumped by every host and webhook write.
	hostsVersion int64
	repos        map[int64]*store.Repo
	rules        map[int64]*store.Rule
	hooks        []store.WebhookEvent
	changes      []store.ChangeRequest
	queued       map[string]store.QueuedJob
	owners       map[string]time.Time
	hosts        map[int64]*store.HostRow
	hooksEP      map[string]*store.WebhookEndpoint
	outcomes     map[string]store.FindingOutcome
	creds        map[int64]*store.HostCredential
	dashboards   map[int64]*store.Dashboard
	learns       []*store.Learning
	learnChecks  map[int64]time.Time // when each learning's facts were last checked
	jobs         []store.Job
	sessions     map[string]store.Session
	sessionID    int64
	seenKeys     map[string]time.Time
	audit        []store.AuditEntry
	models       map[string]store.ModelProfile
	settings     map[string][]byte
	renewals     map[string]*store.TokenRenewal
	// FailSaveRenewed makes the next n SaveRenewedToken calls fail, and
	// FailRenewalWrites every UpdateTokenRenewal (tests of issue #214).
	FailSaveRenewed   int
	FailRenewalWrites bool
}

// New returns an empty store.
func New() *Memory {
	return &Memory{repos: map[int64]*store.Repo{}, rules: map[int64]*store.Rule{}, hosts: map[int64]*store.HostRow{}, hooksEP: map[string]*store.WebhookEndpoint{}, sessions: map[string]store.Session{},
		models: map[string]store.ModelProfile{}, settings: map[string][]byte{}}
}

func (m *Memory) find(platform, host, path string) *store.Repo {
	platform, host, path = store.RepoKey(platform, host, path)
	for _, r := range m.repos {
		if r.Platform == platform && r.Host == host && r.Path == path {
			return r
		}
	}
	return nil
}

func (m *Memory) TouchRepo(_ context.Context, platform, host, path string) (*store.Repo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	r := m.find(platform, host, path)
	if r == nil {
		m.nextID++
		p, h, pa := store.RepoKey(platform, host, path)
		r = &store.Repo{ID: m.nextID, Platform: p, Host: h, Path: pa, Mode: store.ModeInherit, FirstSeen: now, UpdatedAt: now}
		m.repos[r.ID] = r
	}
	r.LastSeen = &now
	c := *r
	return &c, nil
}

func (m *Memory) FindRepo(_ context.Context, platform, host, path string) (*store.Repo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.find(platform, host, path); r != nil {
		c := *r
		return &c, nil
	}
	return nil, store.ErrNotFound
}

func (m *Memory) ListRepos(context.Context) ([]store.Repo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.Repo, 0, len(m.repos))
	for _, r := range m.repos {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) CreateRepo(_ context.Context, platform, host, path, mode string, actor string) (*store.Repo, error) {
	if !store.ValidMode(mode) {
		return nil, fmt.Errorf("mode %q: want inherit, enabled or disabled", mode)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.find(platform, host, path); r != nil {
		c := *r
		return &c, store.ErrDuplicate
	}
	m.nextID++
	p, h, pa := store.RepoKey(platform, host, path)
	r := &store.Repo{ID: m.nextID, Platform: p, Host: h, Path: pa, FirstSeen: time.Now()}
	m.repos[r.ID] = r
	r.Mode, r.UpdatedBy, r.UpdatedAt = mode, actor, time.Now()
	m.addAudit(actor, "repo.create", r.Platform+":"+r.Host+"/"+r.Path, map[string]any{"mode": mode})
	c := *r
	return &c, nil
}

func (m *Memory) UpdateRepo(_ context.Context, id int64, mode string, settings config.Overrides, actor string) (*store.Repo, error) {
	if !store.ValidMode(mode) {
		return nil, fmt.Errorf("mode %q: want inherit, enabled or disabled", mode)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.repos[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	before := *r
	r.Mode, r.Settings, r.UpdatedBy, r.UpdatedAt = mode, settings, actor, time.Now()
	m.addAudit(actor, "repo.update", r.Platform+":"+r.Host+"/"+r.Path, map[string]any{
		"before": map[string]any{"mode": before.Mode}, "after": map[string]any{"mode": mode},
	})
	c := *r
	return &c, nil
}

func (m *Memory) DeleteRepo(_ context.Context, id int64, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.repos[id]
	if !ok {
		return store.ErrNotFound
	}
	delete(m.repos, id)
	detail := map[string]any{"mode": r.Mode, "settings": r.Settings}
	var lost []map[string]string
	for _, d := range m.dashboards {
		if slices.ContainsFunc(d.Repos, func(x store.DashboardRepo) bool { return x.ID == id }) {
			lost = append(lost, map[string]string{"slug": d.Slug, "title": d.Title})
		}
		d.Repos = slices.DeleteFunc(d.Repos, func(x store.DashboardRepo) bool { return x.ID == id })
	}
	if len(lost) > 0 {
		sort.Slice(lost, func(i, j int) bool { return lost[i]["title"]+lost[i]["slug"] < lost[j]["title"]+lost[j]["slug"] })
		detail["dashboards"] = lost
	}
	m.addAudit(actor, "repo.delete", r.Platform+":"+r.Host+"/"+r.Path, detail)
	return nil
}

func (m *Memory) ListRules(context.Context) ([]store.Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.Rule, 0, len(m.rules))
	for _, r := range m.rules {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pattern < out[j].Pattern })
	return out, nil
}

func (m *Memory) CreateRule(_ context.Context, in store.Rule, actor string) (*store.Rule, error) {
	pattern, err := store.NormalizePattern(in.Pattern)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, h, _ := store.RepoKey(in.Platform, in.Host, "")
	var r *store.Rule
	for _, x := range m.rules {
		if x.Platform == p && x.Host == h && x.Pattern == pattern {
			r = x
		}
	}
	if r == nil {
		m.nextID++
		r = &store.Rule{ID: m.nextID, Platform: p, Host: h, Pattern: pattern}
		m.rules[r.ID] = r
	}
	r.Enabled, r.RequireReviewer, r.SkipBranchSync, r.ScoreLabels, r.CommitStatus, r.Approve = in.Enabled, in.RequireReviewer, in.SkipBranchSync, in.ScoreLabels, in.CommitStatus, in.Approve
	r.Settings, r.UpdatedBy, r.UpdatedAt = in.Settings, actor, time.Now()
	m.addAudit(actor, "rule.create", p+":"+h+"/"+pattern, map[string]any{"enabled": in.Enabled})
	c := *r
	return &c, nil
}

func (m *Memory) UpdateRule(_ context.Context, id int64, in store.Rule, actor string) (*store.Rule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rules[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	r.Enabled, r.RequireReviewer, r.SkipBranchSync, r.ScoreLabels, r.CommitStatus, r.Approve = in.Enabled, in.RequireReviewer, in.SkipBranchSync, in.ScoreLabels, in.CommitStatus, in.Approve
	r.Settings, r.UpdatedBy, r.UpdatedAt = in.Settings, actor, time.Now()
	m.addAudit(actor, "rule.update", r.Platform+":"+r.Host+"/"+r.Pattern, map[string]any{"enabled": in.Enabled})
	c := *r
	return &c, nil
}

func (m *Memory) DeleteRule(_ context.Context, id int64, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rules[id]
	if !ok {
		return store.ErrNotFound
	}
	delete(m.rules, id)
	m.addAudit(actor, "rule.delete", r.Platform+":"+r.Host+"/"+r.Pattern, map[string]any{})
	return nil
}

func (m *Memory) ListHosts(context.Context) ([]store.HostRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.HostRow{}
	for _, h := range m.hosts {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Platform+out[i].Host < out[j].Platform+out[j].Host })
	return out, nil
}

func (m *Memory) PutHost(_ context.Context, in store.HostRow, actor string) (*store.HostRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hostsVersion++
	in.Platform, in.Host = strings.ToLower(in.Platform), strings.ToLower(in.Host)
	var h *store.HostRow
	for _, x := range m.hosts {
		if x.Platform == in.Platform && x.Host == in.Host {
			h = x
		}
	}
	if h == nil {
		m.nextID++
		h = &store.HostRow{ID: m.nextID}
		m.hosts[h.ID] = h
	}
	id := h.ID
	*h = in
	h.ID, h.UpdatedBy, h.UpdatedAt = id, actor, time.Now()
	if len(h.Config) == 0 {
		h.Config = json.RawMessage("{}")
	}
	m.addAudit(actor, "host.put", h.Platform+":"+h.Host, map[string]any{"after": map[string]any{"name": h.Name, "enabled": h.Enabled}, "secrets_changed": nonNilList(h.SecretsChanged)})
	c := *h
	return &c, nil
}

func (m *Memory) DeleteHost(_ context.Context, id int64, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hostsVersion++
	h, ok := m.hosts[id]
	if !ok {
		return store.ErrNotFound
	}
	delete(m.hosts, id)
	for k, e := range m.hooksEP {
		if e.HostID == id {
			delete(m.hooksEP, k)
		}
	}
	for k, c := range m.creds {
		if c.HostID == id {
			delete(m.creds, k)
		}
	}
	m.addAudit(actor, "host.delete", h.Platform+":"+h.Host, map[string]any{})
	return nil
}

func (m *Memory) ListDashboards(context.Context) ([]store.Dashboard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Dashboard{}
	for _, d := range m.dashboards {
		c := *d
		c.Repos = m.dashboardRepos(d.Repos)
		c.Patterns = append([]store.DashboardPattern{}, d.Patterns...)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Slug == "default") != (out[j].Slug == "default") {
			return out[i].Slug == "default"
		}
		return out[i].Title+out[i].Slug < out[j].Title+out[j].Slug
	})
	return out, nil
}

// dashboardRepos fills in attached repositories that still exist.
func (m *Memory) dashboardRepos(in []store.DashboardRepo) []store.DashboardRepo {
	out := []store.DashboardRepo{}
	for _, x := range in {
		if r, ok := m.repos[x.ID]; ok {
			out = append(out, store.DashboardRepo{ID: r.ID, Platform: r.Platform, Host: r.Host, Path: r.Path})
		}
	}
	return out
}

func (m *Memory) PutDashboard(_ context.Context, in store.Dashboard, actor string) (*store.Dashboard, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.dashboards {
		if d.Slug == in.Slug && d.ID != in.ID {
			return nil, store.ErrDuplicate
		}
	}
	now := time.Now()
	d, ok := m.dashboards[in.ID]
	action := "dashboard.update"
	if in.ID != 0 && !ok {
		return nil, store.ErrNotFound
	}
	if in.ID == 0 {
		m.nextID++
		d = &store.Dashboard{ID: m.nextID, CreatedAt: now, CreatedBy: actor}
		if m.dashboards == nil {
			m.dashboards = map[int64]*store.Dashboard{}
		}
		m.dashboards[d.ID] = d
		action = "dashboard.create"
	}
	id, created, by := d.ID, d.CreatedAt, d.CreatedBy
	*d = in
	d.ID, d.CreatedAt, d.CreatedBy, d.UpdatedAt, d.UpdatedBy, d.TokenChange = id, created, by, now, actor, ""
	d.Repos = m.dashboardRepos(in.Repos)
	d.Patterns = append([]store.DashboardPattern{}, in.Patterns...)
	m.addAudit(actor, action, d.Slug, map[string]any{"after": map[string]any{"slug": d.Slug, "access": d.Access, "repos": len(d.Repos), "patterns": len(d.Patterns), "token": d.TokenHash != ""}, "token_change": in.TokenChange})
	if in.TokenChange == "rotated" || in.TokenChange == "set" {
		m.addAudit(actor, "dashboard.token.rotate", d.Slug, map[string]any{})
	}
	c := *d
	return &c, nil
}

func (m *Memory) DeleteDashboard(_ context.Context, id int64, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.dashboards[id]
	if !ok {
		return store.ErrNotFound
	}
	delete(m.dashboards, id)
	m.addAudit(actor, "dashboard.delete", d.Slug, map[string]any{})
	return nil
}

func (m *Memory) ListHostCredentials(context.Context) ([]store.HostCredential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.HostCredential{}
	for _, c := range m.creds {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HostID != out[j].HostID {
			return out[i].HostID < out[j].HostID
		}
		return out[i].Pattern < out[j].Pattern
	})
	return out, nil
}

func (m *Memory) PutHostCredential(_ context.Context, in store.HostCredential, actor string) (*store.HostCredential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.hosts[in.HostID]; !ok {
		return nil, store.ErrNotFound
	}
	for _, c := range m.creds {
		if c.HostID == in.HostID && c.Pattern == in.Pattern && c.ID != in.ID {
			return nil, store.ErrDuplicate
		}
	}
	now := time.Now()
	c, ok := m.creds[in.ID]
	if in.ID != 0 && (!ok || c.HostID != in.HostID) {
		return nil, store.ErrNotFound
	}
	if in.ID == 0 {
		m.nextID++
		c = &store.HostCredential{ID: m.nextID, HostID: in.HostID, CreatedAt: now, CreatedBy: actor}
		if m.creds == nil {
			m.creds = map[int64]*store.HostCredential{}
		}
		m.creds[c.ID] = c
	}
	m.hostsVersion++
	c.Name, c.Pattern, c.Enabled, c.Config, c.Secrets, c.UpdatedAt, c.UpdatedBy = in.Name, in.Pattern, in.Enabled, in.Config, in.Secrets, now, actor
	m.addAudit(actor, "credential.put", strconv.FormatInt(c.ID, 10), map[string]any{"after": map[string]any{"host_id": c.HostID, "name": c.Name, "pattern": c.Pattern, "enabled": c.Enabled}, "secrets_changed": nonNilList(in.SecretsChanged)})
	out := *c
	return &out, nil
}

func (m *Memory) DeleteHostCredential(_ context.Context, id int64, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.creds[id]
	if !ok {
		return store.ErrNotFound
	}
	m.hostsVersion++
	delete(m.creds, id)
	m.addAudit(actor, "credential.delete", strconv.FormatInt(id, 10), map[string]any{"host_id": c.HostID, "pattern": c.Pattern})
	return nil
}

func (m *Memory) ListWebhookEndpoints(context.Context) ([]store.WebhookEndpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.WebhookEndpoint{}
	for _, e := range m.hooksEP {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].HostID != out[j].HostID {
			return out[i].HostID < out[j].HostID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt) || (out[i].CreatedAt.Equal(out[j].CreatedAt) && out[i].ID < out[j].ID)
	})
	return out, nil
}

func (m *Memory) PutWebhookEndpoint(_ context.Context, in store.WebhookEndpoint, actor string) (*store.WebhookEndpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hostsVersion++
	if _, ok := m.hosts[in.HostID]; !ok {
		return nil, store.ErrNotFound
	}
	now := time.Now()
	e, ok := m.hooksEP[in.ID]
	if ok && e.HostID != in.HostID {
		return nil, store.ErrNotFound
	}
	if !ok {
		e = &store.WebhookEndpoint{ID: in.ID, HostID: in.HostID, CreatedAt: now, CreatedBy: actor}
		m.hooksEP[in.ID] = e
	}
	e.Name, e.Enabled, e.Secrets, e.UpdatedAt, e.UpdatedBy, e.AcceptSecretToken = in.Name, in.Enabled, in.Secrets, now, actor, in.AcceptSecretToken
	m.addAudit(actor, "webhook.put", e.ID, map[string]any{"after": map[string]any{"host_id": e.HostID, "name": e.Name, "enabled": e.Enabled, "accept_secret_token": e.AcceptSecretToken}, "secrets_changed": nonNilList(in.SecretsChanged)})
	c := *e
	return &c, nil
}

func (m *Memory) DeleteWebhookEndpoint(_ context.Context, id string, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hostsVersion++
	e, ok := m.hooksEP[id]
	if !ok {
		return store.ErrNotFound
	}
	delete(m.hooksEP, id)
	m.addAudit(actor, "webhook.delete", id, map[string]any{"host_id": e.HostID, "name": e.Name})
	return nil
}

func (m *Memory) ListLearnings(context.Context) ([]store.Learning, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Learning{}
	for _, l := range m.learns {
		out = append(out, *l)
	}
	return out, nil
}

func (m *Memory) CreateLearning(_ context.Context, in store.Learning, actor string) (*store.Learning, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if in.SourceRef != "" {
		for _, l := range m.learns {
			if l.SourceRef == in.SourceRef {
				return nil, store.ErrDuplicate
			}
		}
	}
	m.nextID++
	in.ID, in.CreatedAt, in.UpdatedAt, in.UpdatedBy = m.nextID, time.Now(), time.Now(), actor
	in.Platform, in.Host, in.SourceRepo = strings.ToLower(in.Platform), strings.ToLower(in.Host), strings.ToLower(in.SourceRepo)
	c := in
	m.learns = append(m.learns, &c)
	m.addAudit(actor, "learning.create", in.Platform+":"+in.Host+"/"+in.Scope, map[string]any{"text": in.Text})
	out := in
	return &out, nil
}

func (m *Memory) UpdateLearning(_ context.Context, in store.Learning, actor string) (*store.Learning, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.learns {
		if l.ID == in.ID {
			before := *l
			if in.Status != store.LearningDisabled {
				in.Reason, in.ReasonNote = "", ""
			}
			if l.Path != in.Path || l.Scope != in.Scope {
				l.PathMissingAt = nil
				delete(m.learnChecks, l.ID)
			}
			l.Scope, l.Text, l.Path, l.Status, l.UpdatedBy, l.UpdatedAt = in.Scope, in.Text, in.Path, in.Status, actor, time.Now()
			l.Reason, l.ReasonNote, l.PROnly = in.Reason, in.ReasonNote, in.PROnly && l.SourceNumber > 0
			m.addAudit(actor, store.LearningUpdateAction(&before, l), l.Platform+":"+l.Host+"/"+l.Scope, map[string]any{"text": l.Text, "reason": l.Reason, "reason_note": l.ReasonNote})
			c := *l
			return &c, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *Memory) DeleteLearning(_ context.Context, id int64, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, l := range m.learns {
		if l.ID == id {
			m.learns = append(m.learns[:i], m.learns[i+1:]...)
			m.addAudit(actor, "learning.delete", l.Platform+":"+l.Host+"/"+l.Scope, map[string]any{})
			return nil
		}
	}
	return store.ErrNotFound
}

func (m *Memory) SetLearningSource(_ context.Context, platform, host, repo string, number int, state string, at time.Time) (int, error) {
	platform, host, repo = store.RepoKey(platform, host, repo)
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, l := range m.learns {
		if l.Platform != platform || l.Host != host || l.SourceRepo != repo || l.SourceNumber != number || l.SourceState == store.SourceMerged {
			continue
		}
		if l.SourceState != state {
			l.SourceState, l.SourceClosedAt = state, nil
			if state != store.SourceOpen {
				l.SourceClosedAt = &at
			}
		}
		if state == store.SourceMerged && l.PROnly && l.Status != store.LearningDisabled {
			l.Status, l.Reason, l.ReasonNote = store.LearningDisabled, store.ReasonOutdated, store.MergedNote
			l.UpdatedBy, l.UpdatedAt = store.LearningBot, time.Now()
			m.addAudit(store.LearningBot, "learning.update", l.Platform+":"+l.Host+"/"+l.Scope, map[string]any{"text": l.Text, "reason": l.Reason})
			n++
		}
	}
	return n, nil
}

func (m *Memory) ClaimLearningChecks(_ context.Context, before time.Time, limit int) ([]store.Learning, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.learnChecks == nil {
		m.learnChecks = map[int64]time.Time{}
	}
	var out []store.Learning
	for _, l := range m.learns {
		if len(out) == limit {
			break
		}
		if l.Status == store.LearningDisabled || !m.learnChecks[l.ID].Before(before) ||
			(l.Path == "" && (l.SourceNumber == 0 || l.SourceState == store.SourceMerged)) {
			continue
		}
		m.learnChecks[l.ID] = time.Now()
		out = append(out, *l)
	}
	return out, nil
}

func (m *Memory) SetLearningPath(_ context.Context, id int64, path string, missing bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.learns {
		if l.ID == id && l.Path == path {
			if now := time.Now(); !missing {
				l.PathMissingAt = nil
			} else if l.PathMissingAt == nil {
				l.PathMissingAt = &now
			}
		}
	}
	return nil
}

func (m *Memory) InsertWebhookEvents(_ context.Context, events []store.WebhookEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range events {
		m.nextID++
		e.ID = m.nextID
		if e.ReceivedAt.IsZero() {
			e.ReceivedAt = time.Now()
		}
		m.hooks = append(m.hooks, e)
	}
	return nil
}

func (m *Memory) HookStats(context.Context) ([]store.HostHookStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	by := map[string]*store.HostHookStats{}
	var keys []string
	for _, e := range m.hooks {
		if (e.Auth != "signature" && e.Auth != "token") || e.Host == "" {
			continue
		}
		k := e.Platform + ":" + e.Host
		s := by[k]
		if s == nil {
			s = &store.HostHookStats{Platform: e.Platform, Host: e.Host}
			by[k] = s
			keys = append(keys, k)
		}
		s.Verified++
		if slices.Contains(store.CommentKinds, e.Kind) || e.Event == "Note Hook" {
			s.Comments++
		}
		if e.Event == "System Hook" {
			s.SystemHook++
		}
	}
	sort.Strings(keys)
	out := []store.HostHookStats{}
	for _, k := range keys {
		out = append(out, *by[k])
	}
	return out, nil
}

func (m *Memory) ListWebhookEvents(_ context.Context, f store.WebhookFilter) ([]store.WebhookEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.Limit <= 0 {
		f.Limit = 100
	}
	out := []store.WebhookEvent{}
	for i := len(m.hooks) - 1; i >= 0 && len(out) < f.Limit; i-- {
		e := m.hooks[i]
		if (f.Platform != "" && e.Platform != f.Platform) || (f.Outcome != "" && e.Outcome != f.Outcome) ||
			(f.Project != "" && !strings.Contains(strings.ToLower(e.Project), strings.ToLower(f.Project))) ||
			(f.BeforeID > 0 && e.ID >= f.BeforeID) || (f.Endpoint != "" && e.Endpoint != f.Endpoint) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func (m *Memory) EndpointHookStats(_ context.Context, since time.Time) ([]store.EndpointHookStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	by := map[string]*store.EndpointHookStats{}
	var order []string
	for i := len(m.hooks) - 1; i >= 0; i-- {
		e := m.hooks[i]
		if e.Endpoint == "" {
			continue
		}
		st := by[e.Endpoint]
		if st == nil {
			last := e
			st = &store.EndpointHookStats{Endpoint: e.Endpoint, Last: &last}
			by[e.Endpoint] = st
			order = append(order, e.Endpoint)
		}
		if e.ReceivedAt.Before(since) {
			continue
		}
		if e.Outcome == store.HookRejected || e.Outcome == store.HookError {
			st.Rejected++
		} else {
			st.Accepted++
		}
	}
	out := []store.EndpointHookStats{}
	for _, id := range order {
		out = append(out, *by[id])
	}
	return out, nil
}

func (m *Memory) CountWebhookEvents(_ context.Context, since time.Time) (map[string]int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int{}
	for _, e := range m.hooks {
		if !e.ReceivedAt.Before(since) {
			out[e.Outcome]++
		}
	}
	return out, nil
}

func (m *Memory) MarkSeen(_ context.Context, key string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seenKeys == nil {
		m.seenKeys = map[string]time.Time{}
	}
	if t, ok := m.seenKeys[key]; ok && time.Since(t) < ttl {
		return false, nil
	}
	m.seenKeys[key] = time.Now()
	return true, nil
}

func (m *Memory) PruneSeen(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for k, t := range m.seenKeys {
		if t.Before(before) {
			delete(m.seenKeys, k)
			n++
		}
	}
	return n, nil
}

func (m *Memory) PruneWebhookEvents(_ context.Context, before time.Time, keep int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var kept []store.WebhookEvent
	for _, e := range m.hooks {
		if !e.ReceivedAt.Before(before) {
			kept = append(kept, e)
		}
	}
	if len(kept) > keep {
		kept = kept[len(kept)-keep:]
	}
	n := int64(len(m.hooks) - len(kept))
	m.hooks = kept
	return n, nil
}

func (m *Memory) InsertJob(_ context.Context, j store.Job) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	j.ID = m.nextID
	if j.Approval == "" {
		j.Approval = store.ApprovalOf(j.Result)
	}
	m.jobs = append(m.jobs, j)
	return j.ID, nil
}

func (m *Memory) RecentJobs(ctx context.Context, limit int) ([]store.Job, error) {
	return m.ListJobs(ctx, store.JobFilter{Limit: limit})
}

func (m *Memory) ListJobs(_ context.Context, f store.JobFilter) ([]store.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.Limit <= 0 {
		f.Limit = 100
	}
	out := []store.Job{}
	for i := len(m.jobs) - 1; i >= 0 && len(out) < f.Limit; i-- {
		j := m.jobs[i]
		if !jobMatches(j, f) {
			continue
		}
		j.Result = nil
		out = append(out, j)
	}
	return out, nil
}

func jobMatches(j store.Job, f store.JobFilter) bool {
	return (f.Platform == "" || j.Platform == f.Platform) && (f.Repo == "" || strings.EqualFold(j.Repo, f.Repo)) &&
		(f.Host == "" || strings.EqualFold(j.Host, f.Host)) &&
		(f.RepoLike == "" || strings.Contains(strings.ToLower(j.Repo), strings.ToLower(f.RepoLike))) &&
		(f.State == "" || j.State == f.State) && (f.Kind == "" || j.Kind == f.Kind || f.Kind == store.KindMR && j.Kind != store.KindLabels) && (f.Trigger == "" || j.Trigger == f.Trigger) &&
		(f.From.IsZero() || !j.Finished.Before(f.From)) && (f.To.IsZero() || j.Finished.Before(f.To)) &&
		(f.BeforeID == 0 || j.ID < f.BeforeID) && scoreMatches(j, f) && findingMatches(j, f) &&
		(f.Approval == "" || j.Approval == f.Approval) &&
		(f.Ended == "" || (f.Ended == "any" && j.Ended != "") || j.Ended == f.Ended) &&
		(f.Label == "" || hasLabel(j.Labels, f.Label))
}

func findingMatches(j store.Job, f store.JobFilter) bool {
	if f.Severity == "" && f.Category == "" {
		return true
	}
	for _, c := range store.CountFindings(j.Result) {
		if (f.Severity == "" || f.Severity == "any" || strings.EqualFold(c.Severity, f.Severity)) &&
			(f.Category == "" || strings.EqualFold(c.Category, strings.TrimSpace(f.Category))) {
			return true
		}
	}
	return false
}

func scoreMatches(j store.Job, f store.JobFilter) bool {
	if f.ScoreBelow <= 0 {
		return true
	}
	if j.Scores == nil {
		return false
	}
	if f.ScoreKind == "quality" || f.ScoreKind == "security" || f.ScoreKind == "maintainability" {
		return j.Scores.Get(f.ScoreKind) < f.ScoreBelow
	}
	return min(j.Scores.Quality, j.Scores.Security, j.Scores.Maintainability) < f.ScoreBelow
}

func addScores(p *store.MetricPoint, s *store.Scores) {
	if s == nil {
		return
	}
	p.Scored++
	p.QualitySum += int64(s.Quality)
	p.SecuritySum += int64(s.Security)
	p.MaintainabilitySum += int64(s.Maintainability)
}

func (m *Memory) RepoScores(_ context.Context, since time.Time) ([]store.RepoScore, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.RepoScore{}
	idx := map[string]int{}
	for i := len(m.jobs) - 1; i >= 0; i-- { // newest first: the first seen is the latest
		j := m.jobs[i]
		if j.Scores == nil {
			continue
		}
		key := j.Platform + "|" + strings.ToLower(j.Host) + "|" + strings.ToLower(j.Repo)
		k, ok := idx[key]
		if !ok {
			k = len(out)
			idx[key] = k
			out = append(out, store.RepoScore{Platform: j.Platform, Host: strings.ToLower(j.Host), Repo: strings.ToLower(j.Repo),
				Number: j.Number, At: j.Finished, Latest: *j.Scores, Trend: []store.MetricPoint{}})
		}
		if j.Finished.Before(since) {
			continue
		}
		f := j.Finished.UTC()
		day := time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, time.UTC)
		r := &out[k]
		if n := len(r.Trend); n == 0 || !r.Trend[0].Bucket.Equal(day) {
			r.Trend = append([]store.MetricPoint{{Bucket: day}}, r.Trend...)
		}
		addScores(&r.Trend[0], j.Scores)
	}
	sort.Slice(out, func(a, b int) bool {
		return out[a].Platform+out[a].Host+out[a].Repo < out[b].Platform+out[b].Host+out[b].Repo
	})
	return out, nil
}

func (m *Memory) GetJob(_ context.Context, id int64) (*store.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.ID == id {
			c := j
			return &c, nil
		}
	}
	return nil, store.ErrNotFound
}

// Metrics computes rollups on the fly (the Postgres store keeps them).
func (m *Memory) Metrics(_ context.Context, f store.MetricsFilter) ([]store.MetricPoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	trunc := func(t time.Time) time.Time {
		t = t.UTC()
		switch f.Granularity {
		case store.Hourly:
			return t.Truncate(time.Hour)
		case store.Monthly:
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		}
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	by := map[time.Time]*store.MetricPoint{}
	for _, j := range m.jobs {
		if j.Finished.Before(f.From) || !j.Finished.Before(f.To) || (f.Platform != "" && j.Platform != f.Platform) ||
			(f.Host != "" && !strings.EqualFold(j.Host, f.Host)) || (f.Repo != "" && !strings.EqualFold(j.Repo, f.Repo)) {
			continue
		}
		b := trunc(j.Finished)
		p := by[b]
		if p == nil {
			p = &store.MetricPoint{Bucket: b}
			by[b] = p
		}
		p.Jobs++
		switch j.State {
		case "done":
			p.Done++
		case "skipped":
			p.Skipped++
		case "failed":
			p.Failed++
		}
		p.Comments += j.Comments
		p.Files += j.Files
		p.TokensIn += int64(j.TokensIn)
		p.TokensOut += int64(j.TokensOut)
		if !j.Started.IsZero() {
			p.DurationMS += j.Finished.Sub(j.Started).Milliseconds()
		}
		addScores(p, j.Scores)
	}
	out := []store.MetricPoint{}
	for _, p := range by {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Bucket.Before(out[k].Bucket) })
	return out, nil
}

func (m *Memory) TokensUsed(_ context.Context, at time.Time, platform, host, repo string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	day := time.Date(at.UTC().Year(), at.UTC().Month(), at.UTC().Day(), 0, 0, 0, 0, time.UTC)
	var n int64
	for _, j := range m.jobs {
		f := j.Finished.UTC()
		if f.Before(day) || !f.Before(day.Add(24*time.Hour)) {
			continue
		}
		if repo != "" && (j.Platform != platform || !strings.EqualFold(j.Host, host) || !strings.EqualFold(j.Repo, repo)) {
			continue
		}
		n += int64(j.TokensIn + j.TokensOut)
	}
	return n, nil
}

func (m *Memory) PruneJobs(_ context.Context, before, _ time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var kept []store.Job
	for _, j := range m.jobs {
		if !j.Finished.Before(before) {
			kept = append(kept, j)
		}
	}
	n := int64(len(m.jobs) - len(kept))
	m.jobs = kept
	return n, nil
}

func (m *Memory) ListModelProfiles(context.Context) ([]store.ModelProfile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.ModelProfile{}
	for _, p := range m.models {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) PutModelProfile(_ context.Context, name string, cfg config.ModelProfile, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg = cfg.WithoutKey()
	m.models[name] = store.ModelProfile{Name: name, Config: cfg, UpdatedAt: time.Now(), UpdatedBy: actor}
	m.addAudit(actor, "model.put", name, cfg)
	return nil
}

func (m *Memory) DeleteModelProfile(_ context.Context, name string, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.models[name]; !ok {
		return store.ErrNotFound
	}
	delete(m.models, name)
	m.addAudit(actor, "model.delete", name, map[string]any{})
	return nil
}

func (m *Memory) GetSetting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *Memory) PutSetting(ctx context.Context, key string, value any, actor string) error {
	return m.PutSettingAudited(ctx, key, value, value, actor)
}

func (m *Memory) PutSettingAudited(ctx context.Context, key string, value, detail any, actor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	js, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.settings[key] = js
	m.addAudit(actor, "setting.put", key, detail)
	m.stampAudit(ctx)
	return nil
}

func (m *Memory) CreateSession(_ context.Context, idHash []byte, s store.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionID++
	s.ID, s.Created, s.LastSeen = m.sessionID, time.Now(), time.Now()
	if s.Groups == nil {
		s.Groups = []string{}
	}
	m.sessions[string(idHash)] = s
	return nil
}

func (m *Memory) GetSession(_ context.Context, idHash []byte) (*store.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[string(idHash)]
	if !ok || time.Now().After(s.Expires) {
		return nil, store.ErrNotFound
	}
	return &s, nil
}

func (m *Memory) DeleteSession(_ context.Context, idHash []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, string(idHash))
	return nil
}

func (m *Memory) ListSessions(context.Context) ([]store.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.Session{}
	for _, s := range m.sessions {
		if time.Now().Before(s.Expires) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Memory) DeleteSessionByID(_ context.Context, id int64) (*store.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, s := range m.sessions {
		if s.ID == id && time.Now().Before(s.Expires) {
			delete(m.sessions, k)
			return &s, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *Memory) DeleteOtherSessions(_ context.Context, keep []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k := range m.sessions {
		if k != string(keep) {
			delete(m.sessions, k)
			n++
		}
	}
	return n, nil
}

func (m *Memory) addAudit(actor, action, target string, detail any) {
	js, _ := json.Marshal(detail)
	m.audit = append(m.audit, store.AuditEntry{ID: int64(len(m.audit) + 1), At: time.Now(), Actor: actor, Action: action, Target: target, Detail: js})
}

func (m *Memory) Audit(ctx context.Context, actor, action, target string, detail any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addAudit(actor, action, target, detail)
	m.stampAudit(ctx)
	return nil
}

// stampAudit adds the request's client to the newest audit entry.
func (m *Memory) stampAudit(ctx context.Context) {
	if len(m.audit) > 0 {
		c := clientip.From(ctx)
		m.audit[len(m.audit)-1].IP, m.audit[len(m.audit)-1].UserAgent = c.IP, c.UserAgent
	}
}

func (m *Memory) TouchSession(_ context.Context, idHash []byte, ip string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[string(idHash)]
	if !ok || time.Since(s.LastSeen) < time.Minute {
		return nil
	}
	s.LastSeen = time.Now()
	if ip != "" {
		s.IP = ip
	}
	m.sessions[string(idHash)] = s
	return nil
}

func (m *Memory) CreateChangeRequest(ctx context.Context, c store.ChangeRequest) (*store.ChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	c.ID, c.RequestedAt, c.Status = m.nextID, time.Now(), store.ChangePending
	if len(c.Preview) == 0 {
		c.Preview = json.RawMessage("{}")
	}
	m.changes = append(m.changes, c)
	m.addAudit(c.RequestedBy, "change.requested", c.Summary, map[string]any{"id": c.ID, "method": c.Method, "path": c.Path, "after": c.Preview})
	m.stampAudit(ctx)
	return &c, nil
}

func (m *Memory) GetChangeRequest(_ context.Context, id int64) (*store.ChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.changes {
		if c.ID == id {
			return &c, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *Memory) ListChangeRequests(_ context.Context, status string, limit int) ([]store.ChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.ChangeRequest{}
	for i := len(m.changes) - 1; i >= 0; i-- {
		if status == "" || m.changes[i].Status == status {
			out = append(out, m.changes[i])
		}
	}
	return out, nil
}

func (m *Memory) DecideChangeRequest(ctx context.Context, id int64, status, by string, resultStatus int, result string) (*store.ChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.changes {
		c := &m.changes[i]
		if c.ID == id && c.Status == store.ChangePending {
			c.Status, c.DecidedBy, c.DecidedAt, c.ResultStatus, c.Result = status, by, time.Now(), resultStatus, result
			if status != store.ChangePending {
				c.Body = ""
			}
			m.addAudit(by, "change."+status, c.Summary, map[string]any{"id": c.ID, "requested_by": c.RequestedBy, "result_status": resultStatus, "result": result})
			m.stampAudit(ctx)
			out := *c
			return &out, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *Memory) ClaimChangeRequest(_ context.Context, id int64, by string) (*store.ChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.changes {
		c := &m.changes[i]
		if c.ID == id && c.Status == store.ChangePending {
			c.Status, c.DecidedBy, c.DecidedAt = store.ChangeApplying, by, time.Now()
			out := *c
			return &out, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *Memory) FinishChangeRequest(ctx context.Context, id int64, status, by string, resultStatus int, result string) (*store.ChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.changes {
		c := &m.changes[i]
		if c.ID == id && c.Status == store.ChangeApplying {
			c.Status, c.DecidedBy, c.DecidedAt, c.ResultStatus, c.Result, c.Body = status, by, time.Now(), resultStatus, result, ""
			m.addAudit(by, "change."+status, c.Summary, map[string]any{"id": c.ID, "requested_by": c.RequestedBy, "result_status": resultStatus, "result": result})
			m.stampAudit(ctx)
			out := *c
			return &out, nil
		}
	}
	return nil, store.ErrNotFound
}

func nonNilList(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (m *Memory) SearchAudit(_ context.Context, f store.AuditFilter) ([]store.AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 100
	}
	has := func(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }
	out := []store.AuditEntry{}
	for i := len(m.audit) - 1; i >= 0 && len(out) < f.Limit; i-- {
		e := m.audit[i]
		a, prefix := f.Prefix()
		switch {
		case f.BeforeID > 0 && e.ID >= f.BeforeID,
			f.Actor != "" && !has(e.Actor, f.Actor),
			a != "" && prefix && !strings.HasPrefix(e.Action, a),
			a != "" && !prefix && e.Action != a,
			f.Target != "" && !has(e.Target, f.Target),
			f.Query != "" && !has(e.Target, f.Query) && !has(string(e.Detail), f.Query) && !has(e.Actor, f.Query),
			!f.From.IsZero() && e.At.Before(f.From),
			!f.To.IsZero() && !e.At.Before(f.To):
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func (m *Memory) ListAudit(_ context.Context, limit int) ([]store.AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.AuditEntry{}
	for i := len(m.audit) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.audit[i])
	}
	return out, nil
}

func (m *Memory) Close() {}

var _ store.Store = (*Memory)(nil)

// AgeSessions moves every session's last request d into the past (tests
// of the idle timeout).
func (m *Memory) AgeSessions(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, s := range m.sessions {
		s.LastSeen = s.LastSeen.Add(-d)
		m.sessions[k] = s
	}
}

// LastSeen returns the newest session's last request (tests).
func (m *Memory) LastSeen() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	var t time.Time
	for _, s := range m.sessions {
		if s.LastSeen.After(t) {
			t = s.LastSeen
		}
	}
	return t
}

func (m *Memory) PutQueued(_ context.Context, q store.QueuedJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.queued == nil {
		m.queued = map[string]store.QueuedJob{}
	}
	if old, ok := m.queued[q.ID]; ok {
		q.CreatedAt, q.StartedAt = old.CreatedAt, old.StartedAt
	} else {
		q.CreatedAt = time.Now()
	}
	m.queued[q.ID] = q
	return nil
}

func (m *Memory) UpdateQueued(_ context.Context, id string, payload json.RawMessage, readyAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if q, ok := m.queued[id]; ok {
		q.Payload, q.ReadyAt = payload, readyAt
		m.queued[id] = q
	}
	return nil
}

func (m *Memory) StartQueued(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if q, ok := m.queued[id]; ok {
		q.StartedAt = time.Now()
		m.queued[id] = q
	}
	return nil
}

func (m *Memory) WaitQueued(_ context.Context, id string, readyAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if q, ok := m.queued[id]; ok {
		q.StartedAt, q.ReadyAt = time.Time{}, readyAt
		m.queued[id] = q
	}
	return nil
}

func (m *Memory) DeleteQueued(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.queued, id)
	return nil
}

func (m *Memory) ClaimQueued(_ context.Context, owner string, stale time.Duration) ([]store.QueuedJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.QueuedJob{}
	for id, q := range m.queued {
		if seen, ok := m.owners[q.Owner]; q.Owner == owner || (ok && time.Since(seen) <= stale) {
			continue
		}
		q.Owner = owner
		m.queued[id] = q
		out = append(out, q)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *Memory) HeartbeatOwner(_ context.Context, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.owners == nil {
		m.owners = map[string]time.Time{}
	}
	m.owners[owner] = time.Now()
	return nil
}

func (m *Memory) RemoveOwner(_ context.Context, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.owners, owner)
	return nil
}

// Queued lists the saved jobs (tests).
func (m *Memory) Queued() []store.QueuedJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []store.QueuedJob{}
	for _, q := range m.queued {
		out = append(out, q)
	}
	return out
}

func (m *Memory) HostsVersion(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hostsVersion, nil
}

// Impact computes the Impact summary from the saved jobs (the Postgres
// store reads its rollups).
func (m *Memory) Impact(_ context.Context, f store.ImpactFilter) (*store.Impact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &store.Impact{BySeverity: map[string]int{}, ByCategory: []store.FindingCount{}, TopByReviews: []store.RepoCount{}, TopByFindings: []store.RepoCount{}}
	bucket := func(t time.Time) time.Time {
		t = t.UTC()
		if f.Granularity == store.Monthly {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		}
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	points := map[time.Time]*store.ImpactPoint{}
	point := func(t time.Time) *store.ImpactPoint {
		b := bucket(t)
		if points[b] == nil {
			points[b] = &store.ImpactPoint{Bucket: b, Findings: map[string]int{}}
		}
		return points[b]
	}
	prs, repos, cats := map[string]bool{}, map[string]bool{}, map[string]int{}
	diagrams := map[string]bool{}
	labelPRs, labelIssues, issues := map[string]map[string]bool{}, map[string]map[string]bool{}, map[string]bool{}
	byRepoReviews, byRepoFindings := map[store.RepoCount]int{}, map[store.RepoCount]int{}
	first := map[string]store.Job{}
	// Findings count once per merge request, from the first run that
	// reported them (issue #187).
	seen := map[string]map[string]bool{}
	for _, j := range m.jobs { // oldest first
		pr := j.Platform + "|" + strings.ToLower(j.Host) + "|" + strings.ToLower(j.Repo) + "|" + strconv.Itoa(j.Number)
		var fresh []store.FindingCount
		if store.IsReview(j) {
			if _, ok := first[pr]; !ok {
				first[pr] = j
			}
			if seen[pr] == nil {
				seen[pr] = map[string]bool{}
			}
			fresh = store.NewFindings(j.Result, seen[pr])
		}
		b := bucket(j.Finished)
		if b.Before(f.From) || !b.Before(f.To) {
			continue
		}
		if j.Diagram && j.State == "done" {
			diagrams[pr] = true
		}
		if j.State == "done" {
			by := labelPRs
			if j.Kind == store.KindLabels {
				by = labelIssues
			}
			for _, l := range j.Labels {
				if by[l] == nil {
					by[l] = map[string]bool{}
				}
				by[l][pr] = true
				if j.Kind == store.KindLabels {
					issues[pr] = true
				}
			}
		}
		pt := point(j.Finished)
		out.Comments += j.Comments
		if j.Approval == "approved" {
			out.Approvals++
		}
		if j.Scores != nil {
			out.Scored++
			out.QualitySum += int64(j.Scores.Quality)
			out.SecuritySum += int64(j.Scores.Security)
			out.MaintainabilitySum += int64(j.Scores.Maintainability)
			pt.Scored++
			pt.QualitySum += int64(j.Scores.Quality)
			pt.SecuritySum += int64(j.Scores.Security)
			pt.MaintainabilitySum += int64(j.Scores.Maintainability)
		}
		if !store.IsReview(j) {
			continue
		}
		rc := store.RepoCount{Platform: j.Platform, Host: strings.ToLower(j.Host), Repo: strings.ToLower(j.Repo)}
		out.ReviewRuns++
		pt.Reviews++
		prs[pr], repos[rc.Platform+"|"+rc.Host+"|"+rc.Repo] = true, true
		byRepoReviews[rc]++
		for _, fc := range fresh {
			out.Findings += fc.Count
			out.BySeverity[fc.Severity] += fc.Count
			if fc.Category == "security" {
				out.SecurityFindings += fc.Count
			}
			cats[fc.Category] += fc.Count
			pt.Findings[fc.Severity] += fc.Count
			byRepoFindings[rc] += fc.Count
		}
	}
	out.PRsReviewed, out.ActiveRepos, out.PRsWithDiagram = len(prs), len(repos), len(diagrams)
	out.ByLabel = []store.LabelCount{}
	for l, set := range labelPRs {
		out.ByLabel = append(out.ByLabel, store.LabelCount{Label: l, PRs: len(set)})
	}
	sort.Slice(out.ByLabel, func(a, b int) bool {
		if out.ByLabel[a].PRs != out.ByLabel[b].PRs {
			return out.ByLabel[a].PRs > out.ByLabel[b].PRs
		}
		return out.ByLabel[a].Label < out.ByLabel[b].Label
	})
	out.IssuesLabelled, out.IssuesByLabel = len(issues), []store.IssueLabelCount{}
	for l, set := range labelIssues {
		out.IssuesByLabel = append(out.IssuesByLabel, store.IssueLabelCount{Label: l, Issues: len(set)})
	}
	sort.Slice(out.IssuesByLabel, func(a, b int) bool {
		x, y := out.IssuesByLabel[a], out.IssuesByLabel[b]
		return x.Issues > y.Issues || x.Issues == y.Issues && x.Label < y.Label
	})
	var lat []int64
	for _, j := range first {
		if !j.Finished.Before(f.From) && j.Finished.Before(f.To) {
			lat = append(lat, max(0, j.Finished.Sub(j.Enqueued).Milliseconds()))
		}
	}
	if out.FirstReviews = len(lat); len(lat) > 0 {
		sort.Slice(lat, func(i, k int) bool { return lat[i] < lat[k] })
		if n := len(lat); n%2 == 1 {
			out.MedianFirstReviewMS = lat[n/2]
		} else {
			out.MedianFirstReviewMS = (lat[n/2-1] + lat[n/2]) / 2
		}
	}
	for c, n := range cats {
		out.ByCategory = append(out.ByCategory, store.FindingCount{Category: c, Count: n})
	}
	store.SortCounts(out.ByCategory)
	out.Trend = store.SortedPoints(points)
	top := func(by map[store.RepoCount]int) []store.RepoCount {
		list := []store.RepoCount{}
		for rc, n := range by {
			if n > 0 {
				rc.Count = n
				list = append(list, rc)
			}
		}
		sort.Slice(list, func(i, k int) bool {
			if list[i].Count != list[k].Count {
				return list[i].Count > list[k].Count
			}
			return list[i].Repo < list[k].Repo
		})
		if len(list) > f.Top {
			list = list[:f.Top]
		}
		return list
	}
	out.TopByReviews, out.TopByFindings = top(byRepoReviews), top(byRepoFindings)
	out.Outcomes = m.outcomeSummary(f)
	out.LateMerges = m.lateMerges(f)
	return out, nil
}

// lateMerges is Postgres's late_merges, worked out from the jobs.
func (m *Memory) lateMerges(f store.ImpactFilter) store.LateMerges {
	type late struct {
		at      time.Time
		serious bool
		rc      store.RepoCount
	}
	prs := map[string]*late{}
	var order []string
	for _, j := range m.jobs { // oldest first
		if j.Ended != store.EndedMerged || j.State != "done" {
			continue
		}
		pr := j.Platform + "|" + strings.ToLower(j.Host) + "|" + strings.ToLower(j.Repo) + "|" + strconv.Itoa(j.Number)
		l := prs[pr]
		if l == nil {
			l = &late{at: j.Finished, rc: store.RepoCount{Platform: j.Platform, Host: j.Host, Repo: strings.ToLower(j.Repo)}}
			prs[pr] = l
			order = append(order, pr)
		}
		l.serious = l.serious || store.Serious(j.Result)
	}
	out := store.LateMerges{Repos: []store.LateMergeRepo{}}
	by := map[store.RepoCount]*store.LateMergeRepo{}
	var repos []store.RepoCount
	for _, pr := range order {
		l := prs[pr]
		if l.at.Before(f.From) || !l.at.Before(f.To) {
			continue
		}
		r := by[l.rc]
		if r == nil {
			r = &store.LateMergeRepo{Platform: l.rc.Platform, Host: l.rc.Host, Repo: l.rc.Repo}
			by[l.rc] = r
			repos = append(repos, l.rc)
		}
		r.PRs++
		out.PRs++
		if l.serious {
			r.Serious++
			out.Serious++
		}
	}
	for _, rc := range repos {
		out.Repos = append(out.Repos, *by[rc])
	}
	out.Repos = store.SortLateMergeRepos(out.Repos)
	return out
}

// PRFindings lists a merge request's findings once each, as the first
// review run that reported them did.
func (m *Memory) PRFindings(_ context.Context, platform, host, repo string, number int) ([]store.PostedFinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.PostedFinding
	seen := map[string]bool{}
	for _, j := range m.jobs {
		if !store.IsReview(j) || j.Platform != platform || !strings.EqualFold(j.Host, host) || !strings.EqualFold(j.Repo, repo) || j.Number != number {
			continue
		}
		for _, f := range store.ReviewFindings(j.Result) {
			if !seen[f.Key] {
				seen[f.Key] = true
				out = append(out, store.PostedFinding{Key: f.Key, Severity: f.Severity, Category: f.Category, Model: j.Model, Profile: store.ResultProfile(j.Result)})
			}
		}
	}
	return out, nil
}

func (m *Memory) RecordOutcomes(_ context.Context, os []store.FindingOutcome) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.outcomes == nil {
		m.outcomes = map[string]store.FindingOutcome{}
	}
	for _, o := range os {
		o.Repo = strings.ToLower(o.Repo)
		m.outcomes[o.Platform+"|"+o.Host+"|"+o.Repo+"|"+strconv.Itoa(o.Number)+"|"+o.Key] = o
	}
	return nil
}

// Outcomes returns the recorded outcomes (for tests).
func (m *Memory) Outcomes() []store.FindingOutcome {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.FindingOutcome, 0, len(m.outcomes))
	for _, o := range m.outcomes {
		out = append(out, o)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Key < out[k].Key })
	return out
}

func (m *Memory) outcomeSummary(f store.ImpactFilter) store.OutcomeSummary {
	var rows []store.OutcomeRow
	for _, o := range m.outcomes {
		if o.Closed.Before(f.From) || !o.Closed.Before(f.To) {
			continue
		}
		t := o.Closed.UTC()
		b := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		if f.Granularity == store.Monthly {
			b = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		}
		r := store.OutcomeRow{Bucket: b, Model: o.Model, Profile: o.Profile, Repo: o.Platform + ":" + o.Host + "/" + o.Repo,
			Severity: o.Severity, Category: o.Category, Outcome: o.Outcome, N: 1, ThumbsUp: o.ThumbsUp, ThumbsDown: o.ThumbsDown}
		if o.Replies > 0 {
			r.Discussed = 1
		}
		rows = append(rows, r)
	}
	return store.SummarizeOutcomes(rows)
}

// Insights computes a dashboard's numbers from the saved jobs (the
// Postgres store reads its rollups).
func (m *Memory) Insights(_ context.Context, f store.InsightsFilter) (*store.Insights, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &store.Insights{Daily: []store.ImpactPoint{}, Latest: []store.ScoredPR{}, Lowest: []store.ScoredPR{}}
	in := func(j store.Job) bool {
		if f.Repos == nil {
			return true
		}
		p, h, r := store.RepoKey(j.Platform, j.Host, j.Repo)
		for _, x := range f.Repos {
			xp, xh, xr := store.RepoKey(x.Platform, x.Host, x.Repo)
			if p == xp && h == xh && r == xr {
				return true
			}
		}
		return false
	}
	points := map[time.Time]*store.ImpactPoint{}
	latest := map[string]store.ScoredPR{}
	prs := map[string]store.ScoredPR{}
	seen := map[string]map[string]bool{}
	for _, j := range m.jobs { // oldest first
		if !in(j) {
			continue
		}
		p, h, r := store.RepoKey(j.Platform, j.Host, j.Repo)
		var fresh []store.FindingCount
		if store.IsReview(j) {
			pr := p + "|" + h + "|" + r + "|" + strconv.Itoa(j.Number)
			if seen[pr] == nil {
				seen[pr] = map[string]bool{}
			}
			fresh = store.NewFindings(j.Result, seen[pr])
		}
		var s store.ScoredPR
		if j.Scores != nil {
			s = store.ScoredPR{Platform: p, Host: h, Repo: r, Number: j.Number, URL: j.URL, At: j.Finished, Scores: *j.Scores}
			latest[p+"|"+h+"|"+r] = s
		}
		if j.Finished.Before(f.From) || !j.Finished.Before(f.To) {
			continue
		}
		if j.Scores != nil {
			prs[p+"|"+h+"|"+r+"|"+strconv.Itoa(j.Number)] = s
		}
		t := j.Finished.UTC()
		b := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		pt := points[b]
		if pt == nil {
			pt = &store.ImpactPoint{Bucket: b, Findings: map[string]int{}}
			points[b] = pt
		}
		if j.Scores != nil {
			pt.Scored++
			pt.QualitySum += int64(j.Scores.Quality)
			pt.SecuritySum += int64(j.Scores.Security)
			pt.MaintainabilitySum += int64(j.Scores.Maintainability)
		}
		pt.Comments += j.Comments
		if store.IsReview(j) {
			pt.Reviews++
			for _, fc := range fresh {
				pt.Findings[fc.Severity] += fc.Count
			}
		}
	}
	for _, pt := range points {
		out.Daily = append(out.Daily, *pt)
	}
	sort.Slice(out.Daily, func(i, j int) bool { return out.Daily[i].Bucket.Before(out.Daily[j].Bucket) })
	for _, s := range latest {
		out.Latest = append(out.Latest, s)
	}
	sort.Slice(out.Latest, func(i, j int) bool {
		return out.Latest[i].Platform+out.Latest[i].Host+out.Latest[i].Repo < out.Latest[j].Platform+out.Latest[j].Host+out.Latest[j].Repo
	})
	if f.Lowest > 0 {
		for _, s := range prs {
			out.Lowest = append(out.Lowest, s)
		}
		store.SortScored(out.Lowest)
		if len(out.Lowest) > f.Lowest {
			out.Lowest = out.Lowest[:f.Lowest]
		}
	}
	return out, nil
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}
