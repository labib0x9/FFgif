#!/usr/bin/env bash
# Runs the Postman tests with Newman against a running ffgif API.
#
#   ./postman/run.sh                                  # two random seeded users
#   USER_A_EMAIL=.. USER_B_EMAIL=.. ./postman/run.sh  # chosen users
#   ./postman/run.sh --env-var runDestructive=true    # extra args go to newman
#
# Needs: node (npx), the API on BASE_URL, and seeded data (bootstrap seed).
# Users are read from Postgres with psql and the PG_* values in .env.
set -euo pipefail

cd "$(dirname "$0")/.."
BASE_URL="${BASE_URL:-http://localhost:8080}"
USER_PASSWORD="${USER_PASSWORD:-Password123!}" # bootstrap seed's password

if [[ -z "${USER_A_EMAIL:-}" || -z "${USER_B_EMAIL:-}" ]]; then
  if [[ -f .env ]]; then set -a; . ./.env; set +a; fi
  # Random users each run keep clear of the 5-per-15-minutes login limit
  # per email. Each needs at least two saved private GIFs.
  emails=$(PGPASSWORD="${PG_PASSWORD:-}" psql -h "${PG_ADDRESS:-localhost}" -p "${PG_PORT:-5432}" \
    -U "${PG_USER:-ffgif}" -d "${PG_NAME:-ffgif}" -At -v ON_ERROR_STOP=1 -c "
      SELECT u.email FROM users u
      WHERE u.email LIKE '%@ffgif.local' AND u.email <> 'anonymous@ffgif.local'
        AND u.is_verified AND u.deleted_at IS NULL
        AND (SELECT count(*) FROM gifs g
             WHERE g.user_id = u.id AND g.persist AND g.status = 'private' AND NOT g.is_public) >= 2
      ORDER BY random() LIMIT 2;")
  USER_A_EMAIL=$(sed -n 1p <<<"$emails")
  USER_B_EMAIL=$(sed -n 2p <<<"$emails")
  if [[ -z "$USER_A_EMAIL" || -z "$USER_B_EMAIL" ]]; then
    echo "No seeded users found. Run the bootstrap seed, or set USER_A_EMAIL and USER_B_EMAIL." >&2
    exit 1
  fi
fi

echo "Testing $BASE_URL as A=$USER_A_EMAIL B=$USER_B_EMAIL"
mkdir -p postman/results

npx --yes newman@6 run postman/ffgif.postman_collection.json \
  -e postman/ffgif.local.postman_environment.json \
  --env-var "baseUrl=$BASE_URL" \
  --env-var "userA_email=$USER_A_EMAIL" --env-var "userA_password=$USER_PASSWORD" \
  --env-var "userB_email=$USER_B_EMAIL" --env-var "userB_password=$USER_PASSWORD" \
  --reporters cli,junit --reporter-junit-export postman/results/junit.xml \
  "$@"
