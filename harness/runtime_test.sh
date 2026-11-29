#!/usr/bin/env bash
# runtime_test.sh — runtime selection in agent.sh: runtime_of / account_of for Muse, Codex and
# Claude models (exact matching), and the startup refusal when a model is in both lists.
set -uo pipefail
HARNESS_DIR="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
pass_count=0; fail_count=0
pass() { pass_count=$((pass_count + 1)); echo "  ✓ $1"; }
fail() { fail_count=$((fail_count + 1)); echo "  ✗ $1"; }
check() { if eval "$2"; then pass "$1"; else fail "$1"; fi; }

AGENT_ID=test
export AGENT_MUSE_MODELS="muse-wonder-full-1.0,muse-other-1.0"
export AGENT_CODEX_MODELS="gpt-5.5,gpt-6-astra"
sed -n '/^# --- per-account backend availability/,/^# --- research admission/p' "$HARNESS_DIR/agent.sh" > "$TMP/block.sh"
[ -s "$TMP/block.sh" ] || { echo "cannot extract block"; exit 1; }
# shellcheck disable=SC1091
source "$TMP/block.sh"

echo "=== runtime_test ==="
check "muse model -> muse runtime" '[ "$(runtime_of muse-wonder-full-1.0)" = muse ]'
check "muse model -> meta account" '[ "$(account_of muse-wonder-full-1.0)" = meta ]'
check "codex model -> codex runtime" '[ "$(runtime_of gpt-5.5)" = codex ]'
check "codex model -> openai account" '[ "$(account_of gpt-5.5)" = openai ]'
check "claude model -> claude runtime" '[ "$(runtime_of opus)" = claude ]'
check "claude model -> anthropic account" '[ "$(account_of opus)" = anthropic ]'
check "muse matching is exact" '[ "$(runtime_of muse-wonder-1.0)" = claude ] && [ "$(account_of muse-wonder-1.0)" != meta ]'
check "unset muse list changes nothing" '[ "$(AGENT_MUSE_MODELS="" runtime_of muse-wonder-full-1.0)" = claude ]'

echo "Startup refuses a model in both lists"
BIN="$TMP/bin"; mkdir -p "$BIN"
printf '#!/usr/bin/env bash\necho "$*" >> "%s/calls"\nexit 0\n' "$TMP" > "$BIN/odonian"
chmod +x "$BIN/odonian"
: > "$TMP/calls"
out="$(PATH="$BIN:$PATH" ODONIAN_HOME="$TMP/home" ODONIAN_PROJECT=p AGENT_MUSE_MODELS="a,gpt-5.5" AGENT_CODEX_MODELS="gpt-5.5" \
  timeout 20 "$HARNESS_DIR/agent.sh" --model x --kind review slot 2>&1 >/dev/null)"; rc=$?
check "exits non-zero" '[ "$rc" -ne 0 ] && [ "$rc" -ne 124 ]'
check "names the model on stderr" 'case "$out" in *gpt-5.5*) true ;; *) false ;; esac'
check "no claim request was made" '! grep -q "claim" "$TMP/calls"'

echo "$pass_count passed, $fail_count failed"
[ "$fail_count" -eq 0 ]
