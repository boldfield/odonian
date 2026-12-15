# Odonian fleet on Kubernetes

Run the worker/reviewer/merger fleet in-cluster instead of on a laptop. **Merger-first**: the merger
is non-LLM and repo-less (`odonian merge` is pure REST), so it proves the in-cluster plumbing with
no model-provider authentication. Workers and reviewers use a separate, heavier image containing
the model CLIs and build toolchains; both image definitions are present in this repository.

## Reference topology

This describes the author's infrastructure conventions, checked against repository build inputs
on 2026-11-03 (`b3da896`), not a fresh cluster inventory. Replace the contexts, registries,
namespaces and secret references for your installation.

- Two **separate** clusters: `summercamp-cp` (amd64) and `summercamp-lab` (arm64 Pis). They
  are not one mixed cluster, so fleet pods reach the server via its **public ingress**
  (`https://odonian.summercamp.eastharbor.casa`), not a cluster-DNS service name.
- **Placement:** mergers are cheap → run them on the **Pi (lab)** cluster. Workers/reviewers are
  memory-hungry (they build/test the target repo) → the **amd64 (cp)** cluster, with the 8 GB Pi as
  overflow. The real cap is the **subscription rate**, not node count — keep claude-agent replicas
  modest (the harness backs off on rate-limit).
- Images live in the internal registry `docker.summercamp.eastharbor.casa:32050/odonian/*`.

## Build + push the merger image (multi-arch)

```bash
make fleet-builder                     # ONCE: buildx builder that can push to the insecure (HTTP) registry
make merger-image                      # buildx → docker.summercamp.eastharbor.casa:32050/odonian/merger:latest
make merger-image FLEET_TAG=v1         # pin a tag
```

The internal registry serves **HTTP**, and multi-arch `--push` requires the `docker-container`
buildx driver — so a `daemon.json` `insecure-registries` entry is **not** enough; buildkit itself
must be told the registry is http. `make fleet-builder` creates a builder with that config (a
`buildkitd.toml` + `docker buildx create --driver docker-container`). `merger-image` then builds
`linux/amd64,linux/arm64` so the same tag runs on both clusters.

## Deployments are owned by manifests

Build and push images here. Update the matching pins in
[boldfield/manifests](https://github.com/boldfield/manifests), open a PR, and merge after review:

- `cp/odonian-fleet`: workers and reviewers, including the Codex and Muse auth init containers.
- `lab/odonian-fleet`: mergers.
- `cp/argocd/apps/odonian-fleet-{cp,lab}.yaml`: ArgoCD applications.

ArgoCD applies the manifests. There are no deployment copies in this repository.
The retired `fleet-deploy`, `merger-deploy`, `diff-fleet`, and `verify-fleet-tags` targets
fail with a pointer to the manifests project. This prevents an old command from reverting
GitOps-managed image pins. Runtime credentials remain out of band; see `secret.example.yaml`
and the manifests fleet READMEs. Server deployment is a separate migration.

## Workers + reviewers (amd64 / cp cluster)

These run `claude -p` against a real build, so they use the heavier `Dockerfile.fleet` (claude CLI +
Go/Rust/Python/C toolchains + git/gh + the harness + odonian CLI). **amd64-only for now** — the
arm64 (Pi) build comes later with the cross-arch build/test dimension. The merger stays multi-arch
and keeps running on the Pis.

**Note on Go symlinks:** The Dockerfile creates symlinks from `/usr/local/go/bin/{go,gofmt}` to
`/usr/local/bin/` because the Codex-based reviewer (`gpt-6.1-sol` / legacy `gpt-5.5`) rebuilds its
shell's PATH and does not inherit Docker `ENV` additions. Go binaries must be in `/usr/local/bin`
or Go reviews fail spuriously.
The existing `PATH` env var in the Dockerfile still helps all other environments.

**Note on PyYAML:** The Dockerfile installs `python3-yaml` because the manifests repo and other
projects validate Kubernetes manifests through a capability ladder: `kubectl kustomize` if kubectl
is present, else a python3 `yaml.safe_load_all` parse. Without PyYAML, validation silently skips
and broken manifests would pass review. Installing the system package ensures the fallback validation works.

### 1. Build + push the fleet image

```sh
make fleet-builder   # once, if you haven't already (insecure-registry buildx builder)
make fleet-image     # builds linux/amd64, pushes to the internal registry
```

### 2. Subscription auth secret (token never goes through git/logs)

Each worker/reviewer authenticates Claude with a **`claude setup-token`** subscription OAuth
token. Generate it on your laptop, then run the update target (requires Python 3 and kubectl):

```sh
claude setup-token       # complete browser login and copy the printed token
make claude-auth         # paste at the hidden prompt; updates Secret and restarts both deployments
make claude-auth-check   # read-only: checks stored token and every worker/reviewer pod
```

`claude-auth` updates `claude-oauth/token`, restarts **worker and reviewer**, waits for both
rollouts, then checks synchronization. Pod replacement can interrupt in-flight work; choose an
appropriate window. A failed Secret update prevents any restart. A later failure reports partial
completion; inspect the rollout state before retrying. The server and merger are not restarted.

For noninteractive use, supply `CLAUDE_AUTH_TOKEN_FILE` pointing to a protected token file, or
inherit `CLAUDE_CODE_OAUTH_TOKEN` from your environment. File input takes precedence; an invalid
file does not fall back to another credential. Do not put the token in a Make command-line
assignment. Tokens are never printed, included in subprocess arguments, or written to temporary
files by these commands. An existing Secret is patched without replacing unrelated keys/metadata.

```sh
CLAUDE_AUTH_TOKEN_FILE="$HOME/.config/odonian/claude-token" make claude-auth
make claude-auth-check CP_CONTEXT=admin@summercamp-cp FLEET_NAMESPACE=odonian-fleet
```

The check uses no model calls and changes no cluster state. It compares the injected token in
every non-terminating worker/reviewer pod with the Secret, and optionally compares a supplied
file/environment token. It prints only match/mismatch/unknown, never tokens or fingerprints.
Missing resources, incomplete rollouts, zero replicas, mismatches and unverifiable pods return
nonzero. It requires permission to get Secrets/deployments/pods and exec into the fleet containers
(which must provide `sh` and `sha256sum`). The update additionally needs Secret create/patch and
deployment patch/watch access. Both targets honor `CP_CONTEXT` and `FLEET_NAMESPACE`.

**Synchronized does not mean accepted by Claude or within subscription limits.** The check does
not infer token expiry or use `claude auth status` as a live authentication test. Confirm provider
acceptance on the next real Claude dispatch. These targets do not change Codex credentials.

The `odonian-fleet` (server API token) and `odonian-forge-tokens` secrets from the merger setup are
reused — create them in this namespace on the cp cluster too if they aren't there yet.

### 2b. codex auth for gpt-6.1-sol reviewers (and gpt-5.5) — READ THIS, IT EXPIRES

Reviewers that run `gpt-6.1-sol` or `gpt-5.5` (via `AGENT_CODEX_MODELS`) authenticate codex with the `codex-auth`
secret, seeded from `~/.codex/auth.json` (see `secret.example.yaml`). Unlike the claude
`setup-token`, **shared refresh-token snapshots can invalidate one another.**

Under `auth_mode: chatgpt`, codex uses **refresh-token rotation**: every refresh mints a new refresh
token and *revokes the previous one*. The secret is therefore a **snapshot**. The
`codex-auth-setup` initContainer copies it into a writable `codex-home` emptyDir **only at pod
start**, and each pod rotates its own copy independently, never writing back. So every reviewer
replica plus any machine where you run `codex` locally are all rotating the same lineage and
revoking each other. Expect it to break periodically — a 4-replica fleet survived ~13 days.

Symptom: reviewers log `Your access token could not be refreshed because your refresh token was
revoked` plus `401 Unauthorized`, and every Codex reviewer (`gpt-6.1-sol` / `gpt-5.5`) dispatch
exits `rc=1`. Earlier harnesses repeatedly selected failing queue-head work. The current harness
recognizes sign-in failures, backs off the affected account and hands back owned claims where
possible; model-unavailable responses have separate model backoff. This reduces repeated failed
dispatches but does not repair credentials or guarantee progress when every eligible backend is
unavailable. See [operations](../../docs/operations.md) and [configuration](../../docs/configuration.md).

Check and repair:

```sh
make codex-auth-check    # compares local vs cluster token freshness
codex login              # interactive; rotates to a fresh token locally
make codex-auth          # re-seeds the secret AND rolls the reviewers
```

The rollout restart is **mandatory** — updating the secret alone does nothing, because the
initContainer only reads it at pod start. Restarting reviewers can interrupt in-flight work.

Running exactly one codex-capable reviewer reduces the churn (one rotation lineage instead of N) at
the cost of Codex reviewer (`gpt-6.1-sol` / `gpt-5.5`) throughput. `auth_mode: apikey` avoids
rotation entirely but moves you
from subscription to API billing.

### 2c. muse auth for Muse reviewers

Reviewers that run a Muse model (`muse-wonder-1.0`, `muse-wonder-full-1.0`, `muse-ember-1.0`, listed in
`AGENT_MUSE_MODELS`) authenticate with the `muse-auth` secret, seeded from the `auth.json` of a `muse login` run on
Linux with no API key stored by `muse auth` (see `secret.example.yaml`). A macOS
`~/.config/muse/auth.json` does not work: the token is in the keychain, not the file. It is for reviewers only; workers get neither the secret nor
`AGENT_MUSE_MODELS`.

Muse writes lock files and refreshed tokens next to `auth.json`, so an init container copies the
secret into a writable `emptyDir` mounted at `/home/agent/.config/muse`. As with Codex, a refreshed
token lives only in that pod's copy and every reviewer pod refreshes independently, so if the
provider rotates refresh tokens the secret goes stale and must be re-created, then the reviewers
restarted.

Add the Muse models to `ODONIAN_MODELS` so tasks can name them in `review_models`, but not to
`ODONIAN_ESCALATION_LADDER`: Muse is review-only. The harness withholds `META_API_KEY` from Muse. A
model must not appear in both `AGENT_MUSE_MODELS` and `AGENT_CODEX_MODELS`, or the harness exits at
startup.

### 3. Request the rollout in manifests

Verify the image tag exists in the internal registry, update every corresponding pin in
`boldfield/manifests`, and open the rollout PR there. ArgoCD deploys after the human merge gate.
Preserve existing replica counts and authentication Secret references. Do not apply workload
YAML or change workload images directly from this repository.

### Repo clone cache (multi-project mode)

In multi-project mode (`ODONIAN_PROJECT=all`, the fleet default) each pod clones every repo it
ever touches into `$ODONIAN_HOME/repos`. Reviewers accumulate the widest set — one clone per repo
they've ever reviewed — because they poll across all boards. On 2026-08-07 that unbounded cache
filled the 20Gi `emptyDir` HOME and got 37 pods evicted (23 reviewer / 14 worker) with `Usage of
EmptyDir volume "home" exceeds the limit "20Gi"`, with no node under disk/memory/PID pressure — it
was purely the per-pod cap.

`harness/agent.sh` now prunes that cache itself, once per dispatch, before setting up the task's
clone/worktree: it measures `$ODONIAN_HOME` usage and, once it crosses a high-water mark, deletes
the least-recently-used clones (oldest `.odonian-last-used` marker first, never the clone the
in-flight task needs) until usage is back at or under a low-water mark. Two env vars tune it:

- `ODONIAN_REPOS_HIGH_GIB` (default `14`) — usage above this triggers a prune pass.
- `ODONIAN_REPOS_LOW_GIB` (default `8`) — prune deletes clones until usage is at or below this.

Defaults were sized for the reference 20Gi emptyDir, leaving headroom for worktrees and tool caches, which
also live under `$ODONIAN_HOME` but are not touched by this prune — only `$ODONIAN_HOME/repos`
is in scope.

### Research pacing and launcher rollout

Research workers and reviewers request admission before launching a model: `harness/agent.sh` runs
`odonian claim` for the chosen research task, starts the configured model CLI only if the server admits it (passing
`ODONIAN_PRECLAIMED_TASK_ID` and `ODONIAN_PRECLAIMED_ATTEMPT_ID`), renews the permit while the process
lives, and finalizes it on exit. A denied task stays `ready` and the launcher moves on and retries on its
own. Build, design and merge slots are unaffected.

Rolling pacing out to the fleet is an ordering problem, and the image pins live in the manifests repository
(not changed from here):

1. Roll the new fleet image to every research worker and reviewer while the server's
   `ODONIAN_RESEARCH_POLICY_MODE` is still unset or `disabled`; the new launcher works with the policy off.
2. Drain any launcher still on an older image before the server enforces. An older launcher starts the model
   first and lets the model claim, so under `enforce` it spends model usage on claims that are then denied.
3. Only then set the mode (`observe`, then `enforce`) on the server.

The server-side variables, the observe/calibrate queries, the rollback and the smoke test are in
[`docs/runbooks/research-pacing-rollout.md`](../../docs/runbooks/research-pacing-rollout.md). Fleet timing is
tunable with `ODONIAN_RENEW_INTERVAL_SECS` (permit/lease renewal period, default `20`, which must stay well
under `ODONIAN_LEASE_TTL`), `ODONIAN_ADMISSION_TRIES` and `ODONIAN_ADMISSION_RETRY_NAP`.

### PDF rendering and source inspection

The fleet image includes Poppler utilities (`pdfinfo`, `pdftoppm`, `pdftotext`) for PDF rendering
and text extraction, used by research workflows that inspect source PDFs.

**Source-inspection procedure:**

To render or inspect a PDF file within a worker/reviewer pod:

1. **Get PDF metadata:** `pdfinfo /path/to/file.pdf` — lists page count, dimensions, encryption
   status, and other document properties. Metadata alone does not establish redaction.
2. **Render a page to image:** `pdftoppm -png -singlefile -f 2 -l 2 /path/to/file.pdf /tmp/page` —
   renders page 2 of the PDF to a PNG image at `/tmp/page.png`. Use `-f` and `-l` to specify the
   page range; `-png` sets the output format.
3. **Extract text from a page:** `pdftotext -f 2 -l 2 /path/to/file.pdf -` — extracts text from
   page 2, writing to stdout. Scanned pages, extraction restrictions or malformed content can
   produce empty output. Inspect the rendered page; empty text is not proof of redaction.

**Performance note:** Large PDFs or full-document operations (extracting all pages) can be
memory-intensive. Extract specific page ranges when possible. Rendering outputs (images and
extracted text) are ephemeral — store them in temporary directories (`/tmp` or pod-local
`emptyDir` volumes) and clean them up to avoid filling the pod's home volume.

### SVG rendering

### Container memory-limit OOM vs. host memory pressure

**OOMKill variants.** When a fleet pod is OOMKilled, determine whether it hit the **container memory
limit** (a pod-local cgroup constraint) or **host memory pressure** (node-wide resource exhaustion).
Check the kernel log on the node and the pod's status:

- **Container memory-limit OOM:** Kernel records show `CONSTRAINT_MEMCG` (memory cgroup constraint violated)
  with a specific limit in kB (e.g., `6291456 kB = 6 GiB`). The pod's exit status is `137` (OOMKilled).
  The node itself may be healthy with available memory. Mitigation: **reduce concurrent workload within
  the pod**, or raise the pod's memory request/limit. Example: on 2026-12-15, reviewer pods running
  `make check` and `make test` with parallel tool calls exhausted their 6 GiB limit when both processes
  ran concurrently, each consuming ~2.7-2.9 GiB. Sequential execution (check → then test) reduced peak
  usage. Prompts enforce sequential validation of heavyweight targets.
- **Host memory pressure:** Kernel logs show `CONSTRAINT_NONE` or no memory constraint in the OOMKill
  record; the node's `/proc/pressure/memory` or tools like `node-exporter` show significant pressure
  (high `some` and `full` lines). The node may evict multiple pods across namespaces. Mitigation:
  **reduce node population** (fewer pod replicas or smaller pods) or **scale the node pool**.

Do not claim prompting alone provides hard enforcement or that every OOM is caused by concurrency; both
variants require operational response. Use kernel records and node metrics to distinguish them, then
choose the appropriate mitigation path.

The fleet image includes `rsvg-convert` for rendering SVG files to PNG, enabling workflows that
need to convert vector graphics to raster images.

**SVG-to-PNG conversion:**

To render an SVG file within a worker/reviewer pod:

```sh
rsvg-convert /path/to/file.svg -o /tmp/output.png
```

Optional flags:
- `-w <width>` and `-h <height>` — specify output dimensions in pixels; consult `rsvg-convert --help` for aspect-ratio controls
- `-f png` (default) or `-f pdf` — output format
- `--background-color rgb(255,255,255)` — set background color (default: transparent)

**Runtime verification:** The fleet image verifies SVG rendering capability during build by
running a synthetic smoke check (`svg-smoke-check.sh`) as the non-root user (UID 1000). This
ensures `rsvg-convert` and its required libraries are available at runtime.

**Manual smoke-check run:** To verify SVG rendering with the fleet image, override the entrypoint:

```sh
docker run --rm --entrypoint /usr/local/bin/svg-smoke-check.sh <image>
```

### Releasing a new fleet image

1. Build and push an explicit version: `make fleet-image VERSION=<version> FLEET_TAG=<version>`
   and `make merger-image VERSION=<version> FLEET_TAG=<version>`.
2. Verify the published registry manifests and architectures before proposing image pins.
3. Open the rollout PR in `boldfield/manifests`, including the image digest and validation.
4. After review and merge, observe the ArgoCD fleet applications and deployment rollouts.

Do not reuse an existing release tag or use `:latest` for deployed workloads. If image construction
uses an existing runtime base, record its digest and the replacement CLI/harness source revision
in the rollout PR. A rollback is another reviewed change to the manifest pins.
