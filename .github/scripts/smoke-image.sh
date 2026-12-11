#!/usr/bin/env bash
set -euo pipefail

docker network create --internal librecosta-backend
docker network connect --alias librecosta-postgres librecosta-backend "$POSTGRES_CONTAINER"
docker exec -i "$POSTGRES_CONTAINER" psql -X -U postgres -d postgres -f - < deploy/database/provision.sql
docker exec "$POSTGRES_CONTAINER" psql -X -U postgres -d postgres \
  -c "ALTER ROLE harvest_migrator PASSWORD 'release-fixture'" \
  -c "ALTER ROLE harvest_runtime PASSWORD 'release-fixture'"

export HARVEST_IMAGE=harvest:local
export HARVEST_CONFIG="$RUNNER_TEMP/center.yaml"
docker compose -f deploy/compose.yaml config --quiet
docker compose -f deploy/worker.compose.yaml config --quiet
sed 's/<migrator-password>/release-fixture/' deploy/migrate.example.yaml > "$RUNNER_TEMP/migrate.yaml"
docker run --rm --network librecosta-backend \
  -v "$RUNNER_TEMP/migrate.yaml:/run/migrate.yaml:ro" "$HARVEST_IMAGE" \
  migrate up --config /run/migrate.yaml
docker exec -i "$POSTGRES_CONTAINER" psql -X -U harvest_migrator -d harvest -f - < deploy/database/grants.sql

sed '/^  workers:/,$d; s/<runtime-password>/release-fixture/; s/<dedicated-admin-operator-token>/release-fixture-operator-credential/' deploy/center.example.yaml > "$HARVEST_CONFIG"
docker compose -f deploy/compose.yaml up -d --no-build --wait --wait-timeout 75
curl -fsS http://127.0.0.1:8080/readyz
docker compose -f deploy/compose.yaml exec -T harvest /harvest healthcheck --config /etc/harvest/center.yaml
docker compose -f deploy/compose.yaml down
