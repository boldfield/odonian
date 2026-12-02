# MCP server for operator sessions

> Status: design, 2026-12-01. Nothing is built.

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

- Fleet verbs. No tool claims, heartbeats, unclaims, submits, reviews or lands a task. Workers,
  reviewers and mergers keep using the `odonian` CLI from the harness.
- Research permits, evaluation campaigns and pprof.
- Any change to REST authentication. The REST API keeps the static `ODONIAN_TOKEN` and stays on
  the internal network.
- Per-project permissions. An allowlisted operator can act on every project.
- MCP resources, prompts, sampling and elicitation. Tools only.

## Facts this design depends on

Checked against primary sources on 2026-12-01. Re-check them when the work starts.

- The current MCP specification revision is `2026-07-28`. It is sessionless.
- A protected MCP server must publish OAuth Protected Resource Metadata (RFC 9728), must check
  that a token was issued for it (audience), and must not accept or forward tokens issued for
  anything else.
- The authorization server must implement OAuth 2.1, publish metadata (RFC 8414 or OIDC
  discovery) and advertise `code_challenge_methods_supported`. Clients must use PKCE with S256
  and must send a `resource` parameter (RFC 8707).
- Client registration: Client ID Metadata Documents (CIMD) are preferred. Dynamic Client
  Registration is deprecated as of `2026-07-28`.
- A server that fronts a third-party authorization server with one static client id must get the
  user's consent for each client before forwarding to the third party.
- Claude uses CIMD only when the metadata has `client_id_metadata_document_supported: true` and
  `"none"` in `token_endpoint_auth_methods_supported`. It needs a `401` to start sign-in, uses
  only the first `authorization_servers` entry, requires `resource` to equal the URL the user
  entered, sends form-encoded token requests, and times out discovery and token calls at 10 s.
- claude.ai's callback is `https://claude.ai/api/mcp/auth_callback`. Claude Code uses a loopback
  redirect (`http://localhost:PORT/callback` or `http://127.0.0.1:PORT/callback`, random port)
  and the client id `https://claude.ai/oauth/claude-code-client-metadata`.
- claude.ai connects from Anthropic's network (`160.79.104.0/21`), so the endpoint must be public
  on port 443. Claude Code connects from the operator's machine.
- GitHub supports PKCE but has no client registration endpoint and no CIMD support. An OAuth App
  with an empty scope can read the signed-in user's public profile, which includes the login and
  the numeric id.
- The official Go SDK, `github.com/modelcontextprotocol/go-sdk` v1.9.0, needs Go 1.25.0. It has a
  Streamable HTTP handler (`mcp.NewStreamableHTTPHandler`), a stateless mode
  (`StreamableHTTPOptions.Stateless`, the only mode that serves `2026-07-28`), bearer middleware
  (`auth.RequireBearerToken`) and a metadata handler (`auth.ProtectedResourceMetadataHandler`).
  It has no authorization server.

## Shape

GitHub cannot be the authorization server that MCP clients talk to: it offers no client
registration an MCP client can use, and a GitHub token is not issued for Odonian, so accepting one
would be token passthrough. Odonian is therefore its own authorization server and uses GitHub only
to learn who is signing in.

```
MCP client ──(1) POST /mcp, no token ──────────────▶ Odonian   401 + metadata pointer
MCP client ──(2) browser: /oauth/authorize ────────▶ Odonian   consent page
browser    ──(3) redirect ─────────────────────────▶ GitHub    user signs in
browser    ──(4) /oauth/github/callback ───────────▶ Odonian   reads login + id, checks allowlist,
                                                                discards the GitHub token
browser    ──(5) redirect with Odonian's code ─────▶ MCP client
MCP client ──(6) POST /oauth/token (code + PKCE) ──▶ Odonian   access + refresh token
MCP client ──(7) POST /mcp with access token ──────▶ Odonian   tools
```

## A second listener

The MCP and OAuth routes are served on their own listener (`ODONIAN_MCP_ADDR`) with their own mux.
That mux has no REST routes, and the REST mux has no MCP or OAuth routes.

The public route points at the second port only. A mistake in the public route's path rules then
cannot expose the REST API and its static token, because the REST API is not on that port.

The two sides do not share credentials: `/mcp` rejects `ODONIAN_TOKEN`, and the REST API rejects
OAuth access tokens.

## Configuration

| Variable | Meaning |
|---|---|
| `ODONIAN_MCP_ADDR` | Listen address for the MCP listener, for example `:8081`. |
| `ODONIAN_MCP_PUBLIC_URL` | Public origin, for example `https://mcp.example.com`. It is the OAuth issuer; the MCP resource is this plus `/mcp`. |
| `ODONIAN_MCP_GITHUB_CLIENT_ID` | Client id of the GitHub OAuth App. |
| `ODONIAN_MCP_GITHUB_CLIENT_SECRET` | Its client secret. |
| `ODONIAN_MCP_GITHUB_USER_IDS` | Comma-separated numeric GitHub user ids allowed in. |
| `ODONIAN_MCP_CLIENT_IDS` | Comma-separated client id URLs allowed to connect. |

The feature is off unless every variable is set. If some are set and others are not, the server
exits at startup and names the missing ones. An empty allowlist is a startup error, not "allow
everyone".

The user allowlist holds numeric ids, not logins. A GitHub login can be renamed and then
registered by someone else; the numeric id cannot.

## OAuth endpoints

All on the MCP listener.

| Route | Purpose |
|---|---|
| `GET /.well-known/oauth-protected-resource/mcp` and `GET /.well-known/oauth-protected-resource` | Resource metadata: `resource`, one `authorization_servers` entry (the issuer). |
| `GET /.well-known/oauth-authorization-server` | Authorization server metadata. |
| `GET /oauth/authorize` | Validates the request and shows the consent page. |
| `POST /oauth/authorize` | Consent given; redirects to GitHub. |
| `GET /oauth/github/callback` | Return from GitHub. |
| `POST /oauth/token` | `authorization_code` and `refresh_token` grants, form-encoded. |

Authorization server metadata advertises:

- `response_types_supported: ["code"]`
- `grant_types_supported: ["authorization_code", "refresh_token"]`
- `code_challenge_methods_supported: ["S256"]`
- `token_endpoint_auth_methods_supported: ["none"]`
- `client_id_metadata_document_supported: true`
- `authorization_response_iss_parameter_supported: true`
- no `registration_endpoint`

### Clients

Clients are public clients identified by a CIMD URL. There is no Dynamic Client Registration and
no client secret.

- A `client_id` that is not in `ODONIAN_MCP_CLIENT_IDS` is rejected before anything is fetched.
  The server never fetches a URL chosen by an unauthenticated caller.
- For an allowlisted `client_id`, the server fetches the document over HTTPS with a 5 s timeout
  and a 64 KB size cap, follows no redirects, and caches the result for an hour.
- `redirect_uri` must match one in the document exactly. The one exception is loopback: for
  `http://localhost` and `http://127.0.0.1` redirect URIs the port is ignored, as OAuth 2.1 allows
  for native apps.

### Authorize

`GET /oauth/authorize` requires `response_type=code`, `client_id`, `redirect_uri`,
`code_challenge`, `code_challenge_method=S256` and `resource`. `resource` must equal the
configured MCP URL exactly.

- If `client_id` or `redirect_uri` is invalid, the server shows an error page and does not
  redirect.
- Otherwise it shows a consent page naming the client (from its metadata document) and the
  redirect host, with one button. This page is required because Odonian fronts GitHub with a
  single GitHub client id.
- The consent form carries a CSRF token. The page sets `frame-ancestors 'none'`.
- On consent, the server stores the pending request, then redirects to GitHub with an empty
  scope, its own `state`, and its own PKCE challenge.

### GitHub callback

- `state` must match a pending request that is less than 10 minutes old. Each pending request
  can be used once.
- The server exchanges GitHub's code, calls `GET https://api.github.com/user`, takes `id` and
  `login`, and drops the GitHub token. It is never stored, logged or returned.
- If the id is not allowlisted, the server shows a refusal page and does not redirect to the
  client.
- Otherwise it issues an authorization code and redirects to the client's `redirect_uri` with
  `code`, the client's original `state`, and `iss`.

### Token

- `authorization_code`: the code is single-use, lives 60 s, and is bound to the client, the
  redirect URI, the PKCE challenge and the resource. All four are checked. A second use of a code
  revokes the tokens the first use produced.
- `refresh_token`: every use returns a new refresh token and invalidates the old one. Presenting
  an already-used refresh token revokes that whole chain.
- Errors use the OAuth error format (`invalid_grant`, `invalid_request`, and so on).

### Tokens

- Access tokens and refresh tokens are opaque random strings (32 bytes). The database stores
  their SHA-256 hashes, never the tokens.
- Access tokens last 1 hour. Refresh tokens last 30 days from last use.
- Each token row records the GitHub user id and login, the client id and the resource.
- Pending authorize requests and authorization codes are kept in memory. A server restart during
  a sign-in fails that sign-in; the user starts again.
- Expired rows are pruned at startup and once an hour.

Opaque tokens are chosen over JWTs because there is one server process with one database: lookup
is a primary-key read, revocation is a delete, and there are no signing keys to manage.

### Checking a token on `/mcp`

For every request the verifier checks that the token exists, has not expired, was issued for the
configured MCP URL, and belongs to a GitHub user id that is on the allowlist now. Removing an id
from the allowlist and restarting the server therefore locks that user out at once, whatever
tokens they hold.

A missing, unknown or expired token gets `401` with
`WWW-Authenticate: Bearer resource_metadata="<public url>/.well-known/oauth-protected-resource/mcp"`.

### Abuse limits

The metadata, authorize and token endpoints are reachable without a token. They get a per-client
address rate limit, and the pending-request and code maps have a fixed maximum size. The address
comes from the proxy's forwarded header only when `ODONIAN_MCP_TRUSTED_PROXY_HEADER` names one.

## MCP endpoint

- `POST /mcp` on the MCP listener, served by the Go SDK's Streamable HTTP handler in stateless
  mode with JSON responses. No server-initiated messages, so no long-lived streams.
- The server validates the `Origin` header when one is present.
- New dependency: `github.com/modelcontextprotocol/go-sdk`, pinned to an exact version.

## Tools

Read tools:

| Tool | Notes |
|---|---|
| `list_projects` | |
| `list_documents` | By project. |
| `list_tasks` | By project. `state` is required. Returns summaries (no spec bodies). `limit` defaults to 50, maximum 200; the result says whether more exist. |
| `get_task` | Full task, including the spec. |
| `get_task_events` | Newest first, `limit` defaults to 50. Long notes are truncated to 2,000 characters unless `full` is set. |

Write tools:

| Tool | Notes |
|---|---|
| `create_document` | |
| `create_tasks` | A batch for one project, with in-batch `depends_on` by key, as the REST endpoint accepts today. |
| `promote_task` | |
| `transition_task` | `to` and `note`. |
| `update_task` | `review_models`, `depends_on`, `await_checks`. |
| `hold_task`, `release_task` | |
| `set_task_priority`, `move_task_to_front` | |
| `whoami` | Returns the signed-in GitHub login. Used to check a connection. |

Rules for all tools:

- **Same code path as REST.** A tool builds the request the REST handler expects and calls that
  handler function in process, without the static-token middleware. Validation, state-machine
  rules and error codes are therefore identical, and a rule added to a REST handler applies to the
  tool without further work. A REST error becomes a tool error carrying the same error code and
  message.
- **The server sets the actor.** Wherever the REST body has an `actor` field, the tool sets it to
  `mcp:<github login>`. Tool input has no actor field.
- **Bounded output.** No tool returns an unbounded list. `list_tasks` needs a `limit` on the
  store's task filter and on `GET /projects/{id}/tasks`, which do not have one today.
- **Annotations.** Read tools are marked read-only. No tool is marked destructive except
  `transition_task`.

## Audit

Every tool call is logged with the GitHub login, the tool name, the task or project id and the
outcome. Arguments are not logged, because specs can be large. Sign-ins, refusals and token
revocations are logged with the GitHub login and client id. Tokens, codes and the GitHub client
secret are never logged.

## Public route

claude.ai must reach the MCP listener on port 443 with a publicly trusted certificate. The server
today is only on an internal address. The route must:

- point at the MCP listener port and nothing else;
- not put another sign-in in front of it, because an MCP client cannot complete one;
- not restrict by source address, because the operator's browser and Claude Code connect from
  wherever the operator is.

How the route is provided (a tunnel, or a forwarded port on the existing ingress) and the hostname
are deployment decisions, made in the manifests repository.

## Operator setup

1. Create a GitHub OAuth App. Callback URL: `<public url>/oauth/github/callback`.
2. Put the client id and secret in the server's secret; set the other variables.
3. Add the public route.
4. In Claude, add a custom connector with the URL `<public url>/mcp`. In Claude Code:
   `claude mcp add --transport http odonian <public url>/mcp`.
5. Call `whoami`.

## Testing

- Unit tests for each endpoint's refusals: wrong `resource`, unknown client, redirect mismatch,
  missing or wrong PKCE verifier, reused code, reused refresh token, expired token, user not on
  the allowlist, token issued for another resource.
- One end-to-end test with a fake GitHub (`httptest`): discovery, authorize, consent, callback,
  token, a tool call, refresh, then a tool call with the old access token after its user is
  removed from the allowlist.
- A test that the MCP listener serves no REST route and the REST listener serves no MCP or OAuth
  route.
- A test that each write tool produces the same stored result as the equivalent REST call.

## Risks

- **An authorization server is security-sensitive code.** The scope is kept small to make it
  reviewable: one grant flow, public clients only, PKCE required, allowlisted clients, allowlisted
  users, no registration endpoint.
- **Client behaviour changes.** The Claude-specific requirements above were read from current
  documentation and may change. Step 5 of the setup is the check.
- **A stolen refresh token** is usable for up to 30 days. Rotation limits this: the thief and the
  real client cannot both keep using the chain, and the first reuse revokes it.
- **A public endpoint on the server process** means internet traffic reaches the process that
  holds the board. Rate limits and the separate listener bound that; they do not remove it.
