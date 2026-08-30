#!/usr/bin/env bash
# Clone the exact dependency versions used by vendor/ (for reproducibility
# when vendor/ needs to be regenerated). Offline-sandbox friendly: all
# sources are fetched from github.com via git.
set -ex
DEPS=${1:-/tmp/deps}
mkdir -p "$DEPS" && cd "$DEPS"

clone() { git clone -q --depth 1 --branch "$2" "https://github.com/$1" "$3" || true; }

clone gorilla/websocket       v1.5.3  gorilla_websocket
clone golang-jwt/jwt          v5.2.1  golang-jwt_jwt
clone jackc/pgx               v5.7.1  jackc_pgx
clone jackc/puddle            v2.2.2  jackc_puddle
clone jackc/pgpassfile        v1.0.0  jackc_pgpassfile
clone golang/crypto           v0.31.0 golang_crypto      # x/crypto mirror
clone golang/sync             v0.10.0 golang_sync        # x/sync mirror
clone golang/text             v0.21.0 golang_text        # x/text mirror
clone golang/sys              v0.28.0 golang_sys         # x/sys mirror
# pgservicefile has no tags: clone default branch (single commit)
git clone -q --depth 1 https://github.com/jackc/pgservicefile pgservicefile || true

# vendor/ qovluğunu yenidən yığ
python3 "$(dirname "$0")/make-vendor.py" "$DEPS"
