#!/usr/bin/env bash
# Start/stop the MySQL and MariaDB containers used by integration tests.
set -euo pipefail
cd "$(dirname "$0")/.."

start() { # name image port client
  local name=$1 image=$2 port=$3 client=$4
  if [[ -z $(docker ps -q -f "name=^${name}$") ]]; then
    docker rm -f "$name" >/dev/null 2>&1 || true
    docker run -d --name "$name" -e MYSQL_ROOT_PASSWORD=omasql -e MARIADB_ROOT_PASSWORD=omasql \
      -p "127.0.0.1:${port}:3306" "$image" >/dev/null
  fi
  for _ in $(seq 1 90); do
    docker exec "$name" "$client" -uroot -pomasql -e 'select 1' >/dev/null 2>&1 && break
    sleep 1
  done
  docker exec -i "$name" "$client" --default-character-set=utf8mb4 -uroot -pomasql < testdata/fixture.sql
  echo "$name ready on 127.0.0.1:${port}"
}

case "${1:-up}" in
  up)
    start omasql-test-mysql mysql:8.4 33306 mysql
    start omasql-test-mariadb mariadb:10.11 33307 mariadb
    ;;
  down)
    docker rm -f omasql-test-mysql omasql-test-mariadb >/dev/null 2>&1 || true
    ;;
  *) echo "usage: $0 up|down" >&2; exit 2 ;;
esac
