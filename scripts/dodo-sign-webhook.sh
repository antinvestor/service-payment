#!/usr/bin/env bash
# Sign and POST a synthetic Dodo webhook (Standard Webhooks: HMAC-SHA256 over "id.timestamp.body") to a Dodo
# integration pod that runs with a TEST webhook secret. `dodo wh trigger` sends UNSIGNED payloads, which our handler
# correctly answers 400; this script is the signed equivalent for a test-mode environment (never production).
#
#   DODO_WEBHOOK_SECRET=whsec_... scripts/dodo-sign-webhook.sh <url> <event-type> <prompt-id> [amount-minor] [currency]
#
# Example (local pod on :8080):
#   scripts/dodo-sign-webhook.sh http://localhost:8080/webhook/dodo payment.succeeded <prompt-id> 1000 USD
#
# The secret is read from the environment only and never printed. Refuses a url whose host is the production API host
# unless DODO_ALLOW_PROD_HOST=1 (it would record a payment against a real prompt id).
set -euo pipefail
url="${1:?url}"; type="${2:?event type, e.g. payment.succeeded}"; prompt="${3:?prompt id}"
amount="${4:-1000}"; currency="${5:-USD}"
: "${DODO_WEBHOOK_SECRET:?set DODO_WEBHOOK_SECRET (the test-mode whsec_ secret of the pod under test)}"
if [[ "$url" == *"api.stawi.org"* && "${DODO_ALLOW_PROD_HOST:-}" != 1 ]]; then
  echo "refusing to post to the production API host" >&2; exit 2
fi
for t in openssl curl base64 xxd; do command -v "$t" >/dev/null || { echo "missing tool: $t" >&2; exit 2; }; done

id="msg_e2e_$(date +%s)_$RANDOM"
ts="$(date +%s)"
body="$(printf '{"business_id":"bus_e2e","type":"%s","timestamp":"%s","data":{"payload_type":"Payment","payment_id":"pay_e2e_%s","status":"succeeded","total_amount":%s,"currency":"%s","metadata":{"prompt_id":"%s"},"customer":{"customer_id":"cus_e2e","email":"e2e@example.invalid","name":"E2E"}}}' \
  "$type" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$ts" "$amount" "$currency" "$prompt")"
key_hex="$(printf '%s' "${DODO_WEBHOOK_SECRET#whsec_}" | base64 -d | xxd -p -c 256)"
sig="$(printf '%s.%s.%s' "$id" "$ts" "$body" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:$key_hex" -binary | base64)"
curl -sS -o /dev/null -w "HTTP %{http_code}\n" -X POST "$url" -H 'Content-Type: application/json' \
  -H "webhook-id: $id" -H "webhook-timestamp: $ts" -H "webhook-signature: v1,$sig" --data-binary "$body"
