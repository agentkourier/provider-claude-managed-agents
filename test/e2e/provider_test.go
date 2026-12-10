// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// providerProcess runs the provider binary on the host against the kind
// cluster. Its output, across restarts, goes to one log file.
type providerProcess struct {
	bin, kubeconfig, logPath string
	// pidPath records the running provider's PID and binary, next to the
	// cluster's run lock, so a later run from any checkout can stop one a
	// crashed run left behind: two providers on one cluster would act on the
	// same resources at once.
	pidPath string

	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
}

// providerArgs are the provider's flags: a 10s poll, debug logging (the log
// is scanned for secrets at the most verbose level), no leader election (the
// host process runs outside the cluster, lockCluster and stopLeftover keep a
// single instance, and restart-mid-create SIGKILLs and restarts immediately),
// no webhooks and no metrics listener.
var providerArgs = []string{
	"--poll=" + poll.String(),
	"--debug",
	"--no-leader-election",
	"--certs-dir=",
	"--metrics-bind-address=0",
}

// providerEnvAllowed are the host variables the provider gets. Nothing else
// is passed: not ANTHROPIC_ variables (the provider must take its
// credentials from the ProviderConfig alone), not KUBECONFIG, and not
// whatever else the host holds.
var providerEnvAllowed = []string{"PATH", "HOME", "TMPDIR", "USER", "LANG", "LC_ALL", "TZ"}

// providerEnv is the allowed part of the host's environment plus the kind
// cluster's kubeconfig.
func providerEnv(host []string, kubeconfig string) []string {
	env := make([]string, 0, len(providerEnvAllowed)+1)
	for _, kv := range host {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(providerEnvAllowed, name) {
			env = append(env, kv)
		}
	}
	return append(env, "KUBECONFIG="+kubeconfig)
}

func (p *providerProcess) truncateLog() error {
	return os.WriteFile(p.logPath, nil, 0o600)
}

func (p *providerProcess) start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd != nil {
		return errors.New("provider already running")
	}
	f, err := os.OpenFile(p.logPath, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(f, "=== provider start %s\n", time.Now().UTC().Format(time.RFC3339Nano))
	cmd := exec.CommandContext(context.Background(), p.bin, providerArgs...)
	cmd.Env = providerEnv(os.Environ(), p.kubeconfig)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = f.Close()
		close(done)
	}()
	p.cmd, p.done = cmd, done
	return os.WriteFile(p.pidPath, fmt.Appendf(nil, "%d\n%s\n", cmd.Process.Pid, p.bin), 0o600)
}

// stopLeftover stops a provider an earlier run started and never stopped. A
// run that ends in a panic, a -timeout one included, skips TestMain's
// cleanup and leaves the provider running with its PID file in place; the
// next run, from any checkout, once it holds the cluster lock, reads the PID
// and the binary's path from the file, kills that PID and waits for it to
// exit. It acts only on a PID whose command is the recorded binary, so a
// recycled PID is left alone.
func (p *providerProcess) stopLeftover(ctx context.Context) error {
	b, err := os.ReadFile(p.pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	pid, err := strconv.Atoi(lines[0])
	if err != nil || len(lines) != 2 || lines[1] == "" {
		// Not a file start wrote: nothing in it can be checked.
		return os.Remove(p.pidPath)
	}
	bin := lines[1]
	// -ww: the whole command, however long the binary's path. The PID
	// could still be reused between this check and the kill; for that to
	// matter, the provider would have to exit and the PID go to another
	// process within that moment.
	out, err := exec.CommandContext(ctx, "ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if command := strings.TrimSpace(string(out)); err == nil && (command == bin || strings.HasPrefix(command, bin+" ")) {
		fmt.Fprintf(os.Stderr, "stopping provider %d (%s) left by an earlier run\n", pid, bin)
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("killing provider %d left by an earlier run: %w", pid, err)
		}
		if err := waitExit(ctx, pid, 30*time.Second); err != nil {
			return err
		}
	}
	return os.Remove(p.pidPath)
}

// waitExit waits until no process has pid. The leftover's parent, the run
// that crashed, is gone, so init reaps it once it exits.
func waitExit(ctx context.Context, pid int, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("provider %d left by an earlier run has not exited after SIGKILL: %w", pid, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// kill ends the provider at once, as a crash or an evicted pod would.
func (p *providerProcess) kill() { p.signal(syscall.SIGKILL) }

// stop ends the provider gracefully and removes its PID file. It is safe to
// call when it is not running.
func (p *providerProcess) stop() {
	p.signal(syscall.SIGTERM)
	_ = os.Remove(p.pidPath)
}

// running reports whether the provider has been started and not stopped.
func (p *providerProcess) running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cmd != nil
}

func (p *providerProcess) signal(sig syscall.Signal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd == nil {
		return
	}
	_ = p.cmd.Process.Signal(sig)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
	p.cmd, p.done = nil, nil
}

// log returns the provider's output so far.
func (p *providerProcess) log() (string, error) {
	b, err := os.ReadFile(p.logPath)
	return string(b), err
}
