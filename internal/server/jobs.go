package server

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/divmora/code-review-bot/pkg/vcs"
	"github.com/divmora/code-review-console/internal/config"
	"github.com/divmora/code-review-console/internal/executor"
	"github.com/divmora/code-review-console/internal/hosterr"
	"github.com/divmora/code-review-console/internal/hosts"
	"github.com/divmora/code-review-console/internal/store"
	"github.com/divmora/code-review-console/internal/tuning"
)

// target is a code host connection for one webhook: a client for light
// calls (reactions, help, error notes) and the secrets a review job needs.
type target struct {
	client  vcs.Client
	secrets func(ctx context.Context) (map[string]string, error)
	host    hosts.Host
	// botName is the mention handle on this host; reviewer the username
	// that counts as the bot (empty: the token's user).
	botName, reviewer string
	// installation is the GitHub App installation (0 otherwise), saved
	// with queued jobs so they can be rebuilt after a restart.
	installation int64
}

// The target constructors pick the credential for repo (issue #136): the
// most specific matching credential's token, bot name and reviewer, else
// the host's own.

func (s *Server) githubTarget(h hosts.Host, installation int64, repo string) target {
	h = s.hosts.ForRepo(h, repo)
	var tokens vcs.TokenSource = vcs.StaticToken(h.Token)
	if app := s.ghApp(h.ID); app != nil && installation != 0 && h.Credential == 0 {
		tokens = app.Installation(installation)
	} else if h.Token == "" {
		tokens = missingToken(h, repo)
	}
	return target{
		client: vcs.NewGitHub(h.BaseURL, tokens),
		secrets: func(ctx context.Context) (map[string]string, error) {
			// Installation tokens are short-lived (about an hour) and scoped
			// to the installation's repositories.
			tok, err := tokens.Token(ctx)
			if err != nil {
				return nil, fmt.Errorf("github token: %w", err)
			}
			return s.withStateKey(h, map[string]string{"GITHUB_TOKEN": tok, "GITHUB_API_URL": h.BaseURL}), nil
		},
		host:         h,
		botName:      s.mention(h),
		reviewer:     h.Reviewer,
		installation: installation,
	}
}

func (s *Server) gitlabTarget(h hosts.Host, repo string) target {
	h = s.hosts.ForRepo(h, repo)
	return target{
		client: vcs.NewGitLab(h.BaseURL, h.Token, h.SkipTLSVerify),
		secrets: func(context.Context) (map[string]string, error) {
			if h.Token == "" {
				return nil, noCredential(h, repo)
			}
			return s.withStateKey(h, map[string]string{"GITLAB_TOKEN": h.Token}), nil
		},
		host:     h,
		botName:  s.mention(h),
		reviewer: h.Reviewer,
	}
}

func (s *Server) bitbucketTarget(h hosts.Host, repo string) target {
	h = s.hosts.ForRepo(h, repo)
	return target{
		client: vcs.NewBitbucket(h.BaseURL, vcs.BitbucketAuth{Token: h.Token, Email: h.Email, APIToken: h.APIToken}),
		secrets: func(context.Context) (map[string]string, error) {
			if h.Token == "" && h.APIToken == "" {
				return nil, noCredential(h, repo)
			}
			env := map[string]string{}
			if h.Token != "" {
				env["BITBUCKET_TOKEN"] = h.Token
			} else {
				env["BITBUCKET_API_TOKEN"] = h.APIToken
			}
			return s.withStateKey(h, env), nil
		},
		host:     h,
		botName:  s.mention(h),
		reviewer: h.Reviewer,
	}
}

// noCredential is the error for a repository no credential covers on a
// host without its own token.
func noCredential(h hosts.Host, repo string) error {
	group := repo
	if i := strings.LastIndex(repo, "/"); i > 0 {
		group = repo[:i]
	}
	return fmt.Errorf("no credential covers %s on %s, and the host has no token of its own: add a credential for %s under Code hosts", repo, h.Host, group)
}

// missingToken is a token source that fails with noCredential.
func missingToken(h hosts.Host, repo string) vcs.TokenSource {
	return errTokens{noCredential(h, repo)}
}

type errTokens struct{ err error }

func (e errTokens) Token(context.Context) (string, error) { return "", e.err }

// urlHost is a URL's host (with port), lower case.
func urlHost(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Host)
}

// githubWebHost is the web host an API URL serves, the way the CLI works
// it out: api.github.com serves github.com, api.<name>.ghe.com serves
// <name>.ghe.com, and Enterprise Server's https://<host>/api/v3 <host>.
func githubWebHost(api string) string {
	h := urlHost(api)
	if h == "api.github.com" || strings.HasPrefix(h, "api.") && strings.HasSuffix(h, ".ghe.com") {
		return strings.TrimPrefix(h, "api.")
	}
	return h
}

// withStateKey adds CODEREVIEW_STATE_KEY, derived per code host from the
// console's secret key: the CLI (0.6 or later) signs the markers it reads
// back from its comments, so its earlier comments still count after the
// host's token changes to another user (code-review-bot#21). Without a
// secret key nothing is added. Older CLIs ignore the variable.
func (s *Server) withStateKey(h hosts.Host, env map[string]string) map[string]string {
	if k := s.box.Derive("state key\x00" + string(h.Platform) + "\x00" + strings.ToLower(h.Host)); k != nil {
		env["CODEREVIEW_STATE_KEY"] = hex.EncodeToString(k)
	}
	return env
}

var envName = regexp.MustCompile(`[^A-Z0-9_]`)

// engineConfig is the codereview.yaml a job runs with. Only the keys the
// console sets are written; the CLI applies its own defaults to the rest
// and rejects keys it does not know ("console check-config" catches that).
type engineConfig struct {
	Model          string                         `yaml:"model,omitempty"`
	Fallback       []string                       `yaml:"fallback,omitempty"`
	Models         map[string]config.ModelProfile `yaml:"models,omitempty"`
	AllowRepoModel bool                           `yaml:"allow_repo_model,omitempty"`
	Review         map[string]any                 `yaml:"review,omitempty"`
	BotName        string                         `yaml:"bot_name,omitempty"`
	GitHub         *engineGitHub                  `yaml:"github,omitempty"`
	GitLab         []engineGitLab                 `yaml:"gitlab,omitempty"`
	Bitbucket      *engineBitbucket               `yaml:"bitbucket,omitempty"`
}

type engineBitbucket struct {
	APIURL   string `yaml:"api_url,omitempty"`
	Token    string `yaml:"token,omitempty"`
	Email    string `yaml:"email,omitempty"`
	APIToken string `yaml:"api_token,omitempty"`
}

type engineGitHub struct {
	APIURL string `yaml:"api_url,omitempty"`
	// Host is written only when the PR URLs' host isn't what api_url
	// implies (CLI 0.6.1 or later reads it; it binds the token to a host).
	Host string `yaml:"host,omitempty"`
}

type engineGitLab struct {
	BaseURL string `yaml:"base_url"`
	// Host likewise, when MR URLs use another name than base_url.
	Host          string `yaml:"host,omitempty"`
	Token         string `yaml:"token"`
	SkipTLSVerify bool   `yaml:"skip_tls_verify,omitempty"`
}

// jobConfig builds the engine config for a job. Secret values never go into
// the YAML: literal API keys move to env vars and are referenced by name.
//
// prHost is the host of the PR's URL. The CLI only sends the token for PRs
// on the host its API URL implies (code-review-bot#23), so when the PR's
// host is another (an API reached under another name, GitHub Enterprise
// Cloud's api.<name>.ghe.com), the config names it as host.
func (s *Server) jobConfig(ctx context.Context, tgt target, prHost string) ([]byte, map[string]string, error) {
	models, defModel, fallback, err := s.effectiveModels(ctx)
	if err != nil {
		return nil, nil, err
	}
	ec, env := buildEngineConfig(s.tuning.Get(ctx), models, defModel, fallback)
	if tgt.botName != "" {
		ec.BotName = tgt.botName // placeholders (@<bot> summary) follow the host's handle
	}
	// Code host settings for this job; secrets stay in env vars.
	switch h := tgt.host; h.Platform {
	case hosts.GitHub:
		gh := engineGitHub{APIURL: h.BaseURL}
		if gh.APIURL == "https://api.github.com" {
			gh.APIURL = ""
		}
		if prHost != "" && !strings.EqualFold(githubWebHost(h.BaseURL), prHost) {
			gh.Host = prHost
		}
		if gh != (engineGitHub{}) {
			ec.GitHub = &gh
		}
	case hosts.GitLab:
		gl := engineGitLab{BaseURL: h.BaseURL, Token: "${GITLAB_TOKEN}", SkipTLSVerify: h.SkipTLSVerify}
		if prHost != "" && !strings.EqualFold(urlHost(h.BaseURL), prHost) {
			gl.Host = prHost
		}
		ec.GitLab = []engineGitLab{gl}
	case hosts.Bitbucket:
		bb := &engineBitbucket{APIURL: h.BaseURL}
		if h.Token != "" {
			bb.Token = "${BITBUCKET_TOKEN}"
		} else {
			bb.Email, bb.APIToken = h.Email, "${BITBUCKET_API_TOKEN}"
		}
		ec.Bitbucket = bb
	}
	b, err := yaml.Marshal(ec)
	if err != nil {
		return nil, nil, err
	}
	return b, env, nil
}

// EngineConfigWith builds the job config from the tuning settings (review
// engine, bot name, allow_repo_model) and the model profiles, default and
// fallbacks, as YAML plus the env vars holding moved API keys. "console
// check-config" validates it with the CLI.
func EngineConfigWith(t tuning.Settings, models map[string]config.ModelProfile, defModel string, fallback []string) ([]byte, map[string]string, error) {
	ec, env := buildEngineConfig(t, models, defModel, fallback)
	b, err := yaml.Marshal(ec)
	return b, env, err
}

func buildEngineConfig(t tuning.Settings, models map[string]config.ModelProfile, defModel string, fallback []string) (engineConfig, map[string]string) {
	env := map[string]string{}
	clean := map[string]config.ModelProfile{}
	for name, m := range models {
		key := "CODEREVIEW_KEY_" + envName.ReplaceAllString(strings.ToUpper(name), "_")
		m, secret := m.WithKeyEnv(key)
		if secret != "" {
			env[key] = secret
		}
		clean[name] = m
	}
	ec := engineConfig{
		Model:          defModel,
		Fallback:       fallback,
		Models:         clean,
		AllowRepoModel: t.AllowRepoModel,
		Review:         t.Engine.Map(),
		BotName:        t.BotName,
	}
	return ec, env
}

// effectiveModels returns the model profiles, default and fallbacks
// (see models.Service.Effective).
func (s *Server) effectiveModels(ctx context.Context) (map[string]config.ModelProfile, string, []string, error) {
	return s.models.Effective(ctx)
}

type reviewOpts struct {
	Auto      bool
	Full      bool
	Overrides *config.Overrides
	By        string // admin who requested it from the UI
	// Head is the commit the push named ("" when unknown or not a push).
	// A push of another head stops a running automatic review of this
	// one (issue #188).
	Head string
	// debounce is the plain wait after a push, which a merged command or
	// UI request is held to (not the minimum interval).
	debounce time.Duration
}

// checkout is where a review job fetches the PR head from for the CLI's
// cross-file context, with the job's own code host token; nil when
// cross-file context is turned off or there is nothing to fetch. GitHub and
// GitLab keep a ref for every PR head (forks included); Bitbucket fetches
// the source branch, so a PR from a fork has no checkout. The base commit is
// the one the CLI reads from the same API; without it only the head is
// fetched. The second result is the PR's head commit as read here ("" when it
// wasn't).
func (s *Server) checkout(ctx context.Context, tgt target, ref vcs.Ref, secrets map[string]string) (*executor.Checkout, string) {
	if cf := s.tuning.Get(ctx).Engine.CrossFile; cf != nil && cf.Enabled != nil && !*cf.Enabled {
		return nil, ""
	}
	h := tgt.host
	c := &executor.Checkout{URL: "https://" + ref.Host + "/" + ref.Repo + ".git"}
	pr, err := tgt.client.GetPR(ctx, ref)
	if err != nil {
		s.logger.Warn("could not read the pull request; its base commit is not fetched", "pr", ref.String(), "error", err)
		pr = &vcs.PR{}
	}
	c.Base = pr.BaseSHA
	switch h.Platform {
	case hosts.GitHub:
		c.Refs = []string{fmt.Sprintf("refs/pull/%d/head", ref.Number)}
		c.Username, c.Password = "x-access-token", secrets["GITHUB_TOKEN"]
	case hosts.GitLab:
		// The instance URL keeps a path prefix (relative URL root) and http.
		if strings.EqualFold(urlHost(h.BaseURL), ref.Host) {
			c.URL = strings.TrimRight(h.BaseURL, "/") + "/" + ref.Repo + ".git"
		}
		c.Refs = []string{fmt.Sprintf("refs/merge-requests/%d/head", ref.Number)}
		c.Username, c.Password, c.Insecure = "oauth2", secrets["GITLAB_TOKEN"], h.SkipTLSVerify
	case hosts.Bitbucket:
		if pr.HeadBranch == "" {
			return nil, pr.HeadSHA
		}
		c.Refs = []string{"refs/heads/" + pr.HeadBranch}
		if tok := secrets["BITBUCKET_TOKEN"]; tok != "" {
			c.Username, c.Password = "x-token-auth", tok
		} else {
			c.Username, c.Password = "x-bitbucket-api-token-auth", secrets["BITBUCKET_API_TOKEN"]
		}
	default:
		return nil, pr.HeadSHA
	}
	if c.Validate() != nil {
		return nil, pr.HeadSHA
	}
	return c, pr.HeadSHA
}

// reviewedHead looks for a review whose result was lost (issue #261) on the
// pull request: it returns the commit the bot's summary covers when that is
// one of heads or the current head, else "". The CLI writes the summary after
// its comments, so they are posted too.
func (s *Server) reviewedHead(ctx context.Context, tgt target, ref vcs.Ref, heads ...string) string {
	// The job may have used up its time; the look is short.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	pr, err := tgt.client.GetPR(ctx, ref)
	if err != nil {
		s.logger.Warn("could not check whether the review was posted", "pr", ref.String(), "error", err)
		return ""
	}
	st, err := tgt.client.BotState(ctx, pr)
	if err != nil {
		s.logger.Warn("could not check whether the review was posted", "pr", ref.String(), "error", err)
		return ""
	}
	if st == nil || st.ReviewedSHA == "" || !slices.Contains(append(heads, pr.HeadSHA), st.ReviewedSHA) {
		return ""
	}
	return st.ReviewedSHA
}

// shortSHA is a commit's first 7 characters.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (s *Server) newTask(ctx context.Context, tgt target, ref vcs.Ref, kind string, ov *config.Overrides) (executor.Task, error) {
	secrets, err := tgt.secrets(ctx)
	if err != nil {
		return executor.Task{}, err
	}
	cfgYAML, keyEnv, err := s.jobConfig(ctx, tgt, ref.Host)
	if err != nil {
		return executor.Task{}, err
	}
	for k, v := range keyEnv {
		secrets[k] = v
	}
	// Keys of profiles managed in the admin panel: the executor passes
	// only the config file's api_key_env names through on its own.
	extra, err := s.models.KeyEnvs(ctx)
	if err != nil {
		return executor.Task{}, err
	}
	for k, v := range extra {
		if _, taken := secrets[k]; !taken {
			secrets[k] = v
		}
	}
	// Extra variables an admin chose to pass to every review job.
	for _, k := range s.tuning.Get(ctx).ExtraEnv {
		if _, taken := secrets[k]; !taken && tuning.CheckEnvName(k) == nil {
			if v, ok := os.LookupEnv(k); ok {
				secrets[k] = v
			}
		}
	}
	t := executor.Task{
		ID:         fmt.Sprintf("%s-%d-%d", strings.ReplaceAll(ref.Repo, "/", "-"), ref.Number, time.Now().UnixNano()),
		Kind:       kind,
		URL:        webURL(ref),
		Post:       true,
		ConfigYAML: cfgYAML,
		Env:        secrets,
	}
	if kind == "review" || kind == "ask" {
		ov = s.withLearnings(ctx, ref, ov)
	}
	if ov != nil {
		t.Overrides = ov.ForCLI()
	}
	return t, nil
}

// enqueueReview schedules a review, merging with a pending one for the PR.
func (s *Server) enqueueReview(tgt target, ref vcs.Ref, opts reviewOpts, debounce bool) error {
	var delay time.Duration
	if debounce {
		t := s.tuning.Get(context.Background())
		delay = t.DebounceDuration()
		opts.debounce = delay
		// At most one automatic review per interval (issue #188): a push
		// soon after a review waits; later pushes merge into the wait.
		if iv := t.MinIntervalDuration(); iv > 0 && opts.Auto {
			if last := s.queue.LastDone(reviewKey(ref)); !last.IsZero() {
				delay = max(delay, time.Until(last.Add(iv)))
			}
		}
	}
	return s.enqueueReviewWith(tgt, ref, opts, delay, "")
}

// enqueueReviewWith queues a review after delay; id is a saved job to
// reuse (one restored after a restart) or "".
func (s *Server) enqueueReviewWith(tgt target, ref vcs.Ref, opts reviewOpts, delay time.Duration, id string) error {
	cur := opts
	job := &Job{
		Key:   reviewKey(ref),
		Label: "review " + ref.String(),
		State: &cur,
	}
	reMeta := func() {
		kind, trigger := "review", "push"
		if cur.Full {
			kind = "full review"
		}
		if !cur.Auto {
			trigger = "command"
		}
		if cur.By != "" {
			trigger = "ui"
		}
		job.Meta = meta(ref, kind, trigger)
		job.Meta.RequestedBy, job.Meta.Head = cur.By, cur.Head
	}
	job.Delay = delay
	job.Merge = func(older *Job) {
		if o, ok := older.State.(*reviewOpts); ok {
			cur.Full = cur.Full || o.Full
			cur.Auto = cur.Auto && o.Auto
			if cur.By == "" {
				cur.By = o.By
			}
			cur.Head = firstNonEmpty(cur.Head, o.Head)
		}
		if !cur.Auto && job.Delay > cur.debounce {
			// A request merged in: it doesn't wait for the minimum interval.
			job.Delay = cur.debounce
		}
		reMeta()
	}
	// A push of a newer commit stops the running automatic review of an
	// older one: its comments and approval would be for a stale head.
	// Reviews asked for with a command or from the admin panel finish.
	job.Supersedes = func(running *Job) *Superseded {
		o, ok := running.State.(*reviewOpts)
		if !ok || !cur.Auto || cur.Head == "" || !o.Auto || o.By != "" || o.Head == "" || o.Head == cur.Head {
			return nil
		}
		return &Superseded{By: cur.Head, Reason: "superseded by a newer push (" + shortSHA(cur.Head) + ")"}
	}
	reMeta()
	job.Run = func(ctx context.Context, rep *Report) error {
		// The token as it is now: renewed while the job waited (issue #214).
		tgt := s.current(tgt, ref.Repo)
		if cur.By == "" { // requests from the admin panel are not budgeted
			if why := s.overBudget(ctx, ref); why != "" {
				rep.Skipped, rep.Note = true, why
				s.logger.Warn("review skipped: token budget", "pr", ref.String(), "reason", why)
				if !cur.Auto {
					_ = tgt.client.PostComment(ctx, &vcs.PR{Ref: ref}, "⏸️ Review skipped: "+why+".")
				}
				return nil
			}
		}
		t, err := s.newTask(ctx, tgt, ref, "review", cur.Overrides)
		if err != nil {
			return err
		}
		t.Full, t.Auto, t.Commands = cur.Full, cur.Auto, true
		var head string
		t.Checkout, head = s.checkout(ctx, tgt, ref, t.Env)
		// Posting options are resolved when the job runs, so a change in
		// the admin panel applies to reviews still waiting.
		acc := s.access(ctx, ref)
		t.ScoreLabels, t.CommitStatus = acc.ScoreLabels, acc.CommitStatus
		if acc.Approve {
			e := s.settings.Runtime(ctx)
			t.Approval = &executor.Approval{Block: e.ApproveBlock, MinScore: e.ApproveMinScore, MinSecurityScore: e.ApproveMinSecurity, Withdraw: e.ApproveWithdraw, UnusedDeletions: e.ApproveUnused}
		}
		res, err := s.exec.Run(ctx, t)
		if sup := SupersededBy(ctx); sup != nil {
			rep.Skipped, rep.Note = true, sup.Reason
			s.logger.Info("review stopped: a newer commit was pushed", "pr", ref.String(), "head", sup.By)
			return nil
		}
		var lost *executor.LostResultError
		if errors.As(err, &lost) {
			if sha := s.reviewedHead(ctx, tgt, ref, cur.Head, head); sha != "" {
				res, err = &executor.Result{Unreadable: "posted for " + shortSHA(sha) + ", but its result could not be read (" + truncate(lost.Err.Error(), 300) + ")"}, nil
			}
		}
		if err != nil {
			var re *executor.RunError
			if errors.As(err, &re) && re.Logs != "" {
				s.logger.Warn("review job failed", "pr", ref.String(), "executor", s.exec.Name(), "logs", tail(re.Logs, 2000))
			}
			if !cur.Auto && !WillRetry(ctx, err) { // a retry is no failure yet (issue #189)
				_ = tgt.client.PostComment(context.WithoutCancel(ctx), &vcs.PR{Ref: ref}, "⚠️ The review failed: "+truncate(err.Error(), 500))
			}
			return err
		}
		if res.Skipped {
			rep.Skipped, rep.Note = true, res.SkipReason
			s.logger.Info("review skipped", "pr", ref.String(), "reason", res.SkipReason)
			if !cur.Auto {
				_ = tgt.client.PostComment(ctx, &vcs.PR{Ref: ref}, "ℹ️ Review skipped: "+res.SkipReason)
			}
			return nil
		}
		rep.Comments, rep.Files, rep.Model = res.Posted, res.Files, res.Model
		rep.TokensIn, rep.TokensOut = res.TokensIn, res.TokensOut
		rep.Result, rep.Approval = res.Raw, res.Approval
		rep.Diagram, rep.DiagramTokens = res.Diagram, res.DiagramTokens
		rep.Labels, rep.LabelsApplied, rep.LabelsTokens = res.Labels, res.LabelsApplied, res.LabelsTokens
		if sc := res.Scores; sc != nil {
			rep.Scores = &store.Scores{Quality: sc.Quality, Security: sc.Security, Maintainability: sc.Maintainability}
		}
		if res.Stale && res.Posted == 0 && res.Rejected == 0 {
			// The bot saw a newer commit before posting and posted
			// nothing (code-review-bot 0.13.0): kept for its details and
			// tokens, but skipped, so Impact leaves its findings out.
			rep.Skipped, rep.Scores, rep.Approval = true, nil, ""
			rep.Note = "superseded by a newer push (" + shortSHA(res.CurrentHead) + "): not posted"
			s.logger.Info("review not posted: a newer commit was pushed", "pr", ref.String(), "head", res.CurrentHead)
			return nil
		}
		rep.Ended = res.Ended // kept whatever the note says
		switch {
		case res.Stale:
			// Posted, but the head moved before approving: the newer
			// head's review decides the approval.
			rep.Approval, rep.Note = "superseded", "approval superseded by a newer push ("+shortSHA(res.CurrentHead)+")"
		case res.Unreadable != "":
			rep.Note = res.Unreadable
			s.logger.Warn("review result unreadable", "pr", ref.String(), "reason", res.Unreadable, "logs", tail(res.Logs, 2000))
		case res.TooLarge:
			rep.Note = "too many files for an automatic review"
		case res.Partial:
			rep.Note = "partial review"
		case res.FilesIncomplete != "":
			rep.Note = "not all changed files reviewed: " + truncate(res.FilesIncomplete, 200)
		case res.ChangedFiles > 0:
			rep.Note = fmt.Sprintf("%d of %d changed files reviewed so far, over the limit of files per review", res.CoveredFiles, res.ChangedFiles)
		case res.Ended != "" || res.Approval == "not_needed":
			// Merged or closed while the review ran (code-review-bot
			// 0.15.0, its issue #84): the findings were posted, nothing to approve.
			s.endedDuringReview(ctx, ref, rep, res.Ended, res.ApprovalReason)
		case res.Approval == "failed" && approvalSuperseded(tgt.host.Platform, ref.Repo, res.ApprovalReason):
			// The code host refused to approve the reviewed head because a
			// newer commit landed: not a failure (issue #188).
			rep.Approval, rep.Note = "superseded", "approval superseded by a newer push"
			if pr, err := tgt.client.GetPR(ctx, ref); err == nil && pr.HeadSHA != "" {
				rep.Note += " (" + shortSHA(pr.HeadSHA) + ")"
			}
		case res.Approval == "failed":
			// Older CLIs try to approve a merge request merged during the
			// review, and GitLab answers 401, which reads like a missing
			// role (issue #218): look before calling it a failure.
			if state := endedState(ctx, tgt.client, ref); state != "" {
				s.endedDuringReview(ctx, ref, rep, state, "")
				break
			}
			rep.Note = "could not approve: " + truncate(res.ApprovalReason, 200)
		}
		s.logger.Info("review posted", "pr", ref.String(), "executor", s.exec.Name(), "comments", res.Posted, "files", res.Files,
			"tokens_in", res.TokensIn, "tokens_out", res.TokensOut, "approval", res.Approval)
		return nil
	}
	saved := func() queuedPayload {
		p := payloadFor("review", tgt, ref)
		p.Full, p.Auto, p.By, p.Overrides, p.Trigger, p.Head = cur.Full, cur.Auto, cur.By, cur.Overrides, job.Meta.Trigger, cur.Head
		return p
	}
	if err := s.submit(job, saved(), id); err != nil {
		return err
	}
	s.updateSaved(job, saved()) // a merge with a waiting review may have changed the options
	return nil
}

// endedDuringReview records a review of a merge request that was merged or
// closed while it ran (state "merged" or "closed"; "" when the CLI said only
// approval "not_needed", for one already merged when the review started).
func (s *Server) endedDuringReview(_ context.Context, ref vcs.Ref, rep *Report, state, reason string) {
	if rep.Approval != "" {
		rep.Approval = "not_needed"
	}
	if state == "" {
		rep.Note = "approval not needed"
		if reason != "" {
			rep.Note += ": " + truncate(reason, 200)
		}
		return
	}
	rep.Ended = state
	rep.Note = state + " before the review finished"
	s.logger.Info("merge request "+state+" during the review", "pr", ref.String())
}

// endedState is "merged" or "closed" when the merge request is no longer
// open, "" when it is open or can't be read.
func endedState(ctx context.Context, c vcs.Client, ref vcs.Ref) string {
	pr, err := c.GetPR(ctx, ref)
	if err != nil {
		return ""
	}
	switch pr.State {
	case vcs.StateMerged:
		return store.EndedMerged
	case vcs.StateClosed:
		return store.EndedClosed
	}
	return ""
}

// reviewKey is the queue key of a pull request's reviews.
func reviewKey(ref vcs.Ref) string { return "review:" + ref.String() }

// approvalSuperseded tells whether an approval failed only because the
// reviewed head is no longer the pull request's head (HTTP 409 on
// approve: GitLab's "SHA does not match HEAD of source branch").
func approvalSuperseded(platform, repo, reason string) bool {
	e := hosterr.Explain(platform, repo, reason)
	return e != nil && e.Kind == hosterr.Superseded
}

func (s *Server) enqueueAnswer(tgt target, ref vcs.Ref, question string, ov *config.Overrides) error {
	return s.enqueueAnswerWith(tgt, ref, question, ov, "")
}

func (s *Server) enqueueAnswerWith(tgt target, ref vcs.Ref, question string, ov *config.Overrides, id string) error {
	p := payloadFor("answer", tgt, ref)
	p.Question, p.Overrides, p.Trigger = question, ov, "command"
	return s.submit(&Job{
		Key:   fmt.Sprintf("answer:%s:%d", ref.String(), time.Now().UnixNano()),
		Label: "answer " + ref.String(),
		Meta:  meta(ref, "answer", "command"),
		Run: func(ctx context.Context, rep *Report) error {
			tgt := s.current(tgt, ref.Repo)
			if why := s.overBudget(ctx, ref); why != "" {
				rep.Skipped, rep.Note = true, why
				return tgt.client.PostComment(ctx, &vcs.PR{Ref: ref}, "⏸️ Not answered: "+why+".")
			}
			t, err := s.newTask(ctx, tgt, ref, "ask", ov)
			if err != nil {
				return err
			}
			t.Question = question
			_, err = s.exec.Run(ctx, t)
			return err
		},
	}, p, id)
}

// enqueueDiagram runs "@bot diagram": the flow diagram for the current
// head, drawn from the last review and put in the walkthrough, without
// reviewing again (issue #161), then a comment that links to it. An
// admin's "Flow diagram: off" refuses it.
func (s *Server) enqueueDiagram(tgt target, ref vcs.Ref, ov *config.Overrides, id string) error {
	p := payloadFor("diagram", tgt, ref)
	p.Overrides, p.Trigger = ov, "command"
	return s.submit(&Job{
		Key:   fmt.Sprintf("diagram:%s:%d", ref.String(), time.Now().UnixNano()),
		Label: "diagram " + ref.String(),
		Meta:  meta(ref, "diagram", "command"),
		Run: func(ctx context.Context, rep *Report) error {
			tgt := s.current(tgt, ref.Repo)
			pr := &vcs.PR{Ref: ref}
			if ov != nil && ov.Diagram != nil && *ov.Diagram == "off" {
				rep.Skipped, rep.Note = true, "flow diagrams are off for this repository"
				return tgt.client.PostComment(ctx, pr, "ℹ️ Flow diagrams are turned off for this repository in the review console.")
			}
			if why := s.overBudget(ctx, ref); why != "" {
				rep.Skipped, rep.Note = true, why
				return tgt.client.PostComment(ctx, pr, "⏸️ No diagram: "+why+".")
			}
			t, err := s.newTask(ctx, tgt, ref, "diagram", ov)
			if err != nil {
				return err
			}
			res, err := s.exec.Run(ctx, t)
			if err != nil && WillRetry(ctx, err) {
				return err // tried again later (issue #189)
			}
			if err != nil {
				msg := truncate(err.Error(), 500)
				var re *executor.RunError
				if errors.As(err, &re) && strings.Contains(re.Logs, "flag provided but not defined: -diagram-only") {
					msg = "the review CLI is older than code-review-bot " + config.DiagramCLIVersion
				}
				_ = tgt.client.PostComment(context.WithoutCancel(ctx), pr, "⚠️ The flow diagram failed: "+msg)
				return err
			}
			rep.Model, rep.TokensIn, rep.TokensOut = res.Model, res.TokensIn, res.TokensOut
			rep.Diagram, rep.DiagramTokens = res.Diagram, res.DiagramTokens
			if !res.Diagram {
				rep.Note = firstNonEmpty(res.DiagramNote, "no flow to draw")
				return tgt.client.PostComment(ctx, pr, "ℹ️ No flow diagram: "+rep.Note+".")
			}
			// The CLI edits the walkthrough, which notifies nobody: say it's
			// there. The diagram is posted, so a failure here doesn't fail
			// the job (a retry would draw it again).
			where := "walkthrough"
			if u := s.summaryURL(ctx, tgt, pr); u != "" {
				where = "[walkthrough](" + u + ")"
			}
			if err := tgt.client.PostComment(ctx, pr, "🧭 The flow diagram is ready: open **Changed flow** in the "+where+"."); err != nil {
				s.logger.Warn("could not post that the flow diagram is ready", "pr", ref.String(), "error", err)
			}
			return nil
		},
	}, p, id)
}

// summaryURL links to the bot's summary comment (the walkthrough), or is ""
// when it can't be found.
func (s *Server) summaryURL(ctx context.Context, tgt target, pr *vcs.PR) string {
	st, err := tgt.client.BotState(ctx, pr)
	if err != nil {
		s.logger.Debug("could not find the walkthrough comment", "pr", pr.String(), "error", err)
		return ""
	}
	u := webURL(pr.Ref)
	if st == nil || st.SummaryID == "" || u == "" {
		return ""
	}
	switch pr.Platform {
	case vcs.GitHub:
		return u + "#issuecomment-" + st.SummaryID
	case vcs.GitLab:
		return u + "#note_" + st.SummaryID
	case vcs.Bitbucket:
		return u + "#comment-" + st.SummaryID
	}
	return ""
}

func (s *Server) postHelp(tgt target, ref vcs.Ref) error {
	return s.postHelpWith(tgt, ref, "")
}

func (s *Server) postHelpWith(tgt target, ref vcs.Ref, id string) error {
	p := payloadFor("help", tgt, ref)
	p.Trigger = "command"
	return s.submit(&Job{
		Key: fmt.Sprintf("help:%s:%d", ref.String(), time.Now().UnixNano()), Label: "help " + ref.String(),
		Meta: meta(ref, "help", "command"),
		Run: func(ctx context.Context, rep *Report) error {
			tgt := s.current(tgt, ref.Repo)
			return tgt.client.PostComment(ctx, &vcs.PR{Ref: ref}, helpText(firstNonEmpty(tgt.botName, s.tuning.Get(ctx).BotName)))
		},
	}, p, id)
}

func (s *Server) dispatch(tgt target, ref vcs.Ref, cmd command, ov *config.Overrides) error {
	switch cmd.kind {
	case "review":
		return s.enqueueReview(tgt, ref, reviewOpts{Overrides: ov}, false)
	case "full":
		return s.enqueueReview(tgt, ref, reviewOpts{Full: true, Overrides: ov}, false)
	case "help":
		return s.postHelp(tgt, ref)
	case "diagram":
		return s.enqueueDiagram(tgt, ref, ov, "")
	case "remember":
		return s.remember(tgt, ref, cmd.question, cmd.author, cmd.sourceRef)
	default:
		return s.enqueueAnswer(tgt, ref, cmd.question, ov)
	}
}

// mention is the bot's handle on a host: the host's bot_name, else the
// top-level bot_name, else the token's user, so command hints and
// mentions reach the real bot account, else "codereview".
func (s *Server) mention(h hosts.Host) string {
	return firstNonEmpty(h.BotName, s.tuning.Get(context.Background()).BotName, s.self(h), "codereview")
}

// reviewerFor is the username that counts as the bot for tgt's repository.
func (s *Server) reviewerFor(tgt target) string {
	if tgt.reviewer != "" {
		return tgt.reviewer
	}
	return s.self(tgt.host)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// ReviewNow queues a review requested from the admin panel (a pasted URL
// or a re-run). It is an explicit request, so the allowlist, reviewer and
// branch-sync rules do not apply; the repository's settings still do.
func (s *Server) ReviewNow(ctx context.Context, ref vcs.Ref, full bool, by string) error {
	if _, ok := s.hosts.Find(ref.Platform, ref.Host); !ok {
		return fmt.Errorf("no enabled %s host for %s: add it under Code hosts", ref.Platform, ref.Host)
	}
	tgt, err := s.targetFor(ref.Platform, ref.Host, 0, ref.Repo)
	if err != nil {
		return err
	}
	acc := s.access(ctx, ref)
	return s.enqueueReview(tgt, ref, reviewOpts{Full: full, By: by, Overrides: s.overrides(acc)}, false)
}
