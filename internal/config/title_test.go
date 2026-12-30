package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTitleOverride(t *testing.T) {
	for _, c := range []struct {
		t  Title
		ok bool
	}{
		{Title{Mode: "apply", BaseBranches: []string{"main", "!staging"}, TicketPattern: `(?i)ops-\d+`}, true},
		{Title{TicketPattern: "none"}, true}, // mode inherited
		{Title{Mode: "always"}, false},
		{Title{BaseBranches: []string{"!"}}, false},
		{Title{BaseBranches: make([]string, 201)}, false},
		{Title{TicketPattern: "("}, false},
		{Title{TicketPattern: `\d*`}, false},
		{Title{TicketPattern: strings.Repeat("x", 501)}, false},
	} {
		if err := (&Overrides{Title: &c.t}).Validate(nil); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.t, err)
		}
	}
	if err := (&Overrides{AutoTitleInstructions: strings.Repeat("x", 4001)}).Validate(nil); err == nil {
		t.Error("instructions too long")
	}
	// Not set: no keys, which CLIs before TitleCLIVersion would reject.
	b, _ := json.Marshal((&Overrides{}).ForCLI())
	if strings.Contains(string(b), "title") {
		t.Errorf("sent without title settings: %s", b)
	}
}
