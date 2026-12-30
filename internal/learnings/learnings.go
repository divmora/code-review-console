// Package learnings tells an admin which learnings need a look (issue
// #273): the ones that may be outdated, and the ones that are close to
// another. It only points at them; the admin decides.
package learnings

import (
	"regexp"
	"strings"
	"time"

	"github.com/divmora/code-review-console/internal/store"
)

// Flags say why a learning may be outdated.
const (
	// FlagMerged, FlagClosed: the merge request it came from was merged or
	// closed since an admin last saved it.
	FlagMerged = "source_merged"
	FlagClosed = "source_closed"
	// FlagNoFiles: its path matches no file on the default branch.
	FlagNoFiles = "no_files"
	// FlagOneChange: it reads like a rule for one ticket or merge request.
	FlagOneChange = "one_change"
)

// Flags returns why l may be outdated (never nil). An admin who saves a
// learning, changed or not, has looked at it: only what happened after that
// counts.
func Flags(l store.Learning) []string {
	out := []string{}
	if l.Status == store.LearningDisabled {
		return out
	}
	looked := l.UpdatedBy != store.LearningBot
	since := func(t *time.Time) bool { return t != nil && (!looked || t.After(l.UpdatedAt)) }
	// One that waits for approval is looked at anyway, and by then its merge
	// request is usually merged.
	if l.Status == store.LearningActive {
		if since(l.SourceClosedAt) {
			switch l.SourceState {
			case store.SourceMerged:
				out = append(out, FlagMerged)
			case store.SourceClosed:
				out = append(out, FlagClosed)
			}
		}
		if since(l.PathMissingAt) {
			out = append(out, FlagNoFiles)
		}
	}
	if !looked && !l.PROnly && ReadsLikeOneChange(l.Text) {
		out = append(out, FlagOneChange)
	}
	return out
}

var (
	ticketRe = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9})-\d+\b`)
	// Standards, algorithms and the like are written the same way as tickets.
	notTickets = map[string]bool{"UTF": true, "SHA": true, "MD": true, "AES": true, "RSA": true, "CVE": true, "CWE": true, "ISO": true, "IEC": true,
		"RFC": true, "PEP": true, "PSR": true, "ADR": true, "ES": true, "HTTP": true, "TLS": true, "IPV": true, "BASE": true, "ASCII": true, "GPT": true,
		"FIPS": true, "NIST": true, "WCAG": true, "PCI": true, "HS": true, "RS": true, "PKCS": true, "UCS": true, "LATIN": true, "WINDOWS": true, "CP": true}
	changeRe = regexp.MustCompile(`(?i)(^|[\s(])![0-9]+\b|\b(mr|pr|merge request|pull request|ticket) [#!]?[0-9]+\b` +
		`|\b(this|that|the current|another|other|a different|a separate|a later|a follow-?up) (merge request|pull request|mr|pr|ticket|branch|change|story)\b` +
		`|\bout of scope\b`)
)

// ReadsLikeOneChange reports whether a rule names a ticket or a merge
// request, so it probably has no use once that is merged.
func ReadsLikeOneChange(text string) bool {
	for _, m := range ticketRe.FindAllStringSubmatch(text, -1) {
		if !notTickets[m[1]] {
			return true
		}
	}
	return changeRe.MatchString(text)
}

// Similar returns, for each learning in use or waiting, the IDs of the
// learnings close to it: others in use or waiting, and ones an admin
// disabled as wrong or as hiding a real problem. Pairs an admin already
// decided to keep are left out.
func Similar(ls []store.Learning) map[int64][]int64 {
	words := make([]map[string]bool, len(ls))
	for i, l := range ls {
		words[i] = wordsOf(l.Text)
	}
	out := map[int64][]int64{}
	for i, l := range ls {
		if l.Status == store.LearningDisabled {
			continue
		}
		for j, o := range ls {
			if i == j || (o.Status == store.LearningDisabled && !o.Rejected()) || settled(l, o) || !overlap(l, o) || !close(words[i], words[j]) {
				continue
			}
			out[l.ID] = append(out[l.ID], o.ID)
		}
	}
	return out
}

// Rejected returns the first learning an admin rejected (store.Rejected)
// that l is close to, or nil.
func Rejected(l store.Learning, ls []store.Learning) *store.Learning {
	w := wordsOf(l.Text)
	for i, o := range ls {
		if o.Rejected() && overlap(l, o) && close(w, wordsOf(o.Text)) {
			return &ls[i]
		}
	}
	return nil
}

// settled reports whether an admin saved one of the pair after the other
// was there to see. A learning that waits is always shown with the others.
func settled(l, o store.Learning) bool {
	saved := func(x store.Learning, after time.Time) bool {
		return x.UpdatedBy != store.LearningBot && x.UpdatedAt.After(x.CreatedAt) && x.UpdatedAt.After(after)
	}
	switch {
	case l.Status == store.LearningPending || o.Status == store.LearningPending:
		return false
	case o.Status == store.LearningDisabled:
		return saved(l, o.UpdatedAt)
	}
	return saved(l, o.CreatedAt) || saved(o, l.CreatedAt)
}

// overlap reports whether both can apply to the same review.
func overlap(a, b store.Learning) bool {
	if a.Platform != b.Platform || a.Host != b.Host {
		return false
	}
	if a.PROnly && b.PROnly && (a.SourceRepo != b.SourceRepo || a.SourceNumber != b.SourceNumber) {
		return false
	}
	if a.Scope != b.Scope && !a.AsRule().Matches(b.Platform, b.Host, b.Scope) && !b.AsRule().Matches(a.Platform, a.Host, a.Scope) {
		return false
	}
	if a.Path == "" || b.Path == "" || a.Path == b.Path {
		return true
	}
	x, y := PathDir(a.Path), PathDir(b.Path)
	return strings.HasPrefix(x, y) || strings.HasPrefix(y, x)
}

var (
	wordRe    = regexp.MustCompile(`[\p{L}\p{N}]+`)
	stopWords = map[string]bool{}
)

func init() {
	for _, w := range strings.Fields(`a an and are as at be been by can do does for from has have if in into is it its of on or
		so such than that the their them then there these they this those to was were when where which will with
		not no don t s should must may never always only any all code finding flag report comment suggest review reviewer`) {
		stopWords[w] = true
	}
}

// wordsOf is the set of words that carry a rule's meaning.
func wordsOf(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range wordRe.FindAllString(strings.ToLower(text), -1) {
		if stopWords[w] {
			continue
		}
		if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = strings.TrimSuffix(w, "s")
		}
		out[w] = true
	}
	return out
}

// close reports whether two rules share most of their words: half of all
// of them, or three quarters of the shorter one's.
func close(a, b map[string]bool) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) < 3 {
		return len(a) > 0 && len(a) == len(b) && shared(a, b) == len(a)
	}
	n := shared(a, b)
	return 2*n >= len(a)+len(b)-n || (len(a) >= 4 && 4*n >= 3*len(a))
}

func shared(a, b map[string]bool) int {
	n := 0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return n
}
