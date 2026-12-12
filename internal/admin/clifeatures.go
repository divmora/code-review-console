package admin

import (
	"context"
	"fmt"
	"strings"

	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/tuning"
)

// checkEngineCLI refuses review engine settings that need a newer CLI:
// cross-file context (review.cross_file) needs 0.10.0. Older releases
// ignore the key in reviews but fail "console check-config".
func (a *Admin) checkEngineCLI(ctx context.Context, e tuning.Engine) error {
	if e.CrossFile.Empty() {
		return nil
	}
	return a.requireCLI(ctx, cliNeed{"cross-file context", config.CrossFileCLIVersion})
}

// checkModelCLI refuses a model profile's max_tokens_cap (0.10.0) while
// the Executor runs an older release.
func (a *Admin) checkModelCLI(ctx context.Context, m config.ModelProfile) error {
	if _, ok := m["max_tokens_cap"]; !ok {
		return nil
	}
	return a.requireCLI(ctx, cliNeed{"max_tokens_cap", config.MaxTokensCapCLIVersion})
}

// checkCLIFeatures refuses review settings the Executor's code-review-bot
// release can't take: older CLIs reject override keys they don't know, so
// every review would fail. A flow diagram (issue #161) needs 0.7.0, labels
// (issue #162) 0.8.0. Unknown versions (the local executor, latest, a
// digest) are allowed.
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
