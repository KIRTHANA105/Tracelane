#!/usr/bin/env bash
# Phase 3 (step 5a): batch endpoints against BASE (http://localhost:8080 or :3000). All data simulated.
set -u
if [ $# -lt 2 ]; then echo "usage: $0 BASE_URL TAG   e.g. $0 http://localhost:8080 R1   (TAG makes codes unique; use a new one per run)"; exit 2; fi
# Needs curl and python. Writes SIMULATED data into the running stack's database (not the test database).
cd "$(dirname "$0")/.."
TMPD=$(mktemp -d); trap 'rm -rf "$TMPD"' EXIT
BASE="$1"; TAG="$2"; API="$BASE/api/v1"; J='Content-Type: application/json'
DOCKER="${DOCKER:-$(command -v docker || echo "/c/Program Files/Docker/Docker/resources/bin/docker.exe")}"
call() {
  local method="$1" path="$2" body="${3:-}"
  echo "\$ curl -X $method $path${body:+ -d '$body'}"
  local args=(-s -D "$TMPD/h.txt" -o "$TMPD/b.txt" -w '%{http_code}' -X "$method" "$API$path")
  [ -n "$body" ] && args+=(-H "$J" --data-raw "$body")
  local code; code=$(curl "${args[@]}")
  echo "HTTP $code $(grep -i '^location:' "$TMPD/h.txt" | tr -d '\r')"
  LAST=$(cat "$TMPD/b.txt")
  if [ ${#LAST} -gt ${MAX:-900} ]; then echo "${LAST:0:${MAX:-900}}...(truncated, ${#LAST} bytes)"; else echo "$LAST"; fi
  echo
}
field() { python -c "import json,sys; d=json.loads(sys.argv[1]); print(eval(sys.argv[2]))" "$LAST" "$1"; }
wait_batch() { # batch id: the run is asynchronous (202); poll until the batch leaves RUNNING
  local i st=""
  for i in $(seq 1 150); do
    st=$(curl -s "$API/clearing/batches/$1" | python -c "import json,sys; d=json.load(sys.stdin); print(d['status'], (d.get('failure_reason') or ''))")
    case "$st" in RUNNING*) sleep 0.2 ;; *) break ;; esac
  done
  echo "  -> polled GET /clearing/batches/{id} $i time(s): $st"
}
pay() { # from to amount priority ref -> payment id
  curl -s -X POST "$API/payments" -H "$J" -H "Idempotency-Key: k5a-$TAG-$5" \
    --data-raw "{\"external_ref\":\"SIM-$TAG-$5\",\"payer_bank_id\":\"$1\",\"payee_bank_id\":\"$2\",\"amount_minor\":$3,\"currency\":\"INR\",\"priority\":$4}" \
    | python -c "import json,sys; d=json.load(sys.stdin); print(d['id'])"
}

echo "################ $API ################"
for X in A B C; do
  b=$(curl -s -X POST "$API/banks" -H "$J" --data-raw "{\"bank_code\":\"S$X$TAG\",\"name\":\"Simulated Bank $X $TAG\"}" | python -c "import json,sys; print(json.load(sys.stdin)['id'])")
  a=$(curl -s -X POST "$API/accounts" -H "$J" --data-raw "{\"bank_id\":\"$b\",\"currency\":\"INR\"}" | python -c "import json,sys; print(json.load(sys.stdin)['id'])")
  eval "$X=$b; ACC_$X=$a"
done
echo "setup: banks S{A,B,C}$TAG created with INR accounts; funding A with 50000 paise from SIMFUND through the liquidity API"
curl -s -o /dev/null -X POST "$API/accounts/$ACC_A/liquidity" -H "$J" -H "Idempotency-Key: k5a-$TAG-fund" \
  --data-raw '{"direction":"TOP_UP","amount_minor":50000,"reason":"simulated demo funding"}' \
  && echo "  ok: A balance $(curl -s $API/accounts/$ACC_A | python -c "import json,sys; print(json.load(sys.stdin)['available_balance_minor'])")"
P1=$(pay "$B" "$C" 40000 5 1)   # B->C first by priority, but B has 0 until P2 settles
P2=$(pay "$A" "$B" 50000 3 2)   # A->B settles in pass 1
P3=$(pay "$C" "$A" 100000 1 3)  # C->A never has enough
echo "payments: P1 B->C 40000 (prio 5)=$P1  P2 A->B 50000 (prio 3)=$P2  P3 C->A 100000 (prio 1)=$P3"
echo
IDS="[\"$P1\",\"$P2\",\"$P3\"]"

call POST /clearing/batches "{\"strategy\":\"FEASIBLE_FIRST\",\"payment_ids\":$IDS}"
call POST /clearing/batches "{\"strategy\":\"RANDOM\",\"payment_ids\":$IDS}"
MAX=700 call POST /clearing/batches "{\"strategy\":\"PRIORITY\",\"batch_ref\":\"SIM-DEMO-$TAG\",\"payment_ids\":$IDS}"; BID=$(field "d['id']")
call POST /clearing/batches "{\"strategy\":\"FIFO\",\"payment_ids\":[\"$P1\"]}"
call POST "/settlement/batches/$BID/run"
MAX=1800 call POST "/clearing/batches/$BID/calculate"
echo "  -> clearing: $(field "{k: d['clearing'][k] for k in ['gross_total_minor','bilateral_net_total_minor','multilateral_net_total_minor','savings_minor','savings_percent']}")"
echo "  -> schedule (PRIORITY): $(field "d['schedule']")"
echo
call POST "/clearing/batches/$BID/calculate"
call GET "/clearing/batches?status=CALCULATED&limit=1"
MAX=300 call POST "/settlement/batches/$BID/run"
echo "  -> 202 Accepted, batch $(field "d['status']"); the passes run in the background"
wait_batch "$BID"
echo
call POST "/settlement/batches/$BID/run"
MAX=400 call GET "/settlement/batches/$BID/results"
echo "  -> summary: $(field "d['summary']")"
python - "$LAST" <<'PY'
import json,sys
d=json.loads(sys.argv[1])
print("  -> attempts in execution order:")
for a in d['attempts']:
    print(f"     seq {a['seq']}  pass {a['pass_no']}  attempt {a['attempt_no']}  {a['payment_id'][:8]}  {a['result']:8} {a['reason'] or ''}")
print("  -> outcomes:")
for o in d['outcomes']:
    print(f"     {o['external_ref']:14} {o['amount_minor']:>7}  {o['result']:8} status={o['payment_status']:8} settled_in_pass={o['settled_in_pass']} delay_ms={o['delay_ms']}")
PY
echo
echo "balances after run: A=$(curl -s $API/accounts/$ACC_A | python -c "import json,sys; print(json.load(sys.stdin)['available_balance_minor'])") B=$(curl -s $API/accounts/$ACC_B | python -c "import json,sys; print(json.load(sys.stdin)['available_balance_minor'])") C=$(curl -s $API/accounts/$ACC_C | python -c "import json,sys; print(json.load(sys.stdin)['available_balance_minor'])")"
echo
call GET "/clearing/batches?stauts=RUNNING"
call GET "/clearing/batches/00000000-0000-4000-8000-000000000000"
call DELETE "/clearing/batches/$BID"
