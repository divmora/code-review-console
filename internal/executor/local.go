package executor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Local runs the CLI as a child process of the console.
type Local struct {
	Binary string
	// Pass lists env var names copied from the console's environment.
	Pass []string

	versionMu sync.Mutex
	version   string
}

// Version is the local binary's release, from "codereview version". A
// successful answer is kept for the life of the executor (the binary is
// read again when the executor settings change); "" when it can't be read,
// which counts as current and is asked again next time.
func (l *Local) Version(ctx context.Context) string {
	l.versionMu.Lock()
	defer l.versionMu.Unlock()
	if l.version != "" {
		return l.version
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.Binary, "version")
	cmd.Env = baseEnv()
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	if out, err := cmd.Output(); err == nil {
		l.version = strings.TrimSpace(string(out))
	}
	return l.version
}

func (l *Local) Name() string { return "local" }

func (l *Local) Run(ctx context.Context, t Task) (*Result, error) {
	if t.CLIVersion == "" && needsVersion(t) {
		t.CLIVersion = l.Version(ctx)
	}
	args, err := Args(t)
	if err != nil {
		return nil, err
	}
	env, err := Env(t)
	if err != nil {
		return nil, err
	}
	// A clean environment: only what the job needs, never the console's
	// own secrets (database URL, OIDC secret, GitHub App key).
	pass := baseEnv()
	for _, n := range l.Pass {
		if v, ok := os.LookupEnv(n); ok {
			pass = append(pass, n+"="+v)
		}
	}
	dir := os.TempDir()
	if wantCheckout(t) {
		work, err := os.MkdirTemp("", "codereview-")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(work) }()
		dir = filepath.Join(work, "src")
		l.checkout(ctx, t.Checkout, dir, pass)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	cmd := exec.CommandContext(ctx, l.Binary, args...)
	cmd.Env = pass
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// On cancel, stop the whole process group gracefully, then kill.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 10 * time.Second
	var stdout bytes.Buffer
	stderr := newTail(16 << 10)
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	runErr := cmd.Run()
	logs := stderr.String()
	if runErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var ee *exec.ExitError
		if !errors.As(runErr, &ee) {
			return nil, runErr // binary missing, etc.
		}
		return nil, &RunError{ExitCode: ee.ExitCode(), Message: lastErrorLine(logs), Logs: logs}
	}
	res, err := ParseOutput(t.Kind, stdout.Bytes())
	if err != nil {
		return nil, &RunError{Message: err.Error(), Logs: logs}
	}
	res.Logs = logs
	return res, nil
}

// checkout runs checkout.sh into dir. It never fails the job: its log
// lines go to the console's log, and a failed fetch leaves dir empty.
func (l *Local) checkout(ctx context.Context, c *Checkout, dir string, pass []string) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", checkoutScript)
	cmd.Env = append([]string{}, pass...)
	env := checkoutEnv(c, dir, CheckoutMaxKB)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	cmd.Dir = filepath.Dir(dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Run(); err != nil && ctx.Err() == nil {
		slog.Warn("local executor: checkout failed; reviewing without one", "error", err, "logs", strings.TrimSpace(logs.String()))
	} else if s := strings.TrimSpace(logs.String()); s != "" {
		slog.Debug("local executor: checkout", "logs", s)
	}
	_ = os.MkdirAll(dir, 0o700) // the CLI runs there either way
}

// baseEnv is the minimal environment a CLI process needs.
func baseEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH")}
	for _, k := range []string{"HOME", "TMPDIR", "TZ", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
