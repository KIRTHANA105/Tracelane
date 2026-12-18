#!/usr/bin/env bash
# Phase 6: what-if scenarios against BASE (http://localhost:8080 or :3000). All data simulated.
# A simulation runs on a stored snapshot and never changes the real data. Results are never deleted.
set -u
if [ $# -lt 2 ]; then echo "usage: $0 BASE_URL TAG   e.g. $0 http://localhost:8080 S1   (TAG makes codes unique, at most 8 letters/digits; use a new one per run)"; exit 2; fi
# Needs curl and python. Writes SIMULATED data into the running stack's database (not the test database):
# banks, payments, snapshots, scenarios and results are append-only, so a run leaves rows behind.
# Each run adds one stored snapshot per scenario created without base_snapshot_id (default cap: 1000).
cd "$(dirname "$0")/.."
TMPD=$(mktemp -d); trap 'rm -rf "$TMPD"' EXIT
BASE="$1"; TAG="$2"; API="$BASE/api/v1"; J='Content-Type: application/json'
call() {
  local method="$1" path="$2" body="${3:-}"
  echo "\$ curl -X $method $path${body:+ -d '$body'}"
  local args=(-s -D "$TMPD/h.txt" -o "$TMPD/b.txt" -w '%{http_code}' -X "$method" "$API$path")
  [ -n "$body" ] && args+=(-H "$J" --data-raw "$body")
  local code; code=$(curl "${args[@]}")
  echo "HTTP $code $(grep -i '^retry-after:' "$TMPD/h.txt" | tr -d '\r')"
  local size; size=$(wc -c < "$TMPD/b.txt")
  if [ "${MAX:-500}" -eq 0 ]; then :; elif [ "$size" -gt "${MAX:-500}" ]; then echo "$(head -c "${MAX:-500}" "$TMPD/b.txt")...(truncated, $size bytes)"; else cat "$TMPD/b.txt"; echo; fi
}
# show: run python on the last response (d); n maps ids to the demo's names.
show() { python -c "
import json,sys
d=json.load(open(sys.argv[1],encoding='utf-8')); n=dict(a.split('=') for a in sys.argv[3:])
exec(sys.argv[2])" "$TMPD/b.txt" "$1" "${NAMES[@]}"; echo; }
# jget EXPR: evaluate EXPR (d = the last response) and print it.
jget() { python -c "import json,sys; d=json.load(open(sys.argv[1],encoding='utf-8')); print(eval(sys.argv[2]))" "$TMPD/b.txt" "$1"; }
id_of() { python -c "import json,sys; d=json.load(sys.stdin); print(d.get('id') or d)"; }
post() { curl -s -X POST "$API$1" -H "$J" ${3:+-H "Idempotency-Key: $3"} --data-raw "$2" | id_of; }
pay() { post /payments "{\"external_ref\":\"SIM-$TAG-$4\",\"payer_bank_id\":\"$1\",\"payee_bank_id\":\"$2\",\"amount_minor\":$3,\"currency\":\"INR\"}" "k6-$TAG-$4"; }

echo "################ $API ################"
for X in A B C D; do
  b=$(post /banks "{\"bank_code\":\"H$X$TAG\",\"name\":\"Simulated Bank $X $TAG\"}")
  a=$(post /accounts "{\"bank_id\":\"$b\",\"currency\":\"INR\"}")
  eval "$X=$b; ACC_$X=$a"
  curl -s -o /dev/null -X POST "$API/accounts/$a/liquidity" -H "$J" -H "Idempotency-Key: k6-$TAG-fund$X" \
    --data-raw '{"direction":"TOP_UP","amount_minor":10000,"reason":"simulated demo funding"}'
done
P0=$(pay "$A" "$B" 6000 0); P1=$(pay "$B" "$C" 9000 1); P2=$(pay "$C" "$D" 5000 2)
P3=$(pay "$D" "$A" 7000 3); P4=$(pay "$A" "$C" 3000 4)
NAMES=("$P0=P0" "$P1=P1" "$P2=P2" "$P3=P3" "$P4=P4" "$A=A" "$B=B" "$C=C" "$D=D")
echo "setup: banks H{A,B,C,D}$TAG with 10000 paise each; payments P0 A->B 6000, P1 B->C 9000, P2 C->D 5000, P3 D->A 7000, P4 A->C 3000"
echo

echo "=== 1. a scenario stores a snapshot of the real data (the seed is required) ==="
MAX=0 call POST /scenarios "{\"name\":\"walkthrough $TAG\",\"seed\":42,\"horizon_slots\":6}"
SC=$(jget "d['id']")
show "print('  ->', d['disclaimer']); print('  snapshot', {k: d['snapshot'][k] for k in ('bank_count','payment_count','sha256')}, ' config_locked', d['config_locked'])"

echo "=== 2. disruptions are checked against the snapshot when they are added ==="
MAX=200 call POST "/scenarios/$SC/disruptions" "{\"type\":\"BANK_OUTAGE\",\"bank_id\":\"$B\",\"duration_slots\":2}"
MAX=200 call POST "/scenarios/$SC/disruptions" "{\"type\":\"PAYMENT_FAILURE\",\"payment_id\":\"$P3\"}"
MAX=200 call POST "/scenarios/$SC/disruptions" "{\"type\":\"LIQUIDITY_SHOCK\",\"bank_id\":\"$A\",\"amount_minor\":9000}"
echo "(not in the snapshot: a payment id that does not exist)"
MAX=400 call POST "/scenarios/$SC/disruptions" '{"type":"PAYMENT_FAILURE","payment_id":"00000000-0000-4000-8000-000000000000"}'
echo "(a bank that is not a bank of the snapshot)"
MAX=400 call POST "/scenarios/$SC/disruptions" '{"type":"LIQUIDITY_SHOCK","bank_id":"00000000-0000-4000-8000-000000000000","amount_minor":5}'
echo "(more than the balance: refused)"
MAX=400 call POST "/scenarios/$SC/disruptions" "{\"type\":\"LIQUIDITY_SHOCK\",\"bank_id\":\"$D\",\"amount_minor\":90000000}"
echo

echo "=== 3. analyze FIFO: baseline against disrupted, computed by the Python simulator ==="
MAX=0 call POST "/scenarios/$SC/analyze" '{"strategy":"FIFO"}'
show "s=d['simulation']
print('  saved', d['saved'], ' result_hash', d['result_hash'][:16]+'...', ' engine', d['engine_version'])
for k in ('baseline','disrupted'):
    m=s[k]['metrics']; print(f\"  {k:9} settled {m['settled_count']}/{m['payments_total']}  failed {m['failed_count']}  unsettled {m['unsettled_count']}  attempts {m['attempts_count']}  slots {s[k]['slots_run']}\")
print('  affected (SIMULATION_CONFIRMED):')
for p in s['affected']['payments']: print('    ', n[p['payment_id']], p['change'] if 'change' in p else '', p['baseline_status'], '->', p['disrupted_status'])
print('  ->', s['disclaimer'])"
FIRST_HASH=$(jget "d['result_hash']")

echo "=== 4. the same analysis again is a replay: same hash, nothing new saved ==="
MAX=0 call POST "/scenarios/$SC/analyze" '{"strategy":"FIFO"}'
show "print('  saved', d['saved'], ' replay', d['replay'])"
SAME=$(jget "d['result_hash']")
[ "$SAME" = "$FIRST_HASH" ] && echo "  replay hash equals the first hash: yes" || echo "  replay hash equals the first hash: NO"
echo

echo "=== 5. PRIORITY is a separate result of the same scenario ==="
MAX=0 call POST "/scenarios/$SC/analyze" '{"strategy":"PRIORITY"}'
show "print('  saved', d['saved'], ' result_hash', d['result_hash'][:16]+'...')"
MAX=0 call GET "/scenarios/$SC"
show "print('  results:', [(r['strategy'], r['result_hash'][:12]) for r in d['results']], ' config_locked', d['config_locked'])"
echo "(the stored result, byte for byte)"
MAX=0 call GET "/scenarios/$SC?strategy=FIFO"
show "print('  result hash', d['result']['result_hash'][:16]+'...', ' same as first:', d['result']['result_hash']=='$FIRST_HASH')"

echo "=== 6. after a result exists, the configuration is locked ==="
MAX=300 call POST "/scenarios/$SC/disruptions" "{\"type\":\"PAYMENT_DELAY\",\"payment_id\":\"$P0\",\"delay_slots\":1}"
echo "(a new scenario on the same snapshot can try the other idea)"
MAX=0 call GET "/scenarios/$SC" >/dev/null; SNAP=$(jget "d['snapshot']['id']")
MAX=0 call POST /scenarios "{\"name\":\"walkthrough $TAG, second idea\",\"seed\":42,\"horizon_slots\":6,\"base_snapshot_id\":\"$SNAP\"}"
SC2=$(jget "d['id']")
MAX=100 call POST "/scenarios/$SC2/disruptions" "{\"type\":\"PAYMENT_DELAY\",\"payment_id\":\"$P0\",\"delay_slots\":1}"
echo

echo "=== 7. strategies that are not built yet, and unknown ids ==="
MAX=300 call POST "/scenarios/$SC2/analyze" '{"strategy":"CP_SAT"}'
MAX=200 call GET "/scenarios/00000000-0000-4000-8000-000000000000"
MAX=200 call POST /scenarios '{"name":"no seed"}'
echo

echo "=== 8. the real data did not change: P0..P4 are still queued ==="
for p in "$P0" "$P1" "$P2" "$P3" "$P4"; do curl -s "$API/payments/$p" | python -c "import json,sys; d=json.load(sys.stdin); print('  ', d['external_ref'], d['status'])"; done
echo
echo "To see a result survive a restart: docker compose restart backend, then POST /scenarios/$SC/analyze again."
echo "(same hash, saved false). Snapshots, results and scenarios are never deleted: see docs/known-issues.md."
