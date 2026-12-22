package config

import "testing"

func TestLabelsCoveredBy(t *testing.T) {
	for _, c := range []struct {
		name  string
		l     *Labels
		have  []string
		cover bool
	}{
		{"nil", nil, []string{"type::bug"}, false},
		{"no patterns here", &Labels{Mode: "apply"}, []string{"type::bug"}, false},
		{"all scopes", &Labels{Allow: []string{"type::*", "Area::ui"}}, []string{"Type::bug", "area::api", "x"}, true},
		{"one missing", &Labels{Allow: []string{"type::*", "area::*"}}, []string{"type::bug"}, false},
		{"suggest-only scope missing", &Labels{Allow: []string{"type::*"}, SuggestOnly: []string{"priority::*"}}, []string{"type::bug"}, false},
		{"unscoped pattern", &Labels{Allow: []string{"type::*", "backend"}}, []string{"type::bug", "backend"}, false},
		{"wildcard scope", &Labels{Allow: []string{"t*::x"}}, []string{"t*::x"}, false},
		{"nested scope", &Labels{Allow: []string{"a::b::*"}}, []string{"a::b::c"}, true},
	} {
		if got := c.l.CoveredBy(c.have); got != c.cover {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
