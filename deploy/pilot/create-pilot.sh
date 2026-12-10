#!/usr/bin/env bash
# Creates one operator's pilot on Fly: an app, a Managed Postgres cluster (automated daily backups
# and point-in-time recovery), a volume for the write-once audit history, and fresh secrets. Every
# name carries the operator's slug, and nothing is shared with the demo or another operator.
#
#   deploy/pilot/create-pilot.sh <operator-slug> <region> <fly-org>            # prints the plan
#   deploy/pilot/create-pilot.sh <operator-slug> <region> <fly-org> --apply    # creates it (billed)
#
# Secrets are generated here and piped to `fly secrets import`: they are never printed or written
# to disk. The database's connection string goes from `fly mpg attach` straight to the app.
set -euo pipefail

slug="${1:?operator slug, e.g. acme}"
region="${2:?Fly region, e.g. iad}"
org="${3:?Fly organization}"
apply="${4:-}"

[[ "$slug" =~ ^[a-z0-9-]{2,20}$ ]] || { echo "slug: 2-20 of a-z, 0-9 and -" >&2; exit 2; }
app="pilot-$slug-api"
cluster="pilot-$slug-db"
here="$(cd "$(dirname "$0")" && pwd)"
config="$here/generated/$slug.toml"

run() {
  echo "+ $*"
  if [[ "$apply" == "--apply" ]]; then "$@"; fi
}

echo "Pilot for $slug in $region (org $org): app $app, database $cluster"
[[ "$apply" == "--apply" ]] || echo "Dry run: nothing is created. Add --apply to create it (Fly bills these)."

mkdir -p "$here/generated"
sed -e "s/__APP__/$app/" -e "s/__REGION__/$region/" "$here/api.toml.template" > "$config"
echo "Wrote $config"

run fly apps create "$app" --org "$org"

# Managed Postgres prints its connection string with the password: discard it here, and let
# attach set DATABASE_URL on the app as a secret.
echo "+ fly mpg create --name $cluster --org $org --region $region --plan Basic > /dev/null"
[[ "$apply" == "--apply" ]] && fly mpg create --name "$cluster" --org "$org" --region "$region" --plan Basic > /dev/null
if [[ "$apply" == "--apply" ]]; then
  cluster_id="$(fly mpg list --org "$org" --json | python3 -c "import json,sys; print(next(c['id'] for c in json.load(sys.stdin) if c['name'] == '$cluster'))")"
  run fly mpg attach "$cluster_id" -a "$app"
else
  echo "+ fly mpg attach <cluster id of $cluster> -a $app"
fi

run fly volumes create audit --app "$app" --region "$region" --size 3 --snapshot-retention 60 --yes

# Fresh, random secrets, straight into Fly's secret store.
echo "+ fly secrets import -a $app --stage  (TOKEN_SECRET, PROVIDER_WEBHOOK_SECRET, generated)"
if [[ "$apply" == "--apply" ]]; then
  printf 'TOKEN_SECRET=%s\nPROVIDER_WEBHOOK_SECRET=%s\n' "$(openssl rand -hex 32)" "$(openssl rand -hex 32)" \
    | fly secrets import -a "$app" --stage > /dev/null
fi

run fly deploy --config "$config" --ha=false

cat <<EOF

Next, by hand:
  1. The first admin (password typed at the prompt, never on the command line):
       fly ssh console -a $app -C "accounts first-admin <their.user.id>"
     They sign in at https://$app.fly.dev/app/ and enrol an authenticator app, then add everyone else.
  2. Uptime: add https://$app.fly.dev/health to the UPTIME_URLS repository variable (see
     .github/workflows/uptime.yml), and set ERROR_WEBHOOK_URL with fly secrets set -a $app.
  3. Prove a restore: deploy/pilot/restore-drill.sh $cluster (see docs/data-protection.md).
  4. Connect the operator (the integration checklist). It starts in shadow mode: account
     actions are applied by a person (OPERATOR_ADMIN=manual), documents and messages are off.
       - The admin issues an API key per system on Settings > Accounts; each goes into that
         system's own secret store, never email or chat.
       - Load existing customers: backfill -file customers.ndjson -check, then with -api.
       - Their processor: an adapter spec from its partner docs, keys in PROCESSOR_KEYS_<NAME>.
       - Write-backs, once admincheck passes on their sandbox:
           fly secrets import -a $app   (OPERATOR_ADMIN=http, OPERATOR_ADMIN_URL and
           OPERATOR_ADMIN_TOKEN, one per line on stdin: never the token on the command line)
     Integrations (/app/integrations) shows each one live, quiet or off.
EOF
