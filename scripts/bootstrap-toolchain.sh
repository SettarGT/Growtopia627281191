#!/usr/bin/env bash
# Bootstrap the Go toolchain from source when only github.com/codeload.github.com
# is reachable (no proxy.golang.org, no release assets).
#
# Chain: go1.4.3 (C bootstrap) -> go1.19.13 -> go1.21.13 -> go1.22.12 (final)
# Rationale: since Go 1.5 the compiler is written in Go, so we need an old
# C-bootstrap first; each newer release requires a minimum bootstrap version.
set -ex

SRC=/opt/src
cd "$SRC"

build() { # $1=dir $2=tarball
  rm -rf "$1"
  mkdir -p "$1"
  tar xzf "$2" -C "$1" --strip-components=1
  cd "$1/src"
  env GOROOT_BOOTSTRAP="$3" CGO_ENABLED=0 ./make.bash
  cd "$SRC"
}

# ---------- 1) go1.4.3 : the only version whose compiler is plain C ----------
build go1.4 go1.4.3.tar.gz /usr
# NOTE: do NOT delete go1.4/pkg here - it holds the 6g/6l tool binaries
# required to bootstrap go1.19.

# ---------- 2) go1.19.13 (bootstrapped from go1.4) ----------
build go1.19 go1.19.13.tar.gz "$SRC/go1.4"
rm -rf go1.4

# ---------- 3) go1.21.13 (adds log/slog, needed by the server) ----------
build go1.21 go1.21.13.tar.gz "$SRC/go1.19"
rm -rf go1.19

# ---------- 4) go1.22.12 : final toolchain ----------
build go1.22 go1.22.12.tar.gz "$SRC/go1.21"
rm -rf go1.21

# ---------- install ----------
sudo rm -rf /usr/local/go
sudo cp -r "$SRC/go1.22" /usr/local/go
sudo ln -sf /usr/local/go/bin/go /usr/local/bin/go
sudo ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt
rm -rf "$SRC/go1.22"
go version
echo "TOOLCHAIN-READY"
