#!/bin/bash
# Checks sql/ask-db.sql in a throwaway Postgres container: nothing touches the server's own databases or roles.
set -euo pipefail
cd "$(dirname "$0")/../.."
PG_IMAGE=${PG_IMAGE:-postgres:19-alpine}
name=ask-db-sql-test-$$
docker run -d --rm --name "$name" -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=test -e POSTGRES_DB=app "$PG_IMAGE" >/dev/null
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
for _ in $(seq 60); do
  docker exec "$name" pg_isready -h 127.0.0.1 -U postgres -d app -q 2>/dev/null && break
  sleep 1
done
psql() { docker exec -i "$name" psql -X -q -U postgres -d app -v ON_ERROR_STOP=1 "$@"; }
psql < tests/sql/setup.sql
psql -v schema=api -v authenticator=authenticator -v web_roles=web_user < sql/ask-db.sql
psql -v schema=api -v authenticator=authenticator -v web_roles=web_user < sql/ask-db.sql   # runs twice cleanly
psql < tests/sql/checks.sql
psql < tests/sql/pre-request.sql
tests/sql/postgrest.sh "$(docker port "$name" 5432/tcp | head -1 | sed 's/.*://')"
