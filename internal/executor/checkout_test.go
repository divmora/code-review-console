package executor

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/divmora/code-review-console/internal/config"
)

// gitServer serves a repository over git's smart HTTP protocol (git
// http-backend). It has a commit on main and refs/pull/7/head, and answers
// 401 without the Basic credentials x-access-token:good.
type gitServer struct {
	URL  string // clone URL
	Head string // refs/pull/7/head
	Base string // the commit it started from; no ref points at it
	srv  *httptest.Server
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newGitServer(t *testing.T) *gitServer {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	work := filepath.Join(root, "work")
	run(t, root, "init", "-q", "-b", "main", work)
	if err := os.WriteFile(filepath.Join(work, "a.go"), []byte("package a\n\nfunc Helper() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "older")
	// The PR deletes old.bin (2 MiB that doesn't compress).
	big := make([]byte, 2<<20)
	_, _ = rand.Read(big)
	if err := os.WriteFile(filepath.Join(work, "old.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "base")
	base := run(t, work, "rev-parse", "HEAD")
	run(t, work, "rm", "-q", "old.bin")
	if err := os.WriteFile(filepath.Join(work, "b.go"), []byte("package a\n\nfunc use() { Helper() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2 MiB that doesn't compress, for the size limit.
	_, _ = rand.Read(big)
	if err := os.WriteFile(filepath.Join(work, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, work, "add", ".")
	run(t, work, "commit", "-q", "-m", "pr")
	head := run(t, work, "rev-parse", "HEAD")
	// main has moved on since the PR's base.
	run(t, work, "reset", "-q", "--hard", base)
	run(t, work, "commit", "-q", "--allow-empty", "-m", "later")
	bare := filepath.Join(root, "o", "r.git")
	run(t, root, "clone", "-q", "--bare", work, bare)
	run(t, work, "push", "-q", bare, head+":refs/pull/7/head")
	run(t, bare, "config", "http.receivepack", "false")
	g := serveGit(t, root, head)
	g.Base = base
	return g
}

// serveGit serves the bare repository root/o/r.git.
func serveGit(t *testing.T, root, head string) *gitServer {
	t.Helper()
	backend := filepath.Join(run(t, root, "--exec-path"), "git-http-backend")
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:good"))
	mux := http.NewServeMux()
	mux.HandleFunc("/moved/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(r.URL.String(), "/moved/", "/o/", 1), http.StatusFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &gitServer{URL: srv.URL + "/o/r.git", Head: head, srv: srv}
}

// runCheckout runs checkout.sh as the local executor does and returns the
// checkout directory and the script's log.
func runCheckout(t *testing.T, c *Checkout, maxKB int64) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "src")
	cmd := exec.Command("/bin/sh", "-c", checkoutScript)
	cmd.Env = baseEnv()
	for k, v := range checkoutEnv(c, dir, maxKB) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checkout.sh must always succeed: %v\n%s", err, out)
	}
	return dir, string(out)
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("checkout dir: %v", err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestCheckoutFetchesHead(t *testing.T) {
	g := newGitServer(t)
	dir, logs := runCheckout(t, &Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "good"}, CheckoutMaxKB)
	if !strings.Contains(logs, "fetched refs/pull/7/head") {
		t.Errorf("logs: %s", logs)
	}
	// Only .git: nothing from the PR is written as a file.
	if names := entries(t, dir); len(names) != 1 || names[0] != ".git" {
		t.Errorf("checkout holds %v, want only .git", names)
	}
	// What the CLI does (FindGitSearch): the head commit is there, and git
	// grep at it finds the call site in another file.
	run(t, dir, "cat-file", "-e", g.Head+"^{commit}")
	if out := run(t, dir, "grep", "-n", "-w", "Helper", g.Head, "--", "."); !strings.Contains(out, "b.go:3:func use() { Helper() }") {
		t.Errorf("git grep at head: %s", out)
	}
	if strings.Contains(logs, "good") {
		t.Error("the token must not be logged")
	}
}

// The base commit is fetched by its SHA after the head, so the CLI can read
// what the PR deletes (issue #256). When it can't be, the head stays usable
// and nothing of the base is left.
func TestCheckoutFetchesBase(t *testing.T) {
	g := newGitServer(t)
	for name, c := range map[string]struct {
		base  string
		maxKB int64
		log   string
		there bool
	}{
		"fetched":        {g.Base, CheckoutMaxKB, "fetched the base commit " + g.Base, true},
		"unknown commit": {strings.Repeat("1", 40), CheckoutMaxKB, "could not fetch the base commit", false},
		"too large":      {g.Base, 3 << 10, "larger than 3072 KiB; reviewing with the head commit only", false},
		"not a SHA":      {"--upload-pack=x", CheckoutMaxKB, "fetched refs/pull/7/head", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, logs := runCheckout(t, &Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Base: c.base, Username: "x-access-token", Password: "good"}, c.maxKB)
			if !strings.Contains(logs, c.log) {
				t.Errorf("logs: %s", logs)
			}
			if names := entries(t, dir); len(names) != 1 || names[0] != ".git" {
				t.Errorf("checkout holds %v, want only .git", names)
			}
			if out := run(t, dir, "grep", "-n", "-w", "Helper", g.Head, "--", "."); !strings.Contains(out, "b.go:3:") {
				t.Errorf("git grep at head: %s", out)
			}
			if c.there {
				if out := run(t, dir, "ls-tree", "-r", "--name-only", g.Base); out != "a.go\nold.bin" {
					t.Errorf("files at the base: %q", out)
				}
				if size := run(t, dir, "cat-file", "-s", g.Base+":old.bin"); size != "2097152" {
					t.Errorf("old.bin at the base: %s bytes", size)
				}
				return
			}
			if _, err := os.Stat(filepath.Join(dir, ".git", "base")); !os.IsNotExist(err) {
				t.Errorf("the base's objects are left behind: %v", err)
			}
		})
	}
}

func TestCheckoutTriesRefsInOrder(t *testing.T) {
	g := newGitServer(t)
	dir, logs := runCheckout(t, &Checkout{URL: g.URL, Refs: []string{"refs/heads/gone", "refs/pull/7/head"}, Username: "x-access-token", Password: "good"}, CheckoutMaxKB)
	if !strings.Contains(logs, "could not fetch refs/heads/gone") || !strings.Contains(logs, "fetched refs/pull/7/head") {
		t.Errorf("logs: %s", logs)
	}
	run(t, dir, "cat-file", "-e", g.Head+"^{commit}")
}

// A fetch that fails leaves an empty directory and exits 0: the review
// runs without a checkout.
func TestCheckoutFailuresLeaveEmptyDir(t *testing.T) {
	g := newGitServer(t)
	cases := map[string]struct {
		c     *Checkout
		maxKB int64
		log   string
	}{
		"wrong token":    {&Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "bad"}, CheckoutMaxKB, "could not fetch"},
		"too large":      {&Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "good"}, 1024, "larger than 1024 KiB"},
		"no redirects":   {&Checkout{URL: g.srv.URL + "/moved/r.git", Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "good"}, CheckoutMaxKB, "could not fetch"},
		"host is down":   {&Checkout{URL: "http://127.0.0.1:1/o/r.git", Refs: []string{"refs/pull/7/head"}}, CheckoutMaxKB, "could not fetch"},
		"missing branch": {&Checkout{URL: g.URL, Refs: []string{"refs/heads/gone"}, Username: "x-access-token", Password: "good"}, CheckoutMaxKB, "could not fetch"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, logs := runCheckout(t, c.c, c.maxKB)
			if names := entries(t, dir); len(names) != 0 {
				t.Errorf("checkout holds %v, want nothing", names)
			}
			if !strings.Contains(logs, c.log) {
				t.Errorf("logs: %s", logs)
			}
		})
	}
}

func TestCheckoutValidate(t *testing.T) {
	ok := Checkout{URL: "https://github.com/o/r.git", Refs: []string{"refs/pull/1/head"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]Checkout{
		"ssh":         {URL: "ssh://git@github.com/o/r.git", Refs: ok.Refs},
		"credentials": {URL: "https://u:p@github.com/o/r.git", Refs: ok.Refs},
		"no refs":     {URL: ok.URL},
		"option":      {URL: ok.URL, Refs: []string{"--upload-pack=x"}},
		"space":       {URL: ok.URL, Refs: []string{"refs/heads/a b"}},
		"dots":        {URL: ok.URL, Refs: []string{"refs/heads/../x"}},
		"shell":       {URL: ok.URL, Refs: []string{"refs/heads/$(id)"}},
	} {
		if c.Validate() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	// Only reviews run by a CLI with cross-file context fetch.
	task := Task{Kind: "review", Checkout: &ok}
	if !wantCheckout(task) {
		t.Error("review with the current CLI should fetch")
	}
	for name, tk := range map[string]Task{
		"ask":     {Kind: "ask", Checkout: &ok},
		"old CLI": {Kind: "review", Checkout: &ok, CLIVersion: "0.9.0"},
		"none":    {Kind: "review"},
	} {
		if wantCheckout(tk) {
			t.Errorf("%s: should not fetch", name)
		}
	}
}

// The local executor fetches into a temporary directory, runs the CLI
// there and removes it afterwards; the CLI never sees the git settings.
func TestLocalRunsInCheckout(t *testing.T) {
	g := newGitServer(t)
	bin := fakeCLI(t, `
git cat-file -e "$WANT^{commit}" || { echo "error: no head commit in $(pwd)" >&2; exit 1; }
[ -z "$GIT_CONFIG_COUNT" ] || { echo "error: git settings leaked" >&2; exit 1; }
pwd >&2
echo '{"reviewed":["a.go"]}'
`)
	l := &Local{Binary: bin}
	res, err := l.Run(context.Background(), Task{ID: "1", Kind: "review", URL: "u", Env: map[string]string{"WANT": g.Head},
		Checkout: &Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "good"}})
	if err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(res.Logs)
	if filepath.Base(dir) != "src" {
		t.Errorf("CLI ran in %q", dir)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("checkout left behind: %v", err)
	}
	// A failed fetch still runs the review.
	bin = fakeCLI(t, `echo '{"reviewed":[]}'`)
	l = &Local{Binary: bin}
	if _, err := l.Run(context.Background(), Task{ID: "2", Kind: "review", URL: "u",
		Checkout: &Checkout{URL: g.URL, Refs: []string{"refs/pull/7/head"}, Password: "bad"}}); err != nil {
		t.Errorf("a failed checkout must not fail the review: %v", err)
	}
}

func TestDockerCheckoutArgs(t *testing.T) {
	// A fake docker client that prints its arguments and environment.
	bin := fakeCLI(t, `for a in "$@"; do echo "ARG $a" >&2; done
env | sed 's/^/ENV /' >&2
echo '{"reviewed":[]}'`)
	d := &Docker{Binary: bin, Image: "ghcr.io/divmora/code-review-bot:0.12.1"}
	res, err := d.Run(context.Background(), Task{ID: "1", Kind: "review", URL: "https://github.com/o/r/pull/7",
		Checkout: &Checkout{URL: "https://github.com/o/r.git", Refs: []string{"refs/pull/7/head"}, Username: "x-access-token", Password: "ghs_secret"}})
	if err != nil {
		t.Fatal(err)
	}
	logs := res.Logs
	for _, want := range []string{"ARG --entrypoint\nARG /bin/sh\nARG ghcr.io/divmora/code-review-bot:0.12.1\nARG -c", "ARG codereview\nARG review\nARG https://github.com/o/r/pull/7",
		"ARG CODEREVIEW_CHECKOUT_AUTH\n", "ENV CODEREVIEW_CHECKOUT_DIR=/tmp/src", "exec codereview"} {
		if !strings.Contains(logs, want) {
			t.Errorf("missing %q in\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "ARG CODEREVIEW_CHECKOUT_AUTH=") || strings.Contains(logs, "ARG Basic") {
		t.Error("the token must not be in docker's arguments")
	}
	// Without a checkout the image's entrypoint runs as before.
	res, _ = d.Run(context.Background(), Task{ID: "2", Kind: "review", URL: "u"})
	if strings.Contains(res.Logs, "--entrypoint") {
		t.Error("no checkout: no entrypoint override")
	}
}

func TestKubernetesCheckoutInitContainer(t *testing.T) {
	k, err := NewKubernetesWithClient(config.KubeExecutor{Namespace: "ns", Image: "img:0.12.1", TmpSizeLimit: "200Mi",
		CABundle: config.KubeCABundle{ConfigMap: "ca", Key: "ca.crt"}}, nil, fake.NewClientset())
	if err != nil {
		t.Fatal(err)
	}
	if got := k.checkoutMaxKB(); got != 100<<10 {
		t.Errorf("max KiB = %d, want half of /tmp", got)
	}
	env := map[string]string{"OPENAI_API_KEY": "sk", "HTTPS_PROXY": "http://proxy:3128"}
	for key, v := range checkoutEnv(&Checkout{URL: "https://github.com/o/r.git", Refs: []string{"refs/pull/7/head"}, Base: strings.Repeat("a", 40), Password: "t"}, checkoutDir, k.checkoutMaxKB()) {
		env[key] = v
	}
	job := k.jobSpec("crb-x", "ns", nil, []string{"review"}, context.Background())
	addCheckout(job, env)
	pod := job.Spec.Template.Spec
	if len(pod.InitContainers) != 1 {
		t.Fatalf("init containers: %+v", pod.InitContainers)
	}
	init, main := pod.InitContainers[0], pod.Containers[0]
	if main.WorkingDir != "/tmp/src" || init.Image != "img:0.12.1" || init.Command[0] != "/bin/sh" || init.Command[2] != checkoutScript {
		t.Errorf("main %q, init %+v", main.WorkingDir, init)
	}
	if len(init.EnvFrom) != 0 {
		t.Error("the init container must not get the whole job Secret")
	}
	names := map[string]*corev1.EnvVar{}
	for i, e := range init.Env {
		names[e.Name] = &init.Env[i]
	}
	if names["OPENAI_API_KEY"] != nil {
		t.Error("model keys must not reach the init container")
	}
	for _, n := range []string{"CODEREVIEW_CHECKOUT_AUTH", "CODEREVIEW_CHECKOUT_URL", "CODEREVIEW_CHECKOUT_BASE", "HTTPS_PROXY"} {
		if e := names[n]; e == nil || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef.Name != "crb-x" || e.ValueFrom.SecretKeyRef.Key != n {
			t.Errorf("%s: %+v", n, e)
		}
	}
	if e := names["SSL_CERT_DIR"]; e == nil || e.Value != caDir {
		t.Error("the CA bundle must reach the init container")
	}
	if len(init.VolumeMounts) != len(main.VolumeMounts) || *init.SecurityContext.ReadOnlyRootFilesystem != true {
		t.Errorf("init container: same mounts and hardening: %+v", init)
	}
}
