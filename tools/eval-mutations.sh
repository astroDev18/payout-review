#!/usr/bin/env bash
# The eval's deliberate breaks: each switched on in a -tags mutation build of the API, with the
# family that must catch it. A break the eval doesn't fail on is itself a failure. The normal
# build is restored at the end.
set -u
cd "$(dirname "$0")/.."

# mutation|what the eval must fail on (a regular expression). An unapproved rejection is also refused
# by the case lifecycle guard, so the API answers 409 and the batch stops at the first chargeback.
cases=(
  "unknown_settled|A. Unknown processor status failed"
  "case_per_withdrawal|A. Unknown processor status failed"
  "reject_without_approver|D. Reject pending withdrawals failed|processor event .*: (409|500)"
  "not_available_as_no|family C enrichment differs"
)
status=0
for entry in "${cases[@]}"; do
  mutation="${entry%%|*}" family="${entry#*|}"
  GO_TAGS=mutation EVAL_MUTATION="$mutation" docker compose up -d --build --wait api >/dev/null 2>&1
  output=$(docker compose run --rm batch 2>&1)
  if [ $? -ne 0 ] && grep -Eq "$family" <<<"$output"; then
    echo "caught   $mutation (the eval failed on $family)"
  else
    echo "MISSED   $mutation: the eval didn't fail on $family"
    status=1
  fi
done
GO_TAGS= EVAL_MUTATION= docker compose up -d --build --wait api >/dev/null 2>&1
exit $status
