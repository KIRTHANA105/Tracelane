#!/usr/bin/env bash
# Phase 3 (step 5b): liquidity, compensation, queue, ledger, attempts, batch cancel and mark-failed against BASE (http://localhost:8080 or :3000). All data simulated.
set -u
if [ $# -lt 2 ]; then echo "usage: $0 BASE_URL TAG   e.g. $0 http://localhost:8080 R1   (TAG makes codes unique; use a new one per run)"; exit 2; fi
# Needs curl and python. Writes SIMULATED data into the running stack's database (not the test database).
cd "$(dirname "$0")/.."
TMPD=$(mktemp -d); trap 'rm -rf "$TMPD"' EXIT
BASE="$1"; TAG="$2"; API="$BASE/api/v1"; J='Content-Type: application/json'
DOCKER="${DOCKER:-$(command -v docker || echo "/c/Program Files/Docker/Docker/resources/bin/docker.exe")}"
call() { # method path [body]; env KEY= adds Idempotency-Key
  local method="$1" path="$2" body="${3:-}"
  echo "\$ curl -X $method $path${KEY:+ -H 'Idempotency-Key: $KEY'}${body:+ -d '$body'}"
  local args=(-s -D "$TMPD/h.txt" -o "$TMPD/b.txt" -w '%{http_code}' -X "$method" "$API$path")
  [ -n "$body" ] && args+=(-H "$J" --data-raw "$body")
  [ -n "${KEY:-}" ] && args+=(-H "Idempotency-Key: $KEY")
  local code; code=$(curl "${args[@]}")
  echo "HTTP $code $(grep -i '^idempotency-replayed:' "$TMPD/h.txt" | tr -d '\r')"
  LAST=$(cat "$TMPD/b.txt")
  if [ ${#LAST} -gt ${MAX:-600} ]; then echo "${LAST:0:${MAX:-600}}...(truncated, ${#LAST} bytes)"; else echo "$LAST"; fi
  echo
}
field() { python -c "import json,sys; d=json.loads(sys.argv[1]); print(eval(sys.argv[2]))" "$LAST" "$1"; }
pay() { curl -s -X POST "$API/payments" -H "$J" -H "Idempotency-Key: k5b-$TAG-$4" \
  --data-raw "{\"external_ref\":\"SIM-$TAG-$4\",\"payer_bank_id\":\"$1\",\"payee_bank_id\":\"$2\",\"amount_minor\":$3,\"currency\":\"INR\"}" \
  | python -c "import json,sys; print(json.load(sys.stdin)['id'])"; }
wait_batch() { # batch id: the run is asynchronous (202); poll until the batch leaves RUNNING
  local i st=""
  for i in $(seq 1 150); do
    st=$(curl -s "$API/clearing/batches/$1" | python -c "import json,sys; d=json.load(sys.stdin); print(d['status'], (d.get('failure_reason') or ''))")
    case "$st" in RUNNING*) sleep 0.2 ;; *) break ;; esac
  done
  echo "  -> polled GET /clearing/batches/{id} $i time(s): $st"
}
bal() { curl -s "$API/accounts/$1" | python -c "import json,sys; print(json.load(sys.stdin)['available_balance_minor'])"; }

echo "################ $API ################"
for X in A B; do
  b=$(curl -s -X POST "$API/banks" -H "$J" --data-raw "{\"bank_code\":\"L$X$TAG\",\"name\":\"Simulated Bank $X $TAG\"}" | python -c "import json,sys; print(json.load(sys.stdin)['id'])")
  a=$(curl -s -X POST "$API/accounts" -H "$J" --data-raw "{\"bank_id\":\"$b\",\"currency\":\"INR\"}" | python -c "import json,sys; print(json.load(sys.stdin)['id'])")
  eval "$X=$b; ACC_$X=$a"
done
echo "setup: banks L{A,B}$TAG with INR accounts (balance 0)"; echo

echo "=== liquidity (L11) ==="
KEY=liq-$TAG-1 MAX=900 call POST "/accounts/$ACC_A/liquidity" '{"direction":"TOP_UP","amount_minor":50000,"reason":"simulated opening liquidity"}'
KEY=liq-$TAG-1 MAX=160 call POST "/accounts/$ACC_A/liquidity" '{"direction":"TOP_UP","amount_minor":50000,"reason":"simulated opening liquidity"}'
echo "  -> A balance after replay: $(bal $ACC_A)  (once, not twice)"; echo
KEY=liq-$TAG-1 call POST "/accounts/$ACC_A/liquidity" '{"direction":"TOP_UP","amount_minor":99999,"reason":"simulated opening liquidity"}'
KEY=liq-$TAG-2 call POST "/accounts/$ACC_B/liquidity" '{"direction":"WITHDRAW","amount_minor":1,"reason":"simulated overdraw"}'
call POST "/accounts/$ACC_B/liquidity" '{"direction":"TOP_UP","amount_minor":1,"reason":"no key"}'

P1=$(pay "$A" "$B" 30000 1); P2=$(pay "$B" "$A" 99999 2)
echo "payments: P1 A->B 30000 = $P1   P2 B->A 99999 = $P2"; echo

echo "=== batch cancel ==="
MAX=200 call POST /clearing/batches "{\"strategy\":\"FIFO\",\"payment_ids\":[\"$P1\",\"$P2\"]}"; B1=$(field "d['id']")
MAX=420 call POST "/clearing/batches/$B1/cancel" '{"reason":"simulated: wrong selection"}'
call POST "/clearing/batches/$B1/cancel" '{"reason":"again"}'
MAX=200 call POST /clearing/batches "{\"strategy\":\"FIFO\",\"payment_ids\":[\"$P1\",\"$P2\"]}"; B2=$(field "d['id']")
echo "  -> payments released: the same two payments joined batch $B2"; echo
curl -s -o /dev/null -X POST "$API/clearing/batches/$B2/calculate"
MAX=0 call POST "/settlement/batches/$B2/run"; echo "  -> 202 Accepted, batch $(field "d['status']")"; wait_batch "$B2"
echo "  -> summary: $(curl -s "$API/settlement/batches/$B2/results" | python -c "import json,sys; print(json.load(sys.stdin)['summary'])")"; echo

echo "=== queue and attempts ==="
MAX=1200 call GET "/settlement/queue?bank_id=$B"
call GET "/payments/$P2/attempts"

echo "=== ledger and compensation (L10) ==="
MAX=700 call GET "/settlement/ledger?type=SETTLEMENT&payment_id=$P1"; ST=$(field "d['data'][0]['id']")
KEY=liq-$TAG-3 MAX=0 call POST "/accounts/$ACC_B/liquidity" '{"direction":"WITHDRAW","amount_minor":20000,"reason":"simulated: payee spent funds"}'
echo "  -> B balance $(bal $ACC_B)"; echo
call POST "/settlement/ledger/$ST/compensate" '{"reason":"simulated: settlement in error"}'
KEY=liq-$TAG-4 MAX=0 call POST "/accounts/$ACC_B/liquidity" '{"direction":"TOP_UP","amount_minor":20000,"reason":"simulated: payee refunded"}'
MAX=800 call POST "/settlement/ledger/$ST/compensate" '{"reason":"simulated: settlement in error"}'; CMP=$(field "d['id']")
echo "  -> balances A $(bal $ACC_A) B $(bal $ACC_B); payment status/reversed: $(curl -s $API/payments/$P1 | python -c "import json,sys; d=json.load(sys.stdin); print(d['status'], d['reversed'])")"; echo
call POST "/settlement/ledger/$ST/compensate" '{"reason":"again"}'
call POST "/settlement/ledger/$CMP/compensate" '{"reason":"undo the undo"}'
MAX=300 call GET "/settlement/ledger?account_id=$ACC_B&limit=2"; echo "  -> types newest first: $(field "[t['transaction_type'] for t in d['data']]"), next_cursor set: $(field "d['page']['next_cursor'] is not None")"; echo

echo "=== mark a stale RUNNING batch FAILED ==="
MAX=0 call POST /clearing/batches "{\"strategy\":\"FIFO\",\"payment_ids\":[\"$P2\"]}"; B3=$(field "d['id']")
curl -s -o /dev/null -X POST "$API/clearing/batches/$B3/calculate"
"$DOCKER" compose exec -T postgres psql -U clearset -d clearset -q -c "UPDATE settlement_batches SET status='RUNNING', started_at=now() WHERE id='$B3'" \
  && echo "setup: batch $B3 set RUNNING via psql (simulates a server crash mid-run; no runner holds its lock)"; echo
MAX=500 call POST "/settlement/batches/$B3/mark-failed" '{"reason":"simulated: runner crashed"}'
call POST "/settlement/batches/$B2/mark-failed" '{"reason":"not running"}'
