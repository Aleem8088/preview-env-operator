# preview-env-operator

[![ci](https://github.com/Aleem8088/preview-env-operator/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Aleem8088/preview-env-operator/actions/workflows/ci.yml)

A Kubernetes operator that gives every pull request its own short-lived
preview environment, and cleans it up on its own when the PR is closed or the
TTL runs out.

![How preview-env-operator works: animated data flow](docs/img/how-it-works.svg)

Read the full write-up in [docs/blog.md](docs/blog.md). For sharing, there is
an animated GIF at [docs/img/how-it-works.gif](docs/img/how-it-works.gif).

I built this from scratch in Go with controller-runtime. Everything in the
examples and tests (teams, repositories, images other than nginx) is sample
data.

## The problem

Preview environments are one of those things every platform team ends up
building, and the first version is usually a CI job that runs `kubectl apply`
on PR open and `kubectl delete` on PR close. That works until:

- the delete job does not run (cancelled workflow, force-pushed branch, CI
  outage) and namespaces pile up for months,
- a preview has no quota and one PR eats a node,
- every preview can talk to every other namespace, including production-ish
  ones, because nobody wrote NetworkPolicies,
- the CI credentials can create anything anywhere, because the job needs to
  create namespaces.

I wanted the cluster side of this to be a real API instead: CI says "I want a
preview for PR 42 running this image for 72 hours" and the operator owns
everything else, including the guard rails and the cleanup.

## What it does

You create a `PreviewEnvironment` (cluster scoped):

```yaml
apiVersion: preview.aleem8088.github.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: checkout-pr-42
spec:
  team: payments                # bound to the team role in the namespace
  requestedBy: octocat
  git:
    repository: acme/checkout
    ref: feature/faster-cart
    sha: 3f2c1e9
    pullRequest: 42
  image: ghcr.io/acme/checkout:pr-42-3f2c1e9
  port: 8080
  readinessPath: /healthz
  ttl: 72h                      # 1m .. 168h, enforced by CEL
  tier: small                   # small | medium | large
```

and the operator creates, in a namespace called `preview-checkout-pr-42`:

| Object | Why |
|---|---|
| Namespace | labelled `pod-security.kubernetes.io/enforce: restricted`, annotated with team, repo, ref and sha |
| ResourceQuota | CPU, memory, pod count per tier; `services.loadbalancers` and `services.nodeports` are 0 |
| LimitRange | defaults and a per-container ceiling, so the quota cannot be dodged |
| NetworkPolicy `default-deny` | denies all ingress and egress |
| NetworkPolicies `allow-from-ingress`, `allow-same-namespace`, `allow-dns` | the narrow exceptions |
| RoleBinding | binds `spec.team` (a Group) to the `preview-env-team` ClusterRole, in this namespace only |
| Deployment, Service, Ingress | the app itself, reachable at `<name>.<ingress-domain>` |

Status reports a phase (`Provisioning`, `Ready`, `Failed`, `Terminating`), a
`Ready` condition, the URL once the rollout finishes, and `expiresAt`.
`kubectl get previewenvironments` (short names `pe`, `preview`) prints team,
tier, phase, URL, expiry and age.

When the TTL elapses the operator deletes the `PreviewEnvironment`, its
finalizer deletes the namespace, and the object only goes away once the
namespace is gone.

## Architecture

```mermaid
flowchart LR
    subgraph CI["CI (examples/github-actions)"]
        build[build + push image] --> apply[kubectl apply PreviewEnvironment]
        close[PR closed] --> del[kubectl delete PreviewEnvironment]
    end

    apply --> API[(kube-apiserver)]
    del --> API
    API -- "CEL validation<br/>(TTL cap, tier enum, pinned image, name length)" --> API

    subgraph OP["preview-env-operator (2 replicas, leader election)"]
        R[Reconciler]
        C[(label-filtered cache)]
        M[/metrics/]
    end

    API <-- watch --> C
    C --> R
    R -- "server-side apply<br/>(field owner preview-env-operator)" --> API
    R -- "RequeueAfter = expiresAt - now" --> R
    VAP{{ValidatingAdmissionPolicy<br/>operator may only write in preview-*}} -.-> API

    subgraph NS["namespace preview-&lt;name&gt;"]
        Q[ResourceQuota + LimitRange]
        NP[NetworkPolicies]
        RB[RoleBinding team]
        D[Deployment] --> S[Service] --> I[Ingress]
    end
    API --> NS
```

Reconcile, in order:

1. Add the finalizer if missing.
2. If `now >= creationTimestamp + ttl`: emit an `Expired` event, delete the
   `PreviewEnvironment` (with a UID precondition), count it, stop.
3. Read the namespace straight from the API server. If it is missing, create
   it with a plain create (not apply, so a racing creator makes it fail rather
   than be silently merged into). If it exists and is not controlled by this
   object, mark `Failed/NamespaceConflict` and touch nothing.
4. Server-side apply every namespaced object, guard rails first and the
   workload last.
5. Compute readiness the way `kubectl rollout status` does and update status.
6. Return `RequeueAfter` equal to the time left until expiry. Deployment
   status changes come in as watch events, so nothing polls.

## Quickstart (kind)

You need Docker, kind, kubectl and make (on Windows I used Git Bash).

```bash
git clone https://github.com/Aleem8088/preview-env-operator
cd preview-env-operator

make docker-build                 # builds preview-env-operator:dev
make kind-create kind-load        # kind cluster "preview-env-e2e" + load image
make deploy                       # CRD, RBAC, admission policy, manager

kubectl apply -f config/samples/preview_v1alpha1_previewenvironment.yaml
kubectl get previewenvironments -w          # wait for Ready
kubectl -n preview-checkout-pr-42 get all,networkpolicy,resourcequota,rolebinding

# kind has no ingress controller by default; port-forward to see the app
kubectl -n preview-checkout-pr-42 port-forward svc/app 8080:80
curl -s localhost:8080 | head -n 4

kubectl delete previewenvironment checkout-pr-42   # namespace goes with it
make kind-delete
```

Or run the whole thing the way CI does: `make kind-e2e`.

The default ingress domain is `preview.localtest.me`, which resolves to
127.0.0.1, so with an ingress controller listening locally the status URL
works as is. In a real cluster set the manager flags:

| Flag | Default | Meaning |
|---|---|---|
| `--ingress-domain` | `preview.localtest.me` | previews are served at `<name>.<domain>` |
| `--ingress-class` | (cluster default) | `ingressClassName` on every Ingress |
| `--ingress-namespace` | `ingress-nginx` | namespace allowed in by `allow-from-ingress` |
| `--cluster-issuer` | (off) | cert-manager ClusterIssuer; adds TLS and switches the URL to https |
| `--team-cluster-role` | `preview-env-team` | role bound to `spec.team` (the operator needs `bind` on it) |
| `--allow-public-egress` | `false` | adds egress to 0.0.0.0/0 minus private, CGNAT and link-local ranges |
| `--max-concurrent-reconciles` | `4` | worker count |
| `--leader-elect` | `false` (on in the manifests) | |
| `--metrics-secure` | `true` | HTTPS + TokenReview/SubjectAccessReview on `/metrics` |

## Using it from CI

[`examples/github-actions/preview-environment.yml`](examples/github-actions/preview-environment.yml)
is a workflow for an application repo. On PR push it builds and pushes the
image tagged with the commit SHA, applies the `PreviewEnvironment`, waits for
`Ready` and comments the URL. On PR close it deletes the object. Some details I
cared about:

- The CI identity only needs the `preview-env-requester` ClusterRole: CRUD on
  `previewenvironments`, nothing else. It never gets to create namespaces or
  RoleBindings itself.
- Branch names are attacker-controlled. They go through `env:` and `jq --arg`,
  never into the script text or hand-built YAML.
- Fork PRs get no preview, because they get no secrets. The comment in the
  file explains why switching to `pull_request_target` would be a mistake.
- If the teardown job never runs, the TTL still removes the preview.

## Security model

- **The operator's own RBAC** is generated from `+kubebuilder:rbac` markers
  and lists only the verbs it uses. It cannot read Secrets, cannot exec, and can
  only `bind` the one ClusterRole named `preview-env-team` (via
  `resourceNames`), which is how it creates team RoleBindings without holding
  those permissions itself.
- **RBAC alone is not narrow enough**: to create Deployments in namespaces
  that do not exist yet, the ClusterRole has to allow it everywhere. A
  `ValidatingAdmissionPolicy` in `config/policy` closes that gap: requests from
  the operator's service account are only admitted inside `preview-*`
  namespaces other than its own, and RoleBindings may only reference
  `preview-env-team`. The e2e test checks this by impersonating the operator
  and trying to create a Service in `default`.
- **No adoption of foreign namespaces.** If `preview-<name>` exists and is not
  controlled by this `PreviewEnvironment`, the operator refuses and reports it.
  Without this, naming a preview `env-system` would have dropped a team
  RoleBinding into the operator's own namespace. There is an envtest for it.
- **Workloads** run under the `restricted` Pod Security Standard, with no
  service account token mounted, no service links, and default-deny network
  policy in both directions.
- **The image** is a static binary on `distroless/static-debian13:nonroot`,
  runs as UID 65532 with a read-only root filesystem and all capabilities
  dropped.
- **Metrics** are served over HTTPS and require a token allowed to `GET
  /metrics` (`preview-env-metrics-reader`). HTTP/2 is off by default.

## Metrics

| Metric | Type | Notes |
|---|---|---|
| `preview_env_environments{phase,tier}` | gauge | computed from the cache at scrape time, so it cannot drift; every phase/tier pair is reported, zeros included |
| `preview_env_reconcile_errors_total{step}` | counter | step is `namespace`, `apply`, `status`, `expire`, `finalize`, ... |
| `preview_env_expirations_total` | counter | previews deleted because their TTL ran out |
| `preview_env_time_to_ready_seconds` | histogram | creation to first `Ready` |

plus the standard `controller_runtime_*` and `workqueue_*` metrics.

## How it is tested

All of this runs in [CI](.github/workflows/ci.yml) on every push and PR.

- **Unit tests** (`internal/resources`, `internal/config`, `internal/metrics`,
  rollout logic): every rendered object, owner references, security contexts,
  network policy shape, that the quota leaves room for a rolling-update surge
  pod in every tier, flag validation, and the metrics collector against a fake
  client.
- **envtest** (`internal/controller`, real kube-apiserver and etcd):
  - provisioning creates every object with owner references and server-side
    apply managed fields, status goes `Provisioning` -> `Ready` when the
    Deployment reports a full rollout, events are emitted;
  - spec changes (image, tier, TTL extension) flow through;
  - drift is repaired: a deleted NetworkPolicy comes back, a hand-edited
    Deployment image is reverted;
  - a pre-existing namespace is not adopted and survives deletion of the
    `PreviewEnvironment`;
  - TTL expiry deletes the object, the finalizer holds it in `Terminating`
    until the namespace is gone, and the expirations counter moves;
  - the CRD's CEL and OpenAPI rules: TTL bounds, tier enum, pinned image
    (`nginx` and `nginx:latest` rejected, digests and `host:port/app:v1`
    accepted), name length, immutable team, defaults.

  envtest has no garbage collector or namespace controller, so the tests play
  the namespace controller's part (clearing `spec.finalizers`) where needed.
  The reconciler takes a clock, and the expiry test moves it forward instead of
  sleeping for an hour.
- **kind e2e** ([`hack/e2e.sh`](hack/e2e.sh)): builds the image, installs with
  `kubectl apply -k config/default` (two replicas, leader election, admission
  policy), then: CEL rejects a 200h TTL and an `:latest` image; a preview with
  a 1 minute TTL gets all its objects and becomes `Ready`; it serves HTTP 200
  through its Service; the operator's identity is denied in `default` but
  allowed in the preview namespace; a manually deleted preview takes its
  namespace with it; the TTL preview is deleted and its namespace
  garbage-collected; `/metrics` refuses anonymous requests and, with a token,
  shows the expiration and time-to-ready samples. Diagnostics are uploaded as
  a CI artifact when it fails.
- **Static checks**: golangci-lint (config in `.golangci.yml`), shellcheck,
  `make verify-generated` (CRD, RBAC and deepcopy must match the code).

```bash
make test        # unit + envtest (downloads envtest binaries into ./bin)
make lint
make kind-e2e
```

Go was not installed on the Windows machine I built this on, so locally I ran
everything through the `golang` Docker image, for example:
`docker run --rm -v "$PWD:/src" -w /src golang:1.27 make test`.

## Design decisions and trade-offs

- **Cluster-scoped CRD.** A cluster-scoped owner can own both the namespace
  and the objects inside it, so owner references and the garbage collector are
  a working safety net even if someone strips the finalizer. The cost is that
  you grant `previewenvironments` with a ClusterRole, not per namespace.
- **Finalizer and owner references, both.** Owner references alone would
  delete things eventually, but the `PreviewEnvironment` would vanish while
  the namespace is still terminating, and a re-created preview with the same
  name would collide with it. The finalizer orders it.
- **TTL is counted from creation**, not from the last push. That keeps
  `expiresAt` a pure function of the object, so there is no hidden state. To
  extend a preview, raise `spec.ttl` (still capped at 7 days by CEL).
- **Expiry deletes the custom resource**, like the TTL controller for Jobs.
  The alternative, keeping an `Expired` object around, would block CI from
  re-creating a preview with the same name.
- **CEL instead of a webhook.** The validation I needed (bounds, enum,
  immutability, a regex on the image) fits in CEL, and it removes a
  certificate-managed webhook that would have to be up for anyone to create a
  preview.
- **Server-side apply with `ForceOwnership`.** The operator is the only
  intended writer of these objects, so a hand edit is drift and gets taken
  back. Namespaces are the exception: first creation is a plain create.
- **Label-filtered cache.** The manager only caches objects labelled
  `app.kubernetes.io/managed-by=preview-env-operator`, so memory does not grow
  with the size of the cluster. Because of that, the namespace ownership check
  reads through the API server directly.
- **Default-deny egress.** Most real apps need some egress, but I would rather
  a preview fail closed and have someone turn on `--allow-public-egress` (which
  still blocks private ranges and the metadata endpoint) than have PR code
  reach internal services by default.

## Limitations and what is not done

- Only a single container per preview. No sidecars, databases, seeded data or
  Secrets; `env` is plain name/value on purpose.
- No image is published to a registry. You build it (`make docker-build`) and
  load or push it yourself. There is no Helm chart; Kustomize only.
- `readOnlyRootFilesystem` is not forced on preview containers, because many
  app images write to their filesystem. The `restricted` PSS does not require
  it.
- The admission policy hard-codes the operator's namespace and service account
  name, because CEL cannot look them up. If you rename them, edit
  `config/policy/scope_policy.yaml` too.
- Changing `--team-cluster-role` after previews exist fails for those previews,
  since `roleRef` is immutable. They need to be re-created.
- The e2e test does not install an ingress controller or cert-manager, so the
  Ingress and TLS paths are covered by unit and envtest assertions on the
  rendered objects, not by real traffic through an ingress.
- NetworkPolicy enforcement depends on the CNI. The tests check that the
  policies exist and are shaped correctly, not that packets are dropped.
- I have not run this against a long-lived production cluster. It has been run
  on kind in CI and locally.

## Repo layout

```
api/v1alpha1/            CRD types, CEL rules (markers), generated deepcopy
cmd/main.go              manager: flags, metrics server, leader election, cache
internal/controller/     reconciler, cache options, envtest suite
internal/resources/      pure functions rendering every object as SSA apply configs
internal/metrics/        Prometheus metrics and the scrape-time collector
internal/config/         operator settings and their validation
config/crd/              generated CRD
config/rbac/             generated manager ClusterRole + hand-written roles
config/policy/           ValidatingAdmissionPolicy confining the operator
config/manager/          Deployment (2 replicas), PDB, metrics Service
config/default/          kustomize entry point (kubectl apply -k)
config/samples/          sample PreviewEnvironment
hack/e2e.sh              kind end-to-end test
examples/github-actions/ PR workflow that creates and deletes previews
.github/                 CI and Dependabot
```

## License

MIT, see [LICENSE](LICENSE).
