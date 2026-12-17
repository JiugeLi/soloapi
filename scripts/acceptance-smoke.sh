#!/usr/bin/env bash
# End-to-end acceptance check for the reference delivery journey:
# setup -> provider/model/route -> gateway key -> task budget -> two metered calls ->
# settlement, plus the tenant-boundary and diagnostics contracts that guard it.
#
# Requires: Go 1.24+, python3, curl, openssl, psql, and a DISPOSABLE PostgreSQL database.
# The script drops and recreates the `public` schema of SMOKE_DATABASE_URL, so never
# point it at development or production data. For a custom disposable database,
# set SMOKE_EXPECTED_DATABASE to its exact name (default soloapi_smoke).
#
#   SMOKE_DATABASE_URL='postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_smoke?sslmode=disable' \
#     ./scripts/acceptance-smoke.sh
#
# Exit code 0 means every check passed.
set -uo pipefail

: "${SMOKE_DATABASE_URL:?set SMOKE_DATABASE_URL to a disposable database}"
PORT="${SMOKE_PORT:-18080}"
UPSTREAM_PORT="${SMOKE_UPSTREAM_PORT:-18099}"
BASE="http://127.0.0.1:$PORT"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK="$(mktemp -d)" || exit 1
SRV=
MOCK=
FAILED=0

cleanup() {
  [ -n "${SRV:-}" ] && kill "$SRV" 2>/dev/null
  [ -n "${MOCK:-}" ] && kill "$MOCK" 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT

jget() { python3 -c 'import json,sys;d=json.load(sys.stdin);print(eval("d"+sys.argv[1]))' "$1"; }
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; FAILED=1; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "missing dependency: $1"; exit 1; }; }

need go; need python3; need curl; need openssl; need psql

# Check the connected database and reset it in the same transaction. Never
# print the connection string, which can include the database password.
if ! psql -X -w -q -1 -v ON_ERROR_STOP=1 -v expected="${SMOKE_EXPECTED_DATABASE:-soloapi_smoke}" \
  -d "$SMOKE_DATABASE_URL" -f - >/dev/null 2>&1 <<'SQL'
SELECT set_config('soloapi.expected_database', :'expected', true);
DO $$
BEGIN
  IF current_database() <> current_setting('soloapi.expected_database') THEN
    RAISE EXCEPTION 'Unexpected smoke database';
  END IF;
END $$;
DROP SCHEMA public CASCADE;
CREATE SCHEMA public;
SQL
then
  echo "Cannot reset smoke database. Check connectivity, permissions and SMOKE_EXPECTED_DATABASE (default soloapi_smoke)." >&2
  exit 1
fi

cat > "$WORK/mock.py" <<'PY'
from http.server import BaseHTTPRequestHandler, HTTPServer
import json, os

class H(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get('content-length', 0)); self.rfile.read(n)
        body = json.dumps({
            "id": "mock", "object": "chat.completion",
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "hello"}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 1000, "completion_tokens": 500, "total_tokens": 1500},
        }).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass

HTTPServer(('127.0.0.1', int(os.environ['UPSTREAM_PORT'])), H).serve_forever()
PY
UPSTREAM_PORT="$UPSTREAM_PORT" python3 "$WORK/mock.py" & MOCK=$!

export ENV=prod PORT="$PORT" PUBLIC_ORIGIN="$BASE" DATABASE_URL="$SMOKE_DATABASE_URL"
export MASTER_ENCRYPTION_KEY="${SMOKE_MASTER_KEY:-$(openssl rand -hex 32)}"
( cd "$ROOT" && go build -o "$WORK/server" ./cmd/server ) || { echo "build failed"; exit 1; }
"$WORK/server" >"$WORK/server.log" 2>&1 & SRV=$!

for _ in $(seq 1 60); do curl -sf "$BASE/healthz" >/dev/null && break; sleep 0.5; done
curl -sf "$BASE/healthz" >/dev/null || { echo "server did not start"; tail -20 "$WORK/server.log"; exit 1; }
pass "server booted with ENV=prod on a reset database"

SETUP=$(curl -s -X POST "$BASE/api/v1/setup/init" -H 'Content-Type: application/json' -d '{
  "workspace_name":"Main","workspace_slug":"main","email":"owner@smoke.test","password":"OwnerPass123!","display_name":"Owner"}')
TOKEN=$(printf '%s' "$SETUP" | jget "['token']" 2>/dev/null)
[ -n "$TOKEN" ] && pass "setup init issued an owner session" || { fail "setup init: $SETUP"; exit 1; }
USER_ID=$(printf '%s' "$SETUP" | jget "['user_id']")
AUTH="Authorization: Bearer $TOKEN"
JSON="Content-Type: application/json"

PROV=$(curl -s -X POST "$BASE/api/v1/providers" -H "$AUTH" -H "$JSON" -d "{
  \"slug\":\"mock\",\"name\":\"Mock\",\"protocol\":\"openai\",\"base_url\":\"http://127.0.0.1:$UPSTREAM_PORT\",\"api_key\":\"sk-mock\"}")
PROV_ID=$(printf '%s' "$PROV" | jget "['id']" 2>/dev/null)
[ -n "$PROV_ID" ] && pass "provider created" || { fail "provider: $PROV"; exit 1; }

CAP=$(curl -s -X POST "$BASE/api/v1/capabilities" -H "$AUTH" -H "$JSON" -d '{
  "kind":"model","slug":"mock-model","name":"Mock Model","pricing_unit":"token",
  "input_price_nano_usd":1000000000,"output_price_nano_usd":1000000000}')
CAP_ID=$(printf '%s' "$CAP" | jget "['id']" 2>/dev/null)
[ -n "$CAP_ID" ] && pass "model capability created at \$1 per 1M input and output tokens" \
  || { fail "capability: $CAP"; exit 1; }

RT=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/v1/capabilities/$CAP_ID/routes" -H "$AUTH" -H "$JSON" -d "{
  \"provider_id\":\"$PROV_ID\",\"upstream_model\":\"mock-model\",\"upstream_path\":\"/v1/chat/completions\",
  \"priority\":10,\"weight\":100,\"procurement_input_nano_usd\":400000000,\"procurement_output_nano_usd\":400000000}")
[ "$RT" = "201" ] && pass "route bound with procurement cost" || fail "route create returned $RT"

KRES=$(curl -s -X POST "$BASE/api/v1/api-keys" -H "$AUTH" -H "$JSON" -d '{"name":"smoke","daily_limit_nano_usd":500000000}')
SKEY=$(printf '%s' "$KRES" | jget "['key']" 2>/dev/null)
[ -n "$SKEY" ] && pass "gateway API key issued" || { fail "api key: $KRES"; exit 1; }

CR=$(curl -s -X POST "$BASE/api/v1/billing/credit" -H "$AUTH" -H "$JSON" -d "{
  \"user_id\":\"$USER_ID\",\"amount_nano_usd\":100000000,\"idempotency_key\":\"smoke-credit-1\"}")
BAL0=$(printf '%s' "$CR" | jget "['balance_nano_usd']" 2>/dev/null)
[ "$BAL0" = "100000000" ] && pass "wallet credited 0.1 USD" || fail "credit: $CR"

# Buffered response carries its settled debit.
HDR="$WORK/headers"
curl -s -D "$HDR" -o "$WORK/chat.json" -X POST "$BASE/v1/chat/completions" -H "Authorization: Bearer $SKEY" -H "$JSON" \
  -d '{"model":"mock-model","messages":[{"role":"user","content":"hi"}]}'
CHARGE=$(grep -i '^x-soloapi-charge-nano-usd:' "$HDR" | tr -d '\r' | awk '{print $2}')
[ "$CHARGE" = "1500000" ] && pass "response reports the settled charge: 1500000 nano-USD" \
  || fail "charge header was '${CHARGE:-missing}' (expected 1500000 for 1000 in + 500 out at \$1/M)"

BAL1=$(curl -s "$BASE/api/v1/billing/wallet" -H "$AUTH" | jget "['balance_nano_usd']")
[ "$BAL1" = "98500000" ] && pass "wallet debited exactly once for the buffered call" \
  || fail "wallet after call = $BAL1 (expected 98500000)"

# A task budget follows activity instead of expiring mid-run.
TASK=$(curl -s -X POST "$BASE/v1/tasks" -H "Authorization: Bearer $SKEY" -H "$JSON" \
  -d '{"budget_nano_usd":10000000,"ttl_seconds":2}')
TID=$(printf '%s' "$TASK" | jget "['task_id']" 2>/dev/null)
[ -n "$TID" ] && pass "task reserved with a 2s TTL" || { fail "task create: $TASK"; exit 1; }

C1=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/v1/chat/completions" -H "Authorization: Bearer $SKEY" -H "$JSON" \
  -H "X-SoloAPI-Task-Id: $TID" -d '{"model":"mock-model","messages":[{"role":"user","content":"step one"}]}')
[ "$C1" = "200" ] && pass "first task sub-call succeeded" || fail "first sub-call returned $C1"

sleep 4
C2=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/v1/chat/completions" -H "Authorization: Bearer $SKEY" -H "$JSON" \
  -H "X-SoloAPI-Task-Id: $TID" -d '{"model":"mock-model","messages":[{"role":"user","content":"step two"}]}')
[ "$C2" = "200" ] && pass "sub-call still accepted 4s past the original 2s TTL" \
  || fail "sub-call after TTL returned $C2 (budget was not renewed by activity)"

DONE=$(curl -s -X POST "$BASE/v1/tasks/$TID/complete" -H "Authorization: Bearer $SKEY")
ACTUAL=$(printf '%s' "$DONE" | jget "['actual_nano_usd']" 2>/dev/null)
[ "$ACTUAL" = "3000000" ] && pass "task settled 3000000 nano-USD for two metered calls" \
  || fail "task settle actual=$ACTUAL (expected 3000000)"

BAL2=$(curl -s "$BASE/api/v1/billing/wallet" -H "$AUTH" | jget "['balance_nano_usd']")
[ "$BAL2" = "95500000" ] && pass "wallet reflects the task debit exactly once" \
  || fail "wallet after task = $BAL2 (expected 95500000)"

# Tenant boundaries: the slug header is development-only, and a foreign app_id is rejected.
WS2=$(curl -s -X POST "$BASE/api/v1/workspaces" -H "$AUTH" -H "$JSON" -d '{"slug":"acme","name":"Acme"}')
WS2_APP=$(printf '%s' "$WS2" | jget "['solomux_app_id']" 2>/dev/null)
[ -n "$WS2_APP" ] && pass "second workspace created" || { fail "workspace: $WS2"; WS2_APP=""; }

CTX_SLUG=$(curl -s "$BASE/api/v1/portal/context" -H "X-SoloAPI-Workspace-Slug: acme" | jget "['slug']" 2>/dev/null)
[ "$CTX_SLUG" = "main" ] && pass "ENV=prod ignored X-SoloAPI-Workspace-Slug" \
  || fail "portal context resolved '$CTX_SLUG' (expected 'main')"

if [ -n "$WS2_APP" ]; then
  REGCODE=$(curl -s -o "$WORK/reg.json" -w '%{http_code}' -X POST "$BASE/api/v1/auth/register" -H "$JSON" \
    -d "{\"email\":\"intruder@smoke.test\",\"password\":\"IntruderPass123!\",\"app_id\":\"$WS2_APP\"}")
  [ "$REGCODE" = "400" ] && pass "registration with another workspace's app_id rejected" \
    || fail "registration with foreign app_id returned $REGCODE: $(cat "$WORK/reg.json")"

  OKCODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/v1/auth/register" -H "$JSON" \
    -d '{"email":"legit@smoke.test","password":"LegitPass123!"}')
  [ "$OKCODE" = "201" ] && pass "registration with the resolved App still succeeds" \
    || fail "default registration returned $OKCODE"
fi

INV=$(psql -X -w -v ON_ERROR_STOP=1 -d "$SMOKE_DATABASE_URL" -tAc "
  SELECT w.balance_nano_usd = COALESCE((SELECT SUM(amount_nano_usd) FROM ledger_entries WHERE wallet_id = w.id), 0)
     AND w.reserved_nano_usd = COALESCE((SELECT SUM(reserved_nano_usd) FROM wallet_holds
           WHERE wallet_id = w.id AND status IN ('active','settling')), 0)
  FROM wallets w WHERE w.user_id = '$USER_ID'" 2>/dev/null) || fail "wallet reconciliation query failed"
[ "$INV" = "t" ] && pass "ledger sum equals balance and reserved equals active holds" \
  || fail "wallet invariants: $INV"

echo "----"
if [ "$FAILED" = "0" ]; then echo "RESULT: all acceptance checks passed"; else echo "RESULT: failures present"; fi
exit "$FAILED"
