# MCP server for operator sessions

> Status: implemented. Deployment and the check with real Claude clients are pending. Design revised 2026-12-01 after an external design review.

## Goal

An operator working in Claude (claude.ai, the desktop and mobile apps, Claude Code) can read the
board and do operator work on it through typed MCP tools, instead of hand-written `curl` calls
against the REST API. The MCP endpoint is part of the API server process and is reachable from the
public internet. A person signs in with GitHub; only allowlisted GitHub accounts get in.

## Scope

In scope:

- A Streamable HTTP MCP endpoint served by the `odonian` server binary.
- OAuth sign-in for that endpoint, with GitHub as the identity provider.
- Tools for operator work: reading projects, documents, tasks and events; creating documents and
  tasks; promote, transition, update, hold, release and priority.

Out of scope:

- Fleet work. No tool claims, heartbeats, unclaims, submits, reviews or lands a task, and
  `transition_task` cannot complete a task or act on review or merge tasks (see
  [Tools](#tools)). Workers, reviewers and mergers keep using the `odonian` CLI.
- Research permits, evaluation campaigns and pprof.
- Any change to REST authentication. The REST API keeps the static `ODONIAN_TOKEN` and stays on
  the internal network.
- Per-project permissions. An allowlisted operator can act on every project.
- MCP resources, prompts, sampling and elicitation. Tools only.
- Browser-based MCP clients. Requests that carry an `Origin` header are refused.
- Dynamic Client Registration and Client ID Metadata Documents. Clients are pre-registered.

## Facts this design depends on

Checked against primary sources on 2026-12-01. Re-check them when the work starts. The sign-in
vertical slice ([Order of work](#order-of-work)) exists to test the Claude-specific ones early.

- The current MCP specification revision is `2026-07-28`. It is sessionless.
- A protected MCP server must publish OAuth Protected Resource Metadata (RFC 9728), must check
  that a token was issued for it (audience), and must not accept or forward tokens issued for
  anything else.
- The authorization server must implement OAuth 2.1, publish metadata (RFC 8414 or OIDC
  discovery) and advertise `code_challenge_methods_supported`. Clients must use PKCE with S256
  and must send a `resource` parameter (RFC 8707).
- OAuth 2.1 removes `redirect_uri` from the token request.
- Client registration: clients try a pre-registered client id first, then Client ID Metadata
  Documents, then Dynamic Client Registration (deprecated as of `2026-07-28`).
- Claude's connector settings accept a client id entered by the user. Claude Code accepts
  `--client-id` and `--callback-port`.
- Claude needs a `401` to start sign-in, uses only the first `authorization_servers` entry,
  requires `resource` to equal the URL the user entered, and sends form-encoded token requests.
  It times out discovery and code exchange at 10 s and refresh at 30 s.
- claude.ai's callback is `https://claude.ai/api/mcp/auth_callback`. Claude Code uses a loopback
  redirect, `http://localhost:PORT/callback` or `http://127.0.0.1:PORT/callback`.
- claude.ai connects from Anthropic's network, so the endpoint must be public on port 443.
  Claude Code connects from the operator's machine.
- GitHub supports PKCE. When an authorization request omits `scope`, GitHub can reuse scopes the
  user granted that OAuth App before. A token with no scopes can read the signed-in user's public
  profile, which includes the login and the numeric id.
- The official Go SDK, `github.com/modelcontextprotocol/go-sdk` v1.9.0, needs Go 1.25.0. It has a
  Streamable HTTP handler (`mcp.NewStreamableHTTPHandler`), a stateless mode
  (`StreamableHTTPOptions.Stateless`, the only mode that serves `2026-07-28`), bearer middleware
  (`auth.RequireBearerToken`) and a metadata handler (`auth.ProtectedResourceMetadataHandler`).
  It has no authorization server and does not check `Origin` by default.
- Tailscale Funnel serves only the tailnet's `*.ts.net` names and terminates TLS in the Tailscale
  proxy.

## Shape

GitHub cannot be the authorization server that MCP clients talk to: a GitHub token is not issued
for Odonian, so accepting one would be token passthrough. Odonian is therefore its own
authorization server and uses GitHub only to learn who is signing in.

```
MCP client ──(1) POST /mcp, no token ──────────────▶ Odonian   401 + metadata pointer
MCP client ──(2) browser: /oauth/authorize ────────▶ Odonian   sets a session cookie, consent page
browser    ──(3) redirect ─────────────────────────▶ GitHub    user signs in
browser    ──(4) /oauth/github/callback ───────────▶ Odonian   same cookie required; reads id +
                                                                login, checks allowlist, discards
                                                                the GitHub token
browser    ──(5) redirect with Odonian's code ─────▶ MCP client
MCP client ──(6) POST /oauth/token (code + PKCE) ──▶ Odonian   access + refresh token
MCP client ──(7) POST /mcp with access token ──────▶ Odonian   tools
```

An off-the-shelf OAuth broker in front of the server was considered and rejected: it is a second
service to deploy, upgrade and secure for one operator. The server-side scope is kept small
instead: one grant flow, public clients, PKCE required, pre-registered clients, allowlisted users.

## A second listener

The MCP and OAuth routes are served on their own listener (`ODONIAN_MCP_ADDR`) with their own mux.
That mux has no REST routes, and the REST mux has no MCP or OAuth routes. The public route points
at the second port only, so a mistake in the public route cannot expose the REST API.

The two sides do not share credentials: `/mcp` rejects `ODONIAN_TOKEN`, and the REST API rejects
OAuth access tokens.

The MCP listener has its own limits, because it is public:

- `ReadHeaderTimeout` 5 s, `ReadTimeout` 30 s, `WriteTimeout` 60 s, `IdleTimeout` 120 s.
- Request bodies are capped at 1 MB.
- At most 16 requests are handled at once; further requests get `503`.
- Requests whose `Host` is not the public URL's host are refused.

The issuer, the resource URL, callback URLs and cookie attributes come only from
`ODONIAN_MCP_PUBLIC_URL`. Nothing is derived from the incoming request.

On shutdown the server drains both listeners. The existing REST listener has no timeouts today
(`cmd/odonian/main.go:482`); that is unchanged by this work.

## Configuration

| Variable | Meaning |
|---|---|
| `ODONIAN_MCP_ADDR` | Listen address for the MCP listener, for example `:8081`. |
| `ODONIAN_MCP_PUBLIC_URL` | Public origin, for example `https://odonian-mcp.example.ts.net`. It is the OAuth issuer; the MCP resource is this plus `/mcp`. Must be `https`. |
| `ODONIAN_MCP_GITHUB_CLIENT_ID` | Client id of a GitHub OAuth App used for nothing else. |
| `ODONIAN_MCP_GITHUB_CLIENT_SECRET` | Its client secret. |
| `ODONIAN_MCP_GITHUB_USER_IDS` | Comma-separated numeric GitHub user ids allowed in. |
| `ODONIAN_MCP_CLIENTS` | JSON list of pre-registered clients: `client_id`, `name`, `redirect_uris`. |
| `ODONIAN_MCP_TRUST_FORWARDED_FOR` | Optional. `true` to take the caller's address from `X-Forwarded-For`. |

The feature is off unless every required variable is set. If some are set and others are not, the
server exits at startup and names the missing ones. An empty user or client list is a startup
error, not "allow everyone".

The user allowlist holds numeric ids, not logins. A GitHub login can be renamed and then
registered by someone else; the numeric id cannot.

At startup the server revokes every grant whose user id or client id is no longer configured.
Adding the id back later does not bring those grants back.

## OAuth endpoints

All on the MCP listener.

| Route | Purpose |
|---|---|
| `GET /.well-known/oauth-protected-resource/mcp` and `GET /.well-known/oauth-protected-resource` | Resource metadata. |
| `GET /.well-known/oauth-authorization-server` | Authorization server metadata. |
| `GET /oauth/authorize` | Validates the request, sets the session cookie, shows the consent page. |
| `POST /oauth/authorize` | Consent given; redirects to GitHub. |
| `GET /oauth/github/callback` | Return from GitHub. |
| `POST /oauth/token` | `authorization_code` and `refresh_token` grants, form-encoded. |

Resource metadata: `resource` (the MCP URL), `authorization_servers` (one entry, the issuer),
`scopes_supported: ["operator"]`, `bearer_methods_supported: ["header"]`.

Authorization server metadata:

- `issuer`, `authorization_endpoint`, `token_endpoint` (absolute URLs under the public URL)
- `response_types_supported: ["code"]`
- `grant_types_supported: ["authorization_code", "refresh_token"]`
- `code_challenge_methods_supported: ["S256"]`
- `token_endpoint_auth_methods_supported: ["none"]`
- `scopes_supported: ["operator"]`
- `authorization_response_iss_parameter_supported: true`
- no `registration_endpoint`, no `client_id_metadata_document_supported`

There is one scope, `operator`. Every grant gets it whatever the request asks for.

### Clients

Clients are public clients listed in `ODONIAN_MCP_CLIENTS`. The operator enters the client id in
the connector's settings (or passes `--client-id` to Claude Code). The server fetches nothing.

`redirect_uri` must equal one of the client's configured URIs exactly. The one exception is
loopback: for a configured `http://localhost/...` or `http://127.0.0.1/...` URI the port in the
request is ignored, as OAuth 2.1 allows for native apps.

### Parameters

A request that repeats a parameter is refused with `invalid_request`.

### Authorize

`GET /oauth/authorize` requires `response_type=code`, `client_id`, `redirect_uri`,
`code_challenge`, `code_challenge_method=S256` and `resource`. `resource` must equal the
configured MCP URL exactly.

- If `client_id` or `redirect_uri` is invalid, the server shows an error page and does not
  redirect.
- Any other invalid request redirects to `redirect_uri` with `error`, the client's `state`, and
  `iss`.
- Otherwise the server creates a pending request, sets a session cookie
  (`__Host-odonian_oauth`: `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/`, 10 minutes) holding a
  random id that the pending request records, and shows a consent page naming the client and the
  redirect host, with an approve button and a cancel button.
- The consent form carries a CSRF token tied to the same session. The page sets
  `Content-Security-Policy: frame-ancestors 'none'`.
- The policy must not contain a `form-action` directive. Approve and Cancel answer the form
  post with a redirect, and browsers apply `form-action` to every redirect that follows a form
  submission: to GitHub, back to the callback, and on to the client's redirect URI (a loopback
  address or `claude.ai`). v0.29.0 sent `form-action 'self'`, and Safari refused the redirect to
  GitHub, so no one could sign in. The page runs no script and escapes every value it shows, so
  the directive protected little.
- Cancel redirects to the client with `error=access_denied`, `state` and `iss`.
- `POST /oauth/authorize` requires the session cookie and the CSRF token. It then redirects to
  GitHub with `scope=` sent explicitly empty, a fresh `state` recorded on the pending request,
  and the server's own PKCE challenge.

The session cookie is what ties the consent to the sign-in. Without it, someone could approve a
request in their own browser and send the GitHub link to the operator, attaching the operator's
identity to a request the operator never saw.

Pending requests are kept in memory, at most 100 at a time. Expired ones are evicted whenever a
new one is added. A server restart during a sign-in fails that sign-in; the user starts again.

### GitHub callback

- The session cookie must be present and must be the one recorded on the pending request that
  `state` names. The pending request must be under 10 minutes old, must have been approved, and
  can be used once.
- The server exchanges GitHub's code and calls `GET https://api.github.com/user`. Each call to
  GitHub has a 5 s timeout.
- If GitHub reports any granted scope on the token, the sign-in is refused. This guards against
  the OAuth App having been given scopes at some earlier time.
- The server takes `id` and `login` and drops the GitHub token. It is never stored, logged or
  returned.
- If the id is not allowlisted, the server shows a refusal page and does not redirect to the
  client.
- Otherwise it issues an authorization code and redirects to the client's `redirect_uri` with
  `code`, the client's original `state`, and `iss`.

### Stored credentials

Four tables. Tokens and codes are opaque random strings (32 bytes); only their SHA-256 hashes are
stored.

| Table | Holds |
|---|---|
| `mcp_grant` | One row per sign-in: id, GitHub user id and login, client id, resource, created time, absolute expiry (30 days after creation), revoked time and reason. |
| `mcp_auth_code` | Code hash, the client id, redirect URI, PKCE challenge and resource it was issued for, GitHub user id and login, expiry (60 s), used time, and the grant its redemption created. |
| `mcp_access_token` | Token hash, grant id, expiry (1 hour). |
| `mcp_refresh_token` | Token hash, grant id, created time, used time. |

- Access and refresh tokens are in separate tables. The `/mcp` verifier reads only
  `mcp_access_token`, and the refresh grant reads only `mcp_refresh_token`, so one kind cannot be
  accepted as the other.
- A used code or refresh token keeps its row, with the used time set. That row is how a second
  use is recognised.
- A grant ends 30 days after it was created, however often it is refreshed. The operator then
  signs in with GitHub again.
- Revoking a grant sets its revoked time. Every check of an access or refresh token also checks
  the grant, so revocation covers all of the grant's tokens at once.
- Pruning runs at startup and hourly. It deletes expired access tokens, and deletes a grant with
  its codes and tokens once the grant is past its absolute expiry. Revoked grants are kept until
  then, so a replayed credential from a revoked grant is still recognised.

### Token endpoint

Responses carry `Cache-Control: no-store`. A success body is `access_token`,
`token_type: "Bearer"`, `expires_in`, `refresh_token`, `scope: "operator"`. Errors use the OAuth
error format.

`authorization_code`:

1. Look up the code. Check the client id, the PKCE verifier and the `resource` against what the
   code was issued for; if `redirect_uri` is sent it must match too, but it is not required. A
   request that fails these checks gets `invalid_grant` and changes nothing.
2. In one write transaction: mark the code used only if it is unused and unexpired; if that
   update changes no row, stop. Otherwise create the grant, the access token and the refresh
   token.
3. If the code was already used, revoke the grant its first use created and return
   `invalid_grant`.

`refresh_token`:

1. Look up the refresh token and its grant. Check that the client id matches the grant, that
   `resource`, if sent, matches, that the client is still configured, that the user id is still
   allowlisted, and that the grant is neither revoked nor past its absolute expiry. A request
   that fails these checks gets `invalid_grant` and changes nothing.
2. In one write transaction: mark the refresh token used only if it is unused; if that update
   changes no row, stop. Otherwise issue a new access token and a new refresh token on the same
   grant.
3. If the refresh token was already used, revoke the grant and return `invalid_grant`.

Two requests racing on the same code or refresh token therefore cannot both succeed: only one
update finds the row unused.

A known cost: if a refresh response is lost (for example, the server is redeployed mid-request)
and the client retries with the old refresh token, the grant is revoked and the operator signs in
again.

### Checking a token on `/mcp`

For every request the verifier checks that the access token exists and has not expired, that its
grant is not revoked or past its absolute expiry, that the grant was issued for the configured
MCP URL, and that the grant's GitHub user id is on the allowlist.

A missing, unknown or expired token gets `401` with
`WWW-Authenticate: Bearer resource_metadata="<public url>/.well-known/oauth-protected-resource/mcp"`.

### Revoking

`odonian mcp grants list` and `odonian mcp grants revoke <id>` list and revoke grants. They call
`GET /mcp/grants` and `DELETE /mcp/grants/{id}` on the internal REST API, with the static token.
The list shows the grant id, GitHub login, client, created time and last refresh; never a token.

### Abuse limits

- The listener limits above (timeouts, body size, 16 concurrent requests) apply to every route,
  `/mcp` included, and do not depend on knowing the caller's address.
- The authorize and token endpoints also have a per-address rate limit. Its state is bounded and
  entries expire.
- Behind a proxy every caller appears to come from the proxy. The server uses `X-Forwarded-For`
  only when `ODONIAN_MCP_TRUST_FORWARDED_FOR=true`, taking the last address and ignoring any port.
  That setting is safe only when nothing but the proxy can reach the listener, which the
  deployment enforces (see [Public route](#public-route)).

## MCP endpoint

- `POST /mcp` on the MCP listener, served by the Go SDK's Streamable HTTP handler in stateless
  mode with JSON responses. No server-initiated messages, so no long-lived streams.
- A request with an `Origin` header is refused with `403`. Claude's servers and Claude Code do
  not send one; a browser page does.
- Each tool call has a 30 s deadline.
- New dependency: `github.com/modelcontextprotocol/go-sdk`, pinned to an exact version.

## Tools

Read tools:

| Tool | Notes |
|---|---|
| `whoami` | Returns the signed-in GitHub login and id. Used to check a connection. |
| `list_projects` | `limit` defaults to 100. |
| `list_documents` | By project. `limit` defaults to 100. |
| `list_tasks` | By project. `state` is required. Returns summaries (no spec bodies). `limit` defaults to 50, maximum 200. |
| `get_task` | Full task, including the spec. |
| `get_task_events` | Newest first. `limit` defaults to 50, maximum 200. Notes, findings and disputes are truncated to 2,000 characters each unless `full` is set. |

Write tools:

| Tool | Notes |
|---|---|
| `create_document` | |
| `create_tasks` | A batch for one project, with in-batch `depends_on` by key and every field the REST endpoint accepts, including `agent_merge`. |
| `promote_task` | |
| `transition_task` | `to` and `note`. See the restriction below. |
| `update_task` | `review_models`, `depends_on`, `await_checks`. |
| `hold_task`, `release_task` | |
| `set_task_priority`, `move_task_to_front` | `action_key` and `reason` are required inputs. |

### Rules for all tools

**Same code path as REST.** Tools go through one adapter. The adapter has a fixed table of
operations, one per tool; it cannot reach any other handler. For each call it builds the request
the REST handler expects, sets the path values the handler reads (`Request.SetPathValue`), carries
the call's context, runs the handler function through the latency-logging wrapper but not the
static-token middleware, and captures the response. Validation, state rules and error codes are
therefore the REST ones.

**Errors.** A REST error becomes a tool result with `isError: true` and a structured body holding
the REST `code`, `message` and any details (for example, the candidates in an ambiguity error). It
is not a JSON-RPC error.

**Bounded output.** Every list tool takes a `limit`, and the limit is applied in the database
query, after final ordering. Each list tool asks the store for one row more than the limit and
reports `has_more` when it gets it. Any tool result over 256 KB is cut off and marked
`truncated`.

This needs store and REST work, because projects, documents and events have no limit today and
events are read oldest-first in full:

- `limit` on the project, document, task and event queries, and a newest-first option on events.
- `GET /projects/{id}/tasks` accepts `limit`. Without it the response is exactly what it is today
  (a bare array, unbounded), because the fleet depends on that.

**Presence-aware updates.** `update_task` distinguishes a field that is absent, `null`, an empty
list, and `false`, exactly as `PATCH /tasks/{id}` does. The tool passes each provided field
through as raw JSON. Clearing dependencies and setting `await_checks` to `false` are both tested.

**Idempotency keys.** For the priority tools the caller supplies `action_key` and reuses it when
retrying the same action. The server does not generate it.

**Annotations.** Read tools are marked read-only. `transition_task` and `update_task` are marked
destructive: an update can replace dependencies and retire active reviewers. Tool descriptions
state side effects that are not obvious, such as `release_task` triggering review aggregation.

### What `transition_task` may do

Leaving out landing tools does not by itself keep fleet work out, because the REST transition
endpoint is general. The tool is therefore narrower than the endpoint:

- The target must be `ready`, `blocked`, `failed`, or `review` from `checks` (the documented
  operator bypass). It cannot move a task to `done` or `approved`.
- The task must not be a review task or a merge task.

### The actor

Tool input has no actor field. The server sets the actor to `mcp:<github login>`.

Today most operator verbs do not record an actor: transitions and promotions write the event with
actor `system` (`internal/store/store.go:4835`), dependency updates take no actor, and hold
records no event. The store is extended so that transition, promote, update, hold and release
record the actor they are given on the task's event. REST callers that send no actor keep getting
`system`, so existing history and the fleet are unaffected.

### An uncertain write

If a write tool's response is lost, the caller cannot tell whether the write happened.
`create_tasks` has no idempotency key, so a blind retry can create the batch twice. The tool
description says so and tells the caller to list the document's tasks before retrying. An
idempotency key for batch creation is not part of this work.

## Audit

Every tool call is logged with the GitHub login and numeric id, the tool name, the task or project
id and the outcome. Arguments are not logged, because specs can be large. Sign-ins, refusals,
replays and revocations are logged with the GitHub id, login and client id. Tokens, codes and the
GitHub client secret are never logged.

## Public route

The route is a Tailscale Funnel ingress (Tailscale operator, `ingressClassName: tailscale`,
`tailscale.com/funnel: "true"`), as an existing service in the same cluster already uses.

- The hostname is a `*.ts.net` name. `ODONIAN_MCP_PUBLIC_URL` is exactly that origin.
- The ingress routes `/` to the MCP port. It does not route by path prefix: the proxy strips a
  configured prefix, and the discovery and OAuth paths must arrive unchanged.
- The proxy needs Funnel permission in the tailnet policy.
- A NetworkPolicy allows only the Tailscale proxy to reach the MCP port. That is what makes
  `ODONIAN_MCP_TRUST_FORWARDED_FOR=true` safe.
- TLS ends at the Tailscale proxy. The hop from the proxy to the server's Service is plain HTTP
  inside the cluster, as it is for the cluster's other ingresses.
- Funnel has bandwidth limits that cannot be configured and promises no timeouts. The server's own
  limits are the protection.

## Operator setup

1. Create a GitHub OAuth App used only for this. Callback URL:
   `<public url>/oauth/github/callback`.
2. Put the client id and secret in the server's secret; set the other variables, including the
   two clients and their redirect URIs.
3. Add the public route and the NetworkPolicy.
4. In Claude, add a custom connector with the URL `<public url>/mcp` and the client id configured
   for it. In Claude Code:
   `claude mcp add --transport http --client-id <id> odonian <public url>/mcp`.
5. Call `whoami` from each client, then again after an hour to confirm refresh works.

## Order of work

1. Decide the credential schema (this document) before any store code.
2. Build the sign-in vertical slice first: listener, metadata, authorize, GitHub leg, token
   endpoint, verifier, `/mcp` with only `whoami`. Test it end to end against a fake GitHub.
3. Deploy the slice behind Funnel and connect claude.ai and Claude Code to it for real. A fake
   GitHub cannot show whether either client's OAuth behaviour matches this document; this step
   does. Fix the design here if it does not.
4. Only then build the tools.

## Testing

- Unit tests for each endpoint's refusals: wrong `resource`, unknown client, redirect mismatch,
  repeated parameter, missing or wrong PKCE verifier, missing or foreign session cookie at
  consent and at callback, GitHub token with scopes, user not on the allowlist, expired code,
  refresh token presented at `/mcp`, access token presented to the refresh grant, token from a
  revoked grant, grant past its absolute expiry.
- Concurrency tests: two simultaneous redemptions of one code, and of one refresh token; exactly
  one succeeds.
- Replay tests: a reused code and a reused refresh token each revoke the grant, including after a
  server restart.
- A failed check (wrong client, wrong verifier) leaves the code or token usable by the rightful
  client.
- An end-to-end test with a fake GitHub (`httptest`): discovery, authorize, consent, callback,
  token, `whoami`, refresh, then a call after the user is removed from the allowlist.
- The MCP listener serves no REST route and the REST listener serves no MCP or OAuth route.
- Each write tool produces the same stored result as the equivalent REST call, with the actor
  recorded.
- `/mcp` answers a client using protocol `2026-07-28` and one using `2025-11-25`.
- `GET /projects/{id}/tasks` without `limit` returns byte-for-byte what it returned before.

## Risks

- **An authorization server is security-sensitive code.** The scope is small to keep it
  reviewable, and the vertical slice is reviewed and exercised with real clients before anything
  is built on it.
- **Client behaviour changes.** The Claude-specific facts above were read from documentation.
  Step 3 of the order of work is the check.
- **A stolen refresh token** can be used until the legitimate client next refreshes, at which
  point the reuse revokes the grant. If the legitimate client never refreshes again, the thief
  keeps access until the grant's 30-day end. `odonian mcp grants revoke` ends it sooner.
- **A public endpoint on the server process** means internet traffic reaches the process that
  holds the board. The separate listener and its limits bound that; they do not remove it.
