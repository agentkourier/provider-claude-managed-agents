// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/agentkourier/provider-claude-managed-agents/internal/clients"
)

// guard stands in for http.DefaultTransport, which upstream wraps for its
// client, for every test in the package (TestMain), so no test reaches the
// API's default address, or any address off the machine, whatever its
// configuration says.
var guard *guardTransport

// guardTransport passes a plain http request to a loopback address (a fake
// API, a trap) to next. A request to the API's default address (its scheme and
// host) goes to the fake API a test routes it to (routeDefaultTo), and is
// refused when none is routed. Anything else is refused. Each refusal is
// recorded, so the test whose request it was, and TestMain, can fail on it.
type guardTransport struct {
	def     *url.URL
	next    http.RoundTripper
	mu      sync.Mutex
	fake    *url.URL
	refused []string
}

// routeDefaultTo sends requests to the default address to the fake API at
// fake; nil refuses them again.
func (g *guardTransport) routeDefaultTo(fake *url.URL) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fake = fake
}

// refusals returns the requests refused so far, as method and URL.
func (g *guardTransport) refusals() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.refused...)
}

func (g *guardTransport) refuse(r *http.Request, why string) (*http.Response, error) {
	g.mu.Lock()
	g.refused = append(g.refused, r.Method+" "+r.URL.String())
	g.mu.Unlock()
	return nil, errors.New("guardTransport: refused a request " + why)
}

func (g *guardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	fake := g.fake
	g.mu.Unlock()
	if r.URL.Scheme == g.def.Scheme && r.URL.Host == g.def.Host {
		if fake == nil {
			return g.refuse(r, "to the default address")
		}
		// The URL is the fake's, and the Host header the address the request
		// was sent to, so the fake sees which one that was.
		out := r.Clone(r.Context())
		if out.Host == "" {
			out.Host = r.URL.Host
		}
		out.URL.Scheme, out.URL.Host = fake.Scheme, fake.Host
		return g.next.RoundTrip(out)
	}
	if host, _, err := net.SplitHostPort(r.URL.Host); err == nil && r.URL.Scheme == "http" && net.ParseIP(host).IsLoopback() {
		return g.next.RoundTrip(r)
	}
	return g.refuse(r, "off the machine")
}

// TestMain runs the package's tests behind guard, and fails the run if guard
// refused any request.
func TestMain(m *testing.M) {
	os.Exit(runGuarded(m))
}

func runGuarded(m *testing.M) int {
	def, err := url.Parse(clients.DefaultBaseURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	saved := http.DefaultTransport
	guard = &guardTransport{def: def, next: saved}
	http.DefaultTransport = guard
	defer func() { http.DefaultTransport = saved }()
	code := m.Run()
	if refused := guard.refusals(); len(refused) > 0 {
		fmt.Fprintf(os.Stderr, "the transport guard refused %d requests: %v\n", len(refused), refused)
		code = 1
	}
	return code
}
