package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Profile sets how picky the reviewer is.
type Profile string

// Review profiles.
const (
	Chill     Profile = "chill"
	Balanced  Profile = "balanced"
	Assertive Profile = "assertive"
)

// Overrides are per-repository settings an admin sets in the UI. They are
// passed to the CLI as CODEREVIEW_OVERRIDES (JSON); the keys are the CLI's
// documented contract. The CLI validates them again before every review.
type Overrides struct {
	Profile     *Profile `json:"profile,omitempty"`
	MaxComments *int     `json:"max_comments,omitempty"`
	MinSeverity *string  `json:"min_severity,omitempty"`
	// Model is a model profile name.
	Model        *string `json:"model,omitempty"`
	AutoReview   *bool   `json:"auto_review,omitempty"`
	Drafts       *bool   `json:"drafts,omitempty"`
	Instructions string  `json:"instructions,omitempty"` // appended to repo instructions
	// Diagram is the walkthrough's flow diagram: off, auto or always (nil:
	// the repository's .codereview.yaml). "off" also refuses "@bot
	// diagram". Needs code-review-bot 0.7.0 (DiagramCLIVersion).
	Diagram *string `json:"diagram,omitempty"`
	// Labels pick the project's own labels for the PR (nil: the
	// repository's .codereview.yaml). Set fields win over the lower
	// levels. Needs code-review-bot 0.8.0 (LabelsCLIVersion).
	Labels *Labels `json:"labels,omitempty"`
	// LabelIssues also labels the repository's issues, with the same Labels
	// settings (issue #221; nil or false: only pull requests). The console
	// decides it: ForCLI leaves it out, since the CLI rejects keys it
	// doesn't know. Needs code-review-bot 0.15.0 (IssueLabelsCLIVersion).
	LabelIssues *bool `json:"label_issues,omitempty"`
	// Title are the title settings and AutoTitleInstructions how to write
	// one (nil and "": the repository's .codereview.yaml). Set fields win
	// over the lower levels; the instructions replace theirs. Both need
	// code-review-bot 0.28.0 (TitleCLIVersion).
	Title                 *Title `json:"title,omitempty"`
	AutoTitleInstructions string `json:"auto_title_instructions,omitempty"`
	// Learnings are team decisions attached by the console per job (from
	// its learnings store); they are not set in the admin UI's repo form.
	Learnings []Learning `json:"learnings,omitempty"`
}

// ForCLI is o without the settings only the console reads, as a job gets
// it (nil for nil).
func (o *Overrides) ForCLI() *Overrides {
	if o == nil {
		return nil
	}
	c := *o
	c.LabelIssues = nil
	return &c
}

// Labels are label suggestions as the CLI expects them (its "labels"
// override): off, suggest (a line in the walkthrough) or apply (also set
// on the PR). Only labels the project already has and Allow matches are
// used; SuggestOnly ones are shown but never set. Patterns are globs
// ("type::*") or exact names, case-insensitive.
//
// Deny ones are never used, whatever Allow matches. Require pairs a label
// (the key, a pattern too) with companions: it needs exactly one label
// matching each, and they are only used with it. Both need code-review-bot
// 0.15.0 (LabelRulesCLIVersion).
type Labels struct {
	Mode         string              `json:"mode,omitempty"`
	Allow        []string            `json:"allow,omitempty"`
	SuggestOnly  []string            `json:"suggest_only,omitempty"`
	Deny         []string            `json:"deny,omitempty"`
	Require      map[string][]string `json:"require,omitempty"`
	Max          int                 `json:"max,omitempty"`
	Instructions string              `json:"instructions,omitempty"`
}

// Label modes.
const (
	LabelsOff     = "off"
	LabelsSuggest = "suggest"
	LabelsApply   = "apply"
)

// MaxLabels is the CLI's cap on labels per PR.
const MaxLabels = 10

// Empty reports whether no field is set.
func (l *Labels) Empty() bool {
	return l == nil || (l.Mode == "" && l.Allow == nil && l.SuggestOnly == nil && !l.HasRules() && l.Max == 0 && l.Instructions == "")
}

// HasRules reports whether the keys that need LabelRulesCLIVersion are set.
func (l *Labels) HasRules() bool {
	return l != nil && (len(l.Deny) > 0 || len(l.Require) > 0)
}

// CoveredBy reports whether have (an issue's labels) already holds a label
// in every scope the patterns pick from, so there is nothing left to pick.
// It is false when that can't be told from the patterns alone: none are
// set here (the repository's .codereview.yaml may have them), or one is
// unscoped or has a wildcard in its scope.
func (l *Labels) CoveredBy(have []string) bool {
	if l == nil || len(l.Allow) == 0 {
		return false
	}
	scope := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if i := strings.LastIndex(s, "::"); i > 0 {
			return s[:i]
		}
		return ""
	}
	set := map[string]bool{}
	for _, h := range have {
		set[scope(h)] = true
	}
	for _, p := range slices.Concat(l.Allow, l.SuggestOnly) {
		if s := scope(p); s == "" || strings.ContainsAny(s, "*?") || !set[s] {
			return false
		}
	}
	return true
}

// Merge writes the set fields of over onto a copy of l, as the CLI
// merges its levels.
func (l *Labels) Merge(over *Labels) *Labels {
	if over.Empty() {
		return l
	}
	out := Labels{}
	if l != nil {
		out = *l
	}
	if over.Mode != "" {
		out.Mode = over.Mode
	}
	if over.Allow != nil {
		out.Allow = over.Allow
	}
	if over.SuggestOnly != nil {
		out.SuggestOnly = over.SuggestOnly
	}
	if over.Deny != nil {
		out.Deny = over.Deny
	}
	if over.Require != nil {
		out.Require = over.Require
	}
	if over.Max > 0 {
		out.Max = over.Max
	}
	if over.Instructions != "" {
		out.Instructions = over.Instructions
	}
	return &out
}

func (l *Labels) validate() error {
	switch l.Mode {
	case "", LabelsOff, LabelsSuggest, LabelsApply:
	default:
		return fmt.Errorf("labels mode %q: want off, suggest or apply", l.Mode)
	}
	if l.Max < 0 || l.Max > MaxLabels {
		return fmt.Errorf("labels: at most %d labels per pull request", MaxLabels)
	}
	patterns := slices.Concat(l.Allow, l.SuggestOnly, l.Deny)
	for _, p := range slices.Sorted(maps.Keys(l.Require)) {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("labels: a companion rule has no label")
		}
		if len(l.Require[p]) == 0 {
			return fmt.Errorf("labels: the companion rule for %q names no companion", p)
		}
		patterns = append(append(patterns, p), l.Require[p]...)
	}
	if len(patterns) > 200 {
		return fmt.Errorf("labels: at most 200 patterns")
	}
	for _, p := range patterns {
		if strings.TrimSpace(p) == "" || len(p) > 255 {
			return fmt.Errorf("labels: label pattern %q is empty or too long", p)
		}
	}
	if len(l.Instructions) > 4000 {
		return fmt.Errorf("labels: instructions are limited to 4000 characters")
	}
	return nil
}

// Learning is one team decision as the CLI expects it.
type Learning struct {
	Text string `json:"text"`
	Path string `json:"path,omitempty"`
}

// Validate checks values so the admin UI can reject them at once instead
// of failing the next review. profiles are the known model profile names.
func (o *Overrides) Validate(profiles map[string]bool) error {
	if o == nil {
		return nil
	}
	if o.Profile != nil {
		switch *o.Profile {
		case Chill, Balanced, Assertive:
		default:
			return fmt.Errorf("profile %q: want chill, balanced or assertive", *o.Profile)
		}
	}
	if o.MaxComments != nil && (*o.MaxComments < 0 || *o.MaxComments > 200) {
		return fmt.Errorf("max_comments must be between 0 and 200")
	}
	if o.MinSeverity != nil {
		switch *o.MinSeverity {
		case "", "critical", "major", "minor", "nitpick":
		default:
			return fmt.Errorf("min_severity %q: want critical, major, minor or nitpick", *o.MinSeverity)
		}
	}
	if o.Model != nil && *o.Model != "" && !profiles[*o.Model] {
		return fmt.Errorf("model %q is not a model profile", *o.Model)
	}
	if len(o.Instructions) > 8000 {
		return fmt.Errorf("instructions are limited to 8000 characters")
	}
	if o.Diagram != nil {
		switch *o.Diagram {
		case "off", "auto", "always":
		default:
			return fmt.Errorf("diagram %q: want off, auto or always", *o.Diagram)
		}
	}
	if o.Labels != nil {
		if err := o.Labels.validate(); err != nil {
			return err
		}
	}
	if err := o.Title.Validate(); err != nil {
		return err
	}
	if len(o.AutoTitleInstructions) > 4000 {
		return fmt.Errorf("title instructions are limited to 4000 characters")
	}
	return nil
}
