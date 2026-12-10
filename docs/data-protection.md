# Data protection: backups, restores, encryption, secrets

## Backups and point-in-time recovery

| | Hosted demo | A pilot |
|---|---|---|
| Database | Postgres on a Fly volume (unmanaged) | Fly Managed Postgres, one cluster per operator |
| Backups | Daily volume snapshots, kept 5 days, plus one before every migration | Daily backups by Fly, plus point-in-time recovery within the plan's window |
| Restore | A new volume from a snapshot | `fly mpg restore --pitr-time` into a new cluster; the live one is untouched |
| Audit history copy | Hash-chained segments on the app's volume (write-once files) | The same, on its own volume with 60 days of snapshots |

## Proving a restore

`deploy/pilot/restore-drill.sh` restores a backup next to the live database, never over it, then
runs `auditcheck` on the restored copy. That is the test that matters: every audit event is
present, none was edited, and the hash chain matches the write-once copy, so a restore that
silently lost or changed history fails.

**Local drill, 2026-11-28** (`restore-drill.sh local`, the compose stack after ten eval batches):

```
audit_events: live 46435, restored 46435
cases: live 5718, restored 5718
decisions: live 50, restored 50
11 segments, 46435 events verified
The audit history matches its write-once copy.
Restore drill passed.
```

**A pilot** runs `restore-drill.sh fly <cluster-id> <time> --apply` before go-live and then every
quarter, and records the date and result here. Not yet run: no pilot cluster exists.

## Encryption

- **At rest:** Fly volumes are encrypted. The demo database's volume reports `encrypted: true`
  (`fly volumes show vol_r1je3o9gl8xd96zr -a payout-review-b020-db --json`). Managed Postgres
  clusters are encrypted at rest by Fly.
- **In transit:** HTTPS only (`force_https`), and Postgres over Fly's private, encrypted network.

## Secrets

- Only in Fly's secret store. The pilot script generates `TOKEN_SECRET` and
  `PROVIDER_WEBHOOK_SECRET` and pipes them to `fly secrets import`, and the database's connection
  string goes from `fly mpg attach` straight to the app. Neither is printed or written to disk.
- Nothing secret is in the repository: the local stack uses passwords marked `local-only`, and CI
  runs gitleaks over the whole history on every push.
- Passwords are stored as bcrypt hashes; authenticator secrets as the base32 key, in the database
  only. A reset clears both.
