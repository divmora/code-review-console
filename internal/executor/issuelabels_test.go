package executor

import (
	"strings"
	"testing"
)

func TestIssueLabels(t *testing.T) {
	args, err := Args(Task{Kind: "labels", URL: "https://g/app/-/issues/4", Post: true})
	if err != nil || strings.Join(args, " ") != "labels https://g/app/-/issues/4 --format json --post" {
		t.Errorf("args: %v %v", args, err)
	}
	// Shape of code-review-bot 0.15.0 results (the end-to-end test runs the real one): "posted" is a boolean.
	res, err := ParseOutput("labels", []byte(`{"issue_url":"u","labels":{"mode":"apply","suggested":[{"name":"type::bug","reason":"crash"},{"name":"priority::high","suggest_only":true}],"applied":["type::bug"]},
		"labels_usage":{"InputTokens":300,"OutputTokens":20},"usage":{"InputTokens":300,"OutputTokens":20},"model":"m","posted":true,"errors":["labels: x"]}`))
	if err != nil || strings.Join(res.Labels, ",") != "type::bug,priority::high" || strings.Join(res.LabelsApplied, ",") != "type::bug" ||
		res.TokensIn != 300 || res.TokensOut != 20 || res.LabelsTokens != 320 || res.Model != "m" || len(res.Warnings) != 1 || len(res.Raw) == 0 {
		t.Errorf("result: %+v %v", res, err)
	}
	if res, err := ParseOutput("labels", []byte(`{"labels":null,"posted":false,"skipped":true,"skip_reason":"labels.mode is off"}`)); err != nil || !res.Skipped || res.SkipReason != "labels.mode is off" || res.Labels != nil {
		t.Errorf("skipped: %+v %v", res, err)
	}
	if res, err := ParseOutput("labels", []byte(`{"labels":{"suggested":[]},"covered":true,"posted":false}`)); err != nil || !res.LabelsCovered || res.Labels == nil {
		t.Errorf("covered: %+v %v", res, err)
	}
	if _, err := ParseOutput("labels", nil); err == nil {
		t.Error("no output is an error")
	}
}
