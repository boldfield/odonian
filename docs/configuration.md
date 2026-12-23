# Configuration reference

Everything is configured through environment variables. This page lists all of them, grouped by
the process that reads them. Defaults are what the code does when the variable is unset.

## Server (`odonian server`)

| Variable | Default | Meaning |
|---|---|---|
| `ODONIAN_TOKEN` | required | Bearer token. Every endpoint except `GET /healthz` requires `Authorization: Bearer <token>`. |
| `ODONIAN_DB` | `odonian.db` | SQLite database path, created on first run. Opened with `journal_mode=WAL`, `foreign_keys=ON`, and `busy_timeout=5000`. |
| `ODONIAN_ADDR` | `:8080` | Listen address. |
| `ODONIAN_MODELS` | `haiku,sonnet,opus` | Allowlist of model names that may be pinned to a task or named as a reviewer. |
| `ODONIAN_RESEARCH_DEFAULT_MODEL` | unset | Default model for research tasks created without an explicit model. Must be in `ODONIAN_MODELS` if set, or the server refuses to start. When unset, research tasks without an explicit model use the default fallback (prefers `haiku`). Example only: a deployment whose allowlist contains `claude-opus-5-5` could set `ODONIAN_RESEARCH_DEFAULT_MODEL=claude-opus-5-5`; that is a scoped example, not a statement about any active deployment. |
| `ODONIAN_ESCALATION_LADDER` | unset → copy of `ODONIAN_MODELS` | Ordered tiers for the review circuit breaker's escalation path. **When unset, the ladder is a copy of the whole `ODONIAN_MODELS` allowlist, in allowlist order** — every allowed model becomes an escalation tier. So a reviewer-only model that must never receive escalated work is *not* excluded by leaving this unset: set an explicit ladder that omits it. Every entry must be in `ODONIAN_MODELS`, or the server refuses to start. A model can be a valid reviewer without being on the ladder. Scoped example: with `ODONIAN_MODELS=haiku,sonnet,opus,gpt-6.1-sol`, set `ODONIAN_ESCALATION_LADDER=haiku,sonnet,opus` to keep the Codex-routed model review-only. |
| `ODONIAN_ESCALATION_THRESHOLDS` | `haiku=8,sonnet=6,opus=4` | Per-model review-round threshold for build and design tasks. A rejection that pushes a task past its threshold trips the circuit breaker. A malformed value logs a warning and falls back to the defaults. |
| `ODONIAN_RESEARCH_ESCALATION_LADDER` | unset | Ordered tiers for the review circuit breaker's escalation path for research tasks. Empty or unset means research tasks never change tier on rejection. Every entry must be in `ODONIAN_MODELS`. A configured research ladder operates independently of the build/design ladder. |
| `ODONIAN_RESEARCH_ESCALATION_THRESHOLDS` | unset (treated as empty map) | Per-model review-round threshold for research tasks. Only applies if `ODONIAN_RESEARCH_ESCALATION_LADDER` is configured. When a research task's model is not on the research ladder, falls back to `ODONIAN_MAX_REVIEW_ROUNDS`. Build and design tasks use `ODONIAN_ESCALATION_THRESHOLDS` exclusively. |
| `ODONIAN_RESEARCH_ROUND_BUDGET` | `6` | Chain-wide rejected-review-round budget for research tasks (docs/features/research-track.md section 6). Counts rejected rounds across a research task's entire supersede chain — automatic escalation and manual `SupersedeTask` both count, and neither resets it. When the chain-wide count reaches the budget, the task is blocked with reason `decompose` instead of continuing or escalating, whatever its tier. The budget always takes precedence over research escalation: a rejection that would otherwise trip the per-tier circuit breaker blocks instead of escalating if it also reaches the budget. Must be a positive integer; the server refuses to start otherwise. Never applies to build or design tasks. |
| `ODONIAN_RESEARCH_ADJUDICATOR` | unset | Model assigned to finding-scoped adjudication review tasks when a reviewer maintains a worker-disputed research finding (docs/features/research-track.md section 5). Must be in `ODONIAN_MODELS`, or the server refuses to start. Must differ from both of the research task's review_models, checked per task at aggregation time by exact model-name string comparison (e.g., `opus` and `claude-opus-5-5` are not detected as the same). When unset or equal to one of the task's reviewers, a maintained dispute stays blocking with a `research_adjudication_unavailable` event explaining why. The ruling binds only the disputed finding and never votes on the round. |
| `ODONIAN_MAX_REVIEW_ROUNDS` | `5` | Threshold fallback for models with no entry in their respective escalation thresholds. |
| `ODONIAN_LEASE_TTL` | `5m` | Lease granted on claim and extended by each heartbeat. A task whose lease has lapsed is claimable again, so a session that outlives its lease loses the task to another worker. The fleet harness renews leases automatically for its own dispatches (see `ODONIAN_RENEW_INTERVAL_SECS`); agents claiming outside the harness must heartbeat themselves. This page records the code default only; it is not a recommendation to change any production TTL. |
| `ODONIAN_EVENT_TERMINAL_RETENTION_DAYS` | `1` | At startup, audit events for tasks in terminal states older than this are pruned. Events for live tasks are never pruned. Research-track task events are kept indefinitely because the reviewer scorecard is computed from them. |
| `ODONIAN_PPROF` | unset | Enable Go runtime profiling on `/debug/pprof/` when set to exactly `true`. All pprof endpoints require the same bearer-token auth as every other protected route. When unset or any other value, `/debug/pprof/` returns 404. See [Runtime profiling with pprof](#runtime-profiling-with-pprof). |
| `ODONIAN_SLOW_REQUEST_MS` | `500` | Per-request latency logging threshold in milliseconds. Requests at or above this threshold log at INFO level; below it log at DEBUG. `/healthz` is never logged. A non-integer or negative value logs one warning at startup and falls back to the default. |
| `FORGE_TOKENS` | `~/.odonian/forge-tokens` | Path to the per-owner GitHub token file used by PR-watch, supersession PR cleanup, and `odonian merge`. See [Forge tokens](#forge-tokens). |
| `ODONIAN_RESEARCH_POLICY_MODE` | `disabled` | Research admission policy mode: `disabled`, `observe` or `enforce`. Validated at startup; an invalid value or pool configuration stops the server. Read once at start, so changing it means a server restart (pool allowance and active attempts persist across it). Under `enforce`, research claims (`odonian claim`, `next --claim`) are gated by the pool and a denied task stays `ready`; `observe` admits everything and records what `enforce` would have decided; `disabled` writes nothing. Roll out with [the rollout runbook](runbooks/research-pacing-rollout.md). See [Research pacing pools](#research-pacing-pools). |
| `ODONIAN_RESEARCH_POOLS` | unset | JSON object mapping pool names to account pools for research LLM work; ignored when the mode is `disabled`. See [Research pacing pools](#research-pacing-pools). |

One server default is not an environment variable: a task created with an empty `review_models`
is reviewed by the literal default `["opus"]` (`defaultReviewModels` in `internal/store`). The
stored list stays empty; the default is applied when review tasks are spawned and when later
decisions (such as the research adjudicator-conflict check) ask who reviewed a round. There is
no variable to change it — set `review_models` explicitly on the task to use other reviewers.

### Research tasks and escalation

Research tasks use a dedicated escalation ladder and thresholds, separate from the build/design path:

- **No escalation by default.** `ODONIAN_RESEARCH_ESCALATION_LADDER` is empty by default, so research
  tasks keep their assigned model tier. Escalation can be enabled by setting the research ladder.
- **Independent configuration.** A configured research ladder and thresholds operate independently of
  the build/design `ODONIAN_ESCALATION_LADDER` and `ODONIAN_ESCALATION_THRESHOLDS`.
- **Explicit task opt-out still applies.** A research task with `escalate=false` never escalates,
  even when a research ladder is configured.
- **Round budget via threshold fallback.** When no research ladder is configured, or a research task's
  model is not on the configured research ladder, its threshold falls back to `ODONIAN_MAX_REVIEW_ROUNDS`
  (default `5`). This differs from build/design tasks, whose fallback (for `haiku`, `sonnet`, and `opus`)
  is the built-in `ODONIAN_ESCALATION_THRESHOLDS` default of `haiku=8,sonnet=6,opus=4`, not
  `ODONIAN_MAX_REVIEW_ROUNDS`.
- **Chain-wide round budget takes precedence.** Independent of the per-tier threshold above,
  `ODONIAN_RESEARCH_ROUND_BUDGET` (default `6`) counts rejected review rounds across a research task's
  entire supersede chain — every escalation and every manual supersession — and never resets. Once the
  chain-wide count reaches the budget, the task blocks with reason `decompose` instead of escalating or
  continuing, even if the per-tier threshold hasn't been reached yet. The block event lists the blocking
  findings from every round in the chain, oldest first, so the owner can see whether they were shrinking
  or recurring.
- **Disputes are adjudicated per finding.** When a reviewer maintains a worker's dispute of a finding,
  `ODONIAN_RESEARCH_ADJUDICATOR` names a configured model that differs from both reviewers. The server
  spawns an adjudication task scoped to that finding alone; the adjudicator's ruling binds only that
  finding and never votes on the round. See the `ODONIAN_RESEARCH_ADJUDICATOR` variable above.

### Research pacing pools

The research pacing policy (`internal/policy`) decides, for one research LLM start, whether to admit it,
defer it until a time, or ask the caller to retry after an active dispatch finishes. The server applies it
atomically inside the claim of a research task: under `enforce` a denied claim leaves the task `ready`
(exit code 10 from `odonian claim`) and the fleet launcher starts no model for it, then retries when the
server's hint says so. Admitted attempts are durable (`research_pool`, `research_permit`, `research_attempt`),
so state survives a restart. Build, design and merge work is never gated. No production rate is assumed; with
the defaults the policy is `disabled`, which admits everything and records nothing.

Operating it, including choosing values from observed data, shared-account headroom, a safe rollout order and
rollback, is in [`docs/runbooks/research-pacing-rollout.md`](runbooks/research-pacing-rollout.md).

**Modes** (`ODONIAN_RESEARCH_POLICY_MODE`):

- `disabled` (default): everything is admitted and nothing is tracked. `ODONIAN_RESEARCH_POOLS` is ignored.
- `observe`: everything is admitted; each decision also reports what `enforce` would have decided, so
  hypothetical denials can be counted. Observe does not limit spending — but for a model mapped to a
  pool it still creates the durable permit/attempt (debiting a start when the hypothetical decision is
  admit), so attempt fencing and permit finalization behave as under `enforce`. Only an unmapped model
  under `observe` claims with no permit/attempt.
- `enforce`: decisions are applied to every research claim. Every model in `ODONIAN_MODELS` must be mapped
  to a pool, otherwise startup fails. Launchers older than research admission start the model before it
  claims, so drain them before enforcing; see the runbook.

**Pools** (`ODONIAN_RESEARCH_POOLS`) is a JSON object keyed by pool name. Unknown fields are rejected.

```json
{
  "pool_name": {
    "account_id": "string",
    "models": ["model1", "model2"],
    "start_rate": 0.5,
    "burst_capacity": 5,
    "concurrent_dispatch_limit": 3,
    "completion_reserved": 1
  }
}
```

- `account_id`: the external subscription/account. Pool state is keyed by it and shared across all
  projects and workers, so every alias on one account belongs in one pool; two pools with the same
  account are rejected. Renaming an `account_id` (even to fix a typo) makes it a new, never-seen
  account that starts with a full burst and zero active dispatches, so treat it as resetting that
  pool's allowance. Repeated pool names in the JSON object are rejected.
- `models`: non-empty list from `ODONIAN_MODELS`. A model may appear in one pool only.
- `start_rate`: sustained starts per second; finite and greater than zero.
- `burst_capacity`: integer of at least 1; starts available at once when idle. Allowance never exceeds it.
- `concurrent_dispatch_limit`: integer of at least 1; total active dispatches, completion work included.
- `completion_reserved`: integer from 0 to `concurrent_dispatch_limit`. Slots only completion work may
  use. A reservation equal to the limit makes a review-only pool.

Missing, non-numeric, nonfinite, negative or fractional-where-integer values, duplicate model
mappings and reservations above the limit are all rejected.

**Which work is paced.** Only research LLM work: first-pass writing, reviews, rework and adjudication each
spend one start. Build, design and non-LLM merge work is always admitted and uses no allowance.

**Reservation.** First-pass writers may hold at most `concurrent_dispatch_limit - completion_reserved`
slots and can never take a reserved slot, even when none is in use; there is no automatic borrowing.
Completion work may use any free slot up to the total limit. The reservation is on concurrency only; every
paced start spends from the same start-rate allowance.

**Outcomes.**

- Admit: start now; one start is debited and a ticket tracks the active dispatch until released.
- Timed deferral (`rate`): the bucket is empty; retry at the returned not-before time.
- Concurrency-dependent retry (`concurrency` or `reserved_capacity`): an active dispatch must finish
  first. No finish time is invented; a bounded retry interval is returned and no start is spent.
- Unmapped: the model has no pool. Validation prevents this under `enforce` for allowed models; it is
  reported separately so it is never read as a timed deferral.

**Time and changes never mint allowance.** The caller supplies server time. Time earlier than any time
already seen is treated as the latest time seen, so a clock rollback refills nothing and deferral times are
measured from that high-water mark. Refill is fractional and capped at `burst_capacity`. On a policy
change, allowance is first settled at the old rate, then clamped to the new burst; active dispatches are
kept and never interrupted, and a lowered limit simply blocks new starts until the count drains. Removing
and re-adding an account does not refill it, and a ticket releases against the account that admitted it
even if its model has since moved pools. Only an account never seen before starts with a full burst.
Released dispatches free concurrency but do not refund starts.

**Start-rate proxy versus billing.** `start_rate`, `burst_capacity` and the concurrency limit count task
starts and active dispatches. They are proxies for subscription consumption, not exact billing: a start
can use very little or a great deal of quota, other activity on the same external account is invisible,
and nothing here translates starts into a percentage of a subscription. Choose values from observed
dispatch durations and quota trends with headroom.

**Example:**

```bash
export ODONIAN_RESEARCH_POLICY_MODE=observe
export ODONIAN_RESEARCH_POOLS='
{
  "meta": {
    "account_id": "meta-power",
    "models": ["haiku"],
    "start_rate": 0.1,
    "burst_capacity": 2,
    "concurrent_dispatch_limit": 2,
    "completion_reserved": 1
  },
  "anthropic": {
    "account_id": "anthropic-main",
    "models": ["opus", "sonnet"],
    "start_rate": 0.2,
    "burst_capacity": 4,
    "concurrent_dispatch_limit": 4,
    "completion_reserved": 2
  }
}
'
```

The numbers above are illustrative only, not recommendations for any deployment. The runbook has further
illustrative shapes and the queries for calibrating real values.

See `docs/features/research-pacing-and-reviewer-evaluation.md` for the full design and
`docs/runbooks/research-pacing-rollout.md` for the operator runbook and its smoke test
(`bash harness/research_pacing_smoke_test.sh`).

### Runtime profiling with pprof

When `ODONIAN_PPROF=true`, the server registers Go's standard `net/http/pprof` handlers under
`/debug/pprof/` on its own mux, each wrapped in the same bearer-token auth middleware as every
other protected route. Capture a 30-second CPU profile with `curl`, then open it with `go tool
pprof`:

```bash
curl -sf -H "Authorization: Bearer $ODONIAN_TOKEN" \
  -o cpu.pprof \
  "http://localhost:8080/debug/pprof/profile?seconds=30"
go tool pprof -http=:8081 cpu.pprof
```

Other named profiles (`heap`, `goroutine`, `block`, `mutex`, ...) are available the same way, e.g.
`curl -sf -H "Authorization: Bearer $ODONIAN_TOKEN" http://localhost:8080/debug/pprof/heap`.

The review circuit breaker, in full: when every review task for a parent is done and at least one
rejected, the parent's `review_round` is compared with its model's threshold. At or under the
threshold, the parent returns to `ready`. Over it, if the task has `escalate=true` (the default at
creation) and its model is not the top of the ladder, the task is superseded by a copy pinned to
the next tier and that copy is promoted to `ready`; otherwise the parent moves to `blocked`.
The replacement preserves the original `track`, including for design work; see
[supersession](./api.md#post-tasksidsupersede).
Unblocking (`blocked → ready`) clears the assignee and lease but does not yet reset the review
round, so one more rejection re-trips the breaker. Resetting it is specced in
[`docs/specs/2026-08-06-unblock-resets-review-round.md`](./specs/2026-08-06-unblock-resets-review-round.md).

### MCP server (`ODONIAN_MCP_*`)

An optional remote MCP endpoint for operator sessions, on its own listener. Setup is in
[mcp-server.md](mcp-server.md); the design is in [features/mcp-server.md](features/mcp-server.md).

| Variable | Default | Meaning |
|---|---|---|
| `ODONIAN_MCP_ADDR` | required for the feature | Listen address of the MCP listener, for example `:8081`. |
| `ODONIAN_MCP_PUBLIC_URL` | required for the feature | Public origin, for example `https://odonian-mcp.example.ts.net`. Must be `https` and an origin only: no path (other than `/`), query, fragment or userinfo. It is the OAuth issuer; the MCP resource is this plus `/mcp`. |
| `ODONIAN_MCP_GITHUB_CLIENT_ID` | required for the feature | Client id of a GitHub OAuth App used for nothing else. |
| `ODONIAN_MCP_GITHUB_CLIENT_SECRET` | required for the feature | Its client secret. |
| `ODONIAN_MCP_GITHUB_USER_IDS` | required for the feature | Comma-separated numeric GitHub user ids allowed in. Positive integers; at least one. |
| `ODONIAN_MCP_CLIENTS` | required for the feature | JSON list of pre-registered clients, each with `client_id`, `name` and a non-empty `redirect_uris`. At least one client; `client_id` values must be unique and non-empty. |
| `ODONIAN_MCP_TRUST_FORWARDED_FOR` | unset | Exactly `true` takes the caller's address, for rate limiting, from the last `X-Forwarded-For` entry. Safe only when nothing but your proxy can reach the MCP port. |

The feature is off unless every required variable is set. If none is set, no MCP listener starts. If
some are set and others are not, the server exits at startup with `invalid MCP configuration:
MCP configuration incomplete, missing: <names>`. Other startup errors, all fatal and prefixed
`invalid MCP configuration:`: a public URL that does not parse, is not `https`, has no host, or has a
path other than `/`, a query, a fragment or userinfo (`user:pass@`); a user id that is not a positive
integer, or no user id at all; `ODONIAN_MCP_CLIENTS` that is not a valid JSON list, is empty, or has an
entry with an empty or duplicate `client_id` or no `redirect_uris`. An empty list is
an error, never "allow everyone". At startup the server also revokes grants whose user id or client id
is no longer configured.

## Notifier

The notifier is one of the level-triggered reconcilers on the server's reconcile runner. It is a
no-op when `NOTIFY_URL` is unset: nothing is sent and nothing is logged.

| Variable | Default | Meaning |
|---|---|---|
| `NOTIFY_URL` | unset | Webhook to POST notifications to. Unset disables the notifier. |
| `NOTIFY_TOKEN` | required if `NOTIFY_URL` is set | Sent as `Authorization: Bearer <token>` to the webhook. |
| `NOTIFY_INTERVAL` | `30s` | Tick interval for the reconcile runner. This is the cadence for every reconciler, PR-watch included, not only the notifier. |
| `NOTIFY_FAILED_WINDOW` | `1h` | A `failed` task is notified only if it failed within this window. |
| `PRWATCH_RATE_LIMIT_FLOOR` | `1500` | Minimum remaining GitHub primary-quota budget PR-watch will leave for an owner's token. Once per owner per pass, before its first GitHub call, PR-watch checks the token's remaining quota (a free call); if it's at or below this floor, PR-watch enters the same per-owner backoff it uses after a 403 and skips the rest of that owner's checks until the quota window resets. `0` disables the check. The default of 1500 leaves headroom in the shared `odonian-forge-tokens` identity for the fleet's workers and reviewers, which need the quota more urgently than the reconciler does. |

Events the server publishes:

| Task state | Event | Priority | Notes |
|---|---|---|---|
| `approved` | `odonian-review` | P2 | Passed review; awaits the human merge decision. |
| `blocked` | `odonian-blocked` | P2 | Circuit breaker or operator; needs a human. |
| `failed` | `odonian-failed` | P3 | Recency-windowed by `NOTIFY_FAILED_WINDOW`. |
| PR merged | `odonian-merged` | | Published by PR-watch when a linked PR merges. |

The notifier has no dedup: a task that matches is re-published on every tick until it leaves the
matching state. Topics are dashed (`odonian-review`, not `odonian.review`) because ntfy rejects
dots in topic names.

```bash
export NOTIFY_URL="https://notifier.example.com/notify"
export NOTIFY_TOKEN="your-secret-token"
./bin/odonian server
```

## PR-watch reconciler

PR-watch runs on the same runner and needs no configuration beyond `FORGE_TOKENS`. It watches
`approved` tasks with `agent_merge=false` that carry a `pr` link, fetches PR state and review
decisions from GitHub, and applies:

| PR state | Action |
|---|---|
| merged | Task → `done`; publishes `odonian-merged`. |
| closed, unmerged | Task → `abandoned` (terminal). |
| open, "changes requested" newer than the approval | Task → `ready`; posts a marker comment on the PR explaining the bounce. |
| anything else | No action. |

### Forge tokens

The server reads a per-owner token file for PR-watch and stale-PR cleanup. The fleet and merger
need credentials in their own runtime environments as well; configuring only the server does
not authenticate workers. Each file contains one `owner=token` pair per line; quoted tokens and
`#` comments are allowed:

```
# ~/.odonian/forge-tokens (or $FORGE_TOKENS)
owner1=token_for_owner1
owner2="token_for_owner2"
```

PR-watch skips an owner when its token is missing, even for public repositories. It logs
`no forge token for owner` when the skipped count first appears or changes, and logs when the
owner is no longer skipped. Add the matching token to the server's file to enable checks;
the file is read again on later passes. An empty file disables PR-watch's checks, including its
stale-PR cleanup. Cleanup triggered by `POST /tasks/{id}/supersede` also skips GitHub requests when the matching
token is missing or empty, logging the owner and PR once for that cleanup attempt. The board
supersession still commits successfully.

The worker/reviewer harness has a separate fallback to its local `gh` authentication; that does
not authenticate the server or merger. The merger reads only its per-owner token file.
It does not fall back to `gh` authentication or `GH_TOKEN`; a
missing owner entry results in an unauthenticated merge request, which cannot merge the PR.

## Checkwatch reconciler

Checkwatch runs on the same runner and watches `checks` tasks with pull requests. It polls each PR
for the head commit's check status and transitions the task when checks complete, fail, or timeout.
See `docs/features/checks-gate.md` section C7 for the full design. Checkwatch shares the GitHub
rate limiter with PR-watch, so rate limits from either reconciler affect both. Checkwatch reads the same
`FORGE_TOKENS` file as PR-watch and skips owners with no token, as PR-watch does.

| Variable | Default | Meaning |
|---|---|---|
| `CHECKS_POLL_INTERVAL` | `2m` | Minimum time between passes of the reconciler. The reconciler will not run more often than this. |
| `CHECKS_SETTLE` | `2m` | Minimum time a task must stay in `checks` before a green result passes it to `review`. Protects against fast workflows finishing before slow ones register. |
| `CHECKS_NO_RUNS_GRACE` | `5m` | How long to wait after entering `checks` for the first check to appear before passing with "no checks reported". A repository with no CI or a path-filtered push that triggers nothing must not hang forever. |
| `CHECKS_TIMEOUT` | `3h` | Longest a task may stay in `checks` before timing out and moving to `blocked`. Prevents tasks from hanging indefinitely on stuck or missing CI. |

## CLI (`odonian <command>`)

| Variable | Default | Meaning |
|---|---|---|
| `ODONIAN_URL` | required | Base URL of the server. |
| `ODONIAN_TOKEN` | required | Bearer token. |
| `AGENT_ID` | | Agent identity sent on `claim`, `heartbeat`, and `submit`. The harness sets it per slot. |
| `AGENT_MODEL` | | Fallback model for `claim` when `--model` is not given. |
| `ODONIAN_MODEL` | `fleet` | Model name in the `<model>-<role>:` marker stamped on `pr-feedback ack` replies (`haiku-worker:`), so acknowledgements are attributable to a tier under the fleet's shared GitHub identity. |
| `GH_TOKEN` | | Fallback GitHub token for `pr-feedback` when no per-owner forge token applies. |
| `ODONIAN_DELIVERY_MODE` | `pull_request` | `pull_request` (branch + PR on a forge) or `local_commit` (the CLI commits into a local repo; no forge). |
| `ODONIAN_HOME` | `~/.odonian` | Root for harness state: agent ids, worktrees, repo clones, `env`, `forge-tokens`. |
| `ODONIAN_WORKTREE_HOME` | `$ODONIAN_HOME` in the CLI | Per-task worktree root in `local_commit` mode. The CLI requires one of these variables; the worker harness requires `ODONIAN_WORKTREE_HOME` explicitly. Use persistent storage for work that must survive a reboot. The sandbox demo deliberately uses `/tmp/odonian/worktrees`. |
| `ODONIAN_STATE_DIR` | user cache dir / temp dir | Root for the CLI's per-session attempt files (`<dir>/attempts/`): a research `claim` saves the attempt id there so the separate `heartbeat`/`submit`/`unclaim` processes can fence themselves to it. Unset, the CLI uses `<user-cache>/odonian/attempts`, falling back to `<temp>/odonian-attempts`. Mostly a test/isolation knob; fleet pods share nothing through it. |
| `ODONIAN_GATE_ENV` | unset | `local_commit` merge gate only: comma-separated names of *additional* environment variables to pass through to the gate's `make check`/`make test`. The gate otherwise runs with a scrubbed allowlist (basics plus Go/Rust/Python/Node/Java toolchain variables; no tokens or credentials). Name only what the repository's `make` needs — anything named here is visible to agent-written code. |
| `SANDBOX_NAME` | unset | Set by the sandbox runtime (`sbx`), not by the operator. Its presence is how `odonian approve` knows the local-commit gate may run agent-written code here; outside a sandbox the gate refuses unless `--allow-host-gate` is passed. |

The CLI also reads session/attempt identifiers that other processes inject — `ODONIAN_SESSION_ID`,
`CLAUDE_CODE_SESSION_ID`, `CODEX_SESSION_ID`, and the harness pin/preclaim variables. Those are
not operator tunables; see [Internal injected variables](#internal-injected-variables-not-operator-tunables).

## TUI (`odonian-tui`)

The TUI resolves configuration with precedence **flags > environment > config file > defaults**.
The file is TOML at `$XDG_CONFIG_HOME/odonian/config.toml` (default `~/.config/odonian/config.toml`);
a missing file is fine.

| Setting | Env | File key | Flag | Default | Meaning |
|---|---|---|---|---|---|
| Server URL | `ODONIAN_URL` | `url` | `--url` | required | Base URL of the server. |
| Token | `ODONIAN_TOKEN` | `token` | `--token` | required | Bearer token. A token read from a group/world-readable file draws a warning. |
| Actor | `ODONIAN_ACTOR` | `actor` | `--actor` | OS username | Identity recorded for operator actions taken from the TUI. |
| Default project | — | `default_project` | — | unset | File-only; no env or flag equivalent. |
| Poll interval | — | `poll_interval` | — | `2s` | File-only Go duration string; an unparseable value warns and keeps `2s`. |
| Hidden states | — | `hidden_states` | — | `["failed", "abandoned"]` | File-only list of state names the work-item pane hides and does not fetch. `[]` shows every state; an unknown name warns and is ignored. Example: `hidden_states = ["failed", "abandoned", "backlog"]`. |

## Harness (`harness/agent.sh` and its wrappers)

The harness sources `$ODONIAN_HOME/env` (copy `harness/env.example`). Every value can be
overridden per invocation.

| Variable | Default | Meaning |
|---|---|---|
| `ODONIAN_URL`, `ODONIAN_TOKEN` | required | As above. |
| `ODONIAN_PROJECT` | depends on the env file; see below | Set a full project UUID for one board. In `pull_request` mode, literal `all` discovers and drains projects with claimable work, cloning repos on demand. `local_commit` workers/reviewers require a UUID. |
| `ODONIAN_PROJECTS` | unset | In `all` mode, a comma-separated allowlist of project ids. |
| `ODONIAN_REPO` | | Local checkout for single-project mode. Ignored in `all` mode. |
| `ODONIAN_MAIN_REPO` | `$ODONIAN_REPO` | The canonical clone that worktrees are detached from. |
| `ODONIAN_REPOS_HIGH_GIB`, `ODONIAN_REPOS_LOW_GIB` | `14`, `8` | Disk watermarks for the on-demand clone cache in `all` mode: when usage crosses the high mark, clones are evicted until it is under the low mark. |
| `ODONIAN_GOCACHE_MAX_GIB` | `8` | Size cap in GiB for the Go build cache (`go env GOCACHE`). Before each dispatch the harness runs `go clean -cache` when the cache exceeds it, so the cache cannot fill the home volume. |
| `AGENT_SLOT` | wrapper default | Slot name (`worker-1`, `reviewer-2`, …). Each slot gets a persistent agent id and its own worktree. |
| `AGENT_CLAUDE_FLAGS` | empty | Extra flags appended to every `claude -p` dispatch. `sbx.sh` uses it to pass the flag a nested `claude` needs inside a sandbox. |
| `AGENT_CODEX_MODELS` | unset | Comma-separated models to dispatch through `codex exec` instead of `claude -p`. Routing only: removing a model reroutes its tasks to `claude -p`, it does not make them unclaimable. Scoped example: `AGENT_CODEX_MODELS=gpt-6.1-sol` in a deployment whose allowlist contains that model. |
| `AGENT_CODEX_FLAGS` | unset | Extra flags for `codex exec`, on top of the hardcoded `-c model_reasoning_effort=high`. |
| `AGENT_MUSE_MODELS` | unset | Comma-separated models to dispatch through `muse exec` instead of `claude -p`, for reviews only. Matched exactly, like `AGENT_CODEX_MODELS`. A model listed in both `AGENT_MUSE_MODELS` and `AGENT_CODEX_MODELS` is a configuration error: the harness exits at startup and names the model. All Muse models share one account key (`meta`) for account backoff. The harness removes `META_API_KEY` from the Muse child's environment, so Muse uses the signed-in subscription session rather than pay-as-you-go API billing. Do not set it on workers, and keep Muse models off `ODONIAN_ESCALATION_LADDER`. |
| `AGENT_MUSE_FLAGS` | unset | Extra flags for `muse exec`, added after `--model`. No reasoning effort is hardcoded; `muse exec` defaults to high and these flags can override it. |
| `ODONIAN_ACCOUNT_MAX_WINDOW` | `604800` (7 days) | Cap, in seconds, on any single account/model backoff window. |
| `ODONIAN_ACCOUNT_RESET_MARGIN` | `60` | Seconds added after a reset time stated by the provider CLI before the account is probed again. |
| `ODONIAN_ACCOUNT_SIGNIN_WINDOW` | `600` (10 minutes) | How long a sign-in failure holds the whole provider account before one probe dispatch. |
| `ODONIAN_MODEL_UNAVAILABLE_WINDOW` | `1800` (30 minutes) | How long a `model_unavailable` failure holds that one model before one probe dispatch. Unclassified failures instead keep escalating 30s-step backoff capped at 300s, per model (not tunable). |
| `ODONIAN_ADMISSION_TRIES` | `3` | Research preclaim: attempts of an admission claim that ends without a definite answer before it is recorded as ambiguous. |
| `ODONIAN_ADMISSION_RETRY_NAP` | `2` | Seconds slept between those admission retries. |
| `ODONIAN_AMBIGUOUS_RETRY_SECS` | `30` | Seconds an ambiguous admission is locally deferred before its remembered request id is replayed. Server deferral hints (`retry-after`/`not-before`) are clamped to 1–900s in code (not tunable). |
| `ODONIAN_RENEW_POLL_SECS` | `1` | Lease/permit monitors' wake interval while watching the model process. Fractional values are accepted as given to `sleep`. |
| `ODONIAN_RENEW_INTERVAL_SECS` | `20` | Lease (and research permit) renewal period for both harness monitors. Must stay well under `ODONIAN_LEASE_TTL`; nothing validates that for you. |
| `ODONIAN_FENCE_GRACE_SECS` | `5` | Research monitor only: seconds between TERM and KILL when stopping a process whose ownership was positively lost. |
| `ODONIAN_SESSION_RECOVERY` | `on` (anything but `off`) | Legacy dispatches only: `off` disables headless session recovery (resume-then-block) entirely. |
| `ODONIAN_MAX_RESUMES` | `3` | Resumes of a legacy session that ended with its task still owned, before the task is blocked. `0` means zero resumes. A non-numeric value falls back to `3` in code. |
| `ANTHROPIC_DEFAULT_HAIKU_MODEL`, `ANTHROPIC_DEFAULT_SONNET_MODEL`, `ANTHROPIC_DEFAULT_OPUS_MODEL`, `ANTHROPIC_DEFAULT_FABLE_MODEL` | unset in the harness | Model pins. Primarily consumed by the `claude` CLI to resolve the `haiku`/`sonnet`/`opus`/`fable` aliases to specific model ids. `agent.sh` also reads them so an alias and its pinned id share one backoff key and map to the Anthropic account. With no pin, the alias is its own backoff key. `harness/env.example` and `harness/sbx.sh` show scoped example pins; they are examples, not a record of what any deployment runs. `harness/verify-model-config.sh` checks the first three agree between environment and env file. |

Project selection is evaluated after sourcing `$ODONIAN_HOME/env`. The example file supplies
the placeholder `<project-uuid-or-all>` when the variable was unset or empty; replace it before
starting the fleet. That placeholder is treated as a project ID and can leave the slot polling
an empty queue indefinitely. With a different env file, or none, an unset or empty value after
configuration selects **all projects visible to the shared board token** in `pull_request`
mode. `local_commit` workers and reviewers reject this multi-project mode and exit; set a full
UUID for them, as the demo does. Choose an explicit UUID or, for `pull_request`, literal `all`
instead of relying on implicit scope. The repo-less merger uses all-project discovery for an
unset/empty value regardless of delivery mode.

Codex-routed reviewers authenticate with a `codex-auth` secret seeded from `~/.codex/auth.json`.
That credential rotates on every refresh and revokes its predecessor, so a snapshot copied into
several pods decays. [`deploy/fleet/README.md`](../deploy/fleet/README.md) covers the operational
consequences and the `make codex-auth` targets.

Muse-routed reviewers authenticate with a `muse-auth` secret holding the `auth.json` written by a
`muse login` run on Linux, with no API key stored by `muse auth`. A macOS `auth.json` does not
work, because macOS keeps the token in the keychain. The Linux file holds an access token and no
refresh token; when it expires the login is repeated and the secret re-created.
[`deploy/fleet/README.md`](../deploy/fleet/README.md) covers the setup.

### Internal injected variables (not operator tunables)

These are set by one Odonian process for another, per dispatch or per session. They are listed so
an operator reading logs, prompts, or a process environment can recognise them. Do not set them
in `~/.odonian/env`: the harness unsets and re-exports its own per dispatch and clears them
afterwards, and a stale value in an interactive shell can pin or fence the wrong task.

| Variable | Set by | Read by | Meaning |
|---|---|---|---|
| `ODONIAN_SELECTED_TASK_ID` | harness (legacy + merge) | `odonian next` | Pins `next` to the one task the harness selected under the global comparator. If it was raced away, `next` reports nothing claimable; it never falls back to another task. |
| `ODONIAN_PRECLAIMED_TASK_ID` | harness (research) | dispatched model session (prompt) | The task the harness already claimed/admitted before launch. The session works exactly this task and never claims again. |
| `ODONIAN_PRECLAIMED_ATTEMPT_ID` | harness (research) | dispatched model session | The admitted attempt; passed as `--attempt` on every heartbeat/submit to fence the session to it. Empty only when the claim carried no permit: policy `disabled`, or an unmapped model under `observe`. A *mapped* model under `observe` does get a permit and attempt — the claim is granted regardless of the pool decision, but the attempt is created (and a start debited when the hypothetical decision is admit), so fencing, renewal, and finalization all apply exactly as under `enforce`. |
| `ODONIAN_DISPATCH_ID` | harness | harness reaper | Unique marker stamped on the model process's environment (inherited by descendants) so leftovers can be reaped exactly after the dispatch. Never reaches the harness or its monitors. |
| `ODONIAN_SESSION_ID`, then `CLAUDE_CODE_SESSION_ID`, then `CODEX_SESSION_ID` | operator wrapper or the Claude/Codex harness running the worker | `odonian` CLI | First set value names the worker session that keys the CLI's saved attempt file, so a replacement session reclaiming a task never overwrites the file a stale session reads. With none set, the attempt file is per-task only and cannot tell two sessions apart. An explicit `--attempt` always overrides the file. |
| `AGENT_ID` | harness (per slot, from `agents/<slot>.id`) | CLI, model session | Agent identity on claim/heartbeat/submit/unclaim. Standalone CLI users set this themselves; inside the fleet it is harness-owned. |
| `AGENT_MODEL` | harness (task's model, per dispatch) | CLI, model session | Model of the current dispatch; also the fallback for `claim` without `--model`. The harness also exports it as `ODONIAN_MODEL` for the pr-feedback marker, overriding any env-file value for that dispatch. |
