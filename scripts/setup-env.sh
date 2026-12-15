#!/usr/bin/env bash
set -euo pipefail

if ! command -v psql >/dev/null 2>&1 || ! command -v redis-server >/dev/null 2>&1; then
  sudo DEBIAN_FRONTEND=noninteractive apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq postgresql postgresql-client redis-server
fi

sudo pg_ctlcluster 16 main start >/dev/null 2>&1 || sudo service postgresql start >/dev/null 2>&1 || true
sudo service redis-server start >/dev/null 2>&1 || redis-server --daemonize yes >/dev/null 2>&1 || true

sudo -u postgres psql -tc "SELECT 1 FROM pg_roles WHERE rolname='soloapi'" | grep -q 1 || \
  sudo -u postgres psql -c "CREATE ROLE soloapi WITH LOGIN PASSWORD 'soloapi';"
sudo -u postgres psql -tc "SELECT 1 FROM pg_database WHERE datname='soloapi'" | grep -q 1 || \
  sudo -u postgres createdb -O soloapi soloapi
sudo -u postgres psql -tc "SELECT 1 FROM pg_database WHERE datname='soloapi_test'" | grep -q 1 || \
  sudo -u postgres createdb -O soloapi soloapi_test

go mod download
(cd web && npm ci)
