package admin

import (
	"context"
	"fmt"
	"strings"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/tuning"
)

// checkEngineCLI refuses review engine settings that need a newer CLI:
// cross-file context (review.cross_file) needs 0.10.0, the prompt layout
// (review.prompt_layout) 0.14.0, the budget for deleted files
// (review.deletion_batches) 0.27.0, title in the repository defaults
// (review.defaults.title) 0.28.0. Older releases ignore the keys in
// reviews but fail "console check-config".
func (a *Admin) checkEngineCLI(ctx context.Context, e tuning.Engine) error {
	var need []cliNeed
	if !e.CrossFile.Empty() {
		need = append(need, cliNeed{"cross-file context", config.CrossFileCLIVersion})
	}
	if e.PromptLayout != "" {
		need = append(need, cliNeed{"prompt_layout", config.PromptCachingCLIVersion})
	}
	if e.DeletionBatches != 0 {
		need = append(need, cliNeed{"deletion_batches", config.DeletionsCLIVersion})
	}
	if _, ok := e.Defaults["title"]; ok {
		need = append(need, cliNeed{"title settings", config.TitleCLIVersion})
	}
	return a.requireCLI(ctx, need...)
}

// checkModelCLI refuses model profile keys while the Executor runs a
// release older than the one that takes them: max_tokens_cap (0.10.0),
// prompt_cache, reasoning_effort and request_fields (0.14.0), service_tier
// (0.25.0).
func (a *Admin) checkModelCLI(ctx context.Context, m config.ModelProfile) error {
	var need []cliNeed
	if _, ok := m["max_tokens_cap"]; ok {
		need = append(need, cliNeed{"max_tokens_cap", config.MaxTokensCapCLIVersion})
	}
	for _, k := range []string{"prompt_cache", "reasoning_effort", "request_fields"} {
		if _, ok := m[k]; ok {
			need = append(need, cliNeed{k, config.PromptCachingCLIVersion})
		}
	}
	if _, ok := m["service_tier"]; ok {
		need = append(need, cliNeed{"service_tier", config.ServiceTierCLIVersion})
	}
	return a.requireCLI(ctx, need...)
}

// checkCLIFeatures refuses review settings the Executor's code-review-bot
// release can't take: older CLIs reject override keys they don't know, so
// every review would fail. A flow diagram (issue #161) needs 0.7.0, labels
// (issue #162) 0.8.0, and their deny patterns and companion rules and
// issue labels (issue #221) 0.15.0, title settings (issue #266) 0.28.0. Unknown
// versions (the local executor, latest, a digest) are allowed.
func (a *Admin) checkCLIFeatures(ctx context.Context, o *config.Overrides) error {
	if o == nil {
		return nil
	}
	var need []cliNeed
	if o.Diagram != nil {
		need = append(need, cliNeed{"flow diagrams", config.DiagramCLIVersion})
	}
	if !o.Labels.Empty() {
		need = append(need, cliNeed{"labels", config.LabelsCLIVersion})
	}
	if o.Labels.HasRules() {
		need = append(need, cliNeed{"label deny patterns and companion rules", config.LabelRulesCLIVersion})
	}
	if o.LabelIssues != nil && *o.LabelIssues {
		need = append(need, cliNeed{"issue labels", config.IssueLabelsCLIVersion})
	}
	if !o.Title.Empty() || o.AutoTitleInstructions != "" {
		need = append(need, cliNeed{"title settings", config.TitleCLIVersion})
	}
	return a.requireCLI(ctx, need...)
}

type cliNeed = struct{ what, min string }

// requireCLI refuses a setting the Executor's release is too old for.
func (a *Admin) requireCLI(ctx context.Context, need ...cliNeed) error {
	if len(need) == 0 || a.Executor == nil {
		return nil
	}
	st, _, err := a.Executor.Get(ctx)
	if err != nil {
		return nil
	}
	tag, _, _ := strings.Cut(st.Version, "@")
	for _, n := range need {
		if ok, known := config.CLIAtLeast(tag, n.min); known && !ok {
			return fmt.Errorf("%s need code-review-bot %s or later; the Executor runs %s: change its version first", n.what, n.min, tag)
		}
	}
	return nil
}
