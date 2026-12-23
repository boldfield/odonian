#!/usr/bin/env bash
# go_cache_trim_test.sh — trim_go_build_cache in agent.sh. The function is extracted from agent.sh
# and run against a fake `go` on PATH that answers `env GOCACHE` and records `clean -cache` calls.
set -uo pipefail
HARNESS_DIR="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
pass_count=0; fail_count=0
pass() { pass_count=$((pass_count + 1)); echo "  ✓ $1"; }
fail() { fail_count=$((fail_count + 1)); echo "  ✗ $1"; }
check() { if eval "$2"; then pass "$1"; else fail "$1"; fi; }

AGENT_ID=test
sed -n '/^# --- go build cache trim/,/^# --- end go build cache trim/p' "$HARNESS_DIR/agent.sh" > "$TMP/block.sh"
[ -s "$TMP/block.sh" ] || { echo "cannot extract block"; exit 1; }
# shellcheck disable=SC1091
source "$TMP/block.sh"

CACHE="$TMP/gocache"; CALLS="$TMP/calls"; FAKEBIN="$TMP/bin"
mkdir -p "$CACHE" "$FAKEBIN"
cat > "$FAKEBIN/go" <<'GO'
#!/usr/bin/env bash
case "$*" in
  "env GOCACHE") echo "$FAKE_GOCACHE" ;;
  "clean -cache") echo called >> "$FAKE_GO_CALLS"; exit "${FAKE_GO_CLEAN_RC:-0}" ;;
esac
GO
chmod +x "$FAKEBIN/go"
export FAKE_GOCACHE="$CACHE" FAKE_GO_CALLS="$CALLS"
BASE_PATH="$PATH"
PATH="$FAKEBIN:$BASE_PATH"
head -c 2097152 /dev/zero > "$CACHE/entry"   # 2 MiB

echo "=== go_cache_trim_test ==="
: > "$CALLS"; ODONIAN_GOCACHE_MAX_GIB=8 trim_go_build_cache > "$TMP/out" 2>&1; rc=$?
check "under the cap: returns 0" '[ "$rc" -eq 0 ]'
check "under the cap: no clean" '[ ! -s "$CALLS" ]'

: > "$CALLS"; ODONIAN_GOCACHE_MAX_GIB=0 trim_go_build_cache > "$TMP/out" 2>"$TMP/err"; rc=$?
check "over the cap: returns 0" '[ "$rc" -eq 0 ]'
check "over the cap: clean called exactly once" '[ "$(wc -l < "$CALLS")" -eq 1 ]'
check "over the cap: log line printed" 'grep -q "^\[test\] trimmed Go build cache (freed [0-9]* MB)$" "$TMP/out"'

: > "$CALLS"; ODONIAN_GOCACHE_MAX_GIB=1 trim_go_build_cache > "$TMP/out" 2>&1
check "override honoured: 1 GiB cap leaves a 2 MiB cache alone" '[ ! -s "$CALLS" ]'

: > "$CALLS"; FAKE_GO_CLEAN_RC=1 ODONIAN_GOCACHE_MAX_GIB=0 trim_go_build_cache > "$TMP/out" 2>"$TMP/err"; rc=$?
check "clean failure: returns 0" '[ "$rc" -eq 0 ]'
check "clean failure: reported on stderr" '[ -s "$TMP/err" ] && [ ! -s "$TMP/out" ]'

: > "$CALLS"; FAKE_GOCACHE="$TMP/missing" ODONIAN_GOCACHE_MAX_GIB=0 trim_go_build_cache > "$TMP/out" 2>&1; rc=$?
check "missing cache dir: returns 0, no clean" '[ "$rc" -eq 0 ] && [ ! -s "$CALLS" ]'

# Without go: PATH holds only a dir with the few tools the function needs.
NOGO="$TMP/nogo"; mkdir -p "$NOGO"
for t in du cut; do ln -s "$(command -v $t)" "$NOGO/$t"; done
PATH="$NOGO"
ODONIAN_GOCACHE_MAX_GIB=0 trim_go_build_cache > "$TMP/out" 2>&1; rc=$?
PATH="$BASE_PATH"
check "no go on PATH: returns 0 with no output" '[ "$rc" -eq 0 ] && [ ! -s "$TMP/out" ]'

echo "$pass_count passed, $fail_count failed"
[ "$fail_count" -eq 0 ]
