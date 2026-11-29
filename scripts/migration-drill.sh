#!/usr/bin/env bash
set -euo pipefail

# The storage migration tests create isolated v0, v1 and v2 fixtures, migrate
# each to the current app schema (v6), reopen the result, verify WAL/backup
# manifests, and inject failpoints to prove transactional rollback.

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$ROOT_DIR"

echo "migration-drill: app DB v0/v1/v2 -> v6, WAL/backup verification, failpoint rollback"
go test -count=1 -v ./internal/storage -run '^TestMigrate'
echo "migration-drill: PASS"
