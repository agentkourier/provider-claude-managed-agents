# provider-claude-managed-agents

A Crossplane provider for Claude Managed Agents. It
keeps agents, environments, vaults, vault credentials, skills and memory stores in a Managed Agents workspace in line
with namespaced Kubernetes resources, and takes every sensitive value from a Secret.

It serves these managed resources in `managedagents.anthropic.m.agentkourier.dev/v1alpha1`, all namespaced:

| Kind              | Upstream resource                 |
| ----------------- | --------------------------------- |
| `Agent`           | `anthropic_beta_agent`            |
| `Environment`     | `anthropic_beta_environment`      |
| `Vault`           | `anthropic_beta_vault`            |
| `VaultCredential` | `anthropic_beta_vault_credential` |
| `Skill`           | `anthropic_beta_skill`            |
| `MemoryStore`     | `anthropic_beta_memory_store`     |

and `ProviderConfig` (namespaced) and `ClusterProviderConfig` in `anthropic.m.agentkourier.dev/v1beta1`. Crossplane
v2 is required. There are no cluster-scoped managed resources.

## Quickstart

This provider is unofficial, wraps Anthropic's public beta Managed Agents API, and serves `v1alpha1` CRDs (see
[What it is, and what it is not](#what-it-is-and-what-it-is-not)).

### Prerequisites

- A Kubernetes cluster with Crossplane `>=v2.0.0` installed (package metadata declares `>=v2.0.0`, and full package
  installation has been tested on Crossplane `2.5.0`; Kubernetes 1.30 or later is required if you also use the optional
  [model admission policy](#bounding-an-agents-model-at-admission)).
- `kubectl` configured for your cluster (and optionally `crane` if you want to cross-check a release digest from the
  command line).
- An Anthropic workspace API key (`sk-ant-api...`) from the Anthropic Console. Admin keys (`sk-ant-admin...`) and
  OAuth tokens (`sk-ant-oat...`) are not workspace keys.

### 1. Install the provider by digest

GHCR tags are mutable, so install the package by the digest listed under **Verified artifacts** on the
[GitHub Releases](https://github.com/agentkourier/provider-claude-managed-agents/releases) page (see
[RELEASING.md](RELEASING.md#verify-a-release) to verify its signature, SBOM and provenance first). Each release lists
two digests: copy the `Package` index digest (`ghcr.io/agentkourier/provider-claude-managed-agents@sha256:...`), not
the controller `Image` digest.

```sh
DIGEST=sha256:<package index digest from GitHub Releases>
# Optional cross-check if crane is installed (compare the output against the GitHub Release; never install by tag):
# crane digest ghcr.io/agentkourier/provider-claude-managed-agents:v0.1.0
```

If you pull from a private mirror, apply the mirror `ImageConfig` resources before applying the `Provider` (see
[Mirroring and private registries with ImageConfig](#mirroring-and-private-registries-with-imageconfig)). For why
signature verification runs offline rather than through an `ImageConfig`, see
[Signature verification](#signature-verification).

Apply the `Provider` manifest, then wait for Crossplane to report it `Healthy` and establish the `Vault` CRD:

```sh
kubectl apply -f - <<EOF
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-claude-managed-agents
spec:
  package: ghcr.io/agentkourier/provider-claude-managed-agents@${DIGEST}
EOF

kubectl wait --for=condition=Healthy provider/provider-claude-managed-agents --timeout=5m
kubectl wait --for=condition=Established crd/vaults.managedagents.anthropic.m.agentkourier.dev --timeout=2m
```

Under Crossplane's `SafeStart` capability, a `Healthy` provider creates its CRDs only once their managed resource
definitions are activated. On clusters with selective activation, the CRD wait times out until you apply a
`ManagedResourceActivationPolicy` (see [SafeStart and selective activation](#safestart-and-selective-activation)).

### 2. Create the credentials Secret

Create `anthropic-creds` in `default` from standard input (bash or zsh) so the key never enters shell history, process
arguments, or `kubectl`'s `last-applied-configuration` annotation:

```sh
printf 'Anthropic API key: ' && IFS= read -rs key && echo
printf '{"api_key":"%s"}' "$key" |
  kubectl -n default create secret generic anthropic-creds \
    --from-file=credentials=/dev/stdin \
    --dry-run=client -o yaml |
  kubectl apply --server-side -f -
unset key
```

### 3. Apply a ProviderConfig and a first Vault

Apply a namespaced `ProviderConfig` and a minimal `Vault` (matching
[examples/namespaced/providerconfig/providerconfig.yaml](examples/namespaced/providerconfig/providerconfig.yaml) and
[examples/namespaced/managedagents/v1alpha1/vault.yaml](examples/namespaced/managedagents/v1alpha1/vault.yaml)):

```sh
kubectl apply -f - <<'EOF'
apiVersion: anthropic.m.agentkourier.dev/v1beta1
kind: ProviderConfig
metadata:
  name: default
  namespace: default
spec:
  credentials:
    source: Secret
    secretRef:
      name: anthropic-creds
      namespace: default
      key: credentials
---
apiVersion: managedagents.anthropic.m.agentkourier.dev/v1alpha1
kind: Vault
metadata:
  name: example-vault
  namespace: default
spec:
  providerConfigRef:
    kind: ProviderConfig
    name: default
  forProvider:
    displayName: Example vault
    metadata:
      environment: example
EOF
```

### 4. Verify

Wait for the `Vault` to become ready, then list all provider resources with the shared `anthropic` category:

```sh
kubectl -n default wait vault.managedagents.anthropic.m.agentkourier.dev/example-vault \
  --for=condition=Ready --timeout=2m
kubectl get anthropic -A
```

Once `SYNCED` and `READY` are `True`, `EXTERNAL-NAME` holds the Vault's ID in your Anthropic workspace. Remove the test
Vault with `kubectl -n default delete vault.managedagents.anthropic.m.agentkourier.dev example-vault`.

## What it is, and what it is not

- **Unofficial.** It is not an Anthropic, Crossplane or Upbound product, and none of them supports it.
- **Generated.** [Upjet](https://github.com/crossplane/upjet) generates the resources and controllers from Anthropic's
  Terraform provider, [`anthropics/anthropic`](https://github.com/anthropics/terraform-provider-anthropic) v0.1.0,
  which runs inside the provider's process; no Terraform CLI runs. Upstream's constructor is in an internal package,
  so the provider builds on a fork,
  [`agentkourier/terraform-provider-anthropic`](https://github.com/agentkourier/terraform-provider-anthropic), whose
  only change is a package that exports it (`go.mod` replaces upstream with the fork's tag `v0.1.0-xp.1`).
- **Beta, passed through.** Upstream is a public beta, and its README warns of breaking changes
  ([upstream](https://github.com/anthropics/terraform-provider-anthropic/blob/v0.1.0/README.md)). The arguments,
  defaults, plan modifiers and API calls of each resource are upstream's; upstream's schema validators are not, because
  they never run here (see [What the provider refuses](#what-the-provider-refuses)). The other changes this provider
  makes are the ones this README lists. A newer upstream release reaches this provider only by regeneration (below).
- **Alpha.** The resources are `v1alpha1`.

### Tested with

On 2026-12-06 the livecheck ([test/livecheck](test/livecheck/README.md)) passed all 49 of its checks against the real
API, with the `anthropic-beta: managed-agents-2026-04-01` header that Go SDK v2.17.0 sends. The provider ran on the host,
polling every 15 seconds, against a kind v0.33.0 cluster (Kubernetes v1.37.0) that held the CRDs. For each of the six
kinds the run created an object and saw no write across three polls, changed one field and saw exactly one update,
adopted the object by its external name, orphaned it and deleted it. It also covered MCP server URLs from a Secret,
the refusal of undeclared MCP servers, the three credential auth types and their networking, deletion protection, a
refused forced replacement, and a scan of the resources, events and provider log for the run's secrets. The beta API
can change after that date. The provider's end-to-end tests run in CI
against a fake API, in a kind cluster that holds the CRDs, with the provider running outside the cluster. CI installs
kind v0.33.0 ([hack/ci/install-kind-tools.sh](hack/ci/install-kind-tools.sh)), whose default node image is
`kindest/node:v1.37.0` (Kubernetes v1.37.0, as the kind v0.33.0 binary names it).
On 2026-12-06 the demo below ran once against the real API: Crossplane 2.5.0 installed the provider from its own
package and ran it from its own image, the four objects of the example set became Synced and Ready, and over the
next five-minute poll the provider made no update and logged no error.

## Install

The package is `ghcr.io/agentkourier/provider-claude-managed-agents`. Install it by the `Package` index digest listed on
the [GitHub Releases](https://github.com/agentkourier/provider-claude-managed-agents/releases) page (not the controller
`Image` digest and not by tag, because GHCR tags are mutable); [RELEASING.md](RELEASING.md#verify-a-release) shows how
to verify its signature, SBOM and provenance first.

```yaml
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-claude-managed-agents
spec:
  package: ghcr.io/agentkourier/provider-claude-managed-agents@sha256:<package index digest from GitHub Releases>
```

### SafeStart and selective activation

The package declares Crossplane's `SafeStart` capability, so Crossplane runs its controllers only for managed resource
definitions that are active. The Crossplane 2.5.0 Helm chart activates every one by default
(`provider.defaultActivations: ["*"]` in
[its values](https://github.com/crossplane/crossplane/blob/v2.5.0/cluster/charts/crossplane/values.yaml)). If your
cluster activates managed resource definitions selectively, apply a `ManagedResourceActivationPolicy`:

```yaml
apiVersion: apiextensions.crossplane.io/v1alpha1
kind: ManagedResourceActivationPolicy
metadata:
  name: claude-managed-agents
spec:
  activate:
    - "*.managedagents.anthropic.m.agentkourier.dev"
```

### Runtime configuration and leader election

Pass provider flags through a `DeploymentRuntimeConfig` referenced by the Provider's `spec.runtimeConfigRef`. The
container name is `package-runtime`.

Leader election is on by default (`--leader-election`, env `LEADER_ELECTION=true`) and acquires Lease
`crossplane-leader-election-provider-claude-managed-agents` in the pod's service account namespace. Because creates are
synchronous and non-idempotent, leader election stops two live controllers (from `replicas > 1` or during a revision
upgrade overlap) from creating duplicate objects in the workspace. Disable it only when needed (for example, a single
local out-of-cluster run) with `--no-leader-election` or `LEADER_ELECTION=false`. To run with leader election enabled
outside a cluster, set `--leader-election-namespace` (or `LEADER_ELECTION_NAMESPACE`) so controller-runtime knows where
to hold the Lease.

Override other runtime flags (such as `--poll`, `--max-reconcile-rate`, or `--no-enable-secret-cache`) through a
`DeploymentRuntimeConfig`:

```yaml
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: provider-claude-managed-agents
spec:
  deploymentTemplate:
    spec:
      selector: {}
      template:
        spec:
          containers:
            - name: package-runtime
              args:
                - --poll=10m
                - --no-enable-secret-cache
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-claude-managed-agents
spec:
  package: ghcr.io/agentkourier/provider-claude-managed-agents@sha256:<package index digest from GitHub Releases>
  runtimeConfigRef:
    apiVersion: pkg.crossplane.io/v1beta1
    kind: DeploymentRuntimeConfig
    name: provider-claude-managed-agents
```

`--enable-management-policies` is gone: management policies are always on, and passing the flag stops the provider at
startup with an unknown-flag error.

### Mirroring and private registries with ImageConfig

To pull the package from a private mirror, split `rewriteImage` and `registry.authentication.pullSecretRef` into two
`pkg.crossplane.io/v1beta1` `ImageConfig` resources. Crossplane rewrites the image reference first, then resolves pull
secrets against the rewritten reference. A `pullSecretRef` on the `ghcr.io` rewrite `ImageConfig` does not match the
mirror path, so put `pullSecretRef` on a second `ImageConfig` whose `matchImages` prefix is the mirror path.
`pullSecretRef.name` names a `kubernetes.io/dockerconfigjson` Secret in Crossplane's namespace (default
`crossplane-system`). Apply both `ImageConfig` resources before applying the `Provider`:

```yaml
apiVersion: pkg.crossplane.io/v1beta1
kind: ImageConfig
metadata:
  name: provider-claude-managed-agents-mirror-rewrite
spec:
  matchImages:
    - type: Prefix
      prefix: ghcr.io/agentkourier/provider-claude-managed-agents
  rewriteImage:
    prefix: registry.internal.example/agentkourier/provider-claude-managed-agents
---
apiVersion: pkg.crossplane.io/v1beta1
kind: ImageConfig
metadata:
  name: provider-claude-managed-agents-mirror-auth
spec:
  matchImages:
    - type: Prefix
      prefix: registry.internal.example/agentkourier/provider-claude-managed-agents
  registry:
    authentication:
      pullSecretRef:
        name: mirror-registry-creds
```

### Signature verification

The release workflow signs the package and controller image with Cosign v3's default `--new-bundle-format=true`, which
publishes Sigstore protobuf bundles as OCI 1.1 referrers. Crossplane `2.5.0`'s alpha `ImageConfig` Cosign verifier
(`--enable-signature-verification`) looks only for legacy `.sig` tags, so it fails with `no signatures found` on release
packages.

Verify the package and controller image digests offline with `cosign verify` and `gh attestation verify` per
[RELEASING.md](RELEASING.md#verify-a-release) before pinning the `Package` index digest in your `Provider` manifest.
Those commands also pin the workflow commit SHA and push trigger, and verify the SPDX SBOM and SLSA build provenance.

## Credentials

A managed resource names its credentials in `spec.providerConfigRef`. Left out, it is
`{kind: ClusterProviderConfig, name: default}`.

The credentials are a Secret key holding JSON:

```json
{
  "api_key": "<workspace API key>",
  "organization_id": "<organization UUID, optional>",
  "base_url": "<API address, optional>"
}
```

- `api_key` is required.
- `organization_id` is optional. Left out or empty, the provider sends `unchecked`. Upstream then skips its
  organization check and makes no identity request
  ([upstream](https://github.com/anthropics/terraform-provider-anthropic/blob/v0.1.0/internal/provider.go)). Set it to
  the organization's UUID to have upstream stop when the key belongs to another organization
  ([upstream](https://github.com/anthropics/terraform-provider-anthropic/blob/v0.1.0/docs/index.md)). Upstream is
  configured on every reconcile, so a set `organization_id` costs at least one identity request on each.
- `base_url` is optional and points the provider at another API address (the tests use it for a fake API). It is
  accepted only from a ClusterProviderConfig: it decides where the API key and every Secret value are sent. Left out
  or empty, the provider sends the API's default address, `https://api.anthropic.com/`, so the
  `ANTHROPIC_BASE_URL` environment variable of the provider's process, which upstream and the Go SDK would otherwise
  read, never applies.
- A key whose value is JSON `null` is treated as absent (so a null `api_key` is refused as missing).
- Any other key, a value that is neither a string nor `null`, or anything after the JSON object is refused. The
  message never quotes the Secret: it names an unknown key or trailing data by byte offset, and a non-string value by
  its key. The refusal shows in the resource's `Synced=False` condition and no API call is made.

Upstream's other platforms (AWS, Google Cloud, Bedrock), its `ant` CLI profiles and workload identity federation are
not wired.

### ProviderConfig (namespaced)

```yaml
apiVersion: anthropic.m.agentkourier.dev/v1beta1
kind: ProviderConfig
metadata:
  name: default
  namespace: default
spec:
  credentials:
    source: Secret
    secretRef:
      name: anthropic-creds
      namespace: default # required by the CRD; the Secret is always read from the resource's namespace
      key: credentials
```

A namespaced ProviderConfig is used only by managed resources in its own namespace, and it always reads its Secret from
that namespace, whatever `secretRef.namespace` says. Its `source` must be `Secret`: `Environment` and `Filesystem`
would read the provider pod's own environment or files, so they are refused (`Synced=False`, no API call). Its
credentials may not set `base_url`, which would let the namespace send the key and its Secret values to an address of
its choosing: a resource that names a ProviderConfig whose credentials set a non-empty `base_url` is refused
(`Synced=False`, the message naming the ProviderConfig and `base_url`, no API call).

### ClusterProviderConfig

```yaml
apiVersion: anthropic.m.agentkourier.dev/v1beta1
kind: ClusterProviderConfig
metadata:
  name: default
spec:
  credentials:
    source: Secret
    secretRef:
      name: anthropic-creds
      namespace: crossplane-system
      key: credentials
```

A ClusterProviderConfig reads its Secret from the namespace `secretRef` names, and is the only kind whose credentials
may set `base_url`. Its `source` may be `Secret`, `Environment` (the provider pod's environment variable `env.name`)
or `Filesystem` (the file at `fs.path` in the provider pod), each holding the credentials JSON above. `None` reads no
credentials and is refused as empty (`cannot parse credentials: empty`), and `InjectedIdentity` as a source with no
handler (`no extraction handler registered for source: InjectedIdentity`). Both refusals show in `Synced=False`, and no
API call is made. Any managed resource in any namespace can name it, and one named `default` is what a resource without
`providerConfigRef` uses: a team that may create these resources in its namespace can then act on that
ClusterProviderConfig's workspace. In multi-tenant clusters, apply
[examples/policy/tenant-providerconfig.yaml](examples/policy/tenant-providerconfig.yaml) to block tenant namespaces
from using a `ClusterProviderConfig` (see
[Requiring namespaced ProviderConfigs in tenant namespaces](#requiring-namespaced-providerconfigs-in-tenant-namespaces)).

[examples/namespaced/providerconfig](examples/namespaced/providerconfig) has both, and a template of the Secret
(`secret.yaml.tmpl`, which defaults to namespace `default` to match `providerconfig.yaml`; put the Secret in
`crossplane-system` or change `secretRef.namespace` when using `clusterproviderconfig.yaml`).

## Secrets and RBAC

- **Every value upstream marks sensitive comes from a Secret** in the managed resource's own namespace, through a
  `...SecretRef` field: credential tokens and secrets (`tokenWoSecretRef`, `accessTokenWoSecretRef`,
  `refreshTokenWoSecretRef`, `clientSecretWoSecretRef`, `secretValueWoSecretRef`), MCP server URLs
  (`mcpServerUrlSecretRef`, an Agent's `urlSecretRef`) and OAuth token endpoints (`tokenEndpointSecretRef`). None has
  a plain field in the CRDs.
- **The provider reads Secrets.** Crossplane grants every provider's service account all verbs on Secrets in every
  namespace ([Crossplane v2.5.0](https://github.com/crossplane/crossplane/blob/v2.5.0/internal/controller/rbac/provider/roles/roles.go)).
  By default (`--enable-secret-cache`, env `ENABLE_SECRET_CACHE=true`) the provider reads Secrets through an informer
  cache, which holds the cluster's Secrets in its memory; `--no-enable-secret-cache` (or `ENABLE_SECRET_CACHE=false`)
  reads each Secret from the API server instead.
- **An API key manages every Managed Agents object in its workspace.** Grant write access to ProviderConfigs, to
  ClusterProviderConfigs and to their Secrets as you would grant the key.
- The end-to-end tests run the provider with `--debug` and fail if any test Secret value appears in a managed
  resource, its events or the provider's log.

## Managed resources

[examples/namespaced/managedagents/v1alpha1](examples/namespaced/managedagents/v1alpha1) has one manifest per kind,
with the Secrets they read as placeholders; [examples/demo](examples/demo) is a set that works together. For a
Crossplane v2 Composition example that bundles an Environment, Vault, VaultCredential, and Agent behind a namespaced XR,
see [docs/composition/README.md](docs/composition/README.md). A test applies
every example against the CRDs and the provider's checks without a cluster (`config/examples_test.go`).
`examples-generated/` is what Upjet writes and is not maintained by hand.

Each resource reports Crossplane's `Ready` and `Synced` conditions; the object's ID is its
`crossplane.io/external-name` annotation and `status.atProvider.id`. A refused call puts the API's message in
`Synced=False`.

The provider checks each resource every poll interval (5 minutes by default) and puts back a change made outside it,
in the Console for example. A VaultCredential names its Vault by `vaultId`, `vaultIdRef` or `vaultIdSelector`.

### Exploring CRD fields

See [docs/api-reference.md](docs/api-reference.md) for the generated CRD API reference across all provider kinds.
Because the package is hosted on GHCR rather than Upbound Marketplace, `kubectl explain` is also a direct way to inspect
every field and provider-specific description (such as `deletionProtection` defaults and `Skill` file rules) against the
CRDs installed in your cluster:

```sh
kubectl explain agent.managedagents.anthropic.m.agentkourier.dev.spec.forProvider
kubectl explain vaultcredential.managedagents.anthropic.m.agentkourier.dev.spec.forProvider.auth
kubectl explain skill.managedagents.anthropic.m.agentkourier.dev.spec.forProvider.file
```

Add `--recursive` to list the full field tree under any path.

### Delete, protection and orphaning

- **Delete removes the object.** Deleting a resource whose `managementPolicies` include `Delete` (the default, `["*"]`)
  archives its agent or deletes its other object, and then the resource goes. Upstream archives an agent, and deletes
  a skill with every version it published
  ([upstream](https://github.com/anthropics/terraform-provider-anthropic/tree/v0.1.0/docs/resources)).
- **`deletionProtection` defaults to false here**, unlike upstream, where it defaults to true. Agent, Environment,
  Vault, Skill and MemoryStore have it; when the spec leaves it out, the provider sends false.
- **A protected object refuses delete.** If a resource's recorded state has `deletionProtection: true`, deleting the
  resource is refused: the finalizer stays, the object stays, and `Synced=False` carries upstream's message. The
  decision is made on the recorded state, not the spec, and Crossplane makes no update while deleting, so changing the
  spec to false after the delete does nothing. To delete it: set `deletionProtection: false` in `spec.forProvider` (or
  remove it), wait until `status.atProvider.deletionProtection` is `false`, then delete. `Synced=True` alone is not
  enough to wait for: it can still be the condition from before the change. In `spec.initProvider`, the field is taken
  from the object once it exists, so setting it to false there changes nothing. Already deleting: remove `Delete` from `managementPolicies` (below) to let the resource
  go and keep the object.
- **Orphaning.** Namespaced managed resources in Crossplane v2 have no `deletionPolicy`. To keep the object when the
  resource is deleted, leave `Delete` out of `managementPolicies`:

  ```yaml
  spec:
    managementPolicies: ["Observe", "Create", "Update", "LateInitialize"]
  ```

### Rotating a credential

A write-only value (a token, an OAuth secret, an environment variable's value) is sent to the API but never read back,
so the provider cannot see when it changes. Changing the Secret alone sends nothing. To rotate, put the new value in
the Secret and change the field's version companion: `tokenWoVersion`, `accessTokenWoVersion`,
`refreshTokenWoVersion`, `clientSecretWoVersion` or `secretValueWoVersion`. The next reconcile makes one update that
carries the Secret's current value.

### Adopting an existing object

Set `crossplane.io/external-name` to the object's ID on a new resource. The provider manages that object instead of
creating one.

- **No write on adoption itself.** The first reconcile copies the object's values into the fields the spec leaves
  out (late initialization) and saves the spec; it does not update the object, so values set in the Console and left
  out of the spec are kept. Values the spec declares differently from the object are written on the next reconcile,
  as any change would be. A VaultCredential whose `auth` is in `spec.forProvider` makes one update on adoption even
  when nothing differs: its write-only values cannot be read, so the update sends the Secret's values.
- **VaultCredential.** Its external name is the credential's ID alone; its vault comes from the spec (`vaultId`,
  `vaultIdRef` or `vaultIdSelector`).
- **Skill.** An adopted skill is taken over at its live version: its declared files are not published on adoption,
  even when they differ; the next change to them publishes a new version.
- **Agent MCP servers.** Upstream marks a server's URL sensitive, so its value never reaches `status.atProvider`, and
  the spec takes it only from a Secret reference (`urlSecretRef`), which late initialization cannot fill: the provider
  cannot copy the servers into the spec. An agent whose object has MCP servers must declare them, each with
  `urlSecretRef`, in exactly one of `spec.forProvider` and `spec.initProvider`:
  - declared in neither, under management policies that late-initialize and update (the default `*` does), the
    resource is refused with `Synced=False` (`refusing to late-initialize`) before any write, on every check and not
    only on adoption ([below](#removing-an-agents-mcp-servers));
  - declared in both, under policies that create or update, it is refused (`refusing to merge`), because Upjet merges
    the two lists by position;
  - declared only in `spec.initProvider`, the servers are applied on create and then kept as the API holds them: the
    provider does not update them.

  A resource refused from its first check never gets Crossplane's finalizer, so deleting it removes only the resource
  and leaves the agent as it was.
- **VaultCredential `networking`.** The provider does not copy a credential's `auth` from the object into the spec,
  so an adopted environment variable credential must declare its `networking`: the provider refuses a spec without
  it (below). Or declare `auth` only in `spec.initProvider` and leave `networking` out: once the object exists, the
  provider takes the fields only `spec.initProvider` declares from the object, `networking` included. `networking`
  declared there is still checked (below).

### Removing an Agent's MCP servers

The provider cannot copy an Agent's MCP servers into the spec: their URLs are sensitive
([above](#adopting-an-existing-object)). So whenever the object holds MCP servers that neither `spec.forProvider` nor
`spec.initProvider` declares, under management policies that late-initialize and update (the default `*` does), every
check of the Agent is refused with `Synced=False` (`refusing to late-initialize`) before any write. This happens when
`mcpServers` is taken out of the spec to remove an Agent's last servers, and when a server is added in the Console to
an Agent whose spec declares none. Late initialization cannot copy the servers into the spec, so without the refusal
the next update would remove them.

To remove the servers:

1. Take `mcpServers` out of the spec, together with the `mcpToolset` tools that name them (upstream warns that a
   toolset naming a server the agent does not declare is likely to fail the update), and drop `LateInitialize` from
   `spec.managementPolicies`: the default `["*"]` becomes `["Observe", "Create", "Update", "Delete"]`.
2. Wait until `status.atProvider.mcpServers` is empty: the next update removes the servers. `Synced=True` alone is not
   enough to wait for: it can still be the condition from before the change.
3. Set `spec.managementPolicies` back to what it was (the default is `["*"]`).

Without `LateInitialize`, the update writes the spec as it stands, so a value the object holds and the spec leaves
out (one set in the Console since the last check, say) may be removed along with the servers. Removing some of an
Agent's servers while `spec.forProvider` still declares others needs no change to the management policies: the update
sends the servers `spec.forProvider` declares, and the object keeps only those. The `mcpToolset` tools that name a
removed server still go with it. Servers declared only in `spec.initProvider` are kept as the object holds them
([above](#adopting-an-existing-object)), so removing one there changes nothing.

### What the provider refuses

Each refusal below but the last ends the reconcile with `Synced=False` and the reason, and makes no API call for it.

- **A namespaced ProviderConfig that reads the provider's environment or files, or sets `base_url`.** Its `source`
  must be `Secret`, and its credentials may not set a non-empty `base_url`; only a ClusterProviderConfig may do either
  (see [ProviderConfig (namespaced)](#providerconfig-namespaced)). The message names the ProviderConfig and the source
  or field, never the Secret's contents.
- **A Skill file's `source`.** Upstream reads `source`, a path, from the local disk, which inside the provider is the
  provider pod's. The field does not exist in the Skill CRD: the API server refuses it under strict field validation
  (kubectl's default) or prunes it. Give each file's text in `content`; a file without `content` is refused.
- **A missing Secret or key.** A `...SecretRef` whose Secret or key does not exist is refused on every reconcile but a
  delete, observation included, so a resource whose Secret is removed later reports it even with nothing to write. A
  delete still runs, so a missing Secret never blocks removing a resource. Nothing watches Secrets for the provider: a
  refused resource is retried on Crossplane's error back-off and then at the poll interval, not when the Secret
  appears. A key that exists but is empty is sent as the empty string.
- **An Agent's mutually exclusive `multiagent` fields or invalid web tool domain lists.** Under management policies
  that allow `Create` or `Update` (the default `*` does), and skipped on delete, the provider refuses an Agent whose
  `spec.forProvider` or `spec.initProvider` (or both when merged):
  - sets both `multiagent.coordinator` and `multiagent.multiagent20261001`;
  - sets both `enabled` and `disabled` on any `multiagent.multiagent20261001` switch (`advisor`, `subagents`, or
    `workflows`);
  - sets both `allowedDomains` and `blockedDomains`, or an explicit empty list (`[]`), on a `webFetch` or `webSearch`
    tool config under `tools[].agentToolset20260401.configs[]`.
- **A VaultCredential with multiple `auth` variants or missing `environmentVariable` fields.** Under management
  policies that allow `Create` or `Update`, and skipped on delete, the provider refuses a VaultCredential whose
  `spec.forProvider` or `spec.initProvider` (or both when merged):
  - sets more than one variant among `auth.staticBearer`, `auth.mcpOauth`, and `auth.environmentVariable`;
  - sets `auth.environmentVariable` without both `secretName` and `secretValueWoSecretRef` (once the object exists
    and only `spec.initProvider` declares `environmentVariable`, state owns it, matching `networking` below).
- **An environment variable credential's incomplete `networking`.** A VaultCredential whose `auth.environmentVariable`
  fails one of the four checks below is refused on every reconcile but a delete, with a message naming the field.
  Upstream has validators for the first three, which do not run here (below), and upstream would send something else
  in its place. The third is stricter than upstream's: upstream requires `limited.allowedHosts` to be set, so an empty
  list passes it, while the provider refuses an empty list too. The checks run only under management policies that allow `Create` or `Update` (the default `*` does),
  as only a create or an update sends `networking`; an `Observe`-only credential is not checked.
  - `networking` is declared (`... sets no networking`). In a run against the real API, the API refused a create
    without it (`400 auth.networking: Field required`) and kept the credential's networking when an update sent null
    for it, so a provider without this check updated the credential on every poll.
  - Exactly one of `unrestricted` and `limited` is declared. With neither (`... sets neither unrestricted nor
    limited`), upstream sends no networking: the same refused create, or an update on every poll. With both (`... sets
    both unrestricted and limited`), upstream sends `unrestricted` alone and drops `limited.allowedHosts`, so the
    secret could be sent to any host.
  - `limited` names at least one host in `allowedHosts` (`... sets no allowedHosts`). Upstream would send `limited`
    with no hosts; what the API does with that has not been checked.
  - `networking` is declared in only one of `spec.forProvider` and `spec.initProvider` (`... are both set`). Once the
    object exists (has an external name), the provider takes what only `spec.initProvider` declares from the object: a
    variant `spec.forProvider` leaves out, or allowed hosts past the end of `spec.forProvider`'s list. Declared in
    both, narrowing `spec.forProvider`'s `allowedHosts` to fewer hosts than `spec.initProvider`'s would leave the
    hosts past its end on the object, with no update and no error, and `limited` in `spec.forProvider` with
    `unrestricted` in `spec.initProvider` would be sent as both, which upstream sends as `unrestricted` alone.

  `networking` declared in either is checked on its own, before and after the object is created: `spec.initProvider`'s
  is sent again whenever the provider creates the object again, such as after it is deleted outside the provider.
  With `networking` in neither, the spec is refused, except when only `spec.initProvider` declares the environment
  variable and the object exists: the provider then takes the whole environment variable from the object,
  `networking` included.
- **A change upstream can make only by replacing the object**, such as a VaultCredential's `vaultId` or an
  environment variable credential's `secretName`. The provider refuses it (`diff contains fields that require resource
  replacement`) and leaves the object as it is. To replace an object, delete the resource and create a new one.
- **Upstream's checks, where they run.** Upjet plans and applies each change through upstream's plan modifiers,
  `ModifyPlan` and its create, update and delete functions, so their refusals (for example a protected object's
  delete) come back in `Synced=False`. It never calls upstream's schema validation (`ValidateResourceConfig`), so
  upstream's attribute validators (such as one field requiring another, or exactly one of two being set) do not
  run. The provider enforces the high-risk ones listed above before calling the API; specs that violate other
  upstream validators are sent, and only the API refuses them, after the call, with its message in `Synced=False`.
  Limits upstream states only in an attribute's description, such as an agent's at most 20 MCP servers, are likewise
  enforced only by the API. See
  [upstream's resource docs](https://github.com/anthropics/terraform-provider-anthropic/tree/v0.1.0/docs/resources).

## Limits

| Limit | Value | Past it | Changed by |
| ----- | ----- | ------- | ---------- |
| Poll interval: how often each resource is checked for drift | `5m` | A change made outside the provider stays until the next poll | `--poll` |
| Reconcile rate, across the provider | `10` a second | Reconciles wait in the queue | `--max-reconcile-rate` (also each controller's concurrent reconciles) |
| Sync period: the controller cache's full resync | `1h` | | `--sync` |
| API calls of one reconcile (connect, observe, create, update, delete) | `3m` | The calls are cancelled, the resource reports `Synced=False`, and the next reconcile retries; a cut-off create is retried as a new create (below) | Not configurable |
| Credentials for one MCP server URL in one vault: the API's limit, seen in a run against the real API | `1` | A second credential's create is refused with `409 Conflict` (`A credential already exists for this MCP server URL.`); the resource stays `Synced=False` with that message, and the create is retried on Crossplane's error back-off | Not configurable |

Every kind uses Upjet's synchronous connector: each create, update and delete runs inside the reconcile and its
3-minute bound. A create cut off by that bound is recorded as failed (`crossplane.io/external-create-failed`), not
pending, so the next reconcile creates again. If the API had already made the object, it is left in the workspace
untracked, beside the new one: find it in the Console and remove it. A provider that stops mid-create is the other
case, in the next section.

See [Runtime configuration and leader election](#runtime-configuration-and-leader-election) before running multiple
replicas or overlapping revision rollouts.

## If the provider stops during a create

Crossplane records that a create is pending before it calls the API. A provider that stops after that, before the ID
or the create's result is recorded, leaves the resource at `Synced=False` with `cannot determine creation result`, and
never creates a second object: it refuses while `crossplane.io/external-create-pending` is newer than any record of
the create succeeding or failing. To resolve it, look in the Console for the object:

- if it was made, set `crossplane.io/external-name` to its ID and remove `crossplane.io/external-create-pending`, in
  the same edit;
- if not, remove `crossplane.io/external-create-pending` together with any other change to the resource: removing
  the annotation alone does not start a reconcile.

## Troubleshooting

Check package installation and revision health:

```sh
kubectl get providers,providerrevisions
kubectl describe provider provider-claude-managed-agents
```

List all managed resources and provider configs across namespaces, then inspect any resource reporting `Synced=False`
(credential errors, missing Secrets, preflight refusals, and Anthropic API errors all appear in `status.conditions` and
Events):

```sh
kubectl get anthropic -A
kubectl -n default describe vault.managedagents.anthropic.m.agentkourier.dev example-vault
```

Read the provider pod's logs in Crossplane's namespace (default `crossplane-system`):

```sh
kubectl -n crossplane-system logs -l pkg.crossplane.io/provider=provider-claude-managed-agents -c package-runtime
```

For verbose controller-runtime logging, add `--debug` to `args` in your `DeploymentRuntimeConfig`. The provider never
logs Secret values. See [What the provider refuses](#what-the-provider-refuses) and
[If the provider stops during a create](#if-the-provider-stops-during-a-create) for specific refusal and recovery cases.

## Uninstall

Remove resources in this order so Crossplane finalizers delete (or archive) remote objects cleanly before the provider
controller and its CRDs are removed:

1. Delete all managed resources first, deleting dependents (agents, vault credentials, skills and memory stores) before
   vaults and environments. Pass `--wait=false` so a deletion-protected resource does not hang the command. For any
   resource with `deletionProtection: true`, either set `deletionProtection: false` and wait for
   `status.atProvider.deletionProtection` to become `false`, or remove `Delete` from `spec.managementPolicies` to orphan
   the remote object.

   ```sh
   kubectl delete agents.managedagents.anthropic.m.agentkourier.dev,vaultcredentials.managedagents.anthropic.m.agentkourier.dev,skills.managedagents.anthropic.m.agentkourier.dev,memorystores.managedagents.anthropic.m.agentkourier.dev --all -A --wait=false
   kubectl delete vaults.managedagents.anthropic.m.agentkourier.dev,environments.managedagents.anthropic.m.agentkourier.dev --all -A --wait=false
   ```

2. Wait until every managed resource is gone and its finalizers have cleared (query the six managed resource kinds
   directly rather than the `anthropic` category, which also lists `ProviderConfig`, `ClusterProviderConfig`, and
   `ProviderConfigUsage`):

   ```sh
   kubectl get agents.managedagents.anthropic.m.agentkourier.dev,environments.managedagents.anthropic.m.agentkourier.dev,memorystores.managedagents.anthropic.m.agentkourier.dev,skills.managedagents.anthropic.m.agentkourier.dev,vaults.managedagents.anthropic.m.agentkourier.dev,vaultcredentials.managedagents.anthropic.m.agentkourier.dev -A
   ```

   Do not proceed while any managed resource remains. Deleting the `Provider` before finalizers clear removes the
   controller that clears them, so the CRDs hang in `Terminating`, remote objects stay orphaned in your Anthropic
   workspace, and namespaces containing those resources can get stuck terminating.

3. Delete `ProviderConfig` and `ClusterProviderConfig` resources, plus their credentials Secrets if no longer needed:

   ```sh
   kubectl delete providerconfigs.anthropic.m.agentkourier.dev --all -A
   kubectl delete clusterproviderconfigs.anthropic.m.agentkourier.dev --all
   ```

4. Delete the `Provider` and any `DeploymentRuntimeConfig`, `ImageConfig`, or `ManagedResourceActivationPolicy` you
   created for it:

   ```sh
   kubectl delete provider provider-claude-managed-agents

   # Delete optional resources if you created them:
   kubectl delete deploymentruntimeconfig provider-claude-managed-agents --ignore-not-found
   kubectl delete managedresourceactivationpolicy claude-managed-agents --ignore-not-found
   kubectl delete imageconfig \
     provider-claude-managed-agents-mirror-rewrite \
     provider-claude-managed-agents-mirror-auth \
     --ignore-not-found
   ```

## Bounding an Agent's model at admission

[examples/policy/agent-models.yaml](examples/policy/agent-models.yaml) is a ValidatingAdmissionPolicy and binding
that bound the models a namespace's Agents may use. The binding selects namespaces labelled
`managedagents.agentkourier.dev/bound-models: "true"`; in them, an Agent may name only the models listed,
comma-separated, in the namespace's `managedagents.agentkourier.dev/allowed-models` annotation, and none when it is
missing. [examples/policy/namespace.yaml](examples/policy/namespace.yaml) is such a namespace.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: team-agents
  labels:
    managedagents.agentkourier.dev/bound-models: "true"
    managedagents.agentkourier.dev/bound-governance: "true"
    managedagents.agentkourier.dev/bound-providerconfig: "true"
  annotations:
    managedagents.agentkourier.dev/allowed-models: claude-opus-5-5, claude-sonnet-4-5
```

- It reads the agent's model (`model.id`) and its advisors' (`multiagent.multiagent20261001.advisor.enabled.model`
  and each `multiagent.coordinator.agents[].advisor.model`), each in `spec.forProvider` and in `spec.initProvider`,
  since the provider sends a model given in either.
- On create it checks every model. On update it checks only the models the request adds: a model the stored Agent
  already names, in either place, is admitted even after the namespace stops allowing it. So the provider's own
  writes to an existing Agent are not refused for a model it already names, late initialization copying a model from
  `spec.initProvider` into `spec.forProvider` included. A model added where there was none, as late initialization
  does for an adopted agent whose spec left the model out, is checked.
- A model matches an entry only as the same string: an alias and a dated model ID are different entries, so list
  every spelling the namespace may use.
- It does not bound `model.speed`. Upstream describes `fast` as faster output at premium pricing
  ([upstream](https://github.com/anthropics/terraform-provider-anthropic/blob/v0.1.0/docs/resources/beta_agent.md)),
  so pair it with [examples/policy/agent-governance.yaml](examples/policy/agent-governance.yaml) (below) to bound
  `model.speed` and inline agents too.
- A refused request gets `Forbidden` with the model and the models the namespace allows.
- The bound is per namespace, not per workspace. Namespaces are cluster-scoped: whoever may label and annotate a
  namespace sets its bound, not the team writing Agents in it, unless that team may also edit its Namespace. An Agent
  in an unlabelled namespace that names the same ClusterProviderConfig (see
  [ClusterProviderConfig](#clusterproviderconfig)) reaches the same workspace unchecked.
- It needs Kubernetes 1.30 or later: `admissionregistration.k8s.io/v1` ValidatingAdmissionPolicy was introduced in
  1.30 (k8s.io/api `admissionregistration/v1/types.go`), and the optional field selection (`.?`) the policy uses is
  in the API server's CEL environment from 1.28 (k8s.io/apiserver `pkg/cel/environment/base.go`).

The end-to-end tests install the file and check what it admits; `config/examples_test.go` checks that it reads every
model field of the Agent CRD, by paths the CRD has.

What admission cannot see:

- **Agents referenced by ID** (`multiagent.coordinator.agents[].agent.id`, and the `predefinedAgents` of
  `multiagent.multiagent20261001`'s `subagents` and `workflows`). Their models are set on those agents, which the
  policy checks only if they are Agent resources in a bound namespace.
- **Inline agents.** With `inlineAgents` enabled in `subagents` or `workflows` (upstream's default), the agent defines
  agents when it runs, with models no resource holds. Pair with
  [examples/policy/agent-governance.yaml](examples/policy/agent-governance.yaml) (below) to block inline agents by
  default.
- **MCP server hosts.** An Agent's MCP server URLs are read from Secrets and are not in the resource.

### Bounding inline agents and model speed

[examples/policy/agent-governance.yaml](examples/policy/agent-governance.yaml) is an opt-in ValidatingAdmissionPolicy
and binding (`managedagents-agent-governance`) for multiagent and cost governance on `Agent` resources. The binding
selects namespaces labelled `managedagents.agentkourier.dev/bound-governance: "true"` (as in
[examples/policy/namespace.yaml](examples/policy/namespace.yaml)).

- **Inline agents disabled by default.** When `multiagent.multiagent20261001` is set in `spec.forProvider` or
  `spec.initProvider`, each of `subagents` and `workflows` must either be disabled (`disabled: {}`) or explicitly set
  `enabled.inlineAgents: "disabled"`. Omitting `subagents`, `workflows`, or `inlineAgents` is refused because upstream
  defaults them to enabled with inline agents allowed. Annotate the namespace with
  `managedagents.agentkourier.dev/allow-inline-agents: "true"` to opt in to inline agents.
- **Model speed bounded to `standard` by default.** Leaving `model.speed` unset or setting `"standard"` is allowed;
  any other speed (such as `"fast"`, in `spec.forProvider` or `spec.initProvider`) is refused unless the namespace
  annotation `managedagents.agentkourier.dev/allowed-model-speeds` lists it (comma-separated, for example
  `standard, fast`).
- **Non-widening updates.** On `UPDATE`, only newly introduced inline-agent capabilities or newly introduced speeds
  are checked against the namespace's current policy. Existing Agents remain editable for metadata updates, finalizer
  removal during deletion, prompt changes, and late initialization copying `spec.initProvider` into `spec.forProvider`.
- `config/governance_policy_test.go` strictly decodes the policy and binding, checks every referenced field path
  against the generated `Agent` CRD, and compiles and evaluates the CEL expressions with `cel-go`.

### Requiring namespaced ProviderConfigs in tenant namespaces

[examples/policy/tenant-providerconfig.yaml](examples/policy/tenant-providerconfig.yaml) is a
ValidatingAdmissionPolicy and binding that keep tenant namespaces on their own namespaced `ProviderConfig` resources.
The binding selects namespaces labelled `managedagents.agentkourier.dev/bound-providerconfig: "true"` (as in
[examples/policy/namespace.yaml](examples/policy/namespace.yaml)).

- On `CREATE` and `UPDATE` for every resource in `managedagents.anthropic.m.agentkourier.dev/v1alpha1`, it requires
  `spec.providerConfigRef.kind` to equal `ProviderConfig`. Leaving `spec.providerConfigRef` unset (which would default
  to `ClusterProviderConfig/default`) or naming any `ClusterProviderConfig` is refused with `Forbidden`.
- Metadata-only updates to a resource that is already deleting (`metadata.deletionTimestamp` set, with
  `spec.providerConfigRef.kind` unchanged) are allowed so controller finalizer removal is not blocked if a namespace is
  labelled while an existing `ClusterProviderConfig` resource is still present.
- `config/tenant_policy_test.go` compiles and evaluates the policy's CEL expressions against sample managed resources
  and checks the policy and binding structure.

## Stability and upgrade policy

All managed resources are `v1alpha1`, `ProviderConfig` and `ClusterProviderConfig` are `v1beta1`, and both the wrapped
upstream [`anthropics/terraform-provider-anthropic`](https://github.com/anthropics/terraform-provider-anthropic)
(`v0.1.0`) and Anthropic's Managed Agents API (`managed-agents-2026-04-01`) are in public beta.

Before `v1.0.0`, regenerating against a newer upstream Terraform provider can introduce breaking CRD schema changes.
Review the [GitHub Releases](https://github.com/agentkourier/provider-claude-managed-agents/releases) notes (which group
`breaking-change` pull requests) before updating `spec.package`, and install by digest so rolling back is a single edit
to the previous release digest (see [RELEASING.md](RELEASING.md#roll-back)). The package metadata declares Crossplane
`>=v2.0.0`; full package installation has been exercised on Crossplane `2.5.0`.

`go.mod` carries three non-release or fork pins, each with an explicit exit criterion:

- **`crossplane-runtime/v2`** (`v2.5.0-rc.0.0.20260908074656-9b2fb6b1d1ff`): verify commit `9b2fb6b` is included in a
  tagged release (such as `v2.5.0` or newer) and move to that tag.
- **`upjet/v2`** (`main` commit `458b2e0`, pinned for the `pkg/controller/nofork_store.go` fix that protects tracker
  state from being overwritten during state reconstruction): move to the first tagged `upjet/v2` release that includes
  commit `458b2e0`.
- **`agentkourier/terraform-provider-anthropic`** (`v0.1.0-xp.1` `replace` fork, needed only because upstream keeps its
  provider constructor in an `internal` package): drop the fork and `replace` directive once upstream exports its
  constructor. Until then, each upstream release or security fix requires cutting a matching `vX.Y.Z-xp.N` fork tag and
  running `make generate`.

## Known gaps

- **No event when an agent is archived outside the provider.** The provider treats an archived agent as gone, creates
  a new one and records its ID as the external name and in `status.atProvider.id`. It emits no event naming the old
  and new IDs.
- **Real-API behaviour is checked by one run** (see Tested with). The API is in beta; a later change to it can make
  the provider loop or fail where that run passed. The fake API the CI tests use follows upstream's schema and what
  that run found.

## Demo

`make demo` runs the provider in a kind cluster of its own, `provider-cma-demo`, installed by Crossplane 2.5.0 from
the package this checkout builds, against a real workspace, and applies [examples/demo](examples/demo) in the
`managed-agents-demo` namespace: an Environment, a Vault, a VaultCredential and an Agent. Inspect the demo resources
with `kubectl --kubeconfig .cache/demo/kubeconfig -n managed-agents-demo get anthropic`. Set `DEMO_REGISTRY_PORT`
(default `5077`) if port 5077 is already bound on loopback. `make demo-down` removes those objects from the workspace
through the provider (they leave `deletionProtection` unset, so deleting the resources archives the Agent and deletes
the others), then the cluster. It keeps the cluster, and exits non-zero, whenever it cannot tell that the objects are
gone: when the cluster's API server does not answer within 120 seconds, when it cannot read the namespace or the CRDs,
or when resources are still there 10 minutes into either of its two delete phases (agents, credentials, skills and memory
stores, then vaults and environments). Run it again once the cause is fixed. Not configurable.

It needs Docker, kind, kubectl, Helm (v3 or v4), curl and Go, and `ANTHROPIC_API_KEY` set to a workspace API key; the
script never prints the key or puts it on a command line, and no command it runs inherits it. It always targets the
default API address. It uses only its own kubeconfig, `.cache/demo/kubeconfig`, and context, and touches no other
cluster. Crossplane's image and the kind node image are pinned by digest. It starts no session, so it costs API calls
only; the credential stores a placeholder token for a placeholder URL. [hack/demo.sh](hack/demo.sh) lists everything
it makes.

## Development

`make` lists the targets. `make fmt lint test build` needs only Go; `golangci-lint`, `goimports` and Upjet's docs
scraper are `go tool` dependencies pinned in `go.mod`, and the `crossplane` CLI is pinned in `tools/go.mod`.
`make e2e` runs the end-to-end tests against a fake API in a kind cluster of their own, `provider-cma-e2e`; it needs
`kind`, `kubectl` and a container runtime such as Docker. `make e2e-down` deletes only the `provider-cma-e2e` cluster.
See [CONTRIBUTING.md](CONTRIBUTING.md).

### Regenerating

`make generate` regenerates `config/schema.json` and `config/provider-metadata.yaml` (`hack/schema.sh`), then the API
types, controllers, CRDs and `examples-generated/`. `hack/schema.sh` builds the Terraform provider from the module
`go.mod` resolves and dumps its schema with `terraform`, which must be exactly the version the `Makefile` sets in
`SCHEMA_TERRAFORM_VERSION`; Terraform runs only there, never in the provider. It leaves the hand-written files alone:
the ProviderConfig types in `apis/namespaced/v1beta1/types.go` and the ProviderConfig controller in
`internal/controller/namespaced/providerconfig/`. `make generate-check` fails when the generated paths differ from a
fresh run, or hold files a fresh run does not make; CI runs it.

To move to a newer upstream release `vX.Y.Z`:

1. Tag the fork at upstream's `vX.Y.Z` plus its export package, as `vX.Y.Z-xp.N`.
2. In `go.mod`, require `github.com/anthropics/terraform-provider-anthropic vX.Y.Z` and replace it with the fork's
   `vX.Y.Z-xp.N`; set `TerraformProviderVersion` in `config/provider.go` to `X.Y.Z`.
3. Run `make generate`, then `make fmt lint test` and `make e2e`, and commit the regenerated files with the change.

Upjet and upstream move together, by hand; Renovate asks for approval before proposing either.

## Security and releases

Report vulnerabilities as [SECURITY.md](SECURITY.md) says. [RELEASING.md](RELEASING.md) describes how a release is
built, signed and verified, and how to install by digest.

## License

Apache-2.0. See [LICENSE](LICENSE).
