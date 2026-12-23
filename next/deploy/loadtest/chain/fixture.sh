#!/bin/bash
# Fixture of the full-chain load test on the running stack (stack.sh up):
# users, keys and groups by SQL, the accounts through the console API (their
# credentials are encrypted by the core), then the nodes restart. Run it again
# with other values to change C_ACCOUNTS or CONCURRENCY; existing rows stay.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd); . "$HERE/env.sh"
ACCOUNTS=${ACCOUNTS:-5000} B_GROUPS=${B_GROUPS:-50} C_ACCOUNTS=${C_ACCOUNTS:-100} USERS=${USERS:-2000} CONCURRENCY=${CONCURRENCY:-4} D_ACCOUNTS=${D_ACCOUNTS:-10}
q -v users="$USERS" -v b_groups="$B_GROUPS" -f "$HERE/fixture.sql"
(cd "$HERE/../../../e2e" && LT_CHAIN_ACCOUNTS=$((ACCOUNTS + D_ACCOUNTS)) LT_CHAIN_GROUP=910001 E2E_BASE_URL=$NODE1 E2E_ADMIN_EMAIL=admin@sub2api.localhost \
  E2E_ADMIN_PASSWORD="$(cat "$RUN/admin.pass")" E2E_MOCK_URL=$MOCK_URL E2E_MOCK_INTERNAL_URL=$MOCK_URL E2E_NODE_URLS=$NODE1,$NODE2 \
  go test -count=1 -run '^TestLoadtestChainAccounts$' -v .)
q -v b_groups="$B_GROUPS" -v c_accounts="$C_ACCOUNTS" -v d_accounts="$D_ACCOUNTS" -v concurrency="$CONCURRENCY" -f "$HERE/fixture_accounts.sql"
printf '{"accounts":%s,"b_groups":%s,"c_accounts":%s,"users":%s,"concurrency":%s}\n' "$ACCOUNTS" "$B_GROUPS" "$C_ACCOUNTS" "$USERS" "$CONCURRENCY" > "$RUN/fixture-$LT_DB.json"
bash "$HERE/stack.sh" nodes
