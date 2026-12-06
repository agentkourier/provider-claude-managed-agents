// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"time"
)

// observation is what one look at a managed resource sees, in the cluster and
// in the API. The livecheck cannot count the API's requests, as the e2e counts
// the fake's; it counts the provider's writes from its Kubernetes events (one
// UpdatedExternalResource per update it makes), sees the API's writes from the
// object's fingerprint, and, given the provider's log, counts its polls.
type observation struct {
	// exists is false once the resource is gone from the cluster.
	exists bool
	// ready and synced are the conditions' statuses ("True", "False", or
	// "Unknown" when absent).
	ready, synced string
	// conditioned is whether the resource has either condition at all: the
	// provider has reconciled it.
	conditioned bool
	// syncedMessage is the Synced condition's message.
	syncedMessage string
	externalName  string
	// creates and updates count the resource's CreatedExternalResource and
	// UpdatedExternalResource events.
	creates, updates int
	// polls counts the provider's looks at the resource in its log (see
	// reconcileEnds); -1 when the run has no provider log.
	polls int
	// api is the object's fingerprint in the API; "" before it has an
	// external name.
	api string
}

// observer looks at one managed resource.
type observer func(ctx context.Context) (observation, error)

// timing is how often the livecheck looks and how long it waits.
type timing struct {
	// poll is the provider's --poll.
	poll time.Duration
	// tick is how often a wait looks again.
	tick time.Duration
}

// waitFor looks every tick until cond holds, and fails after timeout with
// what cond last said.
func waitFor(ctx context.Context, t timing, timeout time.Duration, what string,
	cond func(ctx context.Context) (bool, string, error)) error {
	deadline := time.Now().Add(timeout)
	var last string
	for {
		ok, desc, err := cond(ctx)
		if err != nil {
			return fmt.Errorf("waiting for %s: %w", what, err)
		}
		if ok {
			return nil
		}
		last = desc
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s; last: %s", timeout, what, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w; last: %s", what, ctx.Err(), last)
		case <-time.After(t.tick):
		}
	}
}

// settled waits three of the provider's polls and checks that nothing was
// written meanwhile: no UpdatedExternalResource event, and the same
// fingerprint in the API. It fails if Synced was ever False. With a provider
// log, the three polls are counted there; without one, it waits three poll
// intervals and a half, and cannot prove the provider polled. A write while it
// waits is a loopError: the resource did not settle.
func settled(ctx context.Context, t timing, obs observer) error {
	start, err := obs(ctx)
	if err != nil {
		return err
	}
	if start.ready != "True" || start.synced != "True" {
		return fmt.Errorf("not Ready and Synced before settling: Ready=%q Synced=%q %s", start.ready, start.synced,
			start.syncedMessage)
	}
	window := 3*t.poll + t.poll/2
	began := time.Now()
	last := start
	var unsynced string
	enough := func(o observation) bool {
		if time.Since(began) < window {
			return false
		}
		return o.polls < 0 || o.polls-start.polls >= 3
	}
	// With a log, a little longer than the window for the third poll to land.
	limit := window + 2*t.poll
	for !enough(last) {
		if time.Since(began) > limit {
			return fmt.Errorf("the provider's log shows %d polls of the resource in %s, want 3: is the provider running "+
				"with --debug and --poll=%s, logging to %s?", last.polls-start.polls, limit.Round(time.Second), t.poll,
				envProviderLog)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("settling: %w", ctx.Err())
		case <-time.After(t.tick):
		}
		if last, err = obs(ctx); err != nil {
			return err
		}
		if last.synced == "False" {
			unsynced = last.syncedMessage
		}
	}
	writes := last.updates - start.updates
	switch {
	case writes > 0 || last.api != start.api:
		return &loopError{msg: fmt.Sprintf("%d updates in three polls, want 0; the API object went from %q to %q",
			writes, start.api, last.api)}
	case unsynced != "":
		return fmt.Errorf("the resource was Synced=False while settling: %s", unsynced)
	case last.ready != "True" || last.synced != "True":
		return fmt.Errorf("not Ready and Synced after settling: Ready=%q Synced=%q %s", last.ready, last.synced,
			last.syncedMessage)
	}
	return nil
}

// onePoll waits for one more poll of the resource: one more in the provider's
// log, or without one, a poll interval and a half.
func onePoll(ctx context.Context, t timing, obs observer) error {
	start, err := obs(ctx)
	if err != nil {
		return err
	}
	began := time.Now()
	return waitFor(ctx, t, 3*t.poll+time.Minute, "one more poll", func(ctx context.Context) (bool, string, error) {
		o, err := obs(ctx)
		if err != nil {
			return false, "", err
		}
		if o.polls < 0 {
			return time.Since(began) >= t.poll+t.poll/2, "", nil
		}
		return o.polls > start.polls, fmt.Sprintf("%d polls", o.polls-start.polls), nil
	})
}
