# Livecheck

The livecheck runs the provider's scenarios against the real Claude Managed Agents API, through a cluster that already
runs the provider and its CRDs. The e2e (`make e2e`) runs the same kinds of scenarios against a fake API in CI; the
livecheck is how a release learns what the fake only guessed. It is owner-run, before a release, and never runs in CI:
`make test` runs only its offline tests.

It is a Go module of its own (`test/livecheck/go.mod`), so its dependencies stay out of the provider's. The official Go
SDK, which the livecheck uses to read and clean up the API's objects, is in both: the provider is built on it through
the Terraform provider, and the provider's tests import it.

## What it costs

API calls only. It starts no session and runs no model, so it spends no tokens. It makes up to 17 objects (4 agents,
1 environment, 4 vaults, 6 vault credentials, 1 skill, 1 memory store), changes a few of them, and reads them on every
poll of the provider and every look of its own (every 2 seconds while it waits). A run takes about 5 to 10 minutes at
the default 15s poll.

## What it does

Every check runs at once, each on resources of its own.

Per kind (`agent`, `environment`, `vault`, `vaultcredential`, `skill`, `memorystore`), in order; a step that fails
skips the rest of its kind:

| Step | What passes |
|------|-------------|
| `create-settle` | The resource becomes Ready and Synced with an external name, after one create, and settles. |
| `change` | One field changed in the spec reaches the API with exactly one update, then it settles. |
| `adopt` | A second resource with the first one's external name becomes Ready and Synced on the same object, never Synced=False, with no create and no update, and settles. A VaultCredential's adoption makes one update: the API never returns its token, so the provider sends the Secret's once. |
| `orphan` | Delete is dropped from the second resource's `managementPolicies`, it is deleted, and the object stays. |
| `delete` | The first resource is deleted and goes; the API archives its agent, or no longer has its other object (404). |

"Settles" means: across three of the provider's polls, no UpdatedExternalResource event about the resource, the same
object in the API (its `updated_at`, an agent's `version`, a skill's `latest_version_id`, `archived_at`), and Synced
never False.

What the fake only guessed:

| Check | What passes, and what it records |
|-------|----------------------------------|
| `agent-mcp-url` | An agent whose MCP server URL comes from a Secret (with the `mcp_toolset` that uses the server) is created, settles and keeps the server. Records whether a GET returns the URL. |
| `agent-mcp-undeclared` | An agent made through the SDK with an MCP server, adopted by a resource that declares no `mcpServers`, is refused with Synced=False naming `mcpServers`, and is not written across a poll. Deleting the refused resource leaves the agent. Records the message. |
| `agent-multiagent` | An agent with `multiagent.multiagent20261001` (`subagents.enabled` and `workflows.enabled`, each with `inlineAgents: "disabled"`) is created, settles across three polls with zero updates, and is archived on delete. Records the returned `multiagent` shape. |
| `credential-auth-types` | A `static_bearer`, an `mcp_oauth` and an `environment_variable` credential are each created, settle and are deleted. Records each `auth` as returned (sensitive values shown as `<set>`), so `injection_location` when the spec leaves it out. For `environment_variable` it also drops `networking` from the spec, which passes only when the provider refuses the change (Synced=False, its message naming `networking`) and writes nothing across a poll; an update, no refusal or a loop fails, and is recorded with the networking the API then holds. It also creates one without `networking` and records what that does. Every credential the run makes in its vault has an MCP server URL, or an environment variable name, of its own. |
| `deletion-protection` | A vault with `deletionProtection: true` is refused on delete with Synced=False and keeps its finalizer and its object across a poll; with Delete dropped from its `managementPolicies` the resource goes and the object stays. Records the message. |
| `forced-replacement` | Moving a credential to another vault is refused with Synced=False; across a poll the credential is not written, stays in its vault, and none is made in the other vault. Records the message, and what deleting the refused resource does to the credential. |
| `no-secret-leaks` | The API key and the run's made-up credential values appear in no managed resource, ProviderConfig or event in the namespace, nor in the run's ClusterProviderConfig when it has one, nor in the provider's log when the run has one. |

What a run against the real API on 2026-12-05 established, with the `anthropic-beta: managed-agents-2026-04-01` header
that the Go SDK this module pins (v2.17.0) sends for agents, vaults and credentials:

- An `environment_variable` credential needs `networking`: the API refuses a create without it, and keeps the
  credential's networking when an update sends none. The provider now refuses such a credential itself, before any
  call, and the fake API refuses the create too.
- A vault holds one credential per MCP server URL: the API refuses a second credential in the same vault for a URL one
  already holds (409 Conflict). The fake API refuses it the same way.
- An agent's MCP server URL is returned by a GET of the agent.

It also records the key's credential scope: its kind by prefix (a workspace API key, `sk-ant-api`; an Admin API key,
`sk-ant-admin`; an OAuth access token, `sk-ant-oat`; else another `sk-ant-` kind, or a prefix not recognised, with no
part of the key shown and workspace or admin not determined), whether the
API's answers carried `anthropic-organization-id` or `anthropic-workspace-id` (present or not; values are never
shown), and how many of its own calls the API answered 401 or 403.

The livecheck cannot count the API's requests, as the e2e counts the fake's. It counts the provider's writes from its
Kubernetes events (Crossplane records one UpdatedExternalResource per update and one CreatedExternalResource per create),
sees the API's writes by reading the object before and after through the official Go SDK, and counts the provider's
polls in its log (`LIVECHECK_PROVIDER_LOG`). Without the log it waits three and a half poll intervals and cannot prove
the provider polled in that time; the run says so.

## What it creates, and how it cleans up

Every name starts with the run's prefix, `livecheck-<8 hex digits>`, printed first: the namespace, every managed
resource in it, the ClusterProviderConfig when the run makes one, and every object in the API (agent and environment names, vault, credential and skill display names, memory store
names).

In the cluster: a namespace named after the prefix (labelled `livecheck.agentkourier.dev/run`), a Secret holding the API
key as the provider reads its credentials, a Secret of made-up credential values and MCP URLs (random per run, not
credentials for anything, never printed), the provider config every resource names, and the managed resources. The key
goes to the cluster in that Secret's body and nowhere else: it is never printed and never in an argument list.

Against the real API the provider config is a namespaced ProviderConfig in the run's namespace. With a base URL (`--fake`
or `LIVECHECK_BASE_URL`) it is a ClusterProviderConfig named after the prefix and labelled
`livecheck.agentkourier.dev/run` with it, reading the Secret in the run's namespace: the provider accepts `base_url`
only from a ClusterProviderConfig. Before it makes anything, such a run checks that it may list ClusterProviderConfigs
and create its own, by a server-side dry run that makes nothing; a ClusterProviderConfig of its name that is already
there fails that check. The run never changes or deletes a ClusterProviderConfig it did not make.

On exit, after a failure, a check's panic or Ctrl-C too, it:

1. if the run made its namespace, deletes every managed resource, ProviderConfigUsage and ProviderConfig in it, strips
   the finalizers that hold them, deletes the namespace, and waits up to 2 minutes for it to go. A namespace of the
   run's name that was already there is not the run's: the setup fails on it, and the cleanup leaves it and what is in
   it alone;
2. if the run made its ClusterProviderConfig, and it still carries the run's label, deletes it and strips the
   finalizers that hold it, even when step 1 failed or ran out of time;
3. then, even when step 1 or 2 failed or ran out of time, lists every kind in the API, archived objects included, and
   archives each live agent, and deletes each environment, vault (each credential in it first), skill and memory store,
   whose name starts with the prefix and a hyphen. That catches objects the provider made and never recorded as well
   as those a failed check left.

Step 1 has 3 minutes, step 2 has 1 and step 3 has 5 of its own; each request to the cluster has 30 seconds. It prints what it
removed, and anything it could not remove with the prefix to find it by. The API has no agent delete, so the run's
agents stay in the workspace, archived. A create already in flight when the cleanup began can land after the sweep;
look for the prefix if a run was interrupted.

## How to run it

It needs a cluster where the provider runs with a short poll and its CRDs are installed, and two variables, from the
environment or from `.env` (see below; the environment wins):

| Variable | |
|----------|-|
| `ANTHROPIC_API_KEY` | The workspace's API key. Required. |
| `LIVECHECK_CLUSTER_CONTEXT` | The kubeconfig context of the cluster. Required. Read from `KUBECONFIG`, else `~/.kube/config`; the current context is not changed. |
| `LIVECHECK_POLL` | The provider's `--poll`: settling waits three of them. Default `15s`; from `1s` to `5m`. |
| `LIVECHECK_PROVIDER_LOG` | A file the provider's `--debug` output is appended to: proves the polls, and is scanned for secrets. Optional, and worth setting. |
| `LIVECHECK_MODEL` | The agents' model. Default `claude-haiku-4-5`. |
| `LIVECHECK_ONLY` | Comma-separated kinds or check names to run (a kind runs its own checks too). Default: all. |
| `LIVECHECK_BASE_URL` | Another API endpoint (an `http` or `https` URL), for the provider and the livecheck both. Optional; the run's first line then names its host instead of the real API, and the resources name a ClusterProviderConfig the run makes. |

It refuses to start, before any call, unless the two required variables are set (an empty value counts as unset) and
`.env` parses, and exits 2. Of the SDK's own
variables it reads none: `ANTHROPIC_BASE_URL`, `ANTHROPIC_AUTH_TOKEN` and the like are ignored, so a stray one in the
shell cannot send the key elsewhere.

What it prints, a panic's trace included, goes through a filter that replaces with `[redacted]` the API key, the
run's made-up values, the base64 of each and of the credentials JSON (as a Secret's data shows them), the workspace or
organization ID an API error's header label names, and any `wrkspc_` ID.

### The provider on the host, against the e2e's kind cluster

```sh
make e2e-cluster                         # kind cluster provider-cma-e2e
export KUBECONFIG=$PWD/.cache/e2e/kubeconfig
kubectl apply --server-side -f package/crds
kubectl wait --for condition=Established --timeout 60s -f package/crds
make build
mkdir -p .cache/livecheck
bin/provider --poll=15s --debug --no-leader-election --certs-dir= --metrics-bind-address=0 >.cache/livecheck/provider.log 2>&1 &

LIVECHECK_CLUSTER_CONTEXT=kind-provider-cma-e2e LIVECHECK_PROVIDER_LOG=$PWD/.cache/livecheck/provider.log make livecheck
```

The provider takes its credentials from the provider config the livecheck makes; it needs no API key in its own
environment. It always sends the credentials' `base_url`, or the API's default address when they have none, so an
`ANTHROPIC_BASE_URL` exported in the shell that starts it does not move its requests. Stop it afterwards (`kill %1`), and `make e2e-down` deletes the cluster. Don't run the e2e on the same
cluster at the same time: it runs a provider of its own.

### A cluster where the provider package is installed

For example the kind demo. Give the provider a short poll with a DeploymentRuntimeConfig, and keep its log in a file:

```yaml
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: livecheck
spec:
  deploymentTemplate:
    spec:
      selector: {}
      template:
        spec:
          containers:
            - name: package-runtime
              args: ["--poll=15s", "--debug"]
```

```sh
kubectl patch provider.pkg.crossplane.io <the Provider's name> --type merge \
  -p '{"spec":{"runtimeConfigRef":{"name":"livecheck"}}}'
kubectl -n crossplane-system logs -f deploy/<the provider's deployment> >provider.log &
LIVECHECK_CLUSTER_CONTEXT=<context> LIVECHECK_PROVIDER_LOG=$PWD/provider.log make livecheck
```

Set `runtimeConfigRef` back afterwards: the package's default poll is 5 minutes.

### The key from .env

`make livecheck` builds the livecheck into `.cache/livecheck/` and runs it from the root of the checkout. The livecheck
reads `.env` there itself, when there is one (`--env-file` names another; `--env-file=` reads none), so a key kept
there reaches it without being typed or printed. `.env` and `.env.*` are gitignored.

`.env` fills only what the environment leaves unset: a variable exported in the environment, even as an empty value,
wins over `.env`. So `LIVECHECK_CLUSTER_CONTEXT=kind-provider-cma-e2e make livecheck` runs against that context
whatever `.env` says. The key follows the same rule, and that is a risk: an `ANTHROPIC_API_KEY` exported for every
shell (a production key in a profile, say) wins over the test workspace's key in `.env`, and the run creates and
deletes objects with it. The run's first line says where the key came from, `key from the environment` or
`key from .env`, and never shows any of it. With a key from the environment the run then waits 5 seconds, saying so,
before it makes anything: Ctrl-C then stops it with nothing made. If it is not the key you meant, `unset
ANTHROPIC_API_KEY` and run again. A key exported empty also wins: the run refuses to start and says the key is set but
empty in the environment, which wins over `.env`.

The livecheck parses `.env` itself and runs or expands nothing in it. Each line is blank, a comment (starting with
`#`), or `NAME=value`, optionally after `export `; a UTF-8 byte order mark at the start of the file is ignored. A value is taken as written: unquoted with no blank or quote in it,
or wholly in matching single or double quotes (removed). A name set twice takes its last value. Any other line stops
the run before it makes anything, exit code 2, with the line's number and none of its text.

A relative path in `.env` or on the command line (`KUBECONFIG`, `LIVECHECK_PROVIDER_LOG`) is taken from the root of
the checkout.

### Against the fake API

`make livecheck LIVECHECK_FLAGS=--fake` serves `test/fakeapi` on 127.0.0.1 and points the run's ClusterProviderConfig
at it: the same flow, no API key, no API call. Only a provider on the host can reach it, so use the first setup above:

```sh
LIVECHECK_CLUSTER_CONTEXT=kind-provider-cma-e2e LIVECHECK_PROVIDER_LOG=.cache/livecheck/provider.log \
  make livecheck LIVECHECK_FLAGS=--fake
```

What it observes is then the fake's guesses, not the API's.

## What the results mean

Each check prints one line as it ends, and the run ends with a summary and what it observed:

- `pass`: the check held.
- `fail`: it did not, or could not finish (a timeout, a refusal it did not expect, a missing CRD); the line says why.
- `loop`: the resource did not settle: the provider wrote it again within three polls. An endless update against the real
  API is the defect the livecheck exists to find; it usually needs a late-initialization fix in the provider's config.
- `skip`: an earlier step of the same kind failed, so this one did not run.

The livecheck's exit code is 0 when every check passed, 1 when one failed or looped or the run could not finish (the
cleanup's errors included), and 2 when it refused to start. `make` shows it as `Error 1` or `Error 2`, and itself exits
2 on either; script against the binary, `.cache/livecheck/livecheck`, to tell them apart.

The "Observed" list is what the run saw of the real API: the shapes the fake guessed (a credential's `auth` as returned,
`injection_location`, `networking`, whether an MCP server's URL is returned), the refusals' messages, an agent's version
after one change, and the key's scope. Record them with the release that was checked.

## Limits

| Limit | Value | Past it |
|-------|-------|---------|
| A kind's steps, or one check | 25 minutes | Its context is cancelled and the step fails. |
| Ready and Synced after a create | 3 minutes | The step fails. |
| Synced=False after a change or a delete that should be refused | 2 minutes | The step fails. |
| A deleted resource to go | 3 minutes | The step fails. |
| Settling | 3.5 poll intervals; with a provider log, until it shows 3 polls, at most 2 poll intervals more | Too few polls in the log fails the step. |
| Cleanup of the cluster | 3 minutes; 2 of them for the namespace to go | The API is swept anyway; what is left is reported. |
| Cleanup of the run's ClusterProviderConfig | 1 minute, after the namespace's | The API is swept anyway; what is left is reported. |
| Cleanup of the API | 5 minutes, after the cluster's | What is left is reported with the prefix to find it by. |
| One request to the cluster | 30 seconds | The request fails, and with it the step or that part of the cleanup. |
| `LIVECHECK_POLL` | 1s to 5m | It refuses to start. |
| The wait before a run with a key from the environment makes anything | 5 seconds | The run goes on; Ctrl-C in the wait stops it with nothing made, exit code 1. |
