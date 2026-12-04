#!/usr/bin/env bash
# Builds the isolated environment the README demo is recorded in: a seeded
# SQLite shop database, a connections file and the Tokyo Night palette.
# Nothing in your own config, history or theme is touched.
#   usage: docs/demo/setup.sh [dir]   (default /tmp/omasql-demo)
set -euo pipefail
d=${1:-/tmp/omasql-demo}
here=$(cd "$(dirname "$0")" && pwd)
rm -rf "$d"
mkdir -p "$d/config/omasql" "$d/state/omarchy/current/theme" "$d/data"
sqlite3 "$d/shop.sqlite" < "$here/seed.sql"
cp "$d/shop.sqlite" "$d/shop-prod.sqlite"
cp "$here/colors.toml" "$d/state/omarchy/current/theme/colors.toml"
cat > "$d/config/omasql/connections.toml" <<TOML
[[connection]]
id     = "shop"
name   = "shop"
group  = "Local"
engine = "sqlite"
path   = "$d/shop.sqlite"

[[connection]]
id     = "shop-prod"
name   = "shop"
group  = "Production"
env    = "production"
color  = "red"
engine = "sqlite"
path   = "$d/shop-prod.sqlite"
TOML
echo "$d"
