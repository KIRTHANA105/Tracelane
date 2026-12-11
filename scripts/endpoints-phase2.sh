#!/usr/bin/env bash
# Exercise every Phase 2 endpoint against BASE (e.g. http://localhost:8080). All data is simulated.
set -u
if [ $# -lt 2 ]; then echo "usage: $0 BASE_URL TAG   e.g. $0 http://localhost:8080 R1   (TAG makes codes unique; use a new one per run)"; exit 2; fi
# Needs curl and python. Writes SIMULATED data into the running stack's database (not the test database).
cd "$(dirname "$0")/.."
TMPD=$(mktemp -d); trap 'rm -rf "$TMPD"' EXIT
BASE="$1"; TAG="$2"           # TAG makes bank codes / refs unique per run
API="$BASE/api/v1"
J='Content-Type: application/json'
LAST=""

# call METHOD PATH [BODY] [extra curl args...]: prints request, status, selected headers, body (truncated)
call() {
  local method="$1" path="$2" body="${3:-}"; shift 3 2>/dev/null || shift $#
  echo "\$ curl -X $method $path${body:+ -d '$body'} $*"
  local args=(-s -D "$TMPD/h.txt" -o "$TMPD/b.txt" -w '%{http_code}' -X "$method" "$API$path")
  [ -n "$body" ] && args+=(-H "$J" --data-raw "$body")
  local code; code=$(curl "${args[@]}" "$@")
  echo "HTTP $code $(grep -iE '^(location|idempotency-replayed|allow):' "$TMPD/h.txt" | tr -d '\r' | tr '\n' ' ')"
  LAST=$(cat "$TMPD/b.txt")
  if [ ${#LAST} -gt 1400 ]; then echo "${LAST:0:1400}...(truncated)"; else echo "$LAST"; fi
  echo
}
field() { python -c "import json,sys; d=json.loads(sys.argv[1]); print(eval(sys.argv[2]))" "$LAST" "$1"; }

echo "################ $API ################"
call GET /health
call GET /ready

echo "---- banks"
call POST /banks "{\"bank_code\":\"sa${TAG}\",\"name\":\"Simulated Bank A ${TAG}\"}";  A=$(field "d['id']")
call POST /banks "{\"bank_code\":\"SB${TAG}\",\"name\":\"Simulated Bank B ${TAG}\"}";  B=$(field "d['id']")
call POST /banks "{\"bank_code\":\"SP${TAG}\",\"name\":\"Simulated Bank P ${TAG}\",\"status\":\"PAUSED\"}"; P=$(field "d['id']")
call POST /banks "{\"bank_code\":\"SA${TAG}\",\"name\":\"Duplicate code\"}"
call POST /banks '{"bank_code":"x","name":"","status":"CLOSED"}'
call GET "/banks?status=PAUSED&limit=2"
call GET "/banks/$A"
call PATCH "/banks/$B" '{"name":"Simulated Bank B (renamed)"}'
call PATCH "/banks/$B" '{"bank_code":"NEWCODE"}'

echo "---- accounts"
call POST /accounts "{\"bank_id\":\"$A\",\"currency\":\"INR\"}"; ACC=$(field "d['id']")
call POST /accounts "{\"bank_id\":\"$B\",\"currency\":\"inr\"}"
call POST /accounts "{\"bank_id\":\"$P\",\"currency\":\"INR\"}"
call POST /accounts "{\"bank_id\":\"$A\",\"currency\":\"INR\"}"
call POST /accounts "{\"bank_id\":\"$A\",\"currency\":\"INR\",\"available_balance\":500}"
call GET "/accounts?bank_id=$A"
call GET "/accounts/$ACC"
call PATCH "/accounts/$ACC" '{"available_balance_minor":1}'

echo "---- payments: create, idempotency, duplicates"
PAY="{\"external_ref\":\"SIM-${TAG}-1\",\"payer_bank_id\":\"$A\",\"payee_bank_id\":\"$B\",\"amount_minor\":1000000,\"currency\":\"INR\",\"priority\":4}"
call POST /payments "$PAY" -H "Idempotency-Key: k-${TAG}-1"; P1=$(field "d['id']")
call POST /payments "$PAY" -H "Idempotency-Key: k-${TAG}-1"
call POST /payments "${PAY/1000000/2000000}" -H "Idempotency-Key: k-${TAG}-1"
call POST /payments "$PAY" -H "Idempotency-Key: k-${TAG}-2"
call POST /payments "$PAY"
call POST /payments "{\"external_ref\":\"SIM-${TAG}-2\",\"payer_bank_id\":\"$A\",\"payee_bank_id\":\"$B\",\"amount_minor\":1.5,\"currency\":\"INR\"}" -H "Idempotency-Key: k-${TAG}-3"
call POST /payments "{\"external_ref\":\"SIM-${TAG}-3\",\"payer_bank_id\":\"$P\",\"payee_bank_id\":\"$B\",\"amount_minor\":5000,\"currency\":\"INR\"}" -H "Idempotency-Key: k-${TAG}-4"
call POST /payments "{\"external_ref\":\"SIM-${TAG}-4\",\"payer_bank_id\":\"$B\",\"payee_bank_id\":\"$A\",\"amount_minor\":250000,\"currency\":\"INR\",\"priority\":2}" -H "Idempotency-Key: k-${TAG}-5"; P4=$(field "d['id']")

echo "---- payments: get, history, actions"
call GET "/payments/$P1"
call POST "/payments/$P1/actions" '{"action":"HOLD","reason":"simulated compliance check"}'
call POST "/payments/$P1/actions" '{"action":"HOLD","reason":"again"}'
call POST "/payments/$P1/actions" '{"action":"RELEASE","reason":"check passed"}'
call POST "/payments/$P4/actions" '{"action":"CANCEL","reason":"simulated customer request"}'
call POST "/payments/$P4/actions" '{"action":"SETTLE","reason":"x"}'
call GET "/payments/$P1/history"

echo "---- payments: list, filters, pagination"
call GET "/payments?bank_id=$A&limit=1"
NEXT=$(field "d['page']['next_cursor']")
call GET "/payments?bank_id=$A&limit=1&cursor=$NEXT"
call GET "/payments?bank_id=$A&status=REJECTED"
call GET "/payments?payer_bank_id=$A&priority_min=4&amount_min_minor=1000000"
call GET "/payments?stauts=QUEUED"

echo "---- errors"
call GET /payments/00000000-0000-0000-0000-000000000000
call GET /nope
call DELETE "/banks/$A"
