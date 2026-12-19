#!/usr/bin/env bash
# End-to-end test against a real cluster (kind in CI). Expects the operator to
# be installed already (`make deploy`). Exercises the whole lifecycle:
# provision -> ready -> serve traffic -> CEL rejection -> admission policy ->
# metrics -> manual delete -> TTL expiry and garbage collection.
set -euo pipefail

OPERATOR_NS=preview-env-system
OPERATOR_SA=preview-env-controller-manager
LEASE=preview-env-operator.preview.aleem8088.github.io
# Small, non-root web server; pinned by digest as the CRD requires.
APP_IMAGE="nginxinc/nginx-unprivileged:1.29-alpine@sha256:0c79d56aee561a1d81c63f00eee5fb5fe29279560cdc55e91425133104c7fbe6"
ARTIFACTS=${ARTIFACTS:-e2e-artifacts}
mkdir -p "$ARTIFACTS"

PIDS=()
cleanup() {
  local pid
  for pid in "${PIDS[@]:-}"; do
    if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; fi
  done
}
dump() {
  echo "::group::diagnostics"
  kubectl get previewenvironments -o yaml >"$ARTIFACTS/previewenvironments.yaml" 2>&1 || true
  kubectl get ns -o wide >"$ARTIFACTS/namespaces.txt" 2>&1 || true
  kubectl get events -A --sort-by=.lastTimestamp >"$ARTIFACTS/events.txt" 2>&1 || true
  kubectl -n "$OPERATOR_NS" logs -l control-plane=controller-manager --tail=-1 --prefix >"$ARTIFACTS/operator.log" 2>&1 || true
  kubectl get all,resourcequota,limitrange,networkpolicy,rolebinding,ingress -A -l app.kubernetes.io/managed-by=preview-env-operator \
    >"$ARTIFACTS/managed-objects.txt" 2>&1 || true
  tail -n 50 "$ARTIFACTS/operator.log" || true
  echo "::endgroup::"
}
trap cleanup EXIT
trap 'echo "FAILED at line $LINENO"; dump' ERR

step() { echo; echo "==> $*"; }
fail() { echo "ASSERTION FAILED: $*" >&2; dump; exit 1; }

# wait_for <seconds> <description> <command...>
wait_for() {
  local timeout=$1 what=$2; shift 2
  local deadline=$((SECONDS + timeout))
  until "$@" >/dev/null 2>&1; do
    if ((SECONDS > deadline)); then fail "timed out after ${timeout}s waiting for: $what"; fi
    sleep 2
  done
  echo "    ok: $what"
}

apply_pe() { # name ttl [image]
  cat <<EOF | kubectl apply -f -
apiVersion: preview.aleem8088.github.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: $1
spec:
  team: e2e-team
  requestedBy: e2e
  git:
    repository: example/e2e
    ref: e2e-branch
    sha: abc1234
    pullRequest: 1
  image: ${3:-$APP_IMAGE}
  port: 8080
  readinessPath: /
  ttl: $2
  tier: small
EOF
}

step "operator is running"
kubectl -n "$OPERATOR_NS" rollout status deploy/preview-env-controller-manager --timeout=120s
wait_for 60 "leader elected" bash -c "kubectl -n $OPERATOR_NS get lease $LEASE -o jsonpath='{.spec.holderIdentity}' | grep -q ."

step "CEL validation rejects bad specs"
out=$(apply_pe e2e-bad-ttl 200h 2>&1 || true)
grep -q "ttl must be at most 168h" <<<"$out" || fail "200h TTL was not rejected: $out"
out=$(apply_pe e2e-bad-image 1h nginx:latest 2>&1 || true)
grep -q "image must be pinned" <<<"$out" || fail "unpinned image was not rejected: $out"
kubectl get previewenvironment e2e-bad-ttl e2e-bad-image >/dev/null 2>&1 && fail "rejected objects exist"
echo "    ok: rejections observed"

step "create a PreviewEnvironment with a 1 minute TTL"
apply_pe e2e-pr-1 1m
NS=preview-e2e-pr-1
wait_for 60 "namespace $NS" kubectl get ns "$NS"

step "all resources exist in $NS"
for r in resourcequota/preview-quota limitrange/preview-limits \
         networkpolicy/default-deny networkpolicy/allow-from-ingress networkpolicy/allow-same-namespace networkpolicy/allow-dns \
         rolebinding/preview-team deployment/app service/app ingress/app; do
  wait_for 30 "$r" kubectl -n "$NS" get "$r"
done
[[ "$(kubectl get ns "$NS" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}')" == restricted ]] \
  || fail "namespace is not enforcing the restricted pod security standard"
[[ "$(kubectl -n "$NS" get rolebinding preview-team -o jsonpath='{.subjects[0].name}')" == e2e-team ]] \
  || fail "rolebinding subject is not the team"
[[ "$(kubectl get ns "$NS" -o jsonpath='{.metadata.ownerReferences[0].kind}')" == PreviewEnvironment ]] \
  || fail "namespace has no owner reference"

step "preview becomes Ready and serves traffic"
kubectl wait previewenvironment/e2e-pr-1 --for=condition=Ready --timeout=150s
url=$(kubectl get previewenvironment e2e-pr-1 -o jsonpath='{.status.url}')
[[ "$url" == "http://e2e-pr-1.preview.localtest.me" ]] || fail "unexpected status.url: $url"
kubectl -n "$NS" port-forward svc/app 18080:80 >"$ARTIFACTS/port-forward-app.log" 2>&1 &
PIDS+=($!)
wait_for 30 "HTTP 200 from the preview" bash -c "curl -fsS -o /dev/null http://127.0.0.1:18080/"

step "admission policy confines the operator's service account to preview namespaces"
out=$(kubectl --as="system:serviceaccount:$OPERATOR_NS:$OPERATOR_SA" -n default create service clusterip vap-probe --tcp=80:80 2>&1 || true)
grep -q "may only write inside preview-\* namespaces" <<<"$out" || fail "operator identity was not confined: $out"
kubectl --as="system:serviceaccount:$OPERATOR_NS:$OPERATOR_SA" -n "$NS" create service clusterip vap-probe --tcp=80:80 --dry-run=server -o name \
  || fail "operator identity was denied inside its own preview namespace"

step "manual delete removes the namespace (finalizer path)"
apply_pe e2e-pr-2 1h
wait_for 60 "namespace preview-e2e-pr-2" kubectl get ns preview-e2e-pr-2
kubectl delete previewenvironment e2e-pr-2 --wait=true --timeout=120s
kubectl get ns preview-e2e-pr-2 >/dev/null 2>&1 && fail "namespace preview-e2e-pr-2 still exists after its PreviewEnvironment was deleted"
echo "    ok: namespace gone before the PreviewEnvironment was released"

step "TTL expiry deletes the PreviewEnvironment and garbage-collects the namespace"
kubectl wait previewenvironment/e2e-pr-1 --for=delete --timeout=180s
kubectl wait namespace/"$NS" --for=delete --timeout=120s
expired=$(kubectl get events -A --field-selector reason=Expired -o jsonpath='{.items[*].involvedObject.name}')
grep -q e2e-pr-1 <<<"$expired" || fail "no Expired event for e2e-pr-1 (got: $expired)"
echo "    ok: expired and cleaned up"

step "metrics endpoint requires a token and exposes operator metrics"
kubectl -n "$OPERATOR_NS" create serviceaccount e2e-metrics --dry-run=client -o yaml | kubectl apply -f -
kubectl create clusterrolebinding e2e-metrics --clusterrole=preview-env-metrics-reader \
  --serviceaccount="$OPERATOR_NS:e2e-metrics" --dry-run=client -o yaml | kubectl apply -f -
leader=$(kubectl -n "$OPERATOR_NS" get lease "$LEASE" -o jsonpath='{.spec.holderIdentity}' | cut -d_ -f1)
kubectl -n "$OPERATOR_NS" port-forward "pod/$leader" 18443:8443 >"$ARTIFACTS/port-forward-metrics.log" 2>&1 &
PIDS+=($!)
wait_for 30 "metrics port open" bash -c "curl -sk -o /dev/null https://127.0.0.1:18443/metrics"
code=$(curl -sk -o /dev/null -w '%{http_code}' https://127.0.0.1:18443/metrics)
[[ "$code" == 401 || "$code" == 403 ]] || fail "anonymous metrics request returned $code"
token=$(kubectl -n "$OPERATOR_NS" create token e2e-metrics --duration=10m)
curl -sk -H "Authorization: Bearer $token" https://127.0.0.1:18443/metrics >"$ARTIFACTS/metrics.txt"
grep -E '^preview_env_expirations_total [1-9]' "$ARTIFACTS/metrics.txt" || fail "expirations metric not incremented"
grep -q '^preview_env_environments{phase="Ready",tier="small"} 0$' "$ARTIFACTS/metrics.txt" \
  || fail "environments gauge should report 0 ready small previews after cleanup"
grep -q '^# TYPE preview_env_time_to_ready_seconds histogram' "$ARTIFACTS/metrics.txt" || fail "time-to-ready histogram missing"
grep -E '^preview_env_time_to_ready_seconds_count [1-9]' "$ARTIFACTS/metrics.txt" || fail "time-to-ready not observed"

echo
echo "e2e passed"
