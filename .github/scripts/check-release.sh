#!/usr/bin/env bash
set -euo pipefail
for suite in center worker; do
  database="${suite}_native_test"
  docker exec "$POSTGRES_CONTAINER" createdb -U postgres "$database"
  cat > "$RUNNER_TEMP/$suite-migrate.yaml" <<EOF
database:
  host: 127.0.0.1
  name: $database
  port: 5432
  user: postgres
  password: release-fixture
  tls_mode: disable
EOF
  ./bin/harvest migrate up --config "$RUNNER_TEMP/$suite-migrate.yaml"
  cp "$RUNNER_TEMP/$suite-migrate.yaml" "$RUNNER_TEMP/$suite.yaml"
  cat >> "$RUNNER_TEMP/$suite.yaml" <<EOF
http:
  listen: 127.0.0.1:18080
auth:
  operators:
    - name: operator
      token: release-integration-operator-credential
EOF
done
task check:native "TEST_CONFIG=$RUNNER_TEMP/center.yaml"
task check:native:workers "TEST_CONFIG=$RUNNER_TEMP/worker.yaml"
