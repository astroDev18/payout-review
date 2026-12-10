#!/usr/bin/env bash
# Run before a prospect demo: loads a fresh batch on the hosted site, checks it scored with zero
# false approvals, and that every guided case the walkthrough opens exists. Exits 1 on any miss.
#   tools/predemo.sh [https://payout-review-b020-api.fly.dev]
# With a password gate, set DEMO_PASSWORD; it is sent as HTTP basic auth and never printed.
set -euo pipefail
BASE="${1:-https://payout-review-b020-api.fly.dev}"
AUTH=()
if [ -n "${DEMO_PASSWORD:-}" ]; then AUTH=(-u "demo:${DEMO_PASSWORD}"); fi
fail() { echo "FAIL: $*"; exit 1; }

curl -fsS "$BASE/health" >/dev/null || fail "the API isn't healthy"
curl -fsS "${AUTH[@]}" -o /dev/null "$BASE/app/" || fail "the app doesn't load (password?)"
echo "Loading a fresh batch (this scores it too, up to a few minutes)..."
curl -fsS "${AUTH[@]}" -X POST "$BASE/demo/batches" -o /dev/null --max-time 300 || fail "the generator didn't make a batch"
REPORT=$(curl -fsS "${AUTH[@]}" "$BASE/demo/eval.json") || fail "no eval report"
FALSE=$(jq -r '.summary.false_approvals' <<<"$REPORT")
[ "$FALSE" = "0" ] || fail "$FALSE false approval(s) in the fresh batch"
TOKEN=$(curl -fsS "${AUTH[@]}" "$BASE/demo/token?user=ops-admin" | jq -r .token)
for ID in $(jq -r '.guide | to_entries[] | .value' <<<"$REPORT"); do
  STATUS=$(curl -s -o /dev/null -w "%{http_code}" -H "Authorization: Bearer $TOKEN" "$BASE/cases/$ID")
  [ "$STATUS" = "200" ] || fail "guided case $ID answers $STATUS"
done
echo "Ready: zero false approvals, $(jq -r '.guide | length' <<<"$REPORT") guided cases present, batch $(jq -r '.batch' <<<"$REPORT")."
