// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
)

// livecheck is one run: its cluster and API clients, the names it makes
// things under, and what it found.
type livecheck struct {
	cfg  config
	kube client.Client
	ws   *workspace
	// log is the provider's log; nil when the run has none.
	log *providerLog
	rep *report
	t   timing

	// prefix starts the name of everything the run makes, in the cluster and
	// in the API; ns is the run's namespace, named prefix too.
	prefix, ns string
	// values are the run's made-up credential values and MCP URLs, by key in
	// the values Secret. Never printed.
	values map[string]string
	// parentVaultMR names the Vault the credential checks put their
	// credentials in; parentVaultID is its object's ID.
	parentVaultMR, parentVaultID string
	// parentAgentMR and parentEnvMR name the Agent and Environment the
	// deployment checks reference.
	parentAgentMR, parentEnvMR string
}

// check is one named check; group is the kind it belongs to, or its own name.
type check struct {
	name, group string
	run         func(ctx context.Context, l *livecheck)
}

// checkTimeout bounds one kind's steps, or one check, together.
const checkTimeout = 25 * time.Minute

// Cleanup's time limits: the namespace's part, its wait included, the
// ClusterProviderConfig's, and then the API's sweep, each with its own.
const (
	clusterCleanupTimeout               = 3 * time.Minute
	clusterProviderConfigCleanupTimeout = time.Minute
	sweepTimeout                        = 5 * time.Minute
)

// run makes the namespace, runs every selected check at once, scans for
// secrets, and prints the summary. Whatever happens, even when ctx is
// cancelled or a check panics, it then removes what it made: the namespace and
// everything in it, if the run made the namespace, and every API object whose
// name starts with the run's prefix and a hyphen. The removal's errors are
// returned with the run's.
func (l *livecheck) run(ctx context.Context) (err error) {
	// m says what the run has made: a namespace or ClusterProviderConfig of
	// its name that was already there is not the run's to remove.
	// setupNamespace records each object in m as it makes it, so the cleanup
	// sees it even when the setup fails or panics part way.
	var m made
	defer func() { err = errors.Join(err, l.cleanup(ctx, m)) }()
	if err = setupNamespace(ctx, l.kube, l.ns, l.prefix, l.cfg, l.values, &m); err != nil {
		return err
	}
	ref := l.spec().ProviderConfigReference
	l.rep.logf("setup", "namespace %s, %s %s, poll %s, provider log %s", l.ns, ref.Kind, ref.Name, l.t.poll,
		map[bool]string{true: l.cfg.providerLog, false: "none (polls unproven)"}[l.log != nil])

	checks := l.checks()
	if l.needsParentVault(checks) {
		if err := l.makeParentVault(ctx); err != nil {
			return fmt.Errorf("the credentials' vault: %w", err)
		}
	}
	if l.needsParentAgentAndEnv(checks) {
		if err := l.makeParentAgentAndEnv(ctx); err != nil {
			return fmt.Errorf("the deployment's parent resources: %w", err)
		}
	}
	var wg sync.WaitGroup
	for _, c := range checks {
		wg.Go(func() {
			cctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			l.guard(c.name, func() { c.run(cctx, l) })
		})
	}
	wg.Wait()
	start := time.Now()
	l.rep.record("no-secret-leaks", start, l.noSecretLeaks(ctx))
	l.rep.note("credential scope", "%s", l.ws.scope(l.cfg.apiKey))
	return nil
}

// cleanup removes what the run made, on contexts of its own that ctx's
// cancellation does not reach: the namespace and everything in it when the run
// made it; then its ClusterProviderConfig when it made one; and then, even
// when those failed or ran out of time, every API object named with the run's
// prefix.
func (l *livecheck) cleanup(ctx context.Context, m made) error {
	var errs []error
	if m.namespace {
		l.rep.logf("cleanup", "removing namespace %s and everything in it", l.ns)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clusterCleanupTimeout)
		if err := cleanupCluster(cctx, l.kube, l.ns, l.t.tick); err != nil {
			errs = append(errs, fmt.Errorf("cleanup of the cluster: %w", err))
		}
		cancel()
	} else {
		l.rep.logf("cleanup", "namespace %s was not made by this run: left as it is", l.ns)
	}
	if m.clusterProviderConfig {
		l.rep.logf("cleanup", "removing ClusterProviderConfig %s", l.prefix)
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clusterProviderConfigCleanupTimeout)
		if err := cleanupClusterProviderConfig(pctx, l.kube, l.prefix); err != nil {
			errs = append(errs, fmt.Errorf("cleanup of the cluster: %w", err))
		}
		cancel()
	} else if usesClusterProviderConfig(l.cfg) {
		l.rep.logf("cleanup", "ClusterProviderConfig %s was not made by this run: left as it is", l.prefix)
	}
	l.rep.logf("cleanup", "removing the API objects named %s-*", l.prefix)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweepTimeout)
	defer cancel()
	removed, err := l.ws.sweep(sctx, l.prefix)
	for _, s := range removed {
		l.rep.logf("cleanup", "removed %s %s (%s)", s.kind, s.id, s.name)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("cleanup of the API: %w; remove what is left by its name, %s-*, by hand",
			err, l.prefix))
	}
	return errors.Join(errs...)
}

// guard runs f, and records a panic in it as a failure of the check name, so
// that a bug in one check neither stops the others nor skips the cleanup.
func (l *livecheck) guard(name string, f func()) {
	start := time.Now()
	defer func() {
		if r := recover(); r != nil {
			l.rep.record(name, start, fmt.Errorf("panic: %v", r))
		}
	}()
	f()
}

// checks returns the checks LIVECHECK_ONLY selects: per kind, and the ones
// for what the fake API only guessed.
func (l *livecheck) checks() []check {
	var out []check
	for _, kc := range kindCases {
		if l.cfg.selected(string(kc.kind)) {
			out = append(out, check{name: string(kc.kind), group: string(kc.kind),
				run: func(ctx context.Context, l *livecheck) { l.kindSteps(ctx, kc) }})
		}
	}
	for _, o := range onceChecks {
		if l.cfg.selected(o.name, o.group) {
			out = append(out, o)
		}
	}
	return out
}

// needsParentVault reports whether a check makes credentials.
func (l *livecheck) needsParentVault(checks []check) bool {
	for _, c := range checks {
		if c.group == string(kCredential) {
			return true
		}
	}
	return false
}

// makeParentVault makes the Vault the credential checks use.
func (l *livecheck) makeParentVault(ctx context.Context) error {
	l.parentVaultMR = l.prefix + "-parent-vault"
	mg := l.newVault(l.parentVaultMR, l.parentVaultMR)
	if err := l.kube.Create(ctx, mg); err != nil {
		return fmt.Errorf("create %s: %w", mg.Name, err)
	}
	id, _, err := l.ready(ctx, mg, kVault, "")
	l.parentVaultID = id
	return err
}

// needsParentAgentAndEnv reports whether a check makes deployments.
func (l *livecheck) needsParentAgentAndEnv(checks []check) bool {
	for _, c := range checks {
		if c.group == string(kDeployment) {
			return true
		}
	}
	return false
}

// makeParentAgentAndEnv makes the Agent and Environment the deployment checks use.
func (l *livecheck) makeParentAgentAndEnv(ctx context.Context) error {
	l.parentAgentMR = l.prefix + "-parent-agent"
	agent := l.newAgent(l.parentAgentMR, l.parentAgentMR)
	if err := l.kube.Create(ctx, agent); err != nil {
		return fmt.Errorf("create %s: %w", agent.Name, err)
	}
	if _, _, err := l.ready(ctx, agent, kAgent, ""); err != nil {
		return err
	}
	l.parentEnvMR = l.prefix + "-parent-environment"
	env := l.newEnvironment(l.parentEnvMR, l.parentEnvMR)
	if err := l.kube.Create(ctx, env); err != nil {
		return fmt.Errorf("create %s: %w", env.Name, err)
	}
	_, _, err := l.ready(ctx, env, kEnvironment, "")
	return err
}

// step is one step of a sequence: the steps after a failed one are skipped.
type step struct {
	name string
	run  func(ctx context.Context) error
}

// steps runs the steps in order, recording each as group/name.
func (l *livecheck) steps(ctx context.Context, group string, steps []step) {
	failed := ""
	for _, s := range steps {
		name := group + "/" + s.name
		if failed != "" {
			l.rep.skipped(name, "after "+failed+" failed")
			continue
		}
		start := time.Now()
		err := s.run(ctx)
		l.rep.record(name, start, err)
		if err != nil {
			failed = s.name
		}
	}
}

// observer looks at mg in the cluster and at its object in the API (of kind
// k, in vault parent for a credential).
func (l *livecheck) observer(mg xpresource.Managed, k kind, parent string) observer {
	return func(ctx context.Context) (observation, error) {
		var o observation
		err := l.kube.Get(ctx, client.ObjectKeyFromObject(mg), mg)
		if kerrors.IsNotFound(err) {
			return o, nil
		}
		if err != nil {
			return o, fmt.Errorf("get %s: %w", mg.GetName(), err)
		}
		o.exists = true
		o.ready, _ = conditionOf(mg, xpv2.TypeReady)
		o.synced, o.syncedMessage = conditionOf(mg, xpv2.TypeSynced)
		// An absent condition has no reason; every condition Crossplane sets has one.
		o.conditioned = mg.GetCondition(xpv2.TypeReady).Reason != "" || mg.GetCondition(xpv2.TypeSynced).Reason != ""
		o.externalName = xpmeta.GetExternalName(mg)
		counts, err := eventCounts(ctx, l.kube, l.ns, string(mg.GetUID()))
		if err != nil {
			return o, err
		}
		o.creates, o.updates = counts[reasonCreated], counts[reasonUpdated]
		o.polls = -1
		if l.log != nil {
			if o.polls, err = l.log.pollsOf(string(mg.GetUID())); err != nil {
				return o, err
			}
		}
		// A resource named after its own name before its create (Crossplane
		// sets the name as a default external name) has no object yet.
		if o.externalName != "" && o.externalName != mg.GetName() {
			if o.api, err = l.ws.fingerprint(ctx, k, parent, o.externalName); err != nil {
				return o, err
			}
		}
		return o, nil
	}
}

// ready waits up to three minutes for mg to be Ready and Synced with an
// external name, and returns the name and the last Synced=False message it
// saw on the way, if any. Its error asks whether the provider runs only when
// the resource never had a condition: the provider's own message says more.
func (l *livecheck) ready(ctx context.Context, mg xpresource.Managed, k kind, parent string) (string, string, error) {
	obs := l.observer(mg, k, parent)
	var unsynced string
	conditions := false
	err := waitFor(ctx, l.t, 3*time.Minute, mg.GetName()+" Ready and Synced", func(ctx context.Context) (bool, string, error) {
		o, err := obs(ctx)
		if err != nil {
			return false, "", err
		}
		conditions = conditions || o.conditioned
		if o.synced == "False" {
			unsynced = o.syncedMessage
		}
		ok := o.ready == "True" && o.synced == "True" && o.externalName != ""
		return ok, fmt.Sprintf("Ready=%q Synced=%q %s", o.ready, o.synced, o.syncedMessage), nil
	})
	if err != nil && !conditions {
		// No condition at all: nothing reconciled the resource.
		return "", unsynced, fmt.Errorf("%w (is the provider running against this cluster?)", err)
	}
	if err != nil {
		return "", unsynced, err
	}
	return xpmeta.GetExternalName(mg), unsynced, nil
}

// syncedFalse waits up to two minutes for Synced=False with a message that
// holds want, and returns the message.
func (l *livecheck) syncedFalse(ctx context.Context, mg xpresource.Managed, want string) (string, error) {
	var msg string
	err := waitFor(ctx, l.t, 2*time.Minute, fmt.Sprintf("Synced=False naming %q", want),
		func(ctx context.Context) (bool, string, error) {
			if err := l.kube.Get(ctx, client.ObjectKeyFromObject(mg), mg); err != nil {
				return false, "", err
			}
			s, m := conditionOf(mg, xpv2.TypeSynced)
			msg = m
			return s == "False" && strings.Contains(strings.ToLower(m), strings.ToLower(want)), "Synced=" + s + " " + m, nil
		})
	return msg, err
}

// deleteAndWait deletes mg and waits up to three minutes for it to go.
func (l *livecheck) deleteAndWait(ctx context.Context, mg xpresource.Managed) error {
	if err := client.IgnoreNotFound(l.kube.Delete(ctx, mg)); err != nil {
		return fmt.Errorf("delete %s: %w", mg.GetName(), err)
	}
	return waitFor(ctx, l.t, 3*time.Minute, mg.GetName()+" gone", func(ctx context.Context) (bool, string, error) {
		err := l.kube.Get(ctx, client.ObjectKeyFromObject(mg), mg)
		if kerrors.IsNotFound(err) {
			return true, "", nil
		}
		if err != nil {
			return false, "", err
		}
		s, m := conditionOf(mg, xpv2.TypeSynced)
		return false, "Synced=" + s + " " + m, nil
	})
}

// removed checks that the object was archived (agents) or deleted (the
// others), as upstream does on delete.
func (l *livecheck) removed(ctx context.Context, k kind, archives bool, parent, id string) error {
	obj, err := l.ws.get(ctx, k, parent, id)
	switch {
	case archives && err == nil && obj["archived_at"] != nil:
		return nil
	case archives && err == nil:
		return fmt.Errorf("%s %s is not archived", k, id)
	case !archives && errors.Is(err, errGone):
		return nil
	case !archives && err == nil:
		return fmt.Errorf("%s %s is still readable after its delete (archived_at=%v)", k, id, obj["archived_at"])
	}
	return err
}

// kept checks that the object is still there, neither archived nor deleted.
func (l *livecheck) kept(ctx context.Context, k kind, parent, id string) error {
	obj, err := l.ws.get(ctx, k, parent, id)
	if errors.Is(err, errGone) {
		return fmt.Errorf("%s %s was deleted, want it kept", k, id)
	}
	if err != nil {
		return err
	}
	if obj["archived_at"] != nil {
		return fmt.Errorf("%s %s was archived, want it kept", k, id)
	}
	return nil
}

// kindSteps runs one kind's steps on a resource of its own: create and
// settle; change one field (exactly one update, then settled); adopt the
// object with a second resource (no write but the kind's adoptWrites, never
// Synced=False); orphan that second resource (the object stays); and delete
// the first (archived or deleted).
func (l *livecheck) kindSteps(ctx context.Context, kc kindCase) {
	name := l.prefix + "-" + string(kc.kind)
	mg := kc.newMR(l, name, name)
	parent := ""
	if kc.kind == kCredential {
		parent = l.parentVaultID
	}
	obs := l.observer(mg, kc.kind, parent)
	var id string
	var adopter xpresource.Managed
	l.steps(ctx, string(kc.kind), []step{
		{"create-settle", func(ctx context.Context) error {
			if err := l.kube.Create(ctx, mg); err != nil {
				return fmt.Errorf("create %s: %w", name, err)
			}
			var err error
			if id, _, err = l.ready(ctx, mg, kc.kind, parent); err != nil {
				return err
			}
			l.rep.logf(name, "created %s %s", kc.kind, id)
			if err := settled(ctx, l.t, obs); err != nil {
				return err
			}
			o, err := obs(ctx)
			if err != nil {
				return err
			}
			if o.creates != 1 {
				return fmt.Errorf("%d creates, want 1", o.creates)
			}
			return nil
		}},
		{"change", func(ctx context.Context) error {
			before, err := l.ws.get(ctx, kc.kind, parent, id)
			if err != nil {
				return err
			}
			o0, err := obs(ctx)
			if err != nil {
				return err
			}
			if err := change(ctx, l.kube, mg, func() { kc.edit(mg) }); err != nil {
				return err
			}
			err = waitFor(ctx, l.t, 2*time.Minute, "the change to reach the API", func(ctx context.Context) (bool, string, error) {
				after, err := l.ws.get(ctx, kc.kind, parent, id)
				return err == nil && kc.edited(before, after), fmt.Sprint(err), nil
			})
			if err != nil {
				return err
			}
			if err := settled(ctx, l.t, obs); err != nil {
				return err
			}
			o1, err := obs(ctx)
			if err != nil {
				return err
			}
			if kc.kind == kAgent {
				after, _ := l.ws.get(ctx, kc.kind, parent, id)
				l.rep.note("agent version after one change", "%v, was %v", after["version"], before["version"])
			}
			if n := o1.updates - o0.updates; n != 1 {
				return fmt.Errorf("%d updates for the change, want 1", n)
			}
			return nil
		}},
		{"adopt", func(ctx context.Context) error {
			adopter = kc.newMR(l, name+"-adopt", name)
			kc.edit(adopter)
			adopter.SetAnnotations(map[string]string{xpmeta.AnnotationKeyExternalName: id})
			before, err := l.ws.fingerprint(ctx, kc.kind, parent, id)
			if err != nil {
				return err
			}
			if err := l.kube.Create(ctx, adopter); err != nil {
				return fmt.Errorf("create %s: %w", adopter.GetName(), err)
			}
			aobs := l.observer(adopter, kc.kind, parent)
			got, unsynced, err := l.ready(ctx, adopter, kc.kind, parent)
			if err != nil {
				return err
			}
			if got != id {
				return fmt.Errorf("external name %s after adoption, want %s", got, id)
			}
			if unsynced != "" {
				return fmt.Errorf("the adopting resource was Synced=False: %s", unsynced)
			}
			// A kind whose adoption writes may write after Ready: wait for
			// those writes, so settling counts only the ones after them.
			err = waitFor(ctx, l.t, 3*l.t.poll+time.Minute, fmt.Sprintf("the adoption's %d updates", kc.adoptWrites),
				func(ctx context.Context) (bool, string, error) {
					o, err := aobs(ctx)
					if err != nil {
						return false, "", err
					}
					if o.synced == "False" {
						unsynced = o.syncedMessage
					}
					return o.updates >= kc.adoptWrites, fmt.Sprintf("%d updates", o.updates), nil
				})
			if err != nil {
				return err
			}
			if unsynced != "" {
				return fmt.Errorf("the adopting resource was Synced=False: %s", unsynced)
			}
			if err := settled(ctx, l.t, aobs); err != nil {
				return err
			}
			o, err := aobs(ctx)
			if err != nil {
				return err
			}
			if o.creates != 0 || o.updates != kc.adoptWrites {
				return fmt.Errorf("adoption made %d creates and %d updates, want 0 and %d", o.creates, o.updates, kc.adoptWrites)
			}
			if kc.adoptWrites == 0 && o.api != before {
				return fmt.Errorf("the API object changed on adoption: %q, was %q", o.api, before)
			}
			return nil
		}},
		{"orphan", func(ctx context.Context) error {
			if err := change(ctx, l.kube, adopter, func() { adopter.SetManagementPolicies(orphanPolicies) }); err != nil {
				return err
			}
			if err := l.deleteAndWait(ctx, adopter); err != nil {
				return err
			}
			return l.kept(ctx, kc.kind, parent, id)
		}},
		{"delete", func(ctx context.Context) error {
			if err := l.deleteAndWait(ctx, mg); err != nil {
				return err
			}
			return l.removed(ctx, kc.kind, kc.archives, parent, id)
		}},
	})
}

// noSecretLeaks scans the namespace's managed resources, ProviderConfigs and
// events, the run's ClusterProviderConfig when it has one, and the provider's
// log when the run has one, for the API key and
// every made-up value. It names what it found, never the value.
func (l *livecheck) noSecretLeaks(ctx context.Context) error {
	secrets := map[string]string{"the API key": string(l.cfg.apiKey)}
	for k, v := range l.values {
		secrets["the value "+k] = v
	}
	var found []string
	scan := func(where, text string) {
		for what, v := range secrets {
			if v != "" && strings.Contains(text, v) {
				found = append(found, what+" in "+where)
			}
		}
	}
	lists := append(managedLists(), &v1beta1.ProviderConfigList{}, &corev1.EventList{})
	for _, lst := range lists {
		if err := l.kube.List(ctx, lst, client.InNamespace(l.ns)); err != nil {
			return fmt.Errorf("list %T: %w", lst, err)
		}
		b, err := json.Marshal(lst)
		if err != nil {
			return fmt.Errorf("encode %T: %w", lst, err)
		}
		scan(fmt.Sprintf("a %T", lst), string(b))
	}
	if usesClusterProviderConfig(l.cfg) {
		pc := &v1beta1.ClusterProviderConfig{}
		if err := l.kube.Get(ctx, client.ObjectKey{Name: l.prefix}, pc); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("get ClusterProviderConfig %s: %w", l.prefix, err)
		}
		b, err := json.Marshal(pc)
		if err != nil {
			return fmt.Errorf("encode ClusterProviderConfig %s: %w", l.prefix, err)
		}
		scan("the ClusterProviderConfig", string(b))
	}
	if l.log != nil {
		inLog, err := l.log.find(secrets)
		if err != nil {
			return err
		}
		for _, what := range inLog {
			found = append(found, what+" in the provider's log")
		}
	} else {
		l.rep.note("secret scan", "the provider's log was not scanned: %s is unset", envProviderLog)
	}
	if len(found) > 0 {
		return fmt.Errorf("found %s", strings.Join(found, "; "))
	}
	return nil
}
