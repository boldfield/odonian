# Muse Code as a review runtime

> Status: design, 2026-11-28. Harness and image support is implemented; the fleet rollout is pending.

## Goal

Reviewers can run a review with the Muse Code CLI (`muse exec`), the same way they can run one
with Codex today. A task opts in by naming a Muse model in `review_models`. Nothing defaults to
Muse: default reviewers, the default author model and the escalation ladder stay on Anthropic
models.

## Scope

In scope:

- The harness dispatches a review through `muse exec` when the model is a Muse model.
- The fleet image carries the Muse CLI.
- Reviewer pods carry a Muse subscription credential.
- Three models: `muse-wonder-1.0`, `muse-wonder-full-1.0`, `muse-ember-1.0`.

Out of scope:

- Authoring with Muse. Workers get neither the credential nor the routing variable, and the
  Muse models stay off `ODONIAN_ESCALATION_LADDER`. This is enforced by deployment, as it is for
  Codex; the server does not reject a task whose author model is a Muse model, and such a task
  would sit unclaimed.
- The research track. Its reviewer pair and adjudicator are unchanged.
- The evaluation adapter (`internal/evaluation/muse.go`, `cmd/muse-adapter`). It stays as it is,
  isolated from dispatch and pinned to `muse-spark-1.3`.
- The local sandbox (`harness/sbx.sh`, `harness/sbx-agent-setup.sh`).

## Runtime selection

`harness/agent.sh` chooses between two runtimes with a boolean (`use_codex`). That becomes a
runtime name with three values:

| Runtime | Chosen when | Account key |
|---|---|---|
| `muse` | the model is in `AGENT_MUSE_MODELS` | `meta` |
| `codex` | the model is in `AGENT_CODEX_MODELS` | `openai` |
| `claude` | otherwise | unchanged |

`AGENT_MUSE_MODELS` is a comma-separated list matched exactly, like `AGENT_CODEX_MODELS`. A model
listed in both is a configuration error: the harness exits at startup and names the model.

`account_of` returns `meta` for a Muse model, so account backoff treats all Muse models as one
account, separate from Anthropic and OpenAI.

## The Muse command

Start:

```
muse exec --disable-approval --disable-sandbox --no-foreign-personal-context \
  --model "$AGENT_MODEL" ${AGENT_MUSE_FLAGS:-} --session-id "$session_id" "$prompt"
```

Resume uses the same command with the same session id and the resume prompt. Muse continues a
session when `muse exec` is given an existing `--session-id`; there is no separate resume
subcommand for headless runs. The harness generates the session id, as it does for Claude, so it
never has to parse one from output.

- `--disable-approval --disable-sandbox`: the reviewer runs `git`, `gh`, `make` and the `odonian`
  CLI unattended inside a pod that is already the sandbox. This matches Codex's
  `--sandbox danger-full-access` and Claude's `--dangerously-skip-permissions`.
- Not `--yolo`: `--yolo` also trusts the workspace, which loads skills and rules from the checkout
  under review.
- `--no-foreign-personal-context`: no personal rules or skills from the pod's home.
- No reasoning effort is hardcoded. `muse exec` defaults to high; `AGENT_MUSE_FLAGS` can override.
- The final answer is on stdout and diagnostics are on stderr, which is what the harness already
  records for a dispatch.
- The harness removes `META_API_KEY` from the Muse child's environment. Muse prefers an API key
  over the signed-in session, and an API key is billed pay-as-you-go rather than against the
  subscription.

## Dispatch failures

`classify_dispatch_failure` matches provider wording to tell a rate limit from a sign-in failure
from an unavailable model. There are no samples of Muse's wording for these yet. Until there are,
a failed Muse dispatch gets the existing generic handling, keyed to the `meta` account. Add
patterns when real failures have been captured from reviewer logs; do not guess them.

## Fleet image

`deploy/fleet/Dockerfile.fleet` installs the Muse CLI with Meta's installer
(`https://dev.meta.ai/install.sh`), for the user the harness runs as.

- The installer takes the current version of the release channel; it has no option for an exact
  version. The image digest is the pin. The build prints `muse --version` so the version is in the
  build log.
- The image sets `MUSE_NO_AUTO_UPDATE=1`. Without it the launcher checks for and installs a new
  version at run time, which would change the CLI under a pinned image.
- The installer supports Linux on x86-64 and arm64. Only the amd64 fleet image needs it.
- `harness/verify-model-config.sh` reports whether `muse` is on `PATH` and, when
  `AGENT_MUSE_MODELS` is set, fails if it is not.

## Credentials

Muse keeps its signed-in session in `~/.config/muse/auth.json` and writes lock files and refreshed
tokens next to it, so the directory must be writable.

Reviewer pods follow the Codex pattern: a `muse-auth` secret holds `auth.json`, and an init
container copies it into a writable directory under the pod's home.

The `auth.json` must come from a `muse login` run on Linux, with no API key stored by `muse auth`.
On macOS Muse keeps the token in the keychain and `auth.json` holds only metadata
(`"storage": "keychain"`), so a secret made from a Mac's file carries no credential. The way that
worked on 2026-11-28: start a Linux container with an empty directory mounted at
`/root/.config/muse`, install Muse with Meta's installer, run `muse login`, approve the code in a
browser, and create the secret from the `auth.json` it writes. That file had an `access_token`
and no keychain reference.

Known limits:

- The Linux `auth.json` held an access token and no refresh token. How long it lasts is not
  known. When it expires, repeat the login and re-create the secret.
- Anything Muse rewrites in the pod's copy is lost when the pod restarts.
- Every reviewer pod starts from the same credential.

Muse also needs a writable location for session logs, because resume depends on them.

## Server configuration

No server code changes. To let tasks name the models, add them to `ODONIAN_MODELS`. Do not add
them to `ODONIAN_ESCALATION_LADDER`.

## Verified so far

On a laptop with Muse Code 1.4.25:

- `muse exec --yolo --model muse-spark-1.3` ran headless, wrote the answer to stdout and exited 0.
- A second `muse exec` with the same `--session-id` continued the first session.
- `muse exec --list-models` lists the three models in scope.
- The release channel is readable without signing in, and the launcher honours
  `MUSE_NO_AUTO_UPDATE=1`.

Not verified:

- The exact flag set above (`--disable-approval --disable-sandbox` without workspace trust).
- A run on any of the three models in scope.
- The install on Linux.
- What Muse prints when it is rate limited or signed out.

## Rollout

1. Merge the harness, image and documentation changes; release the fleet and merger images.
2. Operator creates the `muse-auth` secret in the fleet namespace.
3. Manifests change: the secret mount and init container on reviewers, `AGENT_MUSE_MODELS` on
   reviewers, the three models in `ODONIAN_MODELS`.
4. On one reviewer pod, run the start command by hand with a trivial prompt on each model, then
   again with the same session id. This covers the unverified items above.
5. Create one task with a Muse model in `review_models` and read the review it produces.
