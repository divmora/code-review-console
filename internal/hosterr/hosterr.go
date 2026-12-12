// Package hosterr explains code host API errors that reach the Reviews
// table (issue #190): a failed approval or a failed job carries the raw
// response, as code-review-bot's vcs.HTTPError formats it
// ("gitlab POST /projects/1/merge_requests/94/approve: HTTP 401: {...}").
// Explain maps the common ones to what they usually mean and how to fix
// them; the raw text stays with the job.
package hosterr

import (
	"regexp"
	"strconv"
	"strings"
)

// Kinds of explained errors. They are stable keys: the admin app and the
// per-host grouping use them.
const (
	ApproveDenied = "approve_denied" // 401/403 on approve
	TokenRejected = "token_rejected" // 401 elsewhere
	Forbidden     = "forbidden"      // 403 elsewhere
	NotVisible    = "not_visible"    // 404
	Superseded    = "superseded"     // 409: a newer push landed
	OwnPR         = "own_pr"         // GitHub 422: approving its own PR
	RateLimited   = "rate_limited"   // 429
	HostError     = "host_error"     // 5xx
)

// Operations a failed request was doing.
const (
	OpApprove  = "approve"
	OpWithdraw = "withdraw"
	OpRead     = "read"
	OpPost     = "post"
)

// Explanation is what an error usually means and how to fix it.
type Explanation struct {
	Kind   string `json:"kind"`
	Op     string `json:"op"`
	Status int    `json:"status"`
	// Title is a few words, used to group failures ("Approvals not allowed").
	Title string `json:"title"`
	// Summary says what happened, Fix what to do about it (empty when
	// nothing needs doing).
	Summary string `json:"summary"`
	Fix     string `json:"fix,omitempty"`
}

// httpRe finds vcs.HTTPError text: "<host> <METHOD> <path>: HTTP <status>".
// Requiring the method and path keeps model provider errors
// ("openai: HTTP 401: ...") out: they aren't code host errors.
var httpRe = regexp.MustCompile(`(?:^|\s)\S+ (GET|POST|PUT|PATCH|DELETE) (/\S*): HTTP (\d{3})\b`)

// Explain explains the first code host HTTP error in msg, for repo on
// platform ("github", "gitlab", "bitbucket"). It returns nil when msg
// holds none, or one it has nothing useful to say about.
func Explain(platform, repo, msg string) *Explanation {
	m := httpRe.FindStringSubmatchIndex(msg)
	if m == nil {
		return nil
	}
	method, path := msg[m[2]:m[3]], msg[m[4]:m[5]]
	status, _ := strconv.Atoi(msg[m[6]:m[7]])
	op := opOf(msg[:m[0]], method, path)
	body := strings.ToLower(msg[m[1]:])
	where := repo
	if where == "" {
		where = "this repository"
	}
	user := "the bot user"
	if platform == "github" {
		user = "the bot"
	}
	e := &Explanation{Op: op, Status: status}
	switch {
	case status == 401 && op == OpApprove && platform == "gitlab",
		status == 403 && op == OpApprove:
		// GitLab answers 401, not 403, when the user may not approve.
		e.Kind, e.Title = ApproveDenied, "Approvals not allowed"
		e.Summary = capital(user) + " can't approve in " + where + "."
		e.Fix = approveFix(platform)
	case status == 401:
		e.Kind, e.Title = TokenRejected, "Token rejected"
		e.Summary = "The code host rejected the token used for " + where + ": it is invalid, expired or revoked."
		e.Fix = "Test the host on Code hosts and replace the token, or fix the credential that covers this repository."
	case status == 403 && op == OpWithdraw:
		e.Kind, e.Title = Forbidden, "Approvals can't be withdrawn"
		e.Summary = capital(user) + " can't withdraw its approval in " + where + "."
		e.Fix = withdrawFix(platform)
	case status == 403:
		e.Kind, e.Title = Forbidden, "Access denied"
		e.Summary = "The token can see " + where + " but isn't allowed to " + verb(op) + " there."
		e.Fix = forbiddenFix(platform)
	case status == 404:
		e.Kind, e.Title = NotVisible, "Project not visible"
		e.Summary = "The project or merge request isn't visible to the token used for " + where + "."
		e.Fix = notFoundFix(platform)
	case status == 409:
		e.Kind, e.Title = Superseded, "Superseded by a newer push"
		e.Summary = "A newer push landed while the review ran, so the code host refused to " + verb(op) + " the old head."
		e.Fix = "Nothing to do: the review of the new push takes over."
	case status == 422 && op == OpApprove && strings.Contains(body, "own pull request"):
		e.Kind, e.Title = OwnPR, "Can't approve its own pull requests"
		e.Summary = "GitHub doesn't let the bot approve a pull request that it opened."
		e.Fix = "Expected for pull requests the bot's account opened; nothing to do."
	case status == 429:
		e.Kind, e.Title = RateLimited, "Rate limited"
		e.Summary = "The code host rate-limited the token used for " + where + "."
		e.Fix = "Re-run the review later. If it keeps happening, give the bot its own token or credential instead of sharing one."
	case status >= 500:
		e.Kind, e.Title = HostError, "Code host error"
		e.Summary = "The code host failed to answer (HTTP " + strconv.Itoa(status) + ")."
		e.Fix = "Usually temporary: re-run the review. Check the code host's status if it persists."
	default:
		return nil
	}
	return e
}

// opOf tells what the request was doing, from code-review-bot's error
// prefix ("approve: ", "unapprove: ", "dismiss approval: ") or the path.
func opOf(prefix, method, path string) string {
	p := strings.ToLower(strings.TrimSpace(prefix))
	path = strings.ToLower(path)
	switch {
	case strings.HasSuffix(p, "unapprove:"), strings.HasSuffix(p, "dismiss approval:"),
		strings.HasSuffix(path, "/unapprove"), strings.Contains(path, "/dismissals"),
		method == "DELETE" && strings.HasSuffix(path, "/approve"):
		return OpWithdraw
	case strings.HasSuffix(p, "approve:"), strings.HasSuffix(path, "/approve"):
		return OpApprove
	case method == "GET":
		return OpRead
	}
	return OpPost
}

func verb(op string) string {
	switch op {
	case OpApprove:
		return "approve"
	case OpWithdraw:
		return "withdraw the approval"
	case OpRead:
		return "read the merge request"
	}
	return "post the review"
}

func approveFix(platform string) string {
	switch platform {
	case "gitlab":
		return "Give the bot user the Developer role in the project (or add it to the approval rule that applies), check that approvals aren't restricted to other users, or use a group credential whose user can approve there."
	case "github":
		return "A GitHub App needs the Pull requests: write permission; a token's user needs write access to the repository. Check branch protection too."
	case "bitbucket":
		return "The bot's account needs write access to the repository to approve."
	}
	return "Give the bot's account permission to approve in this repository."
}

func withdrawFix(platform string) string {
	if platform == "github" {
		return "Dismissing reviews needs write access, and branch protection may limit who can dismiss them: allow the bot, or turn off withdrawing approvals in Settings."
	}
	return "Give the bot's account the access it used to approve, or turn off withdrawing approvals in Settings."
}

func forbiddenFix(platform string) string {
	switch platform {
	case "gitlab":
		return "Give the bot user at least the Developer role in the project, and make sure the token has the api scope (or use a group credential that does)."
	case "github":
		return "A GitHub App needs Pull requests: write (and Contents: read) on this repository; a token's user needs write access."
	case "bitbucket":
		return "The bot's account or access token needs write access to the repository and pull request scopes."
	}
	return "Give the bot's token write access to the repository."
}

func notFoundFix(platform string) string {
	switch platform {
	case "gitlab":
		return "Add the bot user to the project (or its group), or use a group credential for it. Private projects answer 404, not 403, to users who aren't members."
	case "github":
		return "Install the GitHub App on this repository (or give the token's user access to it). Private repositories answer 404 to tokens that can't see them."
	case "bitbucket":
		return "Give the bot's account access to the repository, or use a credential for its workspace."
	}
	return "Give the bot's token access to the repository."
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
