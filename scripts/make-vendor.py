#!/usr/bin/env python3
"""
Assemble a Go `vendor/` directory from local git clones of our dependencies.

Why: the build sandbox has no access to proxy.golang.org or any Go module
proxy — only github.com / codeload.github.com. We therefore clone each
dependency at its pinned tag (see scripts/bootstrap-deps.sh) and vendor the
exact packages that the import graph needs. The result is a fully
hermetic, offline-buildable repository: `go build -mod=vendor` never
touches the network.

Usage: python3 scripts/make-vendor.py /tmp/deps
"""
import os
import re
import shutil
import sys

DEPS_DIR = sys.argv[1] if len(sys.argv) > 1 else "/tmp/deps"
VENDOR = os.path.join(os.path.dirname(__file__), "..", "vendor")

GOOS = "linux"
GOARCH = "amd64"
GOVER = (1, 22)

# module path -> (clone dir, version)
MODULES = {
    "github.com/golang-jwt/jwt/v5": ("golang-jwt_jwt", "v5.2.1"),
    "github.com/gorilla/websocket": ("gorilla_websocket", "v1.5.3"),
    "github.com/jackc/pgx/v5": ("jackc_pgx", "v5.7.1"),
    "github.com/jackc/pgpassfile": ("jackc_pgpassfile", "v1.0.0"),
    "github.com/jackc/pgservicefile": ("pgservicefile", "v0.0.0-20240606120523-5a60cdf6a761"),
    "github.com/jackc/puddle/v2": ("jackc_puddle", "v2.2.2"),
    "golang.org/x/crypto": ("golang_crypto", "v0.31.0"),
    "golang.org/x/sync": ("golang_sync", "v0.10.0"),
    "golang.org/x/sys": ("golang_sys", "v0.28.0"),
    "golang.org/x/text": ("golang_text", "v0.21.0"),
}

ROOTS = [
    "github.com/golang-jwt/jwt/v5",
    "github.com/gorilla/websocket",
    "github.com/jackc/pgx/v5/pgxpool",
    "golang.org/x/crypto/argon2",
]

GOOSES = {"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js",
          "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows"}
GOARCHES = {"386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64",
            "mips", "mipsle", "mips64", "mips64le", "mips64p32", "mips64p32le",
            "ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x",
            "sparc", "sparc64", "wasm"}

IMPORT_RE = re.compile(r'^\s*(?:_\s+)?"([^"]+)"', re.M)
BUILD_RE = re.compile(r'^//go:build\s+(.+)$', re.M)


def parse_imports(path):
    src = open(path, encoding="utf-8", errors="replace").read()
    imports = set()
    # crude but adequate: collect import strings in the whole file
    for m in re.finditer(r'"(github\.com/[^"]+|golang\.org/x/[^"]+)"', src):
        imports.add(m.group(1))
    return imports


def file_tags_ok(filename, content):
    """Approximate go build-constraint evaluation for GOOS/GOARCH."""
    base = filename[:-3]
    if filename.endswith("_test.go"):
        return False
    parts = base.split("_")
    for p in parts[1:]:
        if p in GOOSES and p != GOOS:
            return False
        if p in GOARCHES and p != GOARCH:
            return False
    m = BUILD_RE.search(content)
    if m:
        if not eval_build(m.group(1)):
            return False
    return True


def eval_build(expr):
    """Tiny evaluator for the common build-tag expressions."""
    tokens = re.findall(r'[()!]|&&|\|\||[A-Za-z0-9_.]+', expr)
    pos = [0]

    def peek():
        return tokens[pos[0]] if pos[0] < len(tokens) else None

    def take():
        t = peek()
        pos[0] += 1
        return t

    def primary():
        t = take()
        if t == "(":
            v = or_expr()
            take()  # ")"
            return v
        if t == "!":
            return not primary()
        return ident_value(t)

    def and_expr():
        v = primary()
        while peek() == "&&":
            take()
            v = primary() and v
        return v

    def or_expr():
        v = and_expr()
        while peek() == "||":
            take()
            v = and_expr() or v
        return v

    def ident_value(t):
        if t == GOOS or t == GOARCH or t == "gc":
            return True
        if t == "unix":
            return GOOS in ("aix", "android", "darwin", "dragonfly", "freebsd",
                            "illumos", "ios", "linux", "netbsd", "openbsd", "solaris")
        if t in ("cgo", "purego", "appengine", "gccgo", "race", "msan", "asan"):
            return False
        m = re.match(r"go1\.(\d+)", t)
        if m:
            return (1, int(m.group(1))) <= GOVER
        return False  # unknown arch/os tags (s390x, arm64, ...) -> false

    return or_expr()


def module_of(pkg):
    """Return (module, rel) for an import path."""
    best = None
    for mod in MODULES:
        if pkg == mod or pkg.startswith(mod + "/"):
            if best is None or len(mod) > len(best):
                best = mod
    if best is None:
        return None, None
    rel = pkg[len(best):].lstrip("/")
    return best, rel


def collect():
    needed = {}  # module -> set of package rel paths ("" = root)
    queue = list(ROOTS)
    seen = set()
    while queue:
        pkg = queue.pop()
        if pkg in seen:
            continue
        seen.add(pkg)
        mod, rel = module_of(pkg)
        if mod is None:
            print(f"FATAL: import outside known modules: {pkg}")
            sys.exit(1)
        srcdir = os.path.join(DEPS_DIR, MODULES[mod][0])
        if rel:
            srcdir = os.path.join(srcdir, rel.replace("/", os.sep))
        if not os.path.isdir(srcdir):
            print(f"FATAL: package dir missing: {pkg} -> {srcdir}")
            sys.exit(1)
        needed.setdefault(mod, set()).add(rel)
        for f in sorted(os.listdir(srcdir)):
            if not f.endswith(".go"):
                continue
            full = os.path.join(srcdir, f)
            content = open(full, encoding="utf-8", errors="replace").read()
            if not file_tags_ok(f, content):
                continue
            for imp in parse_imports(full):
                m, _ = module_of(imp)
                if m and imp not in seen:
                    queue.append(imp)
    return needed


def copy_files():
    needed = collect()
    if os.path.isdir(VENDOR):
        shutil.rmtree(VENDOR)
    modules_txt = []
    for mod in sorted(needed):
        clone, version = MODULES[mod]
        go_mod_path = os.path.join(DEPS_DIR, clone, "go.mod")
        go_directive = "1.16"
        if os.path.exists(go_mod_path):
            mm = re.search(r"^go\s+(\d+\.\d+)", open(go_mod_path).read(), re.M)
            if mm:
                go_directive = mm.group(1)
        modules_txt.append(f"# {mod} {version}")
        modules_txt.append(f"## explicit; go {go_directive}")
        srcroot = os.path.join(DEPS_DIR, clone)
        for rel in sorted(needed[mod]):
            pkg = mod + ("/" + rel if rel else "")
            modules_txt.append(pkg)
            dst = os.path.join(VENDOR, pkg.replace("/", os.sep))
            src = os.path.join(srcroot, rel) if rel else srcroot
            os.makedirs(dst, exist_ok=True)
            copied = 0
            for f in sorted(os.listdir(src)):
                if (f.endswith(".go") and not f.endswith("_test.go")) or f.endswith(".s"):
                    shutil.copy2(os.path.join(src, f), os.path.join(dst, f))
                    copied += 1
                elif f.startswith("LICENSE") or f == "PATENTS":
                    if rel == "" or rel.count("/") == 0 or True:
                        shutil.copy2(os.path.join(src, f), os.path.join(dst, f))
            if copied == 0:
                print(f"WARN: no go files copied for {pkg}")
    with open(os.path.join(VENDOR, "modules.txt"), "w") as fh:
        fh.write("\n".join(modules_txt) + "\n")
    total = sum(len(files) for _, _, files in os.walk(VENDOR))
    print(f"vendor assembled: {len(needed)} modules, {total} files")


if __name__ == "__main__":
    copy_files()
