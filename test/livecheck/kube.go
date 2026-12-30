// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
)

const (
	// runLabel marks the namespace and the ClusterProviderConfig a run makes,
	// with the run's prefix.
	runLabel = "livecheck.agentkourier.dev/run"
	// credsSecret holds the provider config's credentials: the API key, and
	// the base URL when the run has one.
	credsSecret = "provider-creds"
	// valuesSecret holds the run's made-up credential values and MCP URLs.
	valuesSecret = "livecheck-values"
	// providerConfig is the namespaced ProviderConfig every resource names in
	// a run against the real API.
	providerConfig = "livecheck"
	// kubeRequestTimeout bounds each request to the cluster.
	kubeRequestTimeout = 30 * time.Second
	// ownershipTimeout bounds the look at an object whose create failed.
	ownershipTimeout = 10 * time.Second
)

// usesClusterProviderConfig reports whether the run's resources name a
// ClusterProviderConfig: they do when the run has a base URL (the fake's, or
// LIVECHECK_BASE_URL's), which the provider accepts only from one. A run
// against the real API names a namespaced ProviderConfig.
func usesClusterProviderConfig(cfg config) bool { return cfg.baseURL != "" }

// made is what a run's setup made, and so what its cleanup may remove.
type made struct {
	// namespace is set once the run has made its namespace.
	namespace bool
	// clusterProviderConfig is set once the run has made its
	// ClusterProviderConfig, named after its prefix.
	clusterProviderConfig bool
}

// newScheme returns a scheme with Kubernetes' types and the provider's.
func newScheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, fmt.Errorf("add the Kubernetes types: %w", err)
	}
	if err := namespaced.AddToScheme(s); err != nil {
		return nil, fmt.Errorf("add the provider's types: %w", err)
	}
	return s, nil
}

// newKube returns a client of the cluster that cfg's context names, read from
// cfg's kubeconfig files. It does not change the kubeconfig's current context.
func newKube(cfg config) (client.Client, error) {
	rules := &clientcmd.ClientConfigLoadingRules{Precedence: cfg.kubeconfig}
	rest, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
		&clientcmd.ConfigOverrides{CurrentContext: cfg.clusterContext}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load the context %q: %w", cfg.clusterContext, err)
	}
	// Each request has its own limit, so that a cluster that stops answering
	// cannot hold the cleanup past its own.
	rest.Timeout = kubeRequestTimeout
	s, err := newScheme()
	if err != nil {
		return nil, err
	}
	kube, err := client.New(rest, client.Options{Scheme: s})
	if err != nil {
		return nil, fmt.Errorf("make a client of the context %q: %w", cfg.clusterContext, err)
	}
	return kube, nil
}

// preflight checks that the cluster has the provider's CRDs, before the run
// makes anything. A run that will make a ClusterProviderConfig (one with a base
// URL) also checks that it may list ClusterProviderConfigs, that none is
// named prefix yet, and that it may create the one named prefix, by a
// server-side dry run that makes nothing.
func preflight(ctx context.Context, kube client.Client, cfg config, prefix string) error {
	lists := append(managedLists(), &v1beta1.ProviderConfigList{})
	if usesClusterProviderConfig(cfg) {
		lists = append(lists, &v1beta1.ClusterProviderConfigList{})
	}
	for _, l := range lists {
		if err := kube.List(ctx, l, client.Limit(1)); err != nil {
			return fmt.Errorf("the cluster cannot list %T; are the provider's CRDs installed (package/crds)? %w", l, err)
		}
	}
	if usesClusterProviderConfig(cfg) {
		err := kube.Get(ctx, client.ObjectKey{Name: prefix}, &v1beta1.ClusterProviderConfig{})
		switch {
		case err == nil:
			return fmt.Errorf("a ClusterProviderConfig named %s is already there; the run makes its own under that name", prefix)
		case !kerrors.IsNotFound(err):
			return fmt.Errorf("get ClusterProviderConfig %s: %w", prefix, err)
		}
		if err := kube.Create(ctx, newClusterProviderConfig(prefix, prefix), client.DryRunAll); err != nil {
			return fmt.Errorf("the cluster refuses a dry run of the ClusterProviderConfig %s the run would make: %w", prefix, err)
		}
	}
	return nil
}

// managedLists returns an empty list of each managed resource kind.
func managedLists() []client.ObjectList {
	return []client.ObjectList{
		&v1alpha1.AgentList{}, &v1alpha1.DeploymentList{}, &v1alpha1.EnvironmentList{}, &v1alpha1.VaultList{},
		&v1alpha1.VaultCredentialList{}, &v1alpha1.SkillList{}, &v1alpha1.MemoryStoreList{},
	}
}

// items returns a list's objects.
func items(l client.ObjectList) []client.Object {
	var out []client.Object
	switch l := l.(type) {
	case *v1alpha1.AgentList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.DeploymentList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.EnvironmentList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.VaultList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.VaultCredentialList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.SkillList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.MemoryStoreList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1beta1.ProviderConfigList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1beta1.ProviderConfigUsageList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	}
	return out
}

// credentialsSpec is a provider config's spec that reads the credentials key
// of the Secret credsSecret in ns.
func credentialsSpec(ns string) v1beta1.ProviderConfigSpec {
	return v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
		Source: xpv2.CredentialsSourceSecret,
		CommonCredentialSelectors: xpv2.CommonCredentialSelectors{SecretRef: &xpv2.SecretKeySelector{
			SecretReference: xpv2.SecretReference{Name: credsSecret, Namespace: ns}, Key: "credentials",
		}},
	}}
}

// newClusterProviderConfig is the ClusterProviderConfig a run with a base URL
// makes: named after its prefix, labelled with it, and reading the
// credentials Secret in the run's namespace ns.
func newClusterProviderConfig(prefix, ns string) *v1beta1.ClusterProviderConfig {
	return &v1beta1.ClusterProviderConfig{
		ObjectMeta: metav1.ObjectMeta{Name: prefix, Labels: map[string]string{runLabel: prefix}},
		Spec:       credentialsSpec(ns),
	}
}

// setupNamespace makes the run's namespace, labelled with the run's prefix;
// the Secret holding the API key (and the base URL, when the run has one) as
// the provider reads its credentials; the Secret of made-up values the
// resources read; and the provider config the resources name: a namespaced
// ProviderConfig, or with a base URL a ClusterProviderConfig named after the
// prefix and labelled with it. The key goes to the cluster in the Secret's
// body and nowhere else. It records in m each object the run made as soon as
// it knows, so the caller's cleanup sees it even when a later create fails or
// panics: a namespace or ClusterProviderConfig that was already there (its
// create refused) is not the run's, and the cleanup leaves it alone.
func setupNamespace(ctx context.Context, kube client.Client, ns, prefix string, cfg config, values map[string]string, m *made) error {
	credsJSON, err := credentialsJSON(cfg)
	if err != nil {
		return err
	}
	var pc client.Object = &v1beta1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: providerConfig, Namespace: ns}, Spec: credentialsSpec(ns)}
	if usesClusterProviderConfig(cfg) {
		pc = newClusterProviderConfig(prefix, ns)
	}
	objs := []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{runLabel: prefix}}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: credsSecret, Namespace: ns},
			StringData: map[string]string{"credentials": string(credsJSON)},
		},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: valuesSecret, Namespace: ns}, StringData: values},
		pc,
	}
	for _, o := range objs {
		err := kube.Create(ctx, o)
		// Once its create succeeds, the namespace or ClusterProviderConfig
		// is the run's. A create that failed other than for an existing name
		// (a timeout, say) may have made it anyway: then it is the run's if
		// it carries the run's label. Only these two are the run's to remove
		// on their own; the rest go with the namespace.
		owned := func() bool { return err == nil || (!kerrors.IsAlreadyExists(err) && labelledFor(ctx, kube, o, prefix)) }
		switch o.(type) {
		case *corev1.Namespace:
			m.namespace = owned()
		case *v1beta1.ClusterProviderConfig:
			m.clusterProviderConfig = owned()
		}
		if err != nil {
			// The error names the object, never its data.
			return fmt.Errorf("create %T %s: %w", o, o.GetName(), err)
		}
	}
	return nil
}

// labelledFor reports whether the object of o's kind and name is there with
// the run label set to prefix. It reads into a new, empty object of o's type:
// o itself carries the run's label, and a decode into it would keep that label
// when the stored object has none. It asks on a context of its own, so that a
// run interrupted during the object's create still recognises the object it
// made.
func labelledFor(ctx context.Context, kube client.Client, o client.Object, prefix string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownershipTimeout)
	defer cancel()
	t := reflect.TypeOf(o)
	if t.Kind() != reflect.Pointer {
		return false
	}
	got, ok := reflect.New(t.Elem()).Interface().(client.Object)
	if !ok {
		return false
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
		return false
	}
	return got.GetLabels()[runLabel] == prefix
}

// credentialsJSON is the provider's credentials as the run's Secret holds
// them: the API key, and the base URL when the run has one.
func credentialsJSON(cfg config) ([]byte, error) {
	creds := map[string]string{"api_key": string(cfg.apiKey)}
	if cfg.baseURL != "" {
		creds["base_url"] = cfg.baseURL
	}
	b, err := json.Marshal(creds)
	if err != nil {
		return nil, fmt.Errorf("encode the provider's credentials: %w", err)
	}
	return b, nil
}

// cleanupCluster removes what a run made in the cluster, whatever state it is
// in: it deletes every managed resource, ProviderConfigUsage and
// ProviderConfig in the namespace and strips what finalizers hold them,
// deletes the namespace, and
// waits up to two minutes for the namespace to go. It removes nothing in the
// API: a resource whose finalizer it strips leaves its object, which sweep
// removes. It goes on past a failure and returns every error joined.
func cleanupCluster(ctx context.Context, kube client.Client, ns string, tick time.Duration) error {
	var errs []error
	lists := append(managedLists(), &v1beta1.ProviderConfigUsageList{}, &v1beta1.ProviderConfigList{})
	for _, l := range lists {
		if err := kube.List(ctx, l, client.InNamespace(ns)); err != nil {
			if !kerrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("list %T in %s: %w", l, ns, err))
			}
			continue
		}
		for _, o := range items(l) {
			if err := deleteAndStrip(ctx, kube, o); err != nil {
				errs = append(errs, err)
			}
		}
	}
	nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
	if err := client.IgnoreNotFound(kube.Delete(ctx, nsObj)); err != nil {
		errs = append(errs, fmt.Errorf("delete namespace %s: %w", ns, err))
		return errors.Join(errs...)
	}
	err := waitFor(ctx, timing{tick: tick}, 2*time.Minute, "namespace "+ns+" to go",
		func(ctx context.Context) (bool, string, error) {
			err := kube.Get(ctx, client.ObjectKeyFromObject(nsObj), nsObj)
			if kerrors.IsNotFound(err) {
				return true, "", nil
			}
			return false, fmt.Sprint(err), nil
		})
	return errors.Join(append(errs, err)...)
}

// cleanupClusterProviderConfig deletes the run's ClusterProviderConfig, named
// after its prefix, and strips the finalizers that hold it. It removes it only
// while it still carries the run's label: one without it is not the run's.
func cleanupClusterProviderConfig(ctx context.Context, kube client.Client, prefix string) error {
	pc := &v1beta1.ClusterProviderConfig{}
	if err := kube.Get(ctx, client.ObjectKey{Name: prefix}, pc); err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get ClusterProviderConfig %s: %w", prefix, err)
	}
	if pc.Labels[runLabel] != prefix {
		return fmt.Errorf("ClusterProviderConfig %s does not carry the run's label: left as it is", prefix)
	}
	return deleteAndStrip(ctx, kube, pc)
}

// deleteAndStrip deletes o and then removes the finalizers of what is left
// of it. The delete comes first: while o is live, its reconciler would put a
// stripped finalizer back before the delete.
func deleteAndStrip(ctx context.Context, kube client.Client, o client.Object) error {
	if err := client.IgnoreNotFound(kube.Delete(ctx, o)); err != nil {
		return fmt.Errorf("delete %T %s: %w", o, o.GetName(), err)
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get %T %s after its delete: %w", o, o.GetName(), err)
	}
	if len(o.GetFinalizers()) == 0 {
		return nil
	}
	patch := client.MergeFrom(o.DeepCopyObject().(client.Object))
	o.SetFinalizers(nil)
	if err := client.IgnoreNotFound(kube.Patch(ctx, o, patch)); err != nil {
		return fmt.Errorf("strip the finalizers of %T %s: %w", o, o.GetName(), err)
	}
	return nil
}

// change applies mutate to the latest copy of o and updates it, retrying on a
// conflict with the provider's own writes.
func change(ctx context.Context, kube client.Client, o client.Object, mutate func()) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := kube.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
			return err
		}
		mutate()
		return kube.Update(ctx, o)
	})
	if err != nil {
		return fmt.Errorf("update %s: %w", o.GetName(), err)
	}
	return nil
}

// eventCounts returns how many of the events about the object with that UID
// have each reason, counting an aggregated event as many times as it happened.
func eventCounts(ctx context.Context, kube client.Client, ns string, uid string) (map[string]int, error) {
	var l corev1.EventList
	if err := kube.List(ctx, &l, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list the events in %s: %w", ns, err)
	}
	out := map[string]int{}
	for _, e := range l.Items {
		if string(e.InvolvedObject.UID) != uid {
			continue
		}
		n := int(e.Count)
		if e.Series != nil && int(e.Series.Count) > n {
			n = int(e.Series.Count)
		}
		out[e.Reason] += max(n, 1)
	}
	return out, nil
}

// The events Crossplane's managed reconciler records for each create and
// update it makes.
const (
	reasonCreated = "CreatedExternalResource"
	reasonUpdated = "UpdatedExternalResource"
)

// conditionOf returns a condition's status and message.
func conditionOf(mg xpresource.Managed, t xpv2.ConditionType) (string, string) {
	c := mg.GetCondition(t)
	return string(c.Status), c.Message
}
