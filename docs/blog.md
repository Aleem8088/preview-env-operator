# One namespace per pull request, and nobody has to remember to delete it

A Kubernetes operator that turns "give PR 42 a preview for 72 hours" into a
fenced namespace, a URL on the PR, and a cleanup that happens even when CI
forgets.

![How preview-env-operator works](img/how-it-works.svg)

*The animated diagram is an SVG. There is also a [GIF](img/how-it-works.gif)
and a [PNG](img/how-it-works.png) for places that do not play SVG animation.*

I built this from scratch in Go with controller-runtime. Everything in the
examples and tests (teams, repositories, the `checkout-pr-42` preview, images
other than nginx) is sample data.

## In one minute

- CI creates one cluster-scoped custom resource, a `PreviewEnvironment`. It
  says which image to run, for which team, and for how long (`ttl`, 1m to
  168h).
- CEL rules in the CRD reject bad specs at the API server: a TTL over 7 days,
  an image tagged `:latest` or not pinned at all, a name too long for the
  namespace. No webhook is involved.
- The operator creates a namespace `preview-<name>` and server-side applies
  the guard rails first (ResourceQuota, LimitRange, default-deny
  NetworkPolicies, a team RoleBinding), then the Deployment, Service and
  Ingress.
- When the rollout finishes the status goes to `Ready` with a URL, and the
  example GitHub Actions workflow comments that URL on the PR.
- The reconcile returns `RequeueAfter` equal to the time left. At expiry the
  operator deletes the custom resource and its finalizer deletes the
  namespace. If the PR-close job never runs, the TTL still cleans up.

## The problem

Most platform teams end up building preview environments, and the first
version is usually a CI job that runs `kubectl apply` when a PR opens and
`kubectl delete` when it closes. That holds up until something goes wrong:

- The delete job does not run. The workflow is cancelled, someone force-pushes,
  or CI is down when the PR is merged. The namespace stays, and after a few
  months there are dozens of them, each with a Deployment requesting CPU.
- The preview has no quota, so one PR with a memory leak takes a node.
- Nobody wrote NetworkPolicies, so code from an unreviewed branch can talk to
  every other namespace in the cluster.
- The CI credentials need to create namespaces and RoleBindings, so in
  practice they can create anything anywhere.

Here is a concrete case. A developer opens PR 42 on `acme/checkout` (sample
data) on a Friday. The pipeline deploys it. On Monday the PR gets merged from
the GitHub mobile app while the CI runners are being upgraded, and the
teardown job never fires. With the CI-script approach, `preview-checkout-pr-42`
keeps running until someone notices it in a cost report.

I wanted the cluster side of this to be a real API instead. CI says "I want a
preview for PR 42 running this image for 72 hours", and the operator owns
everything else: the namespace, the guard rails, the status, and the cleanup.

## How it works, step by step

The numbers match the diagram.

### 1. Push

A developer pushes to a pull request. The example workflow in
`examples/github-actions/preview-environment.yml` runs on `pull_request`
(`opened`, `synchronize`, `reopened`, `closed`). It builds the app image and
pushes it to GHCR, tagged `pr-<number>-<first 12 characters of the sha>`.
Fork PRs get no preview, on purpose: they get no secrets, and the file
explains why switching to `pull_request_target` would run untrusted code with
cluster credentials.

### 2. Apply CR

The workflow builds the `PreviewEnvironment` with `jq --arg` (branch names
are attacker-controlled, so they never go into script text or hand-built
YAML) and runs `kubectl apply --server-side --field-manager=github-actions`.
The CI identity only holds the `preview-env-requester` ClusterRole: CRUD on
`previewenvironments` and nothing else.

At the API server, the CRD's CEL rules run. A 200h TTL fails with `ttl must
be at most 168h (7 days)`, an `nginx:latest` image fails with `image must be
pinned to a digest or to a tag other than latest`, and nothing is created.
That is the orange branch in the diagram.

### 3. Watch

The operator runs as two replicas with leader election. The leader's
informer sees the new object and queues a reconcile. Its cache is filtered
to objects labelled `app.kubernetes.io/managed-by=preview-env-operator`, so
it does not hold every Deployment in the cluster in memory.

### 4. Fence the namespace

The reconcile adds the finalizer, checks the TTL, then reads
`preview-<name>` straight from the API server. If it does not exist, the
operator creates it with a plain create, labelled
`pod-security.kubernetes.io/enforce: restricted`. If it exists and is not
controlled by this `PreviewEnvironment`, the operator marks it
`Failed/NamespaceConflict` and does not touch it.

Then it server-side applies the guard rails: a ResourceQuota sized by tier
(with `services.loadbalancers` and `services.nodeports` at 0), a LimitRange,
the `default-deny` NetworkPolicy plus the narrow `allow-same-namespace`,
`allow-dns` and `allow-from-ingress` exceptions, and a RoleBinding that gives
the team's Group the `preview-env-team` ClusterRole in this namespace only.

### 5. Deploy

Only after the guard rails exist does it apply the workload: a Deployment
running the PR image under the `restricted` Pod Security Standard (non-root,
no privilege escalation, all capabilities dropped, no service account token),
a ClusterIP Service on port 80, and an Ingress for `<name>.<ingress-domain>`.

### 6. Ready + URL

Deployment status changes come back as watch events. The operator decides
readiness the way `kubectl rollout status` does: the latest spec has been
observed, every replica is updated and available, and no old replicas are
left. Then it patches status to phase `Ready`, sets the `Ready` condition,
writes `status.url`, records an event, and observes the time to first ready
in a histogram.

### 7. Wait Ready

Back in the workflow, `kubectl wait previewenvironment/$name
--for=condition=Ready --timeout=300s` returns, and the job reads
`.status.url`.

### 8. Comment URL

`gh pr comment --edit-last --create-if-none` posts `Preview for <sha>: <url>`
on the PR, so repeated pushes update one comment instead of adding a new one
each time.

### 9. TTL fires

`expiresAt` is `creationTimestamp + ttl`. Every successful reconcile returns
`RequeueAfter` set to the time left, so the operator wakes up once, at expiry,
instead of polling. Then it deletes the `PreviewEnvironment` with a UID and
resourceVersion precondition, emits an `Expired` event and counts it in
`preview_env_expirations_total`.

### 10. Clean up

Because the object has a finalizer, the delete only sets a
`deletionTimestamp`. The operator sets phase `Terminating`, deletes the
namespace, and removes the finalizer only once the namespace is gone. A new
preview with the same name can never collide with a namespace that is still
terminating. When the PR closes normally, the teardown job runs
`kubectl delete previewenvironment` and the same finalizer path runs.

## Under the hood

### Validation lives in the CRD, not in a webhook

All the input checks I needed were bounds, an enum, immutability and a regex,
and CEL can express all of them. From `api/v1alpha1/previewenvironment_types.go`:

```go
	// +kubebuilder:validation:XValidation:rule="self.contains('@sha256:') || (self.matches(':[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$') && !self.endsWith(':latest'))",message="image must be pinned to a digest or to a tag other than latest"
	Image string `json:"image"`
...
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="ttl must be at least 1m"
	// +kubebuilder:validation:XValidation:rule="duration(self) <= duration('168h')",message="ttl must be at most 168h (7 days)"
	// +optional
	TTL *metav1.Duration `json:"ttl,omitempty"`
```

There is also a rule on the object itself, `self.metadata.name.size() <= 55`,
so that `preview-` plus the name always fits in a 63-character namespace name.

The trade-off: a validating webhook could do more (look things up, check the
registry), but it is a certificate-managed service that has to be up for
anyone to create a preview. With CEL there is nothing extra to run, and
`kubectl apply` gets the error message directly.

### Guard rails first, workload last, all with server-side apply

`internal/resources` renders every object as a pure function of the
`PreviewEnvironment` and the operator config. The order is on purpose. From
`internal/resources/objects.go`:

```go
// NamespacedObjects renders everything that lives inside the namespace, in
// the order it should be applied: guard rails first, workload last, so the
// workload is never briefly running without quota or network policy.
func NamespacedObjects(pe *previewv1alpha1.PreviewEnvironment, cfg config.Config) []Object {
	objs := []Object{
		{"ResourceQuota", QuotaName, ResourceQuota(pe)},
		{"LimitRange", LimitRangeName, LimitRange(pe)},
		{"NetworkPolicy", DefaultDenyPolicyName, DefaultDenyPolicy(pe)},
...
```

The controller applies each one with `client.FieldOwner(resources.FieldOwner),
client.ForceOwnership`. The operator is the only intended writer, so a hand
edit counts as drift and gets reverted on the next reconcile. The envtest
suite checks that: a deleted NetworkPolicy comes back and a hand-edited
Deployment image is reverted.

The namespace is the exception. It is created with a plain create, not an
apply:

```go
		// Create, not apply: a plain create fails if someone else creates
		// the namespace in the meantime, where an apply would silently
		// merge into it.
```

That, plus the ownership check before it, is what stops a preview named
`env-system` from dropping a team RoleBinding into some other namespace. RBAC
on its own cannot be that narrow, because the operator has to create objects
in namespaces that do not exist yet. So `config/policy/scope_policy.yaml` adds
a ValidatingAdmissionPolicy that only admits the operator's service account
inside `preview-*` namespaces, and only lets it bind `preview-env-team`:

```yaml
  validations:
    - expression: >-
        variables.targetNamespace.startsWith("preview-") &&
        variables.targetNamespace != "preview-env-system"
```

### A timer instead of a poller

The controller does not scan for expired previews. Each reconcile ends with
this, in `internal/controller/previewenvironment_controller.go`:

```go
	// Wake up exactly when the TTL elapses instead of polling. Deployment
	// status changes arrive as watch events, so nothing else needs a timer.
	log.V(1).Info("reconciled", "phase", pe.Status.Phase, "requeueAfter", untilExpiry)
	return ctrl.Result{RequeueAfter: untilExpiry}, nil
```

TTL is counted from creation, not from the last push. That keeps `expiresAt`
a pure function of the object, so there is no hidden state to lose when the
leader changes. To extend a preview you raise `spec.ttl`, still capped at 7
days by CEL.

I also chose to delete the custom resource at expiry, like the TTL controller
for Jobs, rather than leave an `Expired` object behind. A leftover object
would block CI from re-creating a preview with the same name.

### Finalizer and owner references, both

The `PreviewEnvironment` is cluster scoped, so it can be the controller owner
of both the namespace and everything inside it. If someone strips the
finalizer, the garbage collector still removes everything. The finalizer is
there for ordering:

```go
	// Finalizer makes sure the namespace is gone before the
	// PreviewEnvironment disappears, so a new preview with the same name
	// never collides with a namespace that is still terminating.
	Finalizer = "preview.aleem8088.github.io/cleanup"
```

The cost of a cluster-scoped CRD is that you grant `previewenvironments` with
a ClusterRole, not per namespace.

## How I tested it

Everything below runs in CI (`.github/workflows/ci.yml`) on every push and
PR, in three jobs: `lint`, `unit + envtest`, and `kind e2e` (which runs only
when the first two pass).

I re-ran `make test` for this post inside the `golang:1.27` Docker image,
because Go is not installed on the Windows machine I built this on. With `-v`
it reported **27 top-level tests and 28 subtests, all passing**:

| Package | Kind | Top-level tests | Statement coverage |
|---|---|---|---|
| `internal/resources` | unit | 11 | 100.0% |
| `internal/config` | unit | 3 (7 subtests) | 100.0% |
| `internal/metrics` | unit, fake client | 3 | 100.0% |
| `internal/controller` | envtest (real kube-apiserver + etcd) and unit | 10 (21 subtests) | 71.8% |

Total statement coverage across all packages, including `cmd` and the API
types, is 58.6%.

The envtest tests cover provisioning (every object, owner references, managed
fields, `Provisioning` to `Ready`), spec changes, drift repair, refusing to
adopt a foreign namespace, TTL expiry with the finalizer holding the object in
`Terminating`, and the CRD rules (`TestCRDValidation` alone has 15 cases).
envtest has no garbage collector or namespace controller, so the tests play
the namespace controller's part where needed.

For the expiry test I did not want to sleep for an hour. The reconciler takes
a clock, and the test uses one with an adjustable offset
(`internal/controller/suite_test.go`):

```go
// offsetClock is real time plus an adjustable offset, so tests can jump past
// a TTL without the clock otherwise standing still.
type offsetClock struct {
```

and then calls `testClock.Set(2 * time.Hour)` to jump past a one-hour TTL.

The kind e2e (`hack/e2e.sh`) builds the image, installs with
`kubectl apply -k config/default` (two replicas, leader election, the
admission policy) and checks the whole lifecycle against a real cluster:
CEL rejects a 200h TTL and an `nginx:latest` image; a preview with a 1 minute
TTL gets all ten objects and becomes `Ready`; it returns HTTP 200 through its
Service; the operator's identity is denied in `default` but allowed in the
preview namespace; a manually deleted preview takes its namespace with it;
the TTL preview is deleted and its namespace garbage-collected; and
`/metrics` refuses anonymous requests and, with a token, shows the expiration
and time-to-ready samples. The last green run on `main` before this post took
about 4 minutes end to end.

Static checks: golangci-lint, shellcheck on `hack/*.sh`, rendering both
kustomizations, and `make verify-generated`, which fails if the CRD, RBAC or
deepcopy code does not match the Go source.

## What broke along the way

These all come from the CI history and commit messages.

- **An expiry counted twice.** The first CI run failed `TestTTLExpiryDeletesEverything`
  with `expirations metric 2, want 1`. A second reconcile working from a stale
  cache copy, one that did not show the `deletionTimestamp` yet, deleted the
  already-terminating object again and counted it again. The fix (commit
  `ab8b72a`) deletes with a resourceVersion precondition, so the stale
  attempt gets a Conflict instead.
- **Lint findings.** The same first run failed golangci-lint: errorlint
  (`%v` instead of `%w`), gocritic, revive on exported constants without
  comments, and staticcheck flagging controller-runtime's deprecated
  `scheme.Builder` in the API package. I switched to apimachinery's
  SchemeBuilder.
- **Shellcheck SC2015.** The next run failed on `A && B || C` in the e2e
  cleanup, which is not an if/else. Fixed in `b1a3dba`.
- **A gauge that disappeared.** The first full e2e run failed with
  `ASSERTION FAILED: environments gauge missing`. After cleanup there were no
  previews, so `preview_env_environments` had no series at all, which reads
  as "unknown" to alerts and graphs, not "zero". Commit `5516482` makes the
  collector report every phase/tier pair, zeros included. The same commit
  makes an expiry delete that hits a Conflict requeue after one second,
  because the newer version may differ only in status, and the predicates
  filter those events out.

## Limitations and what I would do next

From the README, stated plainly:

- One container per preview. No sidecars, databases, seeded data or Secrets;
  `env` is plain name/value on purpose.
- No published image and no Helm chart. You build the image yourself and
  install with Kustomize.
- `readOnlyRootFilesystem` is not forced on preview containers, because many
  app images write to their filesystem.
- The admission policy hard-codes the operator's namespace and service
  account name, because CEL cannot look them up.
- Changing `--team-cluster-role` after previews exist breaks those previews,
  since `roleRef` is immutable. They have to be re-created.
- The e2e test does not install an ingress controller or cert-manager, so the
  Ingress and TLS paths are covered by assertions on the rendered objects,
  not by real traffic.
- NetworkPolicy enforcement depends on the CNI. The tests check that the
  policies exist and have the right shape, not that packets are dropped.
- I have not run this on a long-lived production cluster, only on kind in CI
  and locally.

What I would do next follows from that list: an e2e job with an ingress
controller and a policy-enforcing CNI so traffic and denials are tested for
real, a way to inject Secrets that does not hand them to untrusted PR code,
and a published image.

## Try it yourself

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

## Glossary

- **Operator**: a program running in the cluster that watches a custom
  resource and keeps the real world matching what it describes.
- **CRD (CustomResourceDefinition)**: how you add a new object type, here
  `PreviewEnvironment`, to the Kubernetes API.
- **CEL (Common Expression Language)**: a small expression language the API
  server evaluates to validate objects, with no webhook to run.
- **Reconcile**: one pass of the controller loop. Read the desired state,
  compare it with what exists, fix the difference, report status.
- **Server-side apply (SSA)**: the API server merges your desired fields and
  records which "field manager" owns each one. `ForceOwnership` takes fields
  back from anyone else who changed them.
- **Finalizer**: a marker on an object that stops it from being deleted until
  a controller has finished its cleanup and removed the marker.
- **Owner reference**: a link from a child object to its parent, so the
  garbage collector deletes the child when the parent goes.
- **RequeueAfter**: the controller-runtime way of saying "reconcile this
  object again after this long", used here as the TTL timer.
- **ValidatingAdmissionPolicy**: a built-in admission check written in CEL,
  used here to stop the operator's own identity from writing outside
  `preview-*` namespaces.
- **envtest**: a test harness that starts a real kube-apiserver and etcd
  without kubelets or controllers, so you can test a reconciler against the
  real API.
