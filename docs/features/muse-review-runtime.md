# Muse Code as a review runtime

> Status: shipped in v0.28.0 and rolled out to the fleet on 2026-11-28. First review through the
> harness with a Muse reviewer: 2026-11-29. Open items are under [Not verified](#not-verified).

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
from an unavailable model. Muse's quota message is classified as a usage limit on the `meta`
account, and the reset time it states is honoured. Captured from reviewer pods on 2026-12-19
(request id varies):

```
agent loop failed: model failed: API error 429 [request_id=c3aab7b0-ad82-4fe8-96c7-be5af72bd93a]: Subscription quota exhausted. Your usage window resets at 2026-12-21T00:00:00Z. (rate_limit_error)
```

The match is on the last non-blank line only, on `API error 429` followed by `Subscription quota
exhausted`. `parse_reset_epoch` reads the `resets at <RFC 3339 UTC>` timestamp, so one exhausted
Muse model holds every Muse model until the reset plus the margin (capped like other accounts).

There are no samples of Muse's sign-in or unavailable-model wording yet. Until there are, those
failures get the existing generic handling, keyed to the `meta` account. Add patterns when real
failures have been captured from reviewer logs; do not guess them.

## Fleet image

`deploy/fleet/Dockerfile.fleet` installs the Muse CLI with Meta's installer
(`https://dev.meta.ai/install.sh`) into `/opt/muse`, with a symlink in `/usr/local/bin`. It is
outside `/home/agent` because reviewer pods mount a volume over `/home/agent`, which would hide
an install under the home directory.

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

## Verified

On a laptop with Muse Code 1.4.25, before the build:

- A second `muse exec` with the same `--session-id` continued the first session.
- `muse exec --list-models` lists the three models in scope.
- The release channel is readable without signing in, and the launcher honours
  `MUSE_NO_AUTO_UPDATE=1`.

In a reviewer pod on the `fleet-v0.28.0` image, 2026-11-28:

- The install on Linux: `muse` runs as the pod's user from `/opt/muse`.
- The exact start command above, on each of `muse-wonder-1.0`, `muse-wonder-full-1.0` and
  `muse-ember-1.0`. Each ran a shell command unattended and exited 0 in 12 to 18 seconds.
- Resume: a second run with the same session id continued the first, on all three models.
- The credential: the `auth.json` copied by the init container signed the runs in.
- Muse refuses to start when `/tmp` is inside its workspace, which is the case when the working
  directory is `/`. The harness dispatches from the task worktree, so reviews are not affected;
  a hand check must `cd` somewhere else first.

Through the harness, 2026-11-29:

- One real review on `muse-wonder-1.0`, alongside `opus` and `gpt-5.6-sol`, on a task of another
  project. The Muse reviewer claimed the review, reported running the project's checks and
  tests, and submitted an approval 53 minutes later on a single claim, with no retry or handback. The other
  two reviewers also approved.

## Not verified

- A Muse rejection, and the rework round that follows it.
- A review through the harness on `muse-wonder-full-1.0` or `muse-ember-1.0`.
- A resume through the harness. The only review so far finished in one dispatch.
- What Muse prints when it is signed out or the model is unavailable. Until that is captured,
  there is no Muse-specific classification for those (see [Dispatch failures](#dispatch-failures)).
- How long the credential lasts. It was about one day old at the first review.

## Rollout

Done:

1. Harness, image and documentation changes merged; server, fleet and merger images released as
   v0.28.0.
2. The `muse-auth` secret created in the fleet namespace, from a Linux login.
3. Manifests change applied: the secret mount and init container on reviewers,
   `AGENT_MUSE_MODELS` on reviewers, the three models in `ODONIAN_MODELS`.
4. Hand check in one reviewer pod: the start command on each model, then again with the same
   session id.
5. One task with a Muse model in `review_models`, and its review read.
