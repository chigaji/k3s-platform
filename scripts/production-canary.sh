#!/bin/sh
set -eu

: "${KUBECONFIG:?set KUBECONFIG to the canary cluster kubeconfig}"
: "${PLATFORM_CONFIG:?set PLATFORM_CONFIG to the reviewed production config}"
: "${PLATFORM_BIN:=./bin/platform-cli}"
: "${CANARY_TEAM:=platform-canary}"
: "${CANARY_SERVICE:=sample-express-app}"

namespace="$CANARY_TEAM-$CANARY_SERVICE"

"$PLATFORM_BIN" --kubeconfig "$KUBECONFIG" --config "$PLATFORM_CONFIG" status "$CANARY_SERVICE" --team "$CANARY_TEAM"
kubectl --kubeconfig "$KUBECONFIG" get application -n argocd "$CANARY_TEAM-$CANARY_SERVICE"
kubectl --kubeconfig "$KUBECONFIG" get externalsecret,secretstore -n "$namespace"
kubectl --kubeconfig "$KUBECONFIG" get pipelinerun -n "$namespace" --sort-by=.metadata.creationTimestamp
kubectl --kubeconfig "$KUBECONFIG" wait --for=condition=Available deployment --all -n "$namespace" --timeout=5m

if [ -n "${CANARY_URL:-}" ]; then
  curl --fail --silent --show-error --max-time 15 "$CANARY_URL"
fi
