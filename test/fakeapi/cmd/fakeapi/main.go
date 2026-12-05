// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command fakeapi serves the fake Managed Agents API on its own, for running
// the provider against it by hand. Each request is logged with its
// sensitive body fields shown as <set> or <unset>, never their values. The
// controls are under /_fake/ (see package fakeapi).
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:18080", "listen address")
	flag.Parse()
	api := fakeapi.New(
		fakeapi.WithRequestHook(func(r fakeapi.Request) { log.Print(r) }),
		fakeapi.WithUnexpectedHook(func(method, path string) { log.Printf("unexpected %s %s", method, path) }),
	)
	srv := &http.Server{Addr: *addr, Handler: api, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("fake Managed Agents API on http://%s", *addr)
	log.Fatal(srv.ListenAndServe())
}
