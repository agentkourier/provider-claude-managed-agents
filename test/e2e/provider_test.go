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
	// pidPath records the running provider's PID, so a later run can stop
	// one a crashed run left behind: two providers on one cluster would act
	// on the same resources at once.
	pidPath string

	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
}

// providerArgs are the provider's flags: a 10s poll, debug logging (the log
// is scanned for secrets at the most verbose level), no webhooks and no
// metrics listener.
var providerArgs = []string{"--poll=" + poll.String(), "--debug", "--certs-dir=", "--metrics-bind-address=0"}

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
	return os.WriteFile(p.pidPath, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
}

// stopLeftover stops a provider an earlier run started and never stopped. A
// run that ends in a panic, a -timeout one included, skips TestMain's
// cleanup and leaves the provider running with its PID file in place; the
// next run, once it holds the cluster lock, reads the file and kills that
// PID. It acts only on a PID whose command is this run's provider binary,
// so a recycled PID is left alone.
func (p *providerProcess) stopLeftover(ctx context.Context) error {
	b, err := os.ReadFile(p.pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return os.Remove(p.pidPath)
	}
	out, err := exec.CommandContext(ctx, "ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), p.bin) {
		fmt.Fprintf(os.Stderr, "stopping provider %d left by an earlier run\n", pid)
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Signal(syscall.SIGKILL)
		}
	}
	return os.Remove(p.pidPath)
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
