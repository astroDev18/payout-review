#!/usr/bin/env bash
# Proves a backup restores: restore it next to the live database, then check the restored copy's
# audit history against the write-once export with auditcheck (every event present, unedited,
# the hash chain unbroken). The live database is never touched.
#
#   deploy/pilot/restore-drill.sh local
#       The local compose stack: pg_dump, restore into a scratch database, auditcheck, drop it.
#   deploy/pilot/restore-drill.sh fly <cluster-id> <RFC3339 time> [--apply]
#       A pilot: point-in-time restore into a new, separately billed cluster. Dry run without
#       --apply. Destroy the restored cluster afterwards (the last line printed says how).
set -euo pipefail
cd "$(dirname "$0")/../.."

case "${1:-}" in
local)
  scratch="restore_drill"
  compose=(docker compose)
  echo "Dumping the local database"
  "${compose[@]}" exec -T db pg_dump -U payout_review -d payout_review -Fc > /tmp/payout-review-drill.dump
  "${compose[@]}" exec -T db psql -U payout_review -d postgres -qc "DROP DATABASE IF EXISTS $scratch WITH (FORCE)" -c "CREATE DATABASE $scratch"
  echo "Restoring into $scratch"
  "${compose[@]}" exec -T db pg_restore -U payout_review -d "$scratch" --no-owner --role=payout_review < /tmp/payout-review-drill.dump
  rm -f /tmp/payout-review-drill.dump
  for table in audit_events cases decisions; do
    live=$("${compose[@]}" exec -T db psql -U payout_review -d payout_review -Atc "SELECT count(*) FROM $table")
    restored=$("${compose[@]}" exec -T db psql -U payout_review -d "$scratch" -Atc "SELECT count(*) FROM $table")
    echo "$table: live $live, restored $restored"
  done
  echo "Checking the restored audit history against the write-once export"
  status=0
  "${compose[@]}" --profile jobs run --rm \
    -e DATABASE_URL="postgres://payout_review:local-only-password@db:5432/$scratch?sslmode=disable" auditcheck || status=$?
  "${compose[@]}" exec -T db psql -U payout_review -d postgres -qc "DROP DATABASE $scratch WITH (FORCE)"
  [ "$status" = 0 ] && echo "Restore drill passed." || echo "Restore drill FAILED: see auditcheck above."
  exit "$status"
  ;;
fly)
  cluster="${2:?cluster id (fly mpg list)}"
  at="${3:?RFC3339 time to restore to, e.g. 2026-11-28T09:00:00Z}"
  name="drill-$(date +%Y%m%d%H%M)"
  echo "+ fly mpg restore $cluster --pitr-time $at --name $name"
  if [ "${4:-}" != "--apply" ]; then
    echo "Dry run. Add --apply to restore (a new cluster, billed until destroyed)."
    exit 0
  fi
  fly mpg restore "$cluster" --pitr-time "$at" --name "$name"
  cat <<EOF
When fly mpg status shows it ready:
  1. fly mpg proxy <new cluster id> --local-port 16432
  2. In another terminal, with the pilot's audit export copied locally (fly ssh sftp get /audit):
       DATABASE_URL=<the restored cluster's URL via localhost:16432> AUDIT_EXPORT_DIR=./audit go run ./cmd/auditcheck
     Events after the restore time show as "never exported" only if the export ran after it.
  3. Record the result in docs/data-protection.md, then: fly mpg destroy <new cluster id>
EOF
  ;;
*)
  echo "usage: $0 local | fly <cluster-id> <RFC3339 time> [--apply]" >&2
  exit 2
  ;;
esac
