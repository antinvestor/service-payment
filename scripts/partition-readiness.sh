#!/usr/bin/env bash
# Live production-readiness checks for one partition, five runs per capability.
#
# Groups run in dependency order: partition -> auth -> authorization ->
# settings -> integration. Every function is run RUNS times individually and
# the summary reports passes/failures per function.
#
# Read/write surface used:
#   - tenancy DB (partition, properties) and Keto (access/authorization)
#   - the tenancy access-bootstrap secret (ACCESS_BOOTSTRAP_GRANTS)
#   - notification DB (channel routes, templates)
#   - Hydra admin API (OAuth clients)
#   - payment DB and checkout DB (settings/effective methods)
#   - the checkout internal session API and the Dodo prompt worker (a real
#     test-mode checkout is opened for each integration run)
#
# Requires: kubectl access to the stawihq cluster, curl and jq.
# Usage: scripts/partition-readiness.sh [partition] [tenant]
set -uo pipefail

PARTITION="${1:-${PARTITION:-d7gi6lkpf2t67dlsqreg}}"
TENANT="${2:-${TENANT:-d7gi6lkpf2t67dlsqre0}}"
DODO_SUBJECT="${DODO_SUBJECT:-01m9v31fv2a86z6dhm111tgn1d}"
DODO_CLIENT="${DODO_CLIENT:-service-payment-dodo}"
PRODUCT_ID="${PRODUCT_ID:-pdt_0Nu59L4xYh42h3i2DKyh5}"
PAYMENTS_NS="${PAYMENTS_NS:-prod-payments}"
IDENTITY_NS="${IDENTITY_NS:-prod-identity}"
DATASTORE_NS="${DATASTORE_NS:-prod-datastore}"
RUNS="${RUNS:-5}"
CHECKOUT_PORT="${CHECKOUT_PORT:-18080}"
HYDRA_PORT="${HYDRA_PORT:-14445}"
KETO_PORT="${KETO_PORT:-14466}"

CHECKOUT="http://127.0.0.1:${CHECKOUT_PORT}"
HYDRA="http://127.0.0.1:${HYDRA_PORT}"
KETO="http://127.0.0.1:${KETO_PORT}"

PIDS=()
cleanup() {
  for pid in "${PIDS[@]:-}"; do kill "$pid" 2>/dev/null || true; done
}
trap cleanup EXIT

say() { printf '%s\n' "$*"; }

wait_http() { # url
  local i
  for i in $(seq 1 20); do
    curl -sf -o /dev/null --max-time 2 "$1" && return 0
    sleep 0.5
  done
  return 1
}

psql_q() { # namespace pod database sql
  kubectl -n "$1" exec "$2" -c postgres -- \
    psql -U postgres -d "$3" -tAc "$4" 2>/dev/null | tr -d '\r'
}

RESULTS=()
run_group() { # group name function
  local group="$1" name="$2" fn="$3" pass=0 fail=0 i
  for i in $(seq 1 "$RUNS"); do
    if "$fn" >/dev/null 2>&1; then
      pass=$((pass + 1))
    else
      fail=$((fail + 1))
      say "  FAIL ${group}/${name} run ${i}"
    fi
  done
  RESULTS+=("${group}|${name}|${pass}|${fail}")
  say "  ${group}/${name}: ${pass}/${RUNS} passed"
}

# ---------------------------------------------------------------------------
# Setup
# ---------------------------------------------------------------------------
say "Partition ${PARTITION} (tenant ${TENANT}), ${RUNS} runs per capability"

kubectl -n "$PAYMENTS_NS" port-forward svc/service-payment-checkout "${CHECKOUT_PORT}:80" >/dev/null 2>&1 &
PIDS+=($!)
kubectl -n "$IDENTITY_NS" port-forward svc/hydra-admin "${HYDRA_PORT}:4445" >/dev/null 2>&1 &
PIDS+=($!)
kubectl -n "$IDENTITY_NS" port-forward svc/keto-read "${KETO_PORT}:4466" >/dev/null 2>&1 &
PIDS+=($!)

wait_http "${HYDRA}/health/ready" || wait_http "${HYDRA}/admin/clients" || true
wait_http "${KETO}/health/ready" || wait_http "${KETO}/relation-tuples" || true
wait_http "${CHECKOUT}/readyz" || true

TOKEN="$(kubectl -n "$PAYMENTS_NS" get secret checkout-secrets -o jsonpath='{.data.CHECKOUT_INTERNAL_TOKEN}' 2>/dev/null | base64 -d)"
if [[ -z "$TOKEN" ]]; then
  say "checkout internal token unavailable - integration checks will fail"
fi

# ---------------------------------------------------------------------------
# 1. Partition
# ---------------------------------------------------------------------------
check_partition_row() {
  local row
  row="$(psql_q "$DATASTORE_NS" pg-identity-1 identity_tenancy \
    "select tenant_id || '|' || coalesce(parent_id,'') from partitions where id='${PARTITION}' and deleted_at is null")"
  [[ "$row" == "${TENANT}|"* ]]
}

check_partition_access() {
  local n
  n="$(curl -sf --max-time 5 "${KETO}/relation-tuples?namespace=tenancy_access&object=${TENANT}%2F${PARTITION}&page_size=5" |
    jq -r '(.relation_tuples // []) | length')"
  [[ "${n:-0}" -ge 1 ]]
}

check_partition_roles() {
  local n
  n="$(psql_q "$DATASTORE_NS" pg-identity-1 identity_tenancy \
    "select count(*) from partition_roles where partition_id='${PARTITION}' and deleted_at is null")"
  [[ "${n:-0}" -ge 1 ]]
}

say "[1/5] Partition"
run_group partition "row" check_partition_row
run_group partition "access" check_partition_access
run_group partition "roles" check_partition_roles

# ---------------------------------------------------------------------------
# 2. Authentication
# ---------------------------------------------------------------------------
check_auth_client() {
  local body
  body="$(curl -sf --max-time 5 "${HYDRA}/admin/clients/${DODO_CLIENT}")" || return 1
  jq -e '
    (.audience | index("https://api.stawi.org/payment")) != null and
    (.audience | index("https://api.stawi.org/profile")) != null and
    (.audience | index("https://api.stawi.org/settings")) != null and
    (.audience | index("https://api.stawi.org/billing")) != null and
    (.grant_types | index("client_credentials")) != null and
    .token_endpoint_auth_method == "private_key_jwt"
  ' <<<"$body" >/dev/null
}

check_auth_branding() {
  # branding is optional; when present it must be a valid shape
  local props name
  props="$(psql_q "$DATASTORE_NS" pg-identity-1 identity_tenancy \
    "select coalesce(properties::text,'{}') from partitions where id='${PARTITION}'")"
  name="$(jq -r '.branding_name // ""' <<<"${props:-{}}" 2>/dev/null)"
  [[ -z "$name" || ${#name} -le 60 ]]
}

say "[2/5] Authentication"
run_group auth "hydra client" check_auth_client
run_group auth "branding" check_auth_branding

# ---------------------------------------------------------------------------
# 3. Authorization
# ---------------------------------------------------------------------------
check_authz_grants() {
  local body
  body="$(curl -sf --max-time 5 "${KETO}/relation-tuples?subject_id=${DODO_SUBJECT}&page_size=200")" || return 1
  jq -e '
    [.relation_tuples[].relation] as $r |
    ($r | index("granted_payment_status_update")) != null and
    ($r | index("granted_provider_subscription_sync")) != null and
    ($r | index("granted_profile_view")) != null and
    ($r | index("granted_setting_view")) != null
  ' <<<"$body" >/dev/null
}

# The access pack: the owner is bound on the partition, product service
# accounts hold their grants, and the owner grant is recorded in
# ACCESS_BOOTSTRAP_GRANTS so it survives a rebuild.

keto_count() { # query
  curl -sf --max-time 5 "${KETO}/relation-tuples?$1&page_size=5" |
    jq -r '(.relation_tuples // []) | length'
}

check_access_owner() {
  local n
  n="$(keto_count "namespace=tenancy_access&object=${TENANT}%2F${PARTITION}&relation=owner")" || return 1
  [[ "${n:-0}" -ge 1 ]]
}

check_access_service_accounts() {
  local n
  n="$(keto_count "namespace=tenancy_access&object=${TENANT}%2F${PARTITION}&relation=service")" || return 1
  [[ "${n:-0}" -ge 1 ]]
}

check_access_bootstrap_grants() {
  local raw
  raw="$(kubectl -n "$IDENTITY_NS" get secret tenancy-access-bootstrap \
    -o jsonpath='{.data.ACCESS_BOOTSTRAP_GRANTS}' 2>/dev/null | base64 -d)" || return 1
  [[ -n "$raw" ]] || return 1
  jq -e --arg p "$PARTITION" \
    '[.. | strings | select(contains($p))] | length > 0' <<<"$raw" >/dev/null
}

say "[3/5] Authorization"
run_group authorization "keto grants" check_authz_grants
run_group authorization "owner bound" check_access_owner
run_group authorization "service accounts" check_access_service_accounts
run_group authorization "bootstrap grants" check_access_bootstrap_grants

# ---------------------------------------------------------------------------
# 4. Settings
# ---------------------------------------------------------------------------
check_settings_secret() {
  local keys
  keys="$(kubectl -n "$PAYMENTS_NS" get secret dodo-credentials -o json 2>/dev/null |
    jq -r '.data | keys | sort | join(",")')"
  [[ "$keys" == "DODO_API_KEY,DODO_WEBHOOK_SECRET" ]]
}

# Creates a session and asserts the hosted page offers the card method.
create_session() {
  local body
  body="$(curl -sf --max-time 10 -X POST "${CHECKOUT}/internal/v1/sessions" \
    -H "X-Checkout-Internal-Token: ${TOKEN}" -H 'Content-Type: application/json' \
    -d "{\"name\":\"readiness\",\"amount\":\"10.00\",\"currency\":\"USD\",\"methods\":[\"card\"],\"metadata\":{\"product_id\":\"${PRODUCT_ID}\"},\"email\":\"readiness@example.com\",\"display_name\":\"Readiness\",\"tenant_id\":\"${TENANT}\",\"partition_id\":\"${PARTITION}\"}")" || return 1
  jq -r '.ref // empty' <<<"$body"
}

check_settings_effective_methods() {
  local ref page
  ref="$(create_session)" || return 1
  [[ -n "$ref" ]] || return 1
  page="$(curl -sf --max-time 10 "${CHECKOUT}/c/${ref}")" || return 1
  grep -q 'name="method" value="card"' <<<"$page"
}

# The notification pack: the partition has a support address, an outbound
# email route and templates. The DB is pg-notifications-1 in prod-datastore.
check_notification_support_email() {
  local v
  v="$(psql_q "$DATASTORE_NS" pg-identity-1 identity_tenancy \
    "select coalesce(properties->'support_contacts'->>'email','') from partitions where id='${PARTITION}' and deleted_at is null")"
  [[ -n "$v" ]]
}

check_notification_routes() {
  local rows
  rows="$(psql_q "$DATASTORE_NS" pg-notifications-1 communications_notification \
    "select route_type || '|' || mode || '|' || count(*) from routes where deleted_at is null and partition_id='${PARTITION}' group by route_type, mode")"
  grep -qx 'email|tx|1' <<<"$rows"
}

check_notification_templates() {
  local n
  n="$(psql_q "$DATASTORE_NS" pg-notifications-1 communications_notification \
    "select count(*) from templates where deleted_at is null and partition_id='${PARTITION}'")"
  [[ "${n:-0}" -ge 1 ]]
}

say "[4/5] Settings"
run_group settings "dodo credentials" check_settings_secret
run_group settings "card offered" check_settings_effective_methods
run_group settings "support email" check_notification_support_email
run_group settings "email route" check_notification_routes
run_group settings "templates" check_notification_templates

# ---------------------------------------------------------------------------
# 5. Integration (live test-mode Dodo checkout)
# ---------------------------------------------------------------------------
check_integration() {
  local ref page csrf status redirect i
  ref="$(create_session)" || return 1
  [[ -n "$ref" ]] || return 1
  page="$(curl -sf --max-time 10 "${CHECKOUT}/c/${ref}")" || return 1
  csrf="$(grep -o 'name="csrf" value="[^"]*"' <<<"$page" | head -1 | sed 's/.*value="//; s/"$//')"
  [[ -n "$csrf" ]] || return 1
  curl -sf -o /dev/null --max-time 15 -X POST "${CHECKOUT}/c/${ref}/pay" \
    --data-urlencode "csrf=${csrf}" \
    --data-urlencode "method=card" \
    --data-urlencode "email=readiness@example.com" || return 1
  for i in $(seq 1 20); do
    status="$(curl -sf --max-time 5 "${CHECKOUT}/c/${ref}/status")" || true
    redirect="$(jq -r '.redirect_url // empty' <<<"${status:-{}}" 2>/dev/null)"
    if [[ -n "$redirect" ]]; then
      [[ "$redirect" == https://test.checkout.dodopayments.com/* ]]
      return
    fi
    [[ "$(jq -r '.status // empty' <<<"${status:-{}}" 2>/dev/null)" == "failed" ]] && return 1
    sleep 2
  done
  return 1
}

say "[5/5] Integration"
run_group integration "dodo checkout" check_integration

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
say ""
say "Summary (${RUNS} runs each)"
total_fail=0
for row in "${RESULTS[@]}"; do
  IFS='|' read -r group name pass fail <<<"$row"
  total_fail=$((total_fail + fail))
  printf '  %-14s %-20s %s/%s\n' "$group" "$name" "$pass" "$RUNS"
done
if [[ "$total_fail" -eq 0 ]]; then
  say "READY: every capability passed ${RUNS}/${RUNS}"
  exit 0
fi
say "NOT READY: ${total_fail} failed run(s)"
exit 1
