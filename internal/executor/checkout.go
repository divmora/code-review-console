package executor

import (
	_ "embed"
	"encoding/base64"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/divmora/code-review-console/internal/config"
)

// Checkout is where a review job fetches the pull request's head commit
// from, so the CLI's cross-file context (review.cross_file, code-review-bot
// 0.10.0) can look up call sites with git grep. Every executor runs
// checkout.sh first, in the directory the CLI then runs in; a fetch that
// fails or is too large leaves an empty directory and the review runs as
// before (its details then say there is no git checkout).
type Checkout struct {
	// URL is the repository's clone URL (https, or http for an instance
	// served over plain http).
	URL string
	// Refs are tried in order: the PR's head ref (refs/pull/N/head,
	// refs/merge-requests/N/head) or its source branch.
	Refs []string
	// Base is the full SHA of the PR's base commit, fetched after the head
	// so the CLI can read what the PR deletes ("" for none). When it can't
	// be fetched the head is kept.
	Base string
	// Username and Password are sent as HTTP Basic auth to URL's host only.
	Username, Password string
	// Insecure skips TLS verification (the code host's skip_tls_verify).
	Insecure bool
}

// Checkout limits, for the head and base commits together: a fetch past
// either is stopped, and the review runs without a checkout, or with the
// head only when it was the base's fetch. The local and Docker executors keep checkouts in the
// console's /tmp (times the queue's workers) and a memory-backed tmpfs, so
// they get CheckoutMaxKB; review pods get KubeCheckoutMaxKB, at most half
// of their /tmp limit (see checkoutMaxKB) so the fetch can't get the pod
// evicted.
const (
	CheckoutMaxKB     = 256 << 10
	KubeCheckoutMaxKB = 512 << 10
	CheckoutTimeout   = 120 // seconds
)

//go:embed checkout.sh
var checkoutScript string

// CheckoutScript is the shell script every executor runs before the CLI.
func CheckoutScript() string { return checkoutScript }

// checkoutDir is the directory, under the job's /tmp, that review pods and
// containers fetch into and run the CLI in.
const checkoutDir = "/tmp/src"

var fullSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

var safeRef = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// Validate checks c: an http(s) URL without credentials, and refs that are
// safe to pass to git and the shell (no spaces, no leading dash, no "..").
func (c *Checkout) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("checkout: bad clone URL %q", c.URL)
	}
	if len(c.Refs) == 0 {
		return fmt.Errorf("checkout: no refs")
	}
	for _, r := range c.Refs {
		if !safeRef.MatchString(r) || strings.HasPrefix(r, "-") || strings.Contains(r, "..") {
			return fmt.Errorf("checkout: bad ref %q", r)
		}
	}
	return nil
}

// wantCheckout reports whether t fetches the PR head first: a review with a
// valid Checkout, run by a CLI that has cross-file context.
func wantCheckout(t Task) bool {
	if t.Kind != "review" || t.Checkout == nil || t.Checkout.Validate() != nil {
		return false
	}
	ok, _ := config.CLIAtLeast(t.CLIVersion, config.CrossFileCLIVersion)
	return ok
}

// checkoutEnv is what checkout.sh reads, for a fetch into dir.
func checkoutEnv(c *Checkout, dir string, maxKB int64) map[string]string {
	env := map[string]string{
		"CODEREVIEW_CHECKOUT_DIR":     dir,
		"CODEREVIEW_CHECKOUT_URL":     c.URL,
		"CODEREVIEW_CHECKOUT_REFS":    strings.Join(c.Refs, " "),
		"CODEREVIEW_CHECKOUT_MAX_KB":  strconv.FormatInt(maxKB, 10),
		"CODEREVIEW_CHECKOUT_TIMEOUT": strconv.Itoa(CheckoutTimeout),
	}
	if fullSHA.MatchString(c.Base) {
		env["CODEREVIEW_CHECKOUT_BASE"] = c.Base
	}
	if c.Password != "" {
		env["CODEREVIEW_CHECKOUT_AUTH"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(c.Username+":"+c.Password))
	}
	if c.Insecure {
		env["CODEREVIEW_CHECKOUT_INSECURE"] = "1"
	}
	return env
}
