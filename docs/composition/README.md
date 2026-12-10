# Crossplane v2 composition example

This directory holds a minimal Crossplane v2 composition that bundles four namespaced managed resources behind one namespaced composite resource (`ManagedAgentWorkspace`):

- `Environment` with limited cloud networking restricted to the caller's `allowedHosts`
- `Vault` for session credentials
- `VaultCredential` (`staticBearer`) bound to that `Vault` via `vaultIdSelector.matchControllerRef: true`
- `Agent` with the built-in `agentToolset20260401` toolset and an `mcpToolset` wired to the same MCP server name and Secret

The files live under `docs/composition/` rather than `examples/` so `crossplane xpkg build --examples-root=examples` does not embed platform-specific APIs into the provider package.

## Files

- [xrd.yaml](xrd.yaml): `apiextensions.crossplane.io/v2` `CompositeResourceDefinition` (`scope: Namespaced`, no Claims) defining `ManagedAgentWorkspace` in `platform.agentkourier.dev/v1alpha1`.
- [composition.yaml](composition.yaml): `apiextensions.crossplane.io/v1` `Composition` in `Pipeline` mode using `function-patch-and-transform`.
- [xr.yaml](xr.yaml): Example `ManagedAgentWorkspace` XR and placeholder MCP Secret in the `team-agents` namespace.

## Design choices

**Namespaced XR without Claims.** Crossplane v2 `apiextensions.crossplane.io/v2` defines namespaced XRs directly and removes Claims. Creating a `ManagedAgentWorkspace` in `team-agents` creates its `Environment`, `Vault`, `VaultCredential`, and `Agent` in `team-agents`.

**Tenant-scoped credentials.** The Composition hardcodes `spec.providerConfigRef.kind: ProviderConfig` on all four managed resources and only patches `spec.providerConfigRef.name` from `spec.providerConfigName`. Callers cannot point a composed resource at a `ClusterProviderConfig`.

**Secrets stay in Secrets.** The XR accepts `spec.mcpServer.secretName` instead of raw URLs or tokens. The composed `Agent` and `VaultCredential` read `url` and `token` directly from that Secret in the same namespace.

**Controller-ref vault binding.** `VaultCredential` sets `spec.forProvider.vaultIdSelector.matchControllerRef: true` so it resolves the `Vault` owned by the same `ManagedAgentWorkspace` without patching resource names.

**Automatic readiness.** `function-patch-and-transform` checks each composed resource for `Ready=True` by default, so no separate readiness function is needed when all composed resources are Crossplane managed resources.

## Prerequisites

1. Crossplane `>=v2.0.0` with `provider-claude-managed-agents` installed and `Healthy`.
2. The `function-patch-and-transform` composition function installed:

```yaml
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-patch-and-transform
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-patch-and-transform:v0.10.1
```

3. A namespace with a `ProviderConfig` named `default` backed by your Anthropic workspace API key Secret (see the root README's Credentials section).

## Usage

Apply the XRD and Composition once as a cluster administrator:

```sh
kubectl apply -f docs/composition/xrd.yaml
kubectl apply -f docs/composition/composition.yaml
kubectl wait --for=condition=Established xrd/managedagentworkspaces.platform.agentkourier.dev
```

Create the `team-agents` namespace and enable model bounding (optional, see below):

```sh
kubectl apply -f examples/policy/agent-models.yaml
kubectl apply -f examples/policy/namespace.yaml
```

Create the `default` `ProviderConfig` and its Anthropic credentials Secret in `team-agents`, replace the placeholder `url` and `token` in [xr.yaml](xr.yaml), then apply the XR:

```sh
kubectl apply -f docs/composition/xr.yaml
```

Check the XR and its four composed managed resources:

```sh
kubectl -n team-agents get managedagentworkspaces,anthropic
```

Once all four managed resources are `Synced=True` and `Ready=True`, the XR reports `status.agentId`, `status.environmentId`, `status.vaultId`, and `status.credentialId` in its printer columns.

## Rotating the MCP bearer token

`VaultCredential` treats `tokenWoSecretRef` as write-only. After updating the `token` key in `support-triage-mcp`, increment `spec.mcpServer.tokenVersion` on the `ManagedAgentWorkspace` (for example from `1` to `2`). Crossplane patches `spec.forProvider.auth.staticBearer.tokenWoVersion` on the composed `VaultCredential`, which sends the new token to Anthropic in place.

## Pairing with the model admission policy

[examples/policy/agent-models.yaml](../../examples/policy/agent-models.yaml) bounds the models an `Agent` may use in any namespace carrying label `managedagents.agentkourier.dev/bound-models: "true"`.

Because Crossplane creates the composed `Agent` in the XR's own namespace (`team-agents`), Kubernetes evaluates the `ValidatingAdmissionPolicy` on the composed `Agent` at admission:

- [xr.yaml](xr.yaml) requests `claude-sonnet-4-5`, which is listed in [examples/policy/namespace.yaml](../../examples/policy/namespace.yaml)'s `managedagents.agentkourier.dev/allowed-models` annotation (`claude-opus-5-5, claude-sonnet-4-5`), so the API server admits the composed `Agent`.
- If a caller sets `spec.model` on the XR to a disallowed model, the API server refuses the composed `Agent` with `Forbidden`, and Crossplane surfaces that error in the XR's `Synced` condition.

Two caveats from the policy still apply here:

- The policy checks `Agent` objects, not `ManagedAgentWorkspace` objects directly. A disallowed model fails asynchronously during composition reconcile rather than when `kubectl apply` submits the XR. To reject disallowed models synchronously on the XR itself, add an `enum` constraint on `spec.model` in [xrd.yaml](xrd.yaml) or add a second `ValidatingAdmissionPolicy` targeting `managedagentworkspaces`.
- The policy does not bound `model.speed`, inline agents, or MCP server hosts (MCP URLs live in Secrets). Keep `spec.mcpServer.allowedHosts` narrow on the `Environment` to constrain outbound traffic.
