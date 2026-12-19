#!/bin/sh
BASE="$(cd "$(dirname "$0")/.." && pwd)"
export ADDR="${ADDR:-:18080}"
mkdir -p "$BASE/bin"
exec "$BASE/bin/partition-platform" >> "$BASE/server.log" 2>&1
