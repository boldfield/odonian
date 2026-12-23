#!/usr/bin/env bash
# agent.sh — the unified Odonian fleet engine. One loop, parameterized:
#   --model <tier>            the model this agent claims + runs (e.g. haiku, opus)
#   --kind  <implement|review|merge>  implement = worker, review = reviewer, merge = merger (non-LLM).
#                                      LLM prompts resolve as prompts/<delivery_mode>/<track>/<kind>.md.
#   [slot]                    stable slot name -> persistent agent id + dedicated worktree(s)
#
# PROJECT SCOPE (from $ODONIAN_PROJECT):
#   a project uuid  -> SINGLE-project mode: pinned to that board + $ODONIAN_REPO (back-compat).
#   "all" or empty  -> MULTI-project mode: poll GET /projects?claimable=&model=&kind= (v0.4.0+),
#                      shuffle, and drain every project that has matching work — cloning each
#                      project's repo on demand and standing up a per-(slot,repo) worktree (a
#                      worktree can't span repositories). Optional $ODONIAN_PROJECTS (comma-sep
#                      ids) restricts which projects multi-mode will touch.
#                      local_commit workers/reviewers reject multi-project mode; use a UUID.
#
# Run it straight from the repo's harness/ dir. Code + prompts live next to this script (the dir is
# resolved from this script's own path, and still works if invoked via a symlink); the prompt is read
# FRESH each dispatch. STATE — env, agent ids, repo clones, worktrees — lives under $ODONIAN_HOME
# (~/.odonian) and is NOT versioned. Ctrl-C can interrupt in-flight work; it does not guarantee a drain.
#
# NOTE: assumes each repo's default branch is `main` (matches the implement prompt). master-default repos
# need the prompt parameterized — not supported yet.
#
# NOTE: requires `odonian` CLI to be on PATH for board discovery and polling.
set -uo pipefail
set -m

# --- resolve our REAL directory, even when invoked via a symlink in ~/.odonian ---
_src="${BASH_SOURCE[0]}"
while [ -h "$_src" ]; do
  _d="$(cd -P "$(dirname "$_src")" && pwd)"; _src="$(readlink "$_src")"; [[ $_src != /* ]] && _src="$_d/$_src"
done
HARNESS_DIR="$(cd -P "$(dirname "$_src")" && pwd)"

ODONIAN_HOME="${ODONIAN_HOME:-$HOME/.odonian}"
# Source the env file if present (local fleet). In k8s the config arrives via the container env and
# there is no file — so don't hard-fail when it's absent.
# shellcheck source=/dev/null
[ -f "$ODONIAN_HOME/env" ] && source "$ODONIAN_HOME/env"

# --- parse args ---
MODEL="" KIND="" SLOT=""
while [ $# -gt 0 ]; do
  case "$1" in
    --model) MODEL="${2:?}"; shift 2 ;;
    --kind)  KIND="${2:?}";  shift 2 ;;
    -h|--help) echo "usage: agent.sh --model <tier> --kind <implement|review|merge> [slot]"; exit 0 ;;
    *) SLOT="$1"; shift ;;
  esac
done
case "${KIND:?--kind required}" in implement|review|merge) ;; *) echo "kind must be implement|review|merge" >&2; exit 1 ;; esac

# A model routed to two runtimes is ambiguous: refuse to start, before anything is claimed.
if [ -n "${AGENT_MUSE_MODELS:-}" ] && [ -n "${AGENT_CODEX_MODELS:-}" ]; then
  IFS=, read -ra _muse_models <<<"$AGENT_MUSE_MODELS"
  for _m in "${_muse_models[@]}"; do
    [ -n "$_m" ] || continue
    case ",$AGENT_CODEX_MODELS," in
      *",$_m,"*) echo "model $_m is listed in both AGENT_MUSE_MODELS and AGENT_CODEX_MODELS" >&2; exit 1 ;;
    esac
  done
fi

export AGENT_MODEL="$MODEL"

# ============================== GLOBAL SCHEDULING ==============================
# One comparator orders every candidate the fleet can start, at every priority value: priority
# DESCENDING, task created_at ASCENDING, task ID ASCENDING. All allowed projects are compared as one
# set before anything is dispatched; there is no project shuffle and no per-project head-of-line pick.
# (The server's `next` and the TUI apply the same comparator within a project.)
#
# Candidate rows are US-separated (a non-whitespace separator, so an empty field never collapses):
#   <priority, 20-digit zero-padded><created_at, normalized><task id><model><project id><repo>
# The zero-padded priority and the fixed-width created_at make a byte-wise `LC_ALL=C sort` an exact
# integer / timestamp comparison, independent of locale and of sort's numeric parsing (priorities
# above 1000 — server-generated Move-to-front values — are ordinary integers, never special cased).
US=$'\037'
ALLOW="${ODONIAN_PROJECTS:-}"   # optional comma-separated project id allowlist (MULTI mode)
in_allow() { [ -z "$ALLOW" ] && return 0; case ",$ALLOW," in *",$1,"*) return 0 ;; *) return 1 ;; esac; }

# Sort candidate rows on stdin by the comparator above.
sort_candidates() { LC_ALL=C sort -t "$US" -k1,1r -k2,2 -k3,3; }

# Emit candidate rows for the claimable kind-$2 tasks of project $1 (repo $3 is carried through).
# The integer priority is quoted before jq sees it so a large value is never rounded through a
# float; a missing priority means the default 500. created_at is normalized to a fixed-width UTC
# form (fraction right-padded to 9 digits) because RFC 3339 trims trailing fractional zeros, which
# would otherwise misorder 12:00:00Z against 12:00:00.5Z; a stamp that isn't plain UTC is kept as is.
project_candidates() {
  local pid="$1" kind="$2" repo="${3:-}" tasks_json
  tasks_json="$(odonian tasks --project "$pid" --claimable --kind "$kind" --json 2>/dev/null)" || return 0
  printf '%s' "$tasks_json" | sed -E 's/"priority":[[:space:]]*([0-9]+)/"priority":"\1"/g' \
    | jq -r --arg pid "$pid" --arg repo "$repo" --arg us "$US" '
        def ts: . as $s
          | (capture("^(?<base>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\\.(?<frac>[0-9]+))?(Z|\\+00:00)$") // null) as $m
          | if $m == null then $s else $m.base + "." + ((($m.frac // "") + "000000000")[0:9]) + "Z" end;
        def pad: if test("^[0-9]{1,20}$") then ("00000000000000000000" + .)[-20:] else "00000000000000000500" end;
        .[]? | [ ((.priority // 500) | tostring | pad), ((.created_at // "") | ts), .id, (.model // ""), $pid, $repo ]
        | join($us)' 2>/dev/null
}

# Emit the globally sorted candidate rows of kind $1 across every allowed project that reports
# claimable work. $2 = "repo" restricts to projects with a repo (clone-based worker/reviewer MULTI).
global_candidates() {
  local kind="$1" need_repo="${2:-}" pid prepo
  while IFS="$US" read -r pid prepo; do
    [ -n "$pid" ] || continue
    in_allow "$pid" || continue
    project_candidates "$pid" "$kind" "$prepo"
  done < <(odonian projects --claimable --kind "$kind" --json 2>/dev/null \
      | jq -r --arg us "$US" --arg need "$need_repo" '.[]? | select($need != "repo" or ((.repo // "") != "")) | [.id, (.repo // "")] | join($us)' 2>/dev/null) \
    | sort_candidates
}

# ============================== MERGE-KIND (REPO-LESS) ==============================
# Merge tasks are handled via REST API (internal/forge) and need NO local repo, NO worktree.
# Run as a separate early loop before any clone/worktree setup, then exit.
if [ "$KIND" = "merge" ]; then
  ROLE="merger"
  DEFAULT_SLOT="merger-1"
  SLOT="${SLOT:-${AGENT_SLOT:-$DEFAULT_SLOT}}"

  ID_DIR="$ODONIAN_HOME/agents"; ID_FILE="$ID_DIR/$SLOT.id"
  mkdir -p "$ID_DIR"
  [ -s "$ID_FILE" ] || echo "$SLOT-$(hostname -s)-$(od -An -N3 -tx1 /dev/urandom | tr -d ' ')" > "$ID_FILE"
  export AGENT_ID="$(cat "$ID_FILE")"

  MULTI=0
  case "${ODONIAN_PROJECT:-}" in ""|all|ALL) MULTI=1 ;; esac

  STOP=0
  request_stop() {
    [ "$STOP" -eq 1 ] && return
    STOP=1
    echo "[$AGENT_ID] stop requested — exiting the $ROLE loop. Check PR and task state if a merge was interrupted."
    trap - INT TERM
  }
  trap request_stop INT TERM

  nap() { sleep "$1" & wait $! 2>/dev/null; }

  merge_one() {
    local task_id="$1"
    odonian merge "$task_id"
  }

  # ---- SINGLE-PROJECT MERGE MODE ----
  if [ "$MULTI" = 0 ]; then
    echo "[$AGENT_ID] merger (merge/SINGLE) @ project $ODONIAN_PROJECT; polling"
    while true; do
      [ "$STOP" -eq 1 ] && break
      task_id=$(odonian next --project "$ODONIAN_PROJECT" --kind merge --claim 2>/dev/null)
      if [ -n "$task_id" ]; then
        echo "[$AGENT_ID] $(date '+%H:%M:%S') merging…"
        merge_one "$task_id"
      else
        echo "[$AGENT_ID] $(date '+%H:%M:%S') nothing claimable (merge); sleeping 30s"; nap 30
      fi
    done
  else
    # ---- MULTI-PROJECT MERGE MODE ----
    echo "[$AGENT_ID] merger (merge/MULTI) @ $ODONIAN_URL${ALLOW:+ (allow: $ALLOW)}; discovering work across projects"
    while true; do
      [ "$STOP" -eq 1 ] && break
      # Compare every claimable merge task across all allowed projects as one set (priority desc,
      # created_at asc, id asc) and try them in that order. ODONIAN_SELECTED_TASK_ID pins `next` to
      # the chosen task, so a race or a newer task can never make it claim a different one: it
      # reports nothing claimable and we fall through to the next candidate.
      candidates=()
      while IFS= read -r _row; do candidates+=("$_row"); done < <(global_candidates merge)
      if [ "${#candidates[@]}" -eq 0 ]; then
        echo "[$AGENT_ID] $(date '+%H:%M:%S') no claimable merge work in any project; sleeping 30s"; nap 30; continue
      fi

      worked=0
      for _row in "${candidates[@]}"; do
        [ "$STOP" -eq 1 ] && break
        IFS="$US" read -r _ _ task_id _ pid _ <<< "$_row"
        [ -n "$task_id" ] || continue
        claimed_id=$(ODONIAN_SELECTED_TASK_ID="$task_id" odonian next --project "$pid" --kind merge --claim 2>/dev/null)
        if [ -n "$claimed_id" ]; then
          echo "[$AGENT_ID] $(date '+%H:%M:%S') merging on project [${pid:0:8}]…"
          merge_one "$claimed_id"
          worked=1
          break
        fi
      done
      [ "$STOP" -eq 1 ] && break
      [ "$worked" -eq 0 ] && { echo "[$AGENT_ID] $(date '+%H:%M:%S') candidate tasks raced away; sleeping 10s"; nap 10; }
    done
  fi
  exit 0
fi

# ============================== IMPLEMENT/REVIEW KIND (WORKTREE-DEPENDENT) ==============================
if [ "$KIND" = "review" ]; then
  ROLE="reviewer"
  if [ -n "$MODEL" ]; then
    DEFAULT_SLOT="${MODEL}-rev-1"
  else
    DEFAULT_SLOT="reviewer-1"
  fi
  SLOT="${SLOT:-${AGENT_SLOT:-$DEFAULT_SLOT}}"
else
  ROLE="worker"
  if [ -n "$MODEL" ]; then
    DEFAULT_SLOT="${MODEL}-1"
  else
    DEFAULT_SLOT="worker-1"
  fi
  SLOT="${SLOT:-${AGENT_SLOT:-$DEFAULT_SLOT}}"
fi

# Delivery mode check
DELIVERY_MODE="${ODONIAN_DELIVERY_MODE:-pull_request}"
case "$DELIVERY_MODE" in pull_request|local_commit) ;; *) echo "delivery mode must be pull_request or local_commit" >&2; exit 1 ;; esac

# The prompt is keyed on all three axes — delivery_mode, track, kind — as PATH dimensions:
#   prompts/<delivery_mode>/<track>/<kind>.md
# No special-casing: a new mode/track/kind is just a file. A combo with no prompt (e.g.
# local_commit + design) resolves to a missing path; the caller blocks the task with a note
# and sleeps before continuing, so it cannot keep selecting the same incompatible task.
get_prompt_file() {
  local track="${1:-build}"
  local kind="$2"
  echo "$HARNESS_DIR/prompts/$DELIVERY_MODE/$track/$kind.md"
}

ID_DIR="$ODONIAN_HOME/agents"; ID_FILE="$ID_DIR/$SLOT.id"
REPOS_DIR="$ODONIAN_HOME/repos"     # per-repo clones (multi-mode); LRU-pruned by prune_repos_cache() to stay under $ODONIAN_HOME's emptyDir cap
mkdir -p "$ID_DIR"
[ -s "$ID_FILE" ] || echo "$SLOT-$(hostname -s)-$(od -An -N3 -tx1 /dev/urandom | tr -d ' ')" > "$ID_FILE"
export AGENT_ID="$(cat "$ID_FILE")"

# Mode: single (a uuid) vs multi (all/empty).
MULTI=0
case "${ODONIAN_PROJECT:-}" in ""|all|ALL) MULTI=1 ;; esac

# --- graceful stop ---
STOP=0
CLAUDE_PID=""   # pid (== pgid, via `set -m`) of the in-flight `claude -p`, if any
MON_PID=""      # pid (== pgid) of the in-flight lease-renewal monitor, if any
request_stop() {
  [ "$STOP" -eq 1 ] && return
  STOP=1
  echo "[$AGENT_ID] stop requested — stopping the in-flight $ROLE task and exiting."
  # The in-flight claude runs in its OWN process group (`set -m`, to shield it from the terminal's
  # Ctrl-C), so a group-kill aimed at the fleet's group never reaches it. TERM its group here so it
  # winds down WITH us — otherwise a force-kill of this agent would orphan the claude.
  [ -n "$CLAUDE_PID" ] && kill -TERM "-$CLAUDE_PID" 2>/dev/null || true
  trap - INT TERM
}
trap request_stop INT TERM

# --- helpers ---
norm_repo() { echo "$1" | sed -E 's#^(https://|git@)github\.com[:/]##; s#\.git$##'; }   # -> owner/repo
repo_slug() { norm_repo "$1" | tr '/' '-'; }                                            # -> owner-repo

# --- per-owner GitHub auth ---
# ~/.odonian/forge-tokens optionally pairs a repo OWNER with a PAT (lines: "owner=token"; # comments
# ok). The worker uses the matching token to clone/push/gh for that owner's repos; with no entry it
# falls back to the operator's default gh auth. Git creds stay in the worker, never in Odonian.
# (chmod 600 it — it holds tokens.)
FORGE_TOKENS="${FORGE_TOKENS:-$ODONIAN_HOME/forge-tokens}"
token_for_owner() {
  [ -f "$FORGE_TOKENS" ] || return 0
  # case-insensitive owner match — GitHub owners are case-insensitive (fAIctory == faictory), and the
  # owner derived from the repo URL may differ in case from the forge-tokens entry.
  local val
  val=$(sed -E 's/[[:space:]]*#.*$//' "$FORGE_TOKENS" 2>/dev/null \
        | grep -iE "^[[:space:]]*$1[[:space:]]*=" | head -1 | sed -E 's/^[^=]*=[[:space:]]*//; s/[[:space:]]*$//')
  # tolerate a token wrapped in surrounding quotes ("ghp_…" or 'ghp_…') — a common copy-paste slip
  # that yields HTTP 401 Bad credentials otherwise.
  val="${val#[\"\']}"; val="${val%[\"\']}"
  printf '%s' "$val"
}
# Set GH_TOKEN for a repo owner from the map, or fall back to the operator's default gh auth.
apply_owner_token() {
  local tok; tok="$(token_for_owner "$1")"
  if [ -n "$tok" ]; then export GH_TOKEN="$tok"; else unset GH_TOKEN 2>/dev/null || true; fi
}

# Ensure a local clone of a repo (clone on first sight, fetch otherwise); echo the clone dir.
ensure_clone() {
  local repo="$1" owner_repo slug clone
  owner_repo="$(norm_repo "$repo")"; slug="$(repo_slug "$repo")"; clone="$REPOS_DIR/$slug"
  if [ ! -d "$clone/.git" ]; then
    mkdir -p "$REPOS_DIR"
    gh repo clone "$owner_repo" "$clone" -- --quiet 2>/dev/null \
      || git clone --quiet "https://github.com/$owner_repo.git" "$clone" 2>/dev/null \
      || { echo "[$AGENT_ID] clone failed: $owner_repo" >&2; return 1; }
  fi
  git -C "$clone" fetch origin --quiet 2>/dev/null || true
  # LRU key for prune_repos_cache() — a dedicated marker, NOT the clone dir's own mtime, which
  # routine git operations (fetch, worktree add/prune) touch and would make the ordering meaningless.
  touch "$clone/.odonian-last-used" 2>/dev/null || true
  # If a per-owner token is set, tokenize the remote so the worker's git push/fetch authenticate as
  # that owner (gh commands read GH_TOKEN from the env). No token -> leave the plain remote (default auth).
  if [ -n "${GH_TOKEN:-}" ]; then
    git -C "$clone" remote set-url origin "https://x-access-token:${GH_TOKEN}@github.com/$owner_repo.git" 2>/dev/null || true
  fi
  echo "$clone"
}

# Prune REPOS_DIR (the per-repo clone cache) so $ODONIAN_HOME stays under its emptyDir cap — the
# cache is otherwise unbounded and multi-project reviewers (ODONIAN_PROJECT=all) accumulate a
# clone of every repo they ever review, which is what filled the 20Gi emptyDir and got 37 pods
# evicted with "Usage of EmptyDir volume home exceeds the limit" on 2026-08-07.
#
# Cheap in the common case: one `du -sk` and an immediate return when usage is under the high-water
# mark. Only when over does it walk REPOS_DIR, oldest-.odonian-last-used-first, deleting clones
# one at a time (re-measuring after each) until usage is back at/under the low-water mark. $1 is
# the clone this dispatch is about to use — it is skipped so pruning can never corrupt a running
# task's worktree. Never raises: any failure here is logged and the dispatch proceeds regardless.
prune_repos_cache() {
  local keep="$1" high_kib low_kib usage_kib
  high_kib=$(( ${ODONIAN_REPOS_HIGH_GIB:-14} * 1024 * 1024 ))
  low_kib=$(( ${ODONIAN_REPOS_LOW_GIB:-8} * 1024 * 1024 ))

  usage_kib=$(du -sk "$ODONIAN_HOME" 2>/dev/null | cut -f1)
  [ -n "${usage_kib:-}" ] || return 0
  [ "$usage_kib" -le "$high_kib" ] && return 0
  [ -d "$REPOS_DIR" ] || return 0

  # Build "<lru-key>\t<dir>" rows, oldest first; a clone with no marker sorts oldest (key 0).
  local d key marker rows
  rows=""
  for d in "$REPOS_DIR"/*/; do
    d="${d%/}"
    [ -d "$d" ] || continue
    [ "$d" = "$keep" ] && continue
    marker="$d/.odonian-last-used"
    key=""
    [ -e "$marker" ] && key=$(stat -c %Y "$marker" 2>/dev/null || stat -f %m "$marker" 2>/dev/null)
    rows="$rows${key:-0}	$d
"
  done
  [ -n "$rows" ] || return 0

  local dir size_kib freed_mb
  while IFS=$'\t' read -r _ dir; do
    [ -n "$dir" ] || continue
    usage_kib=$(du -sk "$ODONIAN_HOME" 2>/dev/null | cut -f1)
    [ -n "${usage_kib:-}" ] || break
    [ "$usage_kib" -le "$low_kib" ] && break
    [ -d "$dir" ] || continue
    size_kib=$(du -sk "$dir" 2>/dev/null | cut -f1)
    freed_mb=$(( ${size_kib:-0} / 1024 ))
    rm -rf "$dir" 2>/dev/null || { echo "[$AGENT_ID] prune failed: $(basename "$dir")" >&2; continue; }
    echo "[$AGENT_ID] pruned clone: $(basename "$dir") (freed $freed_mb MB)"
  done < <(printf '%s' "$rows" | sort -n)
  return 0
}

# Keep the Go build cache (`go env GOCACHE`) from filling the home emptyDir: Go itself only trims
# entries unused for five days, and a busy pod reaches tens of GB. When the cache exceeds
# ODONIAN_GOCACHE_MAX_GIB (default 8) it is cleared wholesale. Never fails a dispatch: a missing
# `go`, an unresolvable or absent cache directory, a failed `du`, or a failed clean all return 0.
# --- go build cache trim
trim_go_build_cache() {
  local cache_dir cache_kib max_kib freed_mb
  command -v go >/dev/null 2>&1 || return 0
  cache_dir="$(go env GOCACHE 2>/dev/null)" || return 0
  [ -n "$cache_dir" ] && [ -d "$cache_dir" ] || return 0
  cache_kib="$(du -sk "$cache_dir" 2>/dev/null | cut -f1)"
  [ -n "${cache_kib:-}" ] || return 0
  max_kib=$(( ${ODONIAN_GOCACHE_MAX_GIB:-8} * 1024 * 1024 ))
  [ "$cache_kib" -le "$max_kib" ] && return 0
  freed_mb=$(( cache_kib / 1024 ))
  if go clean -cache >/dev/null 2>&1; then
    echo "[$AGENT_ID] trimmed Go build cache (freed $freed_mb MB)"
  else
    echo "[$AGENT_ID] go clean -cache failed; leaving the Go build cache in place" >&2
  fi
  return 0
}
# --- end go build cache trim

# Ensure this slot's detached worktree for a given clone; echo the worktree dir.
ensure_worktree() {
  local clone="$1" wt
  wt="$ODONIAN_HOME/wt-$SLOT-$(basename "$clone")"
  git -C "$clone" worktree prune 2>/dev/null || true
  [ -e "$wt" ] && { git -C "$clone" worktree remove --force "$wt" 2>/dev/null || rm -rf "$wt"; }
  git -C "$clone" worktree add --detach "$wt" origin/main --quiet 2>/dev/null \
    || { echo "[$AGENT_ID] worktree add failed for $(basename "$clone")" >&2; return 1; }
  echo "$wt"
}

# --- per-account backend availability (bash 3.2: parallel indexed arrays, no assoc arrays) ---
# A dispatch failure (claude/codex exits non-zero) is usually a property of the provider ACCOUNT, not
# the model name or the pod: every Claude model shares one Anthropic account and every Codex model one
# OpenAI account. State is therefore keyed by account (see account_of), so one exhausted account is
# skipped for all its models while the other account keeps dispatching. A usage/session limit holds
# the account until the reset the CLI stated; a sign-in failure holds it for a fixed long window and
# then probes once. Failures that belong to one model only (model_unavailable: no credits for that
# model, model not supported/not found; and anything unclassified) are recorded under a MODEL key
# (see model_key), so the account's other models keep dispatching. State is local to this pod.
FAIL_MODEL_NAMES=()   # account keys
FAIL_MODEL_UNTIL=()   # epoch seconds when the matching account's window ends (0 = elapsed, awaiting probe)
FAIL_MODEL_COUNTS=()  # consecutive failures for that account, for escalating backoff

ACCOUNT_MAX_WINDOW="${ODONIAN_ACCOUNT_MAX_WINDOW:-604800}"     # cap on any single window (7 days)
ACCOUNT_RESET_MARGIN="${ODONIAN_ACCOUNT_RESET_MARGIN:-60}"     # slack added after a stated reset
ACCOUNT_SIGNIN_WINDOW="${ODONIAN_ACCOUNT_SIGNIN_WINDOW:-600}"  # sign-in failure window (10 minutes)
MODEL_UNAVAILABLE_WINDOW="${ODONIAN_MODEL_UNAVAILABLE_WINDOW:-1800}"  # model_unavailable window (30 minutes)

# Echo the runtime for model $1: muse (AGENT_MUSE_MODELS), codex (AGENT_CODEX_MODELS) or claude.
# Both lists are comma-separated and matched exactly.
runtime_of() {
  local m="$1"
  case ",${AGENT_MUSE_MODELS:-}," in *",$m,"*) echo muse; return 0 ;; esac
  case ",${AGENT_CODEX_MODELS:-}," in *",$m,"*) echo codex; return 0 ;; esac
  echo claude
}

# Echo the provider account key for model $1. Derived from the same configuration that lists the
# models: AGENT_CODEX_MODELS (OpenAI) and the ANTHROPIC_DEFAULT_*_MODEL pins plus Claude names and
# tier aliases (Anthropic). An unknown model is its own account.
account_of() {
  local m="$1"
  case ",${AGENT_MUSE_MODELS:-}," in *",$m,"*) echo meta; return 0 ;; esac
  case ",${AGENT_CODEX_MODELS:-}," in *",$m,"*) echo openai; return 0 ;; esac
  case "$m" in
    claude*|opus*|sonnet*|haiku*|fable*|anthropic*) echo anthropic; return 0 ;;
  esac
  case "$m" in
    "") ;;
    "${ANTHROPIC_DEFAULT_HAIKU_MODEL:-}"|"${ANTHROPIC_DEFAULT_SONNET_MODEL:-}"|"${ANTHROPIC_DEFAULT_OPUS_MODEL:-}"|"${ANTHROPIC_DEFAULT_FABLE_MODEL:-}")
      echo anthropic; return 0 ;;
  esac
  echo "model:$m"
}

# Echo the canonical model name for $1: a tier alias (fable|opus|sonnet|haiku) resolves through its
# ANTHROPIC_DEFAULT_*_MODEL pin, so `fable` and `claude-fable-5-1` share one key. A model without a
# pin is its own key.
model_key() {
  local m="$1" pin=""
  case "$m" in
    fable) pin="${ANTHROPIC_DEFAULT_FABLE_MODEL:-}" ;;
    opus) pin="${ANTHROPIC_DEFAULT_OPUS_MODEL:-}" ;;
    sonnet) pin="${ANTHROPIC_DEFAULT_SONNET_MODEL:-}" ;;
    haiku) pin="${ANTHROPIC_DEFAULT_HAIKU_MODEL:-}" ;;
  esac
  echo "${pin:-$m}"
}

# Echo the FAIL_MODEL_NAMES key for model $1 (a model-scoped record), distinct from account keys.
_model_scope_key() { echo "model@$(model_key "$1")"; }

# Echo the index of account $1 in FAIL_MODEL_NAMES, or nothing (rc=1) if not tracked.
_fail_model_index() {
  local i
  for i in "${!FAIL_MODEL_NAMES[@]}"; do
    [ "${FAIL_MODEL_NAMES[$i]}" = "$1" ] && { echo "$i"; return 0; }
  done
  return 1
}

_fail_model_drop() {
  local i="$1"
  unset 'FAIL_MODEL_NAMES[i]' 'FAIL_MODEL_UNTIL[i]' 'FAIL_MODEL_COUNTS[i]'
  FAIL_MODEL_NAMES=("${FAIL_MODEL_NAMES[@]}")
  FAIL_MODEL_UNTIL=("${FAIL_MODEL_UNTIL[@]}")
  FAIL_MODEL_COUNTS=("${FAIL_MODEL_COUNTS[@]}")
}

# True (rc=0) if model $1's account is currently within a failure window — the caller should skip
# claimable tasks pinned to it. When the window elapses the record is kept (so a failed probe
# escalates) but no longer blocks, so the next dispatch is the single probe; success clears it.
model_unavailable() {
  _scope_blocked "$(account_of "$1")" "account $(account_of "$1")" && return 0
  _scope_blocked "$(_model_scope_key "$1")" "model $(model_key "$1")" && return 0
  return 1
}

# True if the record under key $1 (named $2 in logs) is inside its window; see model_unavailable.
_scope_blocked() {
  local k="$1" label="$2" i now
  i="$(_fail_model_index "$k")" || return 1
  now=$(date +%s)
  [ "${FAIL_MODEL_UNTIL[$i]}" -eq 0 ] && return 1
  if [ "$now" -lt "${FAIL_MODEL_UNTIL[$i]}" ]; then
    return 0
  fi
  echo "[$AGENT_ID] $(date '+%H:%M:%S') $label backoff window elapsed; probing with the next dispatch" >&2
  FAIL_MODEL_UNTIL[$i]=0
  return 1
}

# Classify CLI output (file $1): echo "limit", "signin", "model_unavailable" or "other". Never echoes
# the output itself. Only the CLI's own terminal message counts, with each pattern anchored to the
# captured message forms (optional "Error:"/"ERROR:"/"API Error:" prefix). Earlier transcript lines,
# even ones that quote such text verbatim (tool output, a grep of this repo), never classify the
# failure. limit and signin match the last non-blank line only. A model error can be followed by
# trailing warning lines (`[claude-code:unrecognized_model] {...}`, "Claude Code doesn't recognize
# the model ..."), so model_unavailable searches the last 5 non-blank lines: enough to see past
# those few warnings, too few to reach quoted tool output earlier in the transcript.
classify_dispatch_failure() {
  local f="$1" lastf tailf
  [ -s "$f" ] || { echo other; return 0; }
  tailf="$(grep -v '^[[:space:]]*$' "$f" 2>/dev/null | tail -n 5)"
  lastf="$(printf '%s\n' "$tailf" | tail -n 1)"
  local pre='^[[:space:]]*((API )?Error:?|ERROR:?)?[[:space:]]*'
  if printf '%s\n' "$lastf" | grep -Eiq "${pre}(you'?ve|you have) hit your ([a-z0-9-]+ )?(usage |session |weekly )?limit"; then
    echo limit
  elif printf '%s\n' "$lastf" | grep -Eiq 'API error 429.*Subscription quota exhausted'; then
    echo limit
  elif printf '%s\n' "$lastf" | grep -Eiq "${pre}(refresh_token_reused|your refresh token has already been used|failed to authenticate|not logged in|please run /login|invalid api key|(api error: )?401 |.*\(refresh_token_reused\)|.*authentication_error)"; then
    echo signin
  elif printf '%s\n' "$tailf" | grep -Eiq "${pre}(you'?re out of usage credits|there'?s an issue with the selected model|\{.*\"message\":\"the '[^']+' model is not supported when using codex)"; then
    echo model_unavailable
  else
    echo other
  fi
}

# Echo the epoch of the reset time stated in CLI output (file $1), or nothing (rc=1) if absent or
# unparseable. Handles Claude "resets 7:50pm (UTC)" / "resets Oct 27, 7:50pm (Europe/London)" and
# Codex "try again at Oct 27th, 2026 6:32 AM" (pod-local time zone) and Muse "resets at <RFC 3339 UTC>".
parse_reset_epoch() {
  local f="$1" line when tz ts now
  now=$(date +%s)
  line="$(grep -Eim1 'resets at [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z' "$f" 2>/dev/null)"
  if [ -n "$line" ]; then
    # Muse: "Your usage window resets at 2026-12-21T00:00:00Z."
    when="$(printf '%s' "$line" | sed -n 's/.*[Rr]esets at \([0-9]\{4\}-[0-9]\{2\}-[0-9]\{2\}T[0-9:.]*Z\).*/\1/p')"
    [ -n "$when" ] || return 1
    ts="$(date -u -d "$when" +%s 2>/dev/null)" || return 1
    [ "$ts" -gt "$now" ] || return 1
    echo "$ts"
    return 0
  fi
  line="$(grep -Eim1 'resets [^(]*\(' "$f" 2>/dev/null)"
  if [ -n "$line" ]; then
    when="$(printf '%s' "$line" | sed -n 's/.*[Rr]esets \([^()]*[^ ()]\) *(\([^)]*\)).*/\1/p' | tr -d ,)"
    tz="$(printf '%s' "$line" | sed -n 's/.*[Rr]esets [^()]*(\([^)]*\)).*/\1/p')"
    [ -n "$when" ] || return 1
    ts="$(TZ="$tz" date -d "$when" +%s 2>/dev/null)" || return 1
    # A bare clock time that has already passed today means tomorrow.
    if [ "$ts" -le "$now" ] && ! printf '%s' "$when" | grep -Eq '[A-Za-z]{3}'; then ts=$((ts + 86400)); fi
  else
    line="$(grep -Eim1 'try again at ' "$f" 2>/dev/null)"
    [ -n "$line" ] || return 1
    when="$(printf '%s' "$line" | sed -n 's/.*[Tt]ry again at \(.*[0-9apmAPM]\)\.\{0,1\}[^0-9apmAPM]*$/\1/p' | sed 's/\([0-9]\)\(st\|nd\|rd\|th\)/\1/' | tr -d ,)"
    [ -n "$when" ] || return 1
    ts="$(date -d "$when" +%s 2>/dev/null)" || return 1
  fi
  [ "$ts" -gt "$now" ] || return 1
  echo "$ts"
}

# Record a dispatch failure. $1 = model, $2 = class (limit|signin|model_unavailable|other, default
# other); $3 = parsed reset epoch for a limit (optional). limit and signin belong to the model's
# account; model_unavailable and other to the model alone. Windows are capped.
mark_model_unavailable() {
  local m="$1" class="${2:-other}" reset="${3:-}" k scope i count backoff now what
  case "$class" in
    limit|signin) k="$(account_of "$m")"; scope="account $k" ;;
    *) k="$(_model_scope_key "$m")"; scope="model $(model_key "$m")" ;;
  esac
  i="$(_fail_model_index "$k")"
  count=1
  [ -n "$i" ] && count=$((${FAIL_MODEL_COUNTS[$i]} + 1))
  now=$(date +%s)
  case "$class" in
    limit)
      if [ -n "$reset" ]; then
        backoff=$((reset - now + ACCOUNT_RESET_MARGIN))
        what="usage limit; reset at $(date -d "@$reset" '+%Y-%m-%d %H:%M:%S %Z' 2>/dev/null || echo "$reset")"
      else
        backoff=$((count * 30)); [ "$backoff" -gt 300 ] && backoff=300
        what="usage limit with no parseable reset (consecutive failures=$count)"
      fi ;;
    signin)
      backoff="$ACCOUNT_SIGNIN_WINDOW"
      echo "[$AGENT_ID] $(date '+%H:%M:%S') SIGN-IN FAILED for account $k (model $m); re-authenticate. Holding all its models for ${backoff}s, then probing once" >&2
      what="sign-in failure" ;;
    model_unavailable)
      backoff="$MODEL_UNAVAILABLE_WINDOW"
      what="model not available" ;;
    *)
      backoff=$((count * 30)); [ "$backoff" -gt 300 ] && backoff=300
      what="dispatch failure (consecutive failures=$count)" ;;
  esac
  [ "$backoff" -gt "$ACCOUNT_MAX_WINDOW" ] && backoff="$ACCOUNT_MAX_WINDOW"
  [ "$backoff" -lt 1 ] && backoff=1
  if [ -n "$i" ]; then
    FAIL_MODEL_UNTIL[$i]=$((now + backoff)); FAIL_MODEL_COUNTS[$i]=$count
  else
    FAIL_MODEL_NAMES+=("$k"); FAIL_MODEL_UNTIL+=("$((now + backoff))"); FAIL_MODEL_COUNTS+=("$count")
  fi
  if [ "${scope%% *}" = account ]; then
    echo "[$AGENT_ID] $(date '+%H:%M:%S') $scope unavailable ($what); skipping tasks of all its models for ${backoff}s" >&2
  else
    echo "[$AGENT_ID] $(date '+%H:%M:%S') $scope unavailable ($what); skipping its tasks for ${backoff}s" >&2
  fi
}

# Self-heal on a successful dispatch: this model works, so its own record and its account's clear.
# A success on another model of the same account leaves this model's record alone.
clear_model_failures() {
  local i k
  for k in "$(account_of "$1")" "$(_model_scope_key "$1")"; do
    i="$(_fail_model_index "$k")" || continue
    _fail_model_drop "$i"
  done
  return 0
}

# --- research admission (P5) -------------------------------------------------------------------
# Research-track tasks are paced: the harness must be admitted for the EXACT task BEFORE any model
# process exists. Admission is `odonian claim <id>`, which atomically checks eligibility, debits a
# start from the pool, creates the durable permit/attempt, and claims the task. Only research-track
# tasks take this path; build/design/merge dispatch is untouched (the agent still claims for itself).
#
# State of the admission currently held (set by admit_research_task, cleared by clear_preclaim):
P_TASK="" P_ATTEMPT="" P_PERMIT="" P_REQUEST="" P_MODEL=""
SELECTED_TASK_ID=""   # task the loop selected for a legacy (non-preclaimed) dispatch; see dispatch()
ADM_STATE=""    # granted | deferred | busy | lost | ambiguous (outcome of the last admit_research_task)

clear_preclaim() { P_TASK="" P_ATTEMPT="" P_PERMIT="" P_REQUEST="" P_MODEL=""; }

# Deferred tasks: a denied task is skipped by pick_claimable_task until its retry time passes, so
# both discovery loops move on to other eligible tasks/projects/models instead of re-asking.
# Parallel indexed arrays (bash 3.2: no associative arrays).
DEFER_IDS=()
DEFER_UNTIL=()

defer_task() {
  local id="$1" secs="$2" expiry i
  expiry=$(( $(date +%s) + secs ))
  for ((i = 0; i < ${#DEFER_IDS[@]}; i++)); do
    if [ "${DEFER_IDS[$i]}" = "$id" ]; then DEFER_UNTIL[$i]=$expiry; return 0; fi
  done
  DEFER_IDS+=("$id"); DEFER_UNTIL+=("$expiry")
}

# True (rc=0) while task $1 is inside its deferral window. Read-only so it is safe in $(...).
task_deferred() {
  local id="$1" now i
  now=$(date +%s)
  for ((i = 0; i < ${#DEFER_IDS[@]}; i++)); do
    [ "${DEFER_IDS[$i]}" = "$id" ] && [ "${DEFER_UNTIL[$i]}" -gt "$now" ] && return 0
  done
  return 1
}

prune_deferred() {
  local now i ids=() untils=()
  now=$(date +%s)
  for ((i = 0; i < ${#DEFER_IDS[@]}; i++)); do
    if [ "${DEFER_UNTIL[$i]}" -gt "$now" ]; then ids+=("${DEFER_IDS[$i]}"); untils+=("${DEFER_UNTIL[$i]}"); fi
  done
  DEFER_IDS=(); DEFER_UNTIL=()
  for ((i = 0; i < ${#ids[@]}; i++)); do DEFER_IDS+=("${ids[$i]}"); DEFER_UNTIL+=("${untils[$i]}"); done
}

# Echo how long an idle loop should sleep: $1 (the usual nap) shortened to the earliest deferral
# expiry (at least 1s), so a deferred task is re-asked when it is allowed, not 30s later.
idle_nap() {
  local now i remaining best="$1"
  now=$(date +%s)
  for ((i = 0; i < ${#DEFER_IDS[@]}; i++)); do
    remaining=$(( ${DEFER_UNTIL[$i]} - now ))
    [ "$remaining" -lt 1 ] && remaining=1
    [ "$remaining" -lt "$best" ] && best=$remaining
  done
  echo "$best"
}

# Ambiguous admissions: when a claim ends without a definite answer (transport error, timeout) the
# server may or may not have admitted us. Remember that request id per task so the next attempt
# replays the SAME request (the server returns the original admission instead of spending another
# start). Cleared as soon as any definite answer arrives.
AMBIG_IDS=()
AMBIG_REQS=()
ambig_get() {
  local i
  for ((i = 0; i < ${#AMBIG_IDS[@]}; i++)); do
    [ "${AMBIG_IDS[$i]}" = "$1" ] && { echo "${AMBIG_REQS[$i]}"; return 0; }
  done
  return 0
}
ambig_clear() {
  local i ids=() reqs=()
  for ((i = 0; i < ${#AMBIG_IDS[@]}; i++)); do
    [ "${AMBIG_IDS[$i]}" = "$1" ] || { ids+=("${AMBIG_IDS[$i]}"); reqs+=("${AMBIG_REQS[$i]}"); }
  done
  AMBIG_IDS=(); AMBIG_REQS=()
  for ((i = 0; i < ${#ids[@]}; i++)); do AMBIG_IDS+=("${ids[$i]}"); AMBIG_REQS+=("${reqs[$i]}"); done
}
ambig_set() { ambig_clear "$1"; AMBIG_IDS+=("$1"); AMBIG_REQS+=("$2"); }

# RFC 3339 UTC timestamp -> epoch seconds (GNU date, then BSD date). Fails (rc=1) if unparseable.
rfc3339_epoch() {
  local t="$1" e
  e=$(date -u -d "$t" +%s 2>/dev/null) && [ -n "$e" ] && { echo "$e"; return 0; }
  t="${t%%.*}"; t="${t%Z}"
  e=$(date -u -j -f '%Y-%m-%dT%H:%M:%S' "$t" +%s 2>/dev/null) && [ -n "$e" ] && { echo "$e"; return 0; }
  return 1
}

# Seconds to wait after a denial. $1 is the CLI's stderr: `retry-after: N` (an active dispatch must
# finish first) and/or `not-before: <RFC 3339>` (time alone unblocks it). Honors the later of the
# two, clamped to [1, 900]; 30 when the server sent no hint.
deferral_secs() {
  local errf="$1" retry nb secs=0 now e
  retry=$(sed -n 's/^retry-after:[[:space:]]*//p' "$errf" | head -1 | tr -cd '0-9')
  nb=$(sed -n 's/^not-before:[[:space:]]*//p' "$errf" | head -1 | tr -d '[:space:]')
  [ -n "$retry" ] && secs=$retry
  if [ -n "$nb" ] && e=$(rfc3339_epoch "$nb"); then
    now=$(date +%s)
    [ $((e - now + 1)) -gt "$secs" ] && secs=$((e - now + 1))
  fi
  [ "$secs" -eq 0 ] && secs=30
  [ "$secs" -lt 1 ] && secs=1
  [ "$secs" -gt 900 ] && secs=900
  echo "$secs"
}

# Request admission for research task $1 on model $2. Sets ADM_STATE and, when granted, P_*:
#   granted    — task is claimed by us (P_PERMIT/P_ATTEMPT are set when the server issued a permit; they
#                are empty when the policy is disabled/not enforcing and the claim carried no permit).
#   deferred   — pool denied (exit 10): task untouched, deferred for the server's retry hint; no model.
#   busy       — conflict (exit 11, e.g. a live attempt still holds the task); deferred 30s.
#   lost       — another worker claimed it first (exit 3).
#   ambiguous  — no definite answer after retries; the request id is remembered and replayed later.
# Nothing here ever launches a model.
admit_research_task() {
  local task_id="$1" model="$2" req out rc tries=0 errf secs max_tries nap_secs
  max_tries="${ODONIAN_ADMISSION_TRIES:-3}"; nap_secs="${ODONIAN_ADMISSION_RETRY_NAP:-2}"
  ADM_STATE=""
  clear_preclaim
  req="$(ambig_get "$task_id")"
  [ -n "$req" ] || req="$AGENT_ID:$task_id:$(date +%s)-$$-$RANDOM"
  errf="$(mktemp "${TMPDIR:-/tmp}/odonian-claim.XXXXXX")"
  while :; do
    out="$(odonian claim "$task_id" --agent "$AGENT_ID" --model "$model" --request-id "$req" 2>"$errf")"; rc=$?
    case "$rc" in
      0)
        ambig_clear "$task_id"
        P_TASK="$task_id"; P_MODEL="$model"
        P_PERMIT="$(printf '%s' "$out" | jq -r '.permit_id // empty' 2>/dev/null)"
        P_ATTEMPT="$(printf '%s' "$out" | jq -r '.attempt_id // empty' 2>/dev/null)"
        P_REQUEST="$(printf '%s' "$out" | jq -r '.request_id // empty' 2>/dev/null)"
        [ -n "$P_REQUEST" ] || P_REQUEST="$req"
        if [ -z "$P_PERMIT" ] || [ -z "$P_ATTEMPT" ]; then P_PERMIT=""; P_ATTEMPT=""; fi
        ADM_STATE=granted; rm -f "$errf"; return 0 ;;
      10)
        secs="$(deferral_secs "$errf")"
        ambig_clear "$task_id"; defer_task "$task_id" "$secs"
        echo "[$AGENT_ID] $(date '+%H:%M:%S') research admission deferred for ${task_id:0:8} ($(tr '\n' ' ' <"$errf" | sed 's/ *$//')); retry in ${secs}s" >&2
        ADM_STATE=deferred; rm -f "$errf"; return 1 ;;
      3)
        ambig_clear "$task_id"; defer_task "$task_id" 5
        ADM_STATE=lost; rm -f "$errf"; return 1 ;;
      11)
        ambig_clear "$task_id"; defer_task "$task_id" 30
        echo "[$AGENT_ID] $(date '+%H:%M:%S') research admission conflict for ${task_id:0:8}: $(tr '\n' ' ' <"$errf" | sed 's/ *$//')" >&2
        ADM_STATE=busy; rm -f "$errf"; return 1 ;;
      *)
        tries=$((tries + 1))
        if [ "$tries" -ge "$max_tries" ] || [ "$STOP" -eq 1 ]; then
          ambig_set "$task_id" "$req"; defer_task "$task_id" "${ODONIAN_AMBIGUOUS_RETRY_SECS:-30}"
          echo "[$AGENT_ID] $(date '+%H:%M:%S') research admission for ${task_id:0:8} ambiguous (rc=$rc); will replay request $req" >&2
          ADM_STATE=ambiguous; rm -f "$errf"; return 1
        fi
        nap "$nap_secs" ;;
    esac
  done
}

# Finalize the held permit with exit class $1 (completed|failed|cancelled|unknown). Idempotent: a
# permit that is already finalized/fenced/expired answers 409 (exit 11), which is final. A transport
# failure is retried; if it never lands the permit lapses at its lease expiry and the start stays
# debited (uncertain outcomes are never refunded). Clears the held admission either way.
finalize_permit() {
  local class="$1" i rc
  if [ -n "$P_PERMIT" ]; then
    for i in 1 2 3; do
      odonian permit-finalize "$P_PERMIT" --task-id "$P_TASK" --model "$P_MODEL" --agent-id "$AGENT_ID" \
        --request-id "$P_REQUEST" --attempt-id "$P_ATTEMPT" --exit-class "$class" >/dev/null 2>&1; rc=$?
      case "$rc" in 0|11) break ;; esac
      [ "$i" -lt 3 ] && nap 1
    done
    [ "$rc" -ne 0 ] && [ "$rc" -ne 11 ] && echo "[$AGENT_ID] $(date '+%H:%M:%S') could not finalize permit $P_PERMIT (rc=$rc); it will lapse at lease expiry" >&2
  fi
  clear_preclaim
  return 0
}

# Renewal + ownership monitor for one preclaimed research dispatch; runs as a background subshell
# next to the model process and ends when that process does. Every interval it
#   - heartbeats the task lease (fenced to the attempt) while this agent still OWNS the task
#     (in_progress and assigned to us). Once the model submits, ownership ends: heartbeats stop but
#     nothing else changes — the model keeps running and writing its final output;
#   - renews the dispatch permit regardless, so dispatch capacity stays held until the process exits
#     (finalization is the main shell's job, on process exit).
# Ownership is LOST — and the stale process fenced (TERM its group, KILL after a grace) — only on
# positive evidence: the attempt was fenced/expired/finalized under us (409 from heartbeat or permit
# renewal), or the task is in_progress under a different agent. Transient errors never kill work,
# and neither does rate exhaustion. NOTE the lease is a coordination bound, not proof the process
# stopped: a partitioned harness cannot fence what it cannot reach, but the server still rejects
# that process's heartbeat/submit by attempt id.
monitor_dispatch() {
  local pid="$1" ctl="$2" poll interval grace last now owned=1 err rc state assignee lost="" i
  trap - EXIT INT TERM
  poll="${ODONIAN_RENEW_POLL_SECS:-1}"; interval="${ODONIAN_RENEW_INTERVAL_SECS:-20}"; grace="${ODONIAN_FENCE_GRACE_SECS:-5}"
  last=$(date +%s)
  while kill -0 "$pid" 2>/dev/null; do
    sleep "$poll"
    kill -0 "$pid" 2>/dev/null || break
    now=$(date +%s)
    [ $((now - last)) -lt "$interval" ] && continue
    last=$now
    if [ "$owned" -eq 1 ]; then
      if err="$(odonian heartbeat "$P_TASK" --agent "$AGENT_ID" ${P_ATTEMPT:+--attempt "$P_ATTEMPT"} 2>&1 >/dev/null)"; then
        :
      else
        case "$err" in
          *ATTEMPT_FENCED*|*ATTEMPT_EXPIRED*|*ATTEMPT_FINALIZED*) lost="task attempt fenced ($err)" ;;
          *)
            if json="$(odonian show "$P_TASK" --json 2>/dev/null)" && [ -n "$json" ]; then
              state="$(printf '%s' "$json" | jq -r '.state // empty' 2>/dev/null)"
              assignee="$(printf '%s' "$json" | jq -r '.assignee // empty' 2>/dev/null)"
              if [ "$state" = "in_progress" ] && [ -n "$assignee" ] && [ "$assignee" != "$AGENT_ID" ]; then
                lost="task now owned by $assignee"
              elif [ "$state" = "in_progress" ]; then
                echo "[$AGENT_ID] heartbeat for ${P_TASK:0:8} failed transiently: $err" >&2
              elif [ -n "$state" ]; then
                owned=0   # submitted (or otherwise moved on): stop renewing the lease, keep the process
                echo "[$AGENT_ID] task ${P_TASK:0:8} no longer in_progress (state=$state); lease renewal stopped, permit renewal continues" >&2
              fi
            else
              echo "[$AGENT_ID] heartbeat for ${P_TASK:0:8} failed and task lookup failed: $err" >&2
            fi ;;
        esac
      fi
    fi
    if [ -z "$lost" ] && [ -n "$P_PERMIT" ]; then
      odonian permit-renew "$P_PERMIT" --task-id "$P_TASK" --model "$P_MODEL" --agent-id "$AGENT_ID" \
        --request-id "$P_REQUEST" --attempt-id "$P_ATTEMPT" >/dev/null 2>"$ctl/renew.err"; rc=$?
      if [ "$rc" -eq 11 ]; then
        lost="permit lost ($(tr '\n' ' ' <"$ctl/renew.err"))"
      elif [ "$rc" -ne 0 ]; then
        echo "[$AGENT_ID] permit renewal for ${P_PERMIT:0:8} failed transiently (rc=$rc)" >&2
      fi
    fi
    if [ -n "$lost" ]; then
      echo "[$AGENT_ID] $(date '+%H:%M:%S') ownership of ${P_TASK:0:8} lost: $lost — stopping the stale process" >&2
      : > "$ctl/fenced"
      kill -TERM "-$pid" 2>/dev/null
      for ((i = 0; i < grace * 10; i++)); do kill -0 "$pid" 2>/dev/null || exit 0; sleep 0.1; done
      kill -KILL "-$pid" 2>/dev/null
      exit 0
    fi
  done
  exit 0
}

# Lease renewal for one legacy (build/design/review) dispatch; a background subshell next to the
# model process that ends when that process does. The model claims the harness-selected task inside
# its own session, so this watches exactly that id: it reads the task each interval until it is
# in_progress under $AGENT_ID, then heartbeats it (no --attempt) each interval. It stops renewing —
# but never kills the model, and keeps polling only so it exits with the process — when the task is
# raced away (in_progress under another agent), leaves ready/in_progress before we own it, or stops
# being ours after a failed heartbeat (submitted, transitioned, reassigned). Calls go to the Odonian
# server only; reads happen only before the claim and after a failed heartbeat.
monitor_legacy_lease() {
  local pid="$1" task="$2" poll interval last now phase=waiting err json state assignee
  trap - EXIT INT TERM
  poll="${ODONIAN_RENEW_POLL_SECS:-1}"; interval="${ODONIAN_RENEW_INTERVAL_SECS:-20}"
  last=$(date +%s)
  while kill -0 "$pid" 2>/dev/null; do
    sleep "$poll"
    kill -0 "$pid" 2>/dev/null || break
    now=$(date +%s)
    [ $((now - last)) -lt "$interval" ] && continue
    last=$now
    case "$phase" in
      waiting)
        if json="$(odonian show "$task" --json 2>/dev/null)" && [ -n "$json" ]; then
          state="$(printf '%s' "$json" | jq -r '.state // empty' 2>/dev/null)"
          assignee="$(printf '%s' "$json" | jq -r '.assignee // empty' 2>/dev/null)"
          if [ "$state" = "in_progress" ] && [ "$assignee" = "$AGENT_ID" ]; then
            phase=owned
          elif [ "$state" = "in_progress" ] && [ -n "$assignee" ]; then
            phase=stopped
            echo "[$AGENT_ID] task ${task:0:8} was claimed by $assignee; lease renewal not started" >&2
          elif [ -n "$state" ] && [ "$state" != "ready" ] && [ "$state" != "in_progress" ]; then
            phase=stopped
            echo "[$AGENT_ID] task ${task:0:8} is $state and was never ours; lease renewal not started" >&2
          fi
        else
          echo "[$AGENT_ID] task ${task:0:8} lookup failed before claim; retrying" >&2
        fi ;;
      owned)
        if ! err="$(odonian heartbeat "$task" --agent "$AGENT_ID" 2>&1 >/dev/null)"; then
          if json="$(odonian show "$task" --json 2>/dev/null)" && [ -n "$json" ]; then
            state="$(printf '%s' "$json" | jq -r '.state // empty' 2>/dev/null)"
            assignee="$(printf '%s' "$json" | jq -r '.assignee // empty' 2>/dev/null)"
            if [ "$state" = "in_progress" ] && [ "$assignee" = "$AGENT_ID" ]; then
              echo "[$AGENT_ID] heartbeat for ${task:0:8} failed transiently: $err" >&2
            else
              phase=stopped
              echo "[$AGENT_ID] task ${task:0:8} no longer ours (state=${state:-?} assignee=${assignee:-none}); lease renewal stopped" >&2
            fi
          else
            echo "[$AGENT_ID] heartbeat for ${task:0:8} failed and task lookup failed: $err" >&2
          fi
        fi ;;
    esac
  done
  exit 0
}

# Select the first claimable task of kind $2 in project $1 under the shared comparator (priority
# desc, created_at asc, id asc) whose model is not currently in a failure backoff window and which
# is not locally deferred, skipping past any head task(s) that are. Echoes "id<TAB>model" of the
# chosen task, or nothing if the project has no such task (the caller then falls back to its normal
# "nothing claimable" nap — the agent only backs off entirely in that case).
pick_claimable_task() {
  local project="$1" kind="$2" id model
  while IFS="$US" read -r _ _ id model _ _; do
    [ -n "$id" ] || continue
    model_unavailable "$model" && continue
    task_deferred "$id" && continue
    printf '%s\t%s\n' "$id" "$model"
    return 0
  done < <(project_candidates "$project" "$kind" | sort_candidates)
  return 0
}

# --- headless session recovery (legacy dispatches only) ---
# A model that ends its turn while its task is still in_progress under this agent (typically
# "waiting for a notification" that never reaches a headless session) is resumed in the same session,
# up to ODONIAN_MAX_RESUMES times; if it still owns the task after that, or the session cannot be
# resumed, the task is moved to blocked instead of waiting for its lease to lapse.
# ODONIAN_MAX_RESUMES=0 means zero resumes: the task is blocked as soon as the first session ends
# with it still owned. ODONIAN_SESSION_RECOVERY=off bypasses the whole mechanism (the dispatch
# behaves as it did before it existed); lease_renewal_test.sh and priority_scheduling_smoke_test.sh
# export it themselves, because their fake models exit 0 leaving their task owned.

# A random (v4) UUID without uuidgen; claude's --session-id needs one.
new_uuid() {
  local h v
  h="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  v="$(printf '%x' $(( (0x${h:16:1} & 3) | 8 )))"
  printf '%s-%s-4%s-%s%s-%s\n' "${h:0:8}" "${h:8:4}" "${h:13:3}" "$v" "${h:17:3}" "${h:20:12}"
}

# Mask credentials in $1: the values of well-known secret env vars, token-shaped strings, and the
# value after a secret-looking key. Output is the whole text, redacted (truncate AFTER redacting so
# a secret cut by the window can't leak its tail).
redact_secrets() {
  local s="$1" name val
  for name in ODONIAN_TOKEN GH_TOKEN GITHUB_TOKEN GITLAB_TOKEN CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY \
              OPENAI_API_KEY CODEX_API_KEY META_API_KEY FORGE_TOKENS; do
    val="${!name:-}"
    [ "${#val}" -ge 8 ] && s="${s//"$val"/[REDACTED]}"
  done
  printf '%s' "$s" | sed -E \
    -e 's/(sk-ant-|sk-|ghp_|gho_|ghu_|ghs_|ghr_|github_pat_|glpat-|xox[abprs]-)[A-Za-z0-9_-]{8,}/[REDACTED]/g' \
    -e 's/AKIA[0-9A-Z]{16}/[REDACTED]/g' \
    -e 's/eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*/[REDACTED]/g' \
    -e 's#([Bb]earer|[Bb]asic)[[:space:]]+[A-Za-z0-9._~+/=-]{8,}#\1 [REDACTED]#g' \
    -e 's/([A-Za-z0-9_-]*([Tt][Oo][Kk][Ee][Nn]|[Ss][Ee][Cc][Rr][Ee][Tt]|[Pp][Aa][Ss][Ss][Ww][Oo][Rr][Dd]|[Aa][Pp][Ii][_-]?[Kk][Ee][Yy])[A-Za-z0-9_-]*[[:space:]]*[=:][[:space:]]*)[^[:space:]"'"'"',;]+/\1[REDACTED]/g'
}

# 0 = $1 is in_progress under this agent; 1 = it is not (submitted, blocked, raced away, ...);
# 2 = the lookup failed twice, so ownership is unknown.
task_still_owned() {
  local json state assignee try
  for try in 1 2; do
    if json="$(odonian show "$1" --json 2>/dev/null)" && [ -n "$json" ]; then
      state="$(printf '%s' "$json" | jq -r '.state // empty' 2>/dev/null)"
      assignee="$(printf '%s' "$json" | jq -r '.assignee // empty' 2>/dev/null)"
      [ "$state" = "in_progress" ] && [ "$assignee" = "$AGENT_ID" ] && return 0
      return 1
    fi
    [ "$try" -eq 1 ] && sleep 1
  done
  return 2
}

# Hand a task back to ready after a failed dispatch: $1 task id, $2 attempt id (research, may be
# empty), $3 model, $4 failure class. Only when the task is still in_progress and assigned to this
# agent; anything else (submitted, blocked, superseded, owned by someone else) is left alone.
handback_claim() {
  local task="$1" attempt="$2" model="$3" class="$4" acct
  [ -n "$task" ] || return 0
  task_still_owned "$task" || return 0
  case "$class" in
    limit|signin) acct="$(account_of "$model")" ;;
    *) acct="model:$(model_key "$model")" ;;
  esac
  if odonian unclaim "$task" --agent "$AGENT_ID" ${attempt:+--attempt "$attempt"} \
       --reason "backend_unavailable: $acct: $class" >/dev/null 2>&1; then
    echo "[$AGENT_ID] $(date '+%H:%M:%S') handed task ${task:0:8} back to ready (backend_unavailable: $acct: $class)" >&2
  else
    echo "[$AGENT_ID] $(date '+%H:%M:%S') could not hand task ${task:0:8} back; it will lapse at lease expiry" >&2
  fi
  return 0
}

# Run the model once in the foreground (the caller backgrounds it). Args: runtime(claude|codex|muse)
# mode(start|resume) session_id text. start: $3 is the Claude session id to create (may be empty),
# $4 the task prompt. resume: $3 is the session to continue, $4 the resume prompt.
_model_cmd() {
  local runtime="$1" mode="$2" sid="$3" text="$4"
  # Runs only in the model's own backgrounded subshell, so the marker reaches the model and every
  # descendant but never the harness, its monitors or anything else it starts.
  [ -n "$DISPATCH_ID" ] && export ODONIAN_DISPATCH_ID="$DISPATCH_ID"
  if [ "$runtime" = muse ]; then
    # Same command for start and resume: Muse continues a session given an existing --session-id.
    # META_API_KEY is dropped for this child only: Muse would prefer it over the signed-in
    # subscription session and bill it pay-as-you-go. An empty $sid (no recovery) omits --session-id.
    local sid_args=()
    [ -n "$sid" ] && sid_args=(--session-id "$sid")
    # shellcheck disable=SC2086
    exec env -u META_API_KEY muse exec --disable-approval --disable-sandbox --no-foreign-personal-context \
      --model "$AGENT_MODEL" ${AGENT_MUSE_FLAGS:-} "${sid_args[@]}" "$text"
  fi
  if [ "$runtime" = codex ]; then
    # Everything but the subcommand goes before `resume`: `codex exec resume` takes no --sandbox.
    # shellcheck disable=SC2086
    if [ "$mode" = resume ]; then
      exec codex exec -m "$AGENT_MODEL" --sandbox danger-full-access -c model_reasoning_effort=high ${AGENT_CODEX_FLAGS:-} resume "$sid" "$text"
    fi
    # shellcheck disable=SC2086
    exec codex exec -m "$AGENT_MODEL" --sandbox danger-full-access -c model_reasoning_effort=high ${AGENT_CODEX_FLAGS:-} "$text"
  fi
  # >>> remove --dangerously-skip-permissions if you want interactive permission prompts <<<
  # AGENT_CLAUDE_FLAGS appends extra flags to the nested claude (default empty, so the normal fleet
  # is unchanged). sbx.sh sets it to --allow-dangerously-skip-permissions, which a NESTED `claude -p`
  # requires inside an sbx sandbox; it is unquoted on purpose so multiple flags word-split.
  if [ "$mode" = resume ]; then
    # shellcheck disable=SC2086
    exec claude -p --dangerously-skip-permissions ${AGENT_CLAUDE_FLAGS:-} --resume "$sid" "$text" --model "$AGENT_MODEL"
  fi
  if [ -n "$sid" ]; then
    # shellcheck disable=SC2086
    exec claude -p --dangerously-skip-permissions ${AGENT_CLAUDE_FLAGS:-} --session-id "$sid" "$text" --model "$AGENT_MODEL"
  fi
  # shellcheck disable=SC2086
  exec claude -p --dangerously-skip-permissions ${AGENT_CLAUDE_FLAGS:-} "$text" --model "$AGENT_MODEL"
}

# Move task $1 to blocked, with a note naming this agent, the session count ($2), why ($3) and the
# last 500 characters (secrets redacted) of the model's final message ($4).
block_unfinished_task() {
  local task="$1" sessions="$2" why="$3" last note
  last="$(redact_secrets "$4")"
  last="${last: -500}"
  note="agent $AGENT_ID: model session(s) ended with the task still in_progress ($sessions session(s) run; $why). Last model message (final 500 chars): ${last:-<none>}"
  echo "[$AGENT_ID] $(date '+%H:%M:%S') blocking task ${task:0:8}: $why after $sessions session(s)" >&2
  odonian transition "$task" --to blocked --note "$note" >/dev/null 2>&1 \
    || echo "[$AGENT_ID] could not move task ${task:0:8} to blocked" >&2
}

# --- dispatch process reaping ---
# The model's Bash tool runs commands in their own process groups (and a model can setsid), so
# background work outlives the model process and a group-kill never reaches it. dispatch() therefore
# stamps the model's environment with a unique ODONIAN_DISPATCH_ID; every descendant inherits it,
# whatever its process group or session. After the model (and any resume) has exited the harness
# kills exactly the processes carrying that marker: TERM, a short grace, then KILL. Unmarked
# processes, the harness and its monitors are never signalled, and there is no kill-everything-
# reparented-to-PID-1 shortcut, so this is safe on a developer machine.
DISPATCH_ID=""   # marker of the in-flight dispatch, if any; cleanup() reaps it too

# Succeeds if the NUL-separated environment file $2 holds the marker $1. Pure bash: no fork per process.
_environ_has_marker() {
  local kv
  while IFS= read -r -d '' kv; do
    [ "$kv" = "ODONIAN_DISPATCH_ID=$1" ] && return 0
  done 2>/dev/null <"$2"
  return 1
}

# Pids (one per line) of every process whose environment carries marker $1, never this shell.
# Linux reads /proc/<pid>/environ; macOS/BSD fall back to `ps -E`, which appends the environment to
# the command line (matched here, never logged).
list_dispatch_pids() {
  local id="$1" p pid line
  [ -n "$id" ] || return 0
  if [ -r /proc/self/environ ]; then
    for p in /proc/[0-9]*; do
      pid="${p#/proc/}"
      if [ "$pid" = "$$" ] || [ "$pid" = "$BASHPID" ]; then continue; fi
      _environ_has_marker "$id" "$p/environ" && echo "$pid"
    done
  else
    ps -Eww -A -o pid= -o command= 2>/dev/null | while IFS= read -r line; do
      case "$line" in *"ODONIAN_DISPATCH_ID=$id"*) ;; *) continue ;; esac
      line="${line#"${line%%[![:space:]]*}"}"; pid="${line%%[[:space:]]*}"
      if [ "$pid" = "$$" ] || [ "$pid" = "$BASHPID" ]; then continue; fi
      echo "$pid"
    done
  fi
  return 0
}

# First 120 characters of process $1's command line, secrets redacted (never its environment).
_proc_cmd() {
  local cmd
  if [ -r "/proc/$1/cmdline" ]; then cmd="$(tr '\0' ' ' <"/proc/$1/cmdline" 2>/dev/null)"
  else cmd="$(ps -ww -p "$1" -o command= 2>/dev/null)"
  fi
  cmd="$(redact_secrets "$cmd")"
  printf '%s' "${cmd:0:120}"
}

# Kill every process carrying dispatch marker $1 and log what was reaped. Always returns 0.
reap_dispatch_procs() {
  local id="$1" pids pid n i round
  local -a found
  [ -n "$id" ] || return 0
  pids="$(list_dispatch_pids "$id")"
  [ -n "$pids" ] || return 0
  # shellcheck disable=SC2206
  found=($pids)
  n=${#found[@]}
  echo "[$AGENT_ID] $(date '+%H:%M:%S') reaping $n process(es) left behind by the dispatch:" >&2
  for pid in "${found[@]}"; do echo "[$AGENT_ID]   pid $pid: $(_proc_cmd "$pid")" >&2; done
  kill -TERM "${found[@]}" 2>/dev/null || true
  for ((i = 0; i < 20; i++)); do
    pids="$(list_dispatch_pids "$id")"
    [ -n "$pids" ] || return 0
    sleep 0.1
  done
  for round in 1 2 3 4 5; do
    pids="$(list_dispatch_pids "$id")"
    [ -n "$pids" ] || return 0
    # shellcheck disable=SC2086
    kill -KILL $pids 2>/dev/null || true
    sleep 0.2
  done
  pids="$(list_dispatch_pids "$id")"
  [ -z "$pids" ] || echo "[$AGENT_ID] $(date '+%H:%M:%S') could not reap: $(echo $pids)" >&2
  return 0
}

# Run one claude task, shielded from Ctrl-C, waiting until it truly finishes. Captures claude's
# exit code: a non-zero exit means claude could not run (out of credits, auth, missing binary) —
# NOT that the task is bad. On failure this marks $AGENT_MODEL's backend unavailable (see above)
# rather than sleeping the whole pod, so a pass immediately following a failure can still
# dispatch a different, healthy model's claimable work instead of idling out the backoff.
dispatch() {
  # Substitute the __AGENT_MODEL__ placeholder with this dispatch's actual model so the agent
  # self-identifies correctly (e.g. review prompts sign PR comments "<model>-reviewer:" instead of
  # a hardcoded "opus-reviewer:"). sed (not envsubst) for portability; the token is unique so other
  # $VARS in the prompt are left for the agent's own shell to expand at runtime.
  local prompt; prompt="$(sed "s/__AGENT_MODEL__/$AGENT_MODEL/g" "$PROMPT_FILE")"

  # Export ODONIAN_MODEL for the dispatched agent to use (pr-feedback ack marker default is ${ODONIAN_MODEL:-fleet}-worker:)
  export ODONIAN_MODEL="$AGENT_MODEL"

  # Preclaimed contract (research): the harness already claimed the task, so the prompt must skip
  # next/claim and fence its heartbeat/submit to the admitted attempt. Always reset first — these
  # are exported and must never leak from one dispatch into the next (legacy) one.
  unset ODONIAN_PRECLAIMED_TASK_ID ODONIAN_PRECLAIMED_ATTEMPT_ID ODONIAN_SELECTED_TASK_ID
  if [ -n "$P_TASK" ]; then
    export ODONIAN_PRECLAIMED_TASK_ID="$P_TASK"
    [ -n "$P_ATTEMPT" ] && export ODONIAN_PRECLAIMED_ATTEMPT_ID="$P_ATTEMPT"
  elif [ -n "${SELECTED_TASK_ID:-}" ]; then
    # Legacy (build/design/review) dispatch: the agent still runs `odonian next` + `claim` itself,
    # but `next` is pinned to the task this harness selected under the global comparator. If that
    # task was raced away `next` reports nothing claimable; it never falls back to another task.
    export ODONIAN_SELECTED_TASK_ID="$SELECTED_TASK_ID"
  fi

  local runtime
  runtime="$(runtime_of "$AGENT_MODEL")"

  # Legacy (build/design/review) dispatches record the model's output so a session that ends with
  # its task still owned can be resumed (Claude gets a known --session-id; Codex's id is read from
  # its stderr header) and the blocked fallback can quote the final message. Research is untouched.
  local legacy=0 recover=0 task="" max_resumes sessions=0 resumes=0 mode=start text="$prompt" session_id=""
  local rcdir="" out="" err="" last_msg="" own
  local rc=0 ctl="" fenced=0 pid tail_pids=""
  if [ -z "$P_TASK" ] && [ -n "${SELECTED_TASK_ID:-}" ]; then
    legacy=1; task="$SELECTED_TASK_ID"
    if [ "${ODONIAN_SESSION_RECOVERY:-on}" != off ]; then
      recover=1
      max_resumes="${ODONIAN_MAX_RESUMES:-3}"
      case "$max_resumes" in ""|*[!0-9]*) max_resumes=3 ;; esac
      [ "$runtime" = codex ] || session_id="$(new_uuid)"
    fi
  fi

  # Every dispatch records the model's output (replayed to the log) so a non-zero exit can be
  # classified: usage limit / sign-in failure / other.
  rcdir="$(mktemp -d "${TMPDIR:-/tmp}/odonian-session.XXXXXX")"
  out="$rcdir/out"; err="$rcdir/err"
  : >"$out"; : >"$err"   # exist before tail -f opens them, or a fast tail loses the session's output
  DISPATCH_ID="$(new_uuid)"
  while :; do
    sessions=$((sessions + 1))
    if [ "$recover" -eq 1 ]; then
      _model_cmd "$runtime" "$mode" "$session_id" "$text" >"$out" 2>"$err" &
    else
      _model_cmd "$runtime" start "" "$text" >"$out" 2>"$err" &
    fi
    CLAUDE_PID=$!   # tracked so request_stop()/cleanup() can tear down this claude's process group
    pid=$CLAUDE_PID
    # Non-recover dispatches stream live: tail the recorded files until the model exits (it still
    # lets a non-zero exit be classified afterwards).
    tail_pids=""
    if [ "$recover" -ne 1 ]; then
      tail -n +1 -f -s 0.2 --pid="$pid" "$out" 2>/dev/null & tail_pids="$!"
      tail -n +1 -f -s 0.2 --pid="$pid" "$err" >&2 2>/dev/null & tail_pids="$tail_pids $!"
    fi
    # Preclaimed research: a sibling monitor renews the permit/task lease for the life of the process.
    if [ -n "$P_TASK" ]; then
      ctl="$(mktemp -d "${TMPDIR:-/tmp}/odonian-dispatch.XXXXXX")"
      monitor_dispatch "$pid" "$ctl" &
      MON_PID=$!
    elif [ "$legacy" -eq 1 ]; then
      # Legacy dispatch: renew the selected task's lease once the model has claimed it (never fences).
      # One monitor per model process, each gone before the next session starts.
      monitor_legacy_lease "$pid" "$task" &
      MON_PID=$!
    fi
    # Wait unconditionally first: the child may already be gone, and wait still yields its status. The
    # loop re-waits when a trapped signal interrupts wait while the child is still alive.
    wait "$pid"; rc=$?
    while kill -0 "$pid" 2>/dev/null; do wait "$pid"; rc=$?; done
    CLAUDE_PID=""
    # shellcheck disable=SC2086
    [ -z "$tail_pids" ] || wait $tail_pids 2>/dev/null
    if [ -n "$MON_PID" ]; then
      kill -TERM "-$MON_PID" 2>/dev/null || true
      wait "$MON_PID" 2>/dev/null || true
      MON_PID=""
      if [ -n "$ctl" ]; then
        [ -e "$ctl/fenced" ] && fenced=1
        rm -rf "$ctl"
      fi
    fi
    [ "$recover" -eq 1 ] || break
    [ -s "$out" ] && cat "$out"
    [ -s "$err" ] && cat "$err" >&2

    last_msg="$(cat "$out" 2>/dev/null)"
    if [ "$runtime" = codex ] && [ -z "$session_id" ]; then
      session_id="$(sed -n 's/^session id: *\([0-9A-Fa-f-]\{36\}\).*/\1/p' "$err" 2>/dev/null | head -1)"
    fi

    # Only a clean exit with the task still ours is resumed; non-zero exits and stops keep their
    # handling below, and a task that was submitted, blocked or claimed elsewhere is left alone.
    [ "$rc" -eq 0 ] && [ "$STOP" -ne 1 ] || break
    task_still_owned "$task"; own=$?
    [ "$own" -eq 2 ] && echo "[$AGENT_ID] $(date '+%H:%M:%S') could not read task ${task:0:8} after the model exited; not resuming" >&2
    [ "$own" -eq 0 ] || break
    if [ "$resumes" -ge "$max_resumes" ]; then
      block_unfinished_task "$task" "$sessions" "still not finished after $resumes resume(s) (ODONIAN_MAX_RESUMES=$max_resumes)" "$last_msg"
      break
    fi
    if [ -z "$session_id" ]; then
      block_unfinished_task "$task" "$sessions" "the model session cannot be resumed (no session id)" "$last_msg"
      break
    fi
    resumes=$((resumes + 1))
    mode=resume
    text="You are running headless: ending your turn ends your session, and no notification, wakeup or monitor will resume you. Your task $task is still in_progress and assigned to you. Check the state of whatever you were waiting on, wait for it in the foreground, then submit it, or block it with a reason. Do not end your turn while the task is in_progress."
    echo "[$AGENT_ID] $(date '+%H:%M:%S') task ${task:0:8} still in_progress after session $sessions; resuming ($resumes/$max_resumes)" >&2
  done
  local fail_class=other fail_reset=""
  if [ "$rc" -ne 0 ]; then
    cat "$out" "$err" 2>/dev/null | grep -v '^[[:space:]]*$' | tail -n 5 > "$rcdir/all"
    fail_class="$(classify_dispatch_failure "$rcdir/all")"
    if [ "$fail_class" = limit ]; then tail -n 1 "$rcdir/all" > "$rcdir/last"; fail_reset="$(parse_reset_epoch "$rcdir/last")"; fi
  fi
  rm -rf "$rcdir"
  # The model and every resume are done: nothing the dispatch started may outlive it (success,
  # failure, stop request alike) or the next dispatch inherits its CPU load and its heartbeat loops.
  reap_dispatch_procs "$DISPATCH_ID"
  DISPATCH_ID=""
  unset ODONIAN_PRECLAIMED_TASK_ID ODONIAN_PRECLAIMED_ATTEMPT_ID ODONIAN_SELECTED_TASK_ID
  # Finalize the research permit exactly once, now that the process is truly gone (never earlier:
  # a submit ends task ownership, not the dispatch). rc 126/127 = the model binary could not be
  # launched at all; that and any non-zero exit are `failed`, a fenced/stopped run `cancelled`.
  local hb_task="$task" hb_attempt=""
  if [ -n "$P_TASK" ]; then
    hb_task="$P_TASK"; hb_attempt="$P_ATTEMPT"
    local exit_class=failed
    if [ "$fenced" -eq 1 ]; then exit_class=cancelled
    elif [ "$rc" -eq 0 ]; then exit_class=completed
    elif [ "$STOP" -eq 1 ]; then exit_class=cancelled
    elif [ "$rc" -eq 126 ] || [ "$rc" -eq 127 ]; then echo "[$AGENT_ID] $(date '+%H:%M:%S') launch error (rc=$rc) for research task ${P_TASK:0:8}" >&2
    fi
    finalize_permit "$exit_class"
    clear_preclaim
  fi
  # If we're shutting down, the non-zero rc is our own TERM of claude — don't treat it as a credit
  # failure and don't back off; just unwind so the loop can exit promptly. Likewise a fenced
  # (stale-ownership) stop is our own kill, not a backend failure.
  [ "$STOP" -eq 1 ] && return "$rc"
  [ "$fenced" -eq 1 ] && return "$rc"
  if [ "$rc" -ne 0 ]; then
    handback_claim "$hb_task" "$hb_attempt" "$AGENT_MODEL" "$fail_class"
    echo "[$AGENT_ID] $(date '+%H:%M:%S') dispatch exited rc=$rc (likely out of credits/auth) for model $AGENT_MODEL" >&2
    mark_model_unavailable "$AGENT_MODEL" "$fail_class" "$fail_reset"
  else
    clear_model_failures "$AGENT_MODEL"
  fi
  return "$rc"
}

nap() { sleep "$1" & wait $! 2>/dev/null; }

# Cleanup: drop ALL of this slot's worktrees (single wt-$SLOT and multi wt-$SLOT-*), prune clones.
cleanup() {
  # Backstop: if a claude dispatch is still tracked when we exit (force-quit, error), KILL its
  # process group so it can't outlive us as an orphan. (Cannot run if WE are SIGKILLed — that's why
  # request_stop TERMs it on the graceful path.)
  [ -n "$CLAUDE_PID" ] && kill -KILL "-$CLAUDE_PID" 2>/dev/null || true
  [ -n "$MON_PID" ] && kill -KILL "-$MON_PID" 2>/dev/null || true
  # ...and whatever else the in-flight dispatch started (a SIGKILL of the model's group misses
  # background work in other process groups).
  [ -n "$DISPATCH_ID" ] && reap_dispatch_procs "$DISPATCH_ID"
  # Same backstop for an admitted research permit that never reached its normal finalization (an exit
  # between admission and dispatch, or mid-dispatch): the process is gone/killed, so release the slot.
  [ -n "$P_TASK" ] && finalize_permit cancelled
  echo "[$AGENT_ID] cleaning up worktrees for slot $SLOT"
  for wt in "$ODONIAN_HOME/wt-$SLOT" "$ODONIAN_HOME"/wt-"$SLOT"-*; do
    [ -e "$wt" ] && rm -rf "$wt"
  done
  for clone in "$REPOS_DIR"/* "${ODONIAN_MAIN_REPO:-${ODONIAN_REPO:-/nonexistent}}"; do
    [ -d "$clone/.git" ] && git -C "$clone" worktree prune 2>/dev/null || true
  done
}
trap cleanup EXIT

# ============================== SINGLE-PROJECT MODE ==============================
if [ "$MULTI" = 0 ]; then
  WT=""  # Initialize WT; set only in pull_request mode
  # local_commit mode: use ODONIAN_REPO directly (CLI-managed worktree), skip clone
  if [ "$DELIVERY_MODE" = "local_commit" ]; then
    : "${ODONIAN_WORKTREE_HOME:?ODONIAN_WORKTREE_HOME required for local_commit mode}"
    MAIN_REPO="$ODONIAN_REPO"
    export ODONIAN_WORKTREE_HOME
    cd "$MAIN_REPO" || { echo "[$AGENT_ID] failed to cd to ODONIAN_REPO ($MAIN_REPO)" >&2; exit 1; }
    AGENT_MODEL_STR="${MODEL:+$MODEL/}$KIND"
    echo "[$AGENT_ID] $ROLE ($AGENT_MODEL_STR) SINGLE (local_commit) @ project $ODONIAN_PROJECT @ $MAIN_REPO; polling"
  else
    # pull_request mode: standard clone + worktree setup
    MAIN_REPO="${ODONIAN_MAIN_REPO:-$ODONIAN_REPO}"
    WT="$ODONIAN_HOME/wt-$SLOT"
    # Guard: refuse if MAIN_REPO doesn't match the pinned project's repo.
    _proj_repo=$(odonian project "$ODONIAN_PROJECT" --json | jq -r '.repo // ""')
    _origin=$(git -C "$MAIN_REPO" remote get-url origin 2>/dev/null || echo "")
    if [ -n "$_proj_repo" ] && [ "$(norm_repo "$_proj_repo")" != "$(norm_repo "$_origin")" ]; then
      echo "[$AGENT_ID] REFUSING: project $ODONIAN_PROJECT repo is '$(norm_repo "$_proj_repo")' but ODONIAN_REPO ($MAIN_REPO) points at '$(norm_repo "$_origin")'." >&2
      exit 1
    fi
    [ -n "$_proj_repo" ] && apply_owner_token "$(norm_repo "$_proj_repo" | cut -d/ -f1)"   # gh auth for the pinned project's owner
    git -C "$MAIN_REPO" fetch origin --quiet || true
    git -C "$MAIN_REPO" worktree prune
    [ -e "$WT" ] && { git -C "$MAIN_REPO" worktree remove --force "$WT" 2>/dev/null || rm -rf "$WT"; }
    git -C "$MAIN_REPO" worktree add --detach "$WT" origin/main
    export ODONIAN_REPO="$WT"; cd "$WT" || { echo "worktree cd failed"; exit 1; }
    AGENT_MODEL_STR="${MODEL:+$MODEL/}$KIND"
    echo "[$AGENT_ID] $ROLE ($AGENT_MODEL_STR) SINGLE @ project $ODONIAN_PROJECT @ $WT; polling"
  fi
  while true; do
    [ "$STOP" -eq 1 ] && break
    prune_deferred
    # Pick the first claimable task under the shared comparator (priority desc, created_at asc, id
    # asc) whose model isn't in a failure backoff window and that isn't deferred (see pick_claimable_task).
    sel=$(pick_claimable_task "$ODONIAN_PROJECT" "$KIND")
    if [ -z "$sel" ]; then
      _idle="$(idle_nap 30)"
      echo "[$AGENT_ID] $(date '+%H:%M:%S') nothing claimable ($KIND) with an available model; sleeping ${_idle}s"; nap "$_idle"; continue
    fi
    task_id="${sel%%$'\t'*}"; task_model="${sel#*$'\t'}"
    # Read track from task, default to 'build' if absent
    task_track=$(odonian show "$task_id" --json 2>/dev/null | jq -r '.track // "build"')
    # An unreadable task must not default to a build prompt: a research task would then reach a
    # model without admission. Treat it as transient and look again shortly.
    if [ -z "$task_track" ]; then echo "[$AGENT_ID] $(date '+%H:%M:%S') could not read task $task_id; retrying shortly" >&2; nap 5; continue; fi
    PROMPT_FILE="$(get_prompt_file "$task_track" "$KIND")"
    if [ ! -f "$PROMPT_FILE" ]; then
      odonian transition "$task_id" --to blocked --note "no prompt for $DELIVERY_MODE/$task_track/$KIND: $PROMPT_FILE"
      echo "[$AGENT_ID] $(date '+%H:%M:%S') prompt not found: $PROMPT_FILE; blocking task $task_id"; nap 30; continue
    fi
    # Research is paced: get admitted for THIS task before any model process exists. A denial
    # leaves the task untouched, launches nothing, and defers it (honoring the server's retry hint)
    # so the next pass picks other eligible work instead of re-asking.
    if [ "$task_track" = "research" ]; then
      if ! admit_research_task "$task_id" "$task_model"; then
        [ "$STOP" -eq 1 ] && break
        continue
      fi
    fi
    trim_go_build_cache
    echo "[$AGENT_ID] $(date '+%H:%M:%S') claimable $KIND; dispatching ($task_model/$task_track)…"
    export AGENT_MODEL="$task_model"
    SELECTED_TASK_ID="$task_id"
    dispatch
    SELECTED_TASK_ID=""
    [ -n "$MODEL" ] && export AGENT_MODEL="$MODEL"   # restore original model for slot identity (if initially provided)
    [ -n "$WT" ] && git -C "$WT" fetch origin --quiet 2>/dev/null || true
    [ -n "$WT" ] && git -C "$WT" checkout --detach --force origin/main --quiet 2>/dev/null || true
    [ "$STOP" -eq 1 ] && break
  done
  exit 0
fi

# ============================== MULTI-PROJECT MODE ==============================
# local_commit mode requires single-project (works with a pre-set worktree); multi-project clones multiple repos.
if [ "$DELIVERY_MODE" = "local_commit" ]; then
  echo "[$AGENT_ID] local_commit mode requires SINGLE-project mode; ODONIAN_PROJECT must be set" >&2
  exit 1
fi

AGENT_MODEL_STR="${MODEL:+$MODEL/}$KIND"
echo "[$AGENT_ID] $ROLE ($AGENT_MODEL_STR) MULTI @ $ODONIAN_URL${ALLOW:+ (allow: $ALLOW)}; discovering work across projects"
while true; do
  [ "$STOP" -eq 1 ] && break
  # Collect EVERY claimable task of my kind (any model) from all allowed projects and order the
  # whole set by the shared comparator (priority desc, created_at asc, id asc) before dispatching
  # anything: the best task wins regardless of which project it is in, including when every task has
  # the default priority (oldest first). No project shuffle. (while-read, not mapfile: macOS ships
  # bash 3.2.)
  candidates=()
  while IFS= read -r _row; do candidates+=("$_row"); done < <(global_candidates "$KIND" repo)
  if [ "${#candidates[@]}" -eq 0 ]; then
    echo "[$AGENT_ID] $(date '+%H:%M:%S') no claimable $KIND work in any project; sleeping 30s"; nap 30; continue
  fi

  worked=0
  deferred_this_pass=0
  failed_projects=" "
  prune_deferred
  for _row in "${candidates[@]}"; do
    [ "$STOP" -eq 1 ] && break
    IFS="$US" read -r _ _ task_id task_model pid prepo <<< "$_row"
    [ -n "$task_id" ] && [ -n "$pid" ] || continue
    # Local filters: a task pinned to a backend in a failure backoff window, or one still inside
    # its admission-denial/claim-race deferral, is passed over so lower candidates (other models,
    # other projects) still make progress. Done before cloning so an ineligible task costs nothing.
    model_unavailable "$task_model" && continue
    task_deferred "$task_id" && continue
    case "$failed_projects" in *" $pid "*) continue ;; esac   # clone/worktree setup already failed this pass
    apply_owner_token "$(norm_repo "$prepo" | cut -d/ -f1)"   # auth as the repo's owner (default auth if unmapped)
    prune_repos_cache "$REPOS_DIR/$(repo_slug "$prepo")"
    trim_go_build_cache
    clone="$(ensure_clone "$prepo")" || { failed_projects="$failed_projects$pid "; continue; }
    wt="$(ensure_worktree "$clone")" || { failed_projects="$failed_projects$pid "; continue; }
    export ODONIAN_PROJECT="$pid" ODONIAN_REPO="$wt"
    cd "$wt" || continue
    # Read track from task, default to 'build' if absent
    task_track=$(odonian show "$task_id" --json 2>/dev/null | jq -r '.track // "build"')
    if [ -z "$task_track" ]; then echo "[$AGENT_ID] $(date '+%H:%M:%S') could not read task $task_id; skipping" >&2; defer_task "$task_id" 5; continue; fi
    PROMPT_FILE="$(get_prompt_file "$task_track" "$KIND")"
    if [ ! -f "$PROMPT_FILE" ]; then
      odonian transition "$task_id" --to blocked --note "no prompt for $DELIVERY_MODE/$task_track/$KIND: $PROMPT_FILE"
      echo "[$AGENT_ID] $(date '+%H:%M:%S') prompt not found: $PROMPT_FILE; blocking task $task_id"; nap 30; continue
    fi
    # Research is paced: get admitted for THIS task before any model process exists. A denial leaves
    # the task untouched, launches nothing, and defers it; move on to the next candidate.
    if [ "$task_track" = "research" ]; then
      if ! admit_research_task "$task_id" "$task_model"; then
        [ "$STOP" -eq 1 ] && break
        deferred_this_pass=1
        continue
      fi
    fi
    echo "[$AGENT_ID] $(date '+%H:%M:%S') dispatching ($task_model/$task_track/$KIND) on $(norm_repo "$prepo") [${pid:0:8}]…"
    export AGENT_MODEL="$task_model"
    SELECTED_TASK_ID="$task_id"
    dispatch
    SELECTED_TASK_ID=""
    [ -n "$MODEL" ] && export AGENT_MODEL="$MODEL"   # restore original model for slot identity (if initially provided)
    git -C "$wt" checkout --detach --force origin/main --quiet 2>/dev/null || true
    worked=1
    break   # one task per discovery pass, then re-list fresh so the next pick sees current priorities
  done
  [ "$STOP" -eq 1 ] && break
  # candidates existed but every one raced away / was ineligible / failed setup — brief sleep, then
  # re-list. A research deferral this pass means other candidates may still be eligible: re-list
  # straight away, skipping the deferred task. Otherwise wait, but no longer than the earliest
  # deferral expiry.
  if [ "$worked" -eq 0 ]; then
    if [ "$deferred_this_pass" -eq 1 ]; then _idle=1; else _idle="$(idle_nap 10)"; fi
    echo "[$AGENT_ID] $(date '+%H:%M:%S') no dispatchable candidate this pass; sleeping ${_idle}s"; nap "$_idle"
  fi
done
