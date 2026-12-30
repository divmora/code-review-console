package config

import (
	"fmt"
	"regexp"
	"strings"
)

// Title are the pull request title settings as the CLI expects them (its
// "title" override, issue #266): off, suggest (a line in the walkthrough
// when the title is inaccurate; the CLI's default) or apply (also replace a
// title that says nothing, at most once per PR). A generated title keeps
// the current one's ticket keys. Needs code-review-bot TitleCLIVersion.
type Title struct {
	Mode string `json:"mode,omitempty"`
	// BaseBranches limits suggest and apply to PRs into matching branches
	// (globs); "!pattern" excludes.
	BaseBranches []string `json:"base_branches,omitempty"`
	// TicketPattern is a regular expression for the ticket keys to keep;
	// "none" keeps none.
	TicketPattern string `json:"ticket_pattern,omitempty"`
	// TicketFromBranch takes the key from the source branch when the title
	// has none.
	TicketFromBranch *bool `json:"ticket_from_branch,omitempty"`
}

// Title modes.
const (
	TitleOff     = "off"
	TitleSuggest = "suggest"
	TitleApply   = "apply"
)

// NoTicketPattern as the pattern keeps no ticket keys.
const NoTicketPattern = "none"

// Empty reports whether no field is set.
func (t *Title) Empty() bool {
	return t == nil || (t.Mode == "" && len(t.BaseBranches) == 0 && t.TicketPattern == "" && t.TicketFromBranch == nil)
}

// Merge writes the set fields of over onto a copy of t, as the CLI merges
// its levels.
func (t *Title) Merge(over *Title) *Title {
	if over.Empty() {
		return t
	}
	out := Title{}
	if t != nil {
		out = *t
	}
	if over.Mode != "" {
		out.Mode = over.Mode
	}
	if len(over.BaseBranches) > 0 {
		out.BaseBranches = over.BaseBranches
	}
	if over.TicketPattern != "" {
		out.TicketPattern = over.TicketPattern
	}
	if over.TicketFromBranch != nil {
		out.TicketFromBranch = over.TicketFromBranch
	}
	return &out
}

// Validate checks the values as the CLI does.
func (t *Title) Validate() error {
	if t == nil {
		return nil
	}
	switch t.Mode {
	case "", TitleOff, TitleSuggest, TitleApply:
	default:
		return fmt.Errorf("title mode %q: want off, suggest or apply", t.Mode)
	}
	if len(t.BaseBranches) > 200 {
		return fmt.Errorf("title: at most 200 target branch patterns")
	}
	for _, p := range t.BaseBranches {
		if strings.TrimSpace(strings.TrimPrefix(p, "!")) == "" || len(p) > 255 {
			return fmt.Errorf("title: target branch pattern %q is empty or too long", p)
		}
	}
	if len(t.TicketPattern) > 500 {
		return fmt.Errorf("title: the ticket pattern is limited to 500 characters")
	}
	if t.TicketPattern != "" && t.TicketPattern != NoTicketPattern {
		re, err := regexp.Compile(t.TicketPattern)
		if err != nil {
			return fmt.Errorf("title: ticket pattern: %w", err)
		}
		if re.MatchString("") {
			return fmt.Errorf("title: ticket pattern %q matches empty text", t.TicketPattern)
		}
	}
	return nil
}
