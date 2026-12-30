package learnings

import (
	"slices"
	"testing"
	"time"

	"github.com/divmora/code-review-console/internal/store"
)

func TestFlags(t *testing.T) {
	day := func(n int) *time.Time {
		x := time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC)
		return &x
	}
	mk := func(by string, saved int, f store.LearningFacts) store.Learning {
		return store.Learning{Status: store.LearningActive, Text: "Zeros are dropped on purpose.", UpdatedBy: by, UpdatedAt: *day(saved), LearningFacts: f}
	}
	merged := func(n int) store.LearningFacts {
		return store.LearningFacts{SourceState: store.SourceMerged, SourceClosedAt: day(n)}
	}
	with := func(l store.Learning, f func(*store.Learning)) store.Learning { f(&l); return l }
	for name, c := range map[string]struct {
		l    store.Learning
		want []string
	}{
		"nothing known":                  {mk("bot", 1, store.LearningFacts{}), nil},
		"merged, never looked at":        {mk("bot", 5, merged(4)), []string{FlagMerged}},
		"merged after an admin saved it": {mk("a@x", 1, merged(4)), []string{FlagMerged}},
		"saved by an admin since":        {mk("a@x", 5, merged(4)), nil},
		"closed":                         {mk("a@x", 1, store.LearningFacts{SourceState: store.SourceClosed, SourceClosedAt: day(4)}), []string{FlagClosed}},
		"no files":                       {mk("a@x", 1, store.LearningFacts{PathMissingAt: day(4)}), []string{FlagNoFiles}},
		"no files, kept":                 {mk("a@x", 5, store.LearningFacts{PathMissingAt: day(4)}), nil},
		"disabled":                       {with(mk("bot", 1, merged(4)), func(l *store.Learning) { l.Status = store.LearningDisabled }), nil},
		"waiting":                        {with(mk("bot", 1, merged(4)), func(l *store.Learning) { l.Status = store.LearningPending }), nil},
		"waiting, for one ticket": {with(mk("bot", 1, merged(4)), func(l *store.Learning) {
			l.Status, l.Text = store.LearningPending, "The retry helper belongs to PAY-812."
		}), []string{FlagOneChange}},
		"for one ticket, kept":            {with(mk("a@x", 1, store.LearningFacts{}), func(l *store.Learning) { l.Text = "The retry helper belongs to PAY-812." }), nil},
		"for one ticket, already limited": {with(mk("bot", 1, store.LearningFacts{PROnly: true}), func(l *store.Learning) { l.Text = "Out of scope here." }), nil},
	} {
		if got := Flags(c.l); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestReadsLikeOneChange(t *testing.T) {
	for text, want := range map[string]bool{
		"This code comes from another ticket; do not comment on it here.": true,
		"The helper is added by MR !412.":                                 true,
		"Ignore the schema files, they are part of PAY-812.":              true,
		"Renaming is out of scope.":                                       true,
		"Files are read as UTF-8 and hashed with SHA-256.":                false,
		"CVE-2026-1234 doesn't apply, the parser is not used.":            false,
		"Do not flag this issue in legacy controllers.":                   false,
		"The brand colour is #333333 everywhere.":                         false,
		"Every branch of the switch returns.":                             false,
	} {
		if got := ReadsLikeOneChange(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestSimilar(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mk := func(id int64, status, scope, path, text string) store.Learning {
		at := t0.Add(time.Duration(id) * time.Hour)
		return store.Learning{ID: id, Platform: "gitlab", Host: "gl", Status: status, Scope: scope, Path: path, Text: text, CreatedAt: at, UpdatedAt: at, UpdatedBy: "bot"}
	}
	const a = "Account numbers are compared without leading zeros on purpose."
	const b = "Leading zeros are dropped on purpose when account numbers are compared."
	const other = "Controllers in the legacy folder are frozen; do not refactor them."
	check := func(name string, want map[int64][]int64, ls ...store.Learning) {
		t.Helper()
		got := Similar(ls)
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", name, got, want)
			return
		}
		for id, w := range want {
			if !slices.Equal(got[id], w) {
				t.Errorf("%s: %v, want %v", name, got, want)
			}
		}
	}
	active, pending := store.LearningActive, store.LearningPending
	check("same rule", map[int64][]int64{1: {2}, 2: {1}}, mk(1, active, "acme/pay", "", a), mk(2, pending, "acme/pay", "", b), mk(3, active, "acme/pay", "", other))
	check("wider scope", map[int64][]int64{1: {2}, 2: {1}}, mk(1, active, "acme", "", a), mk(2, pending, "acme/pay", "", b))
	check("other repository", nil, mk(1, active, "acme/web", "", a), mk(2, pending, "acme/pay", "", b))
	check("other files", nil, mk(1, active, "acme", "api/**", a), mk(2, pending, "acme", "web/**", b))
	check("files within", map[int64][]int64{1: {2}, 2: {1}}, mk(1, active, "acme", "api/**", a), mk(2, pending, "acme", "api/pay/*.php", b))

	off := mk(1, store.LearningDisabled, "acme/pay", "", a)
	check("disabled without a reason", nil, off, mk(2, pending, "acme/pay", "", b))
	off.Reason = store.ReasonOutdated
	check("disabled as outdated", nil, off, mk(2, pending, "acme/pay", "", b))
	off.Reason = store.ReasonWrong
	check("disabled as wrong", map[int64][]int64{2: {1}}, off, mk(2, pending, "acme/pay", "", b))
	if r := Rejected(mk(0, active, "acme/pay", "", b), []store.Learning{off}); r == nil || r.ID != 1 {
		t.Errorf("rejected: %+v", r)
	}

	// An admin who saves one of an active pair keeps both.
	one, two := mk(1, active, "acme", "", a), mk(2, active, "acme", "", b)
	check("undecided", map[int64][]int64{1: {2}, 2: {1}}, one, two)
	two.UpdatedBy, two.UpdatedAt = "a@x", two.CreatedAt.Add(time.Minute)
	check("kept", nil, one, two)
}

func TestPathMatcher(t *testing.T) {
	for _, c := range []struct {
		pattern, file string
		want          bool
	}{
		{"api/**", "api/a/b.php", true},
		{"api/**", "web/a.php", false},
		{"api/**/Legacy/*.php", "api/Legacy/a.php", true},
		{"api/**/Legacy/*.php", "api/x/y/Legacy/a.php", true},
		{"api/*.php", "api/x/a.php", false},
		{"*.php", "api/x/a.php", true},
		{"composer.json", "sub/composer.json", true},
		{"api/legacy", "api/legacy/a.php", true},
		{"/api/legacy/", "api/legacy/a.php", true},
		{"api/*.{js,ts}", "api/a.ts", true},
		{"api/a.js, web/**", "web/b.js", true},
		{"API/A.js", "api/a.js", true},
		{"api/a.js", "api/a.jsx", false},
	} {
		m, ok := PathMatcher(c.pattern)
		if !ok || m(c.file) != c.want {
			t.Errorf("%q on %q: ok %v, want %v", c.pattern, c.file, ok, c.want)
		}
	}
	for _, p := range []string{"", "api/[ab].js", "api/{a", `api\a`} {
		if _, ok := PathMatcher(p); ok {
			t.Errorf("%q can't be read", p)
		}
	}
	for p, want := range map[string]string{"api/**": "api/", "api/v1/a.php": "api/v1/", "api/v*/a.php": "api/", "*.php": "", "a/b, c/d": "", "/api/x/*": "api/x/"} {
		if got := PathDir(p); got != want {
			t.Errorf("PathDir(%q) = %q, want %q", p, got, want)
		}
	}
}
