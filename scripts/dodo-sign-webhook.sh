#!/usr/bin/env bash
# Sign and POST a synthetic Dodo webhook (Standard Webhooks: HMAC-SHA256 over "id.timestamp.body") to a Dodo
# integration pod of a NON-PRODUCTION stack that runs with a TEST webhook secret. `dodo wh trigger` sends UNSIGNED
# payloads, which our handler correctly answers 400; this is the signed equivalent.
#
#   DODO_WEBHOOK_SECRET=whsec_... scripts/dodo-sign-webhook.sh <url> <event-type> <prompt-id> [amount-minor] [currency]
#
# <event-type>: payment.succeeded|failed|cancelled|processing, or subscription.active|on_hold|cancelled|updated|renewed.
#
# Target guard (an allow-list; the test secret alone protects nothing: production runs Dodo test mode too):
#   - the host must be in DODO_E2E_ALLOWED_HOSTS (comma separated, exact, case-insensitive), or be localhost, 127.0.0.1 or
#     ::1 with DODO_E2E_NON_PROD=1. That flag is YOUR assertion that the port-forward or local pod is not production.
#   - a host containing "prod", and stawi.org or any *.stawi.org host, is always refused, even if listed. Redirects are not followed.
# The secret is read from the environment only (never argv, never printed). A "whsec_" secret is base64-decoded, any
# other value is used byte for byte, as the handler does. This records a real payment against the prompt id: use a test
# prompt on the stack under test.
set -euo pipefail
[[ $# -ge 3 ]] || { sed -n '2,17p' "$0" >&2; exit 2; }
command -v python3 >/dev/null || { echo "missing tool: python3" >&2; exit 2; }
: "${DODO_WEBHOOK_SECRET:?set DODO_WEBHOOK_SECRET (the test-mode secret of the pod under test)}"
exec python3 -I - "$@" <<'PY'
import base64, hashlib, hmac, json, os, random, sys, time, urllib.error, urllib.parse, urllib.request
url, etype, prompt = sys.argv[1], sys.argv[2], sys.argv[3]
amount = int(sys.argv[4]) if len(sys.argv) > 4 else 1000
currency = sys.argv[5] if len(sys.argv) > 5 else "USD"

# Compare hosts in one canonical form: lowercase, no trailing dot ("api.stawi.org." is the same host in DNS).
def canon(h):
    return h.strip().lower().rstrip(".")
host = canon(urllib.parse.urlsplit(url).hostname or "")
if not host.isascii():
    sys.exit("refusing %r: non-ASCII host (look-alike dots or IDN); use the ASCII name" % host)
allowed = {canon(h) for h in os.environ.get("DODO_E2E_ALLOWED_HOSTS", "").split(",") if h.strip()}
local = host in ("localhost", "127.0.0.1", "::1") and os.environ.get("DODO_E2E_NON_PROD") == "1"
if host == "stawi.org" or host.endswith(".stawi.org"):
    sys.exit("refusing %r: the stawi.org zone is production, even if allow-listed" % host)
if not host or "prod" in host or not (host in allowed or local):
    sys.exit("refusing %r: not an allowed non-production host (set DODO_E2E_ALLOWED_HOSTS, or DODO_E2E_NON_PROD=1 for localhost)" % host)

status = {"succeeded": "succeeded", "failed": "failed", "cancelled": "cancelled", "processing": "processing",
          "active": "active", "on_hold": "on_hold", "updated": "active", "renewed": "active"}
kind, _, name = etype.partition(".")
if kind not in ("payment", "subscription") or name not in status:
    sys.exit("unsupported event type %r" % etype)
now = int(time.time())
meta = {"prompt_id": prompt}
cust = {"customer_id": "cus_e2e", "email": "e2e@example.invalid", "name": "E2E"}
if kind == "payment":
    data = {"payload_type": "Payment", "payment_id": "pay_e2e_%d" % now, "status": status[name],
            "total_amount": amount, "currency": currency, "metadata": meta, "customer": cust}
else:
    data = {"payload_type": "Subscription", "subscription_id": "sub_e2e_%d" % now, "status": status[name],
            "recurring_pre_tax_amount": amount, "currency": currency, "metadata": meta, "customer": cust}
body = json.dumps({"business_id": "bus_e2e", "type": etype,
                   "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)), "data": data},
                  separators=(",", ":")).encode()

secret = os.environ["DODO_WEBHOOK_SECRET"].strip()
key = base64.b64decode(secret[len("whsec_"):]) if secret.startswith("whsec_") else secret.encode()
wid, ts = "msg_e2e_%d_%d" % (now, random.randrange(10**6)), str(now)
sig = base64.b64encode(hmac.new(key, wid.encode() + b"." + ts.encode() + b"." + body, hashlib.sha256).digest()).decode()
req = urllib.request.Request(url, data=body, method="POST", headers={
    "Content-Type": "application/json", "webhook-id": wid, "webhook-timestamp": ts, "webhook-signature": "v1," + sig})
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None  # a redirect could carry the signed body to a host the guard never saw

try:
    with urllib.request.build_opener(NoRedirect).open(req, timeout=20) as r:
        print("HTTP", r.status)
except urllib.error.HTTPError as e:
    print("HTTP", e.code)
    sys.exit(1)
PY
