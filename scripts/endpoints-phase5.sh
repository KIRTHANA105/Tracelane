#!/usr/bin/env bash
# Phase 5: graph analysis endpoints against BASE (http://localhost:8080 or :3000). All data simulated.
# Findings are POTENTIAL exposure: graph reachability never proves that one payment depends on another.
set -u
if [ $# -lt 2 ]; then echo "usage: $0 BASE_URL TAG   e.g. $0 http://localhost:8080 R1   (TAG makes codes unique, at most 8 letters/digits; use a new one per run)"; exit 2; fi
# Needs curl and python. Writes SIMULATED data into the running stack's database (not the test database).
# Stops the analysis container for a moment to show the 503, then starts it again.
cd "$(dirname "$0")/.."
TMPD=$(mktemp -d)
BASE="$1"; TAG="$2"; API="$BASE/api/v1"; J='Content-Type: application/json'
DOCKER="${DOCKER:-$(command -v docker || echo "/c/Program Files/Docker/Docker/resources/bin/docker.exe")}"
STOPPED=""; trap '[ -n "$STOPPED" ] && "$DOCKER" compose start analysis >/dev/null 2>&1; rm -rf "$TMPD"' EXIT
call() {
  local method="$1" path="$2" body="${3:-}"
  echo "\$ curl -X $method $path${body:+ -d '$body'}"
  local args=(-s -D "$TMPD/h.txt" -o "$TMPD/b.txt" -w '%{http_code}' -X "$method" "$API$path")
  [ -n "$body" ] && args+=(-H "$J" --data-raw "$body")
  local code; code=$(curl "${args[@]}")
  echo "HTTP $code $(grep -i '^retry-after:' "$TMPD/h.txt" | tr -d '\r')"
  local size; size=$(wc -c < "$TMPD/b.txt")
  if [ "$size" -gt "${MAX:-500}" ]; then echo "$(head -c "${MAX:-500}" "$TMPD/b.txt")...(truncated, $size bytes)"; else cat "$TMPD/b.txt"; echo; fi
}
# show: run python on the last response (d) with the demo's payment names (n).
show() { python -c "
import json,sys
d=json.load(open(sys.argv[1],encoding='utf-8')); n=dict(a.split('=') for a in sys.argv[3:])
exec(sys.argv[2])" "$TMPD/b.txt" "$1" "${NAMES[@]}"; echo; }
post() { curl -s -X POST "$API$1" -H "$J" ${3:+-H "Idempotency-Key: $3"} --data-raw "$2" | python -c "import json,sys; d=json.load(sys.stdin); print(d.get('id') or d)"; }
pay() { post /payments "{\"external_ref\":\"SIM-$TAG-$4\",\"payer_bank_id\":\"$1\",\"payee_bank_id\":\"$2\",\"amount_minor\":$3,\"currency\":\"INR\"}" "k5-$TAG-$4"; }

echo "################ $API ################"
for X in A B C D; do
  b=$(post /banks "{\"bank_code\":\"G$X$TAG\",\"name\":\"Simulated Bank $X $TAG\"}")
  a=$(post /accounts "{\"bank_id\":\"$b\",\"currency\":\"INR\"}")
  eval "$X=$b; ACC_$X=$a"
done
curl -s -o /dev/null -X POST "$API/accounts/$ACC_A/liquidity" -H "$J" -H "Idempotency-Key: k5-$TAG-fund" \
  --data-raw '{"direction":"TOP_UP","amount_minor":11000,"reason":"simulated demo funding"}'
P0=$(pay "$A" "$D" 1000 0); P1=$(pay "$A" "$B" 30000 1); P2=$(pay "$B" "$C" 20000 2)
P3=$(pay "$C" "$A" 15000 3); P4=$(pay "$C" "$D" 4000 4); P5=$(pay "$A" "$B" 5000 5)
NAMES=("$P0=P0" "$P1=P1" "$P2=P2" "$P3=P3" "$P4=P4" "$P5=P5" "$A=A" "$B=B" "$C=C" "$D=D")
echo "setup: banks G{A,B,C,D}$TAG, A funded with 11000 paise"
echo "payments: P0 A->D 1000, P1 A->B 30000, P2 B->C 20000, P3 C->A 15000, P4 C->D 4000, P5 A->B 5000   (cycle A->B->C->A)"
BATCH=$(post /clearing/batches "{\"strategy\":\"FIFO\",\"payment_ids\":[\"$P0\",\"$P2\"]}")
curl -s -o /dev/null -X POST "$API/clearing/batches/$BATCH/calculate"; curl -s -o /dev/null -X POST "$API/settlement/batches/$BATCH/run"
for i in $(seq 1 150); do st=$(curl -s "$API/clearing/batches/$BATCH" | python -c "import json,sys; print(json.load(sys.stdin)['status'])"); [ "$st" = RUNNING ] && sleep 0.2 || break; done
for p in "$P0" "$P2"; do curl -s "$API/payments/$p" | python -c "import json,sys; d=json.load(sys.stdin); print('  after a batch of P0 and P2:', d['external_ref'], d['status'], d['status_reason'] or '')"; done
echo

echo "=== affected payments: what could the DELAYED P2 (B->C) hold up? ==="
MAX=300 call GET "/analysis/affected-payments?payment_id=$P2"
show "print('  ->', d['disclaimer'])
for p in d['affected_payments']: print(f\"     hop {p['hop']}  {n[p['payment_id']]} {n[p['payer']['bank_id']]}->{n[p['payee']['bank_id']]} {p['amount_minor']:>6}  via {'>'.join(n[v] for v in p['via']):8} {p['label']}\")
print('     summary', d['summary'])"
MAX=0 call GET "/analysis/affected-payments?payment_id=$P2&max_depth=1"
show "print('  -> depth 1:', [n[p['payment_id']] for p in d['affected_payments']])"

echo "=== bank exposure: C ==="
MAX=0 call GET "/analysis/banks/$C/exposure"
show "p=d['position']; print('  -> position', {k:p[k] for k in ('available_balance_minor','open_outgoing_minor','open_incoming_minor','shortfall_minor','shortfall_if_no_incoming_minor')})
for s in ('downstream','upstream'): print('     '+s, [(n[x['payment_id']],x['hop']) for x in d[s]['payments']], {x['label'] for x in d[s]['payments']})
for c in d['cycles']['items']: print('     cycle', '->'.join(n[b] for b in c['bank_ids']), [([n[i] for i in s['payment_ids']], s['total_minor']) for s in c['steps']], c['label'])"

echo "=== network ==="
for q in "" "?status=SETTLED"; do
  MAX=0 call GET "/analysis/network$q"
  show "mine={k for k,v in n.items() if len(v)==1}
print('  -> whole network:', {k:d['snapshot'][k] for k in ('bank_count','payment_count')}, 'statuses', sorted(d['totals']['by_status']))
for x in d['nodes']:
  if x['bank_id'] in mine: print(f\"     bank {n[x['bank_id']]}: balance {x['available_balance_minor']:>6}  open out {x['open_outgoing_minor']:>6}  open in {x['open_incoming_minor']:>6}  insufficient_liquidity {x['insufficient_liquidity']}\")
for e in d['edges']:
  if e['payer_bank_id'] in mine: print(f\"     edge {n[e['payer_bank_id']]}->{n[e['payee_bank_id']]}: {[n[i] for i in e['payment_ids']]} {e['by_status']}\")"
done

echo "=== errors ==="
call GET "/analysis/affected-payments"
call GET "/analysis/affected-payments?payment_id=$P0"
call GET "/analysis/affected-payments?payment_id=00000000-0000-4000-8000-000000000000"
call GET "/analysis/network?status=QUEUED"
call GET "/analysis/banks/00000000-0000-4000-8000-000000000000/exposure"
call POST "/analysis/network" '{}'
echo

echo "=== analysis service down ==="
STOPPED=1; "$DOCKER" compose stop analysis >/dev/null 2>&1 && echo "setup: docker compose stop analysis"
call GET "/analysis/network"
call GET "/ready"
"$DOCKER" compose start analysis >/dev/null 2>&1 && STOPPED="" && echo "setup: docker compose start analysis"
for i in $(seq 1 60); do [ "$(curl -s -o /dev/null -w '%{http_code}' "$API/analysis/network")" = 200 ] && break; sleep 0.5; done
MAX=0 call GET "/analysis/network"
