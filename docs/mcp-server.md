# MCP server: operator guide

The `odonian` server can serve a remote MCP endpoint for operator sessions (Claude, Claude Code).
This page is the setup and reference guide. The design, and the reasons for it, are in
[features/mcp-server.md](features/mcp-server.md). Fleet agents do not use this endpoint.

The endpoint is a separate listener with its own mux. It serves no REST route, and the REST
listener serves no MCP or OAuth route. `/mcp` rejects `ODONIAN_TOKEN`; the REST API rejects OAuth
access tokens.

## What you need

- A public `https` origin whose port 443 reaches the MCP listener (`ODONIAN_MCP_ADDR`).
  See [Public route](#public-route).
- A GitHub OAuth App used for nothing else.
- The numeric GitHub user id of each person allowed in.
- A client id you choose for each Claude client.

The variables are in [configuration.md](configuration.md#mcp-server-odonian_mcp).

## 1. Create the GitHub OAuth App

In GitHub, go to Settings, Developer settings, OAuth Apps, New OAuth App.

- Authorization callback URL: `<public url>/oauth/github/callback`, for example
  `https://odonian-mcp.example.ts.net/oauth/github/callback`.
- Create a client secret.

Put the client id in `ODONIAN_MCP_GITHUB_CLIENT_ID` and the secret in
`ODONIAN_MCP_GITHUB_CLIENT_SECRET`, in the server's secret store. Use the app only for this
endpoint. The server asks GitHub for no scopes and refuses the sign-in if GitHub reports any
granted scope on the token. It reads the signed-in user's id and login, then discards the GitHub
token.

## 2. Find a numeric GitHub user id

The allowlist holds numeric ids, not logins, because a login can be renamed and registered by
someone else. To read an id:

```
curl -s https://api.github.com/users/<login>
```

and take the `id` field. Put the ids, comma-separated, in `ODONIAN_MCP_GITHUB_USER_IDS`.

## 3. Configure the clients

`ODONIAN_MCP_CLIENTS` is a JSON list. Each entry has `client_id`, `name` and `redirect_uris`.
Clients are public clients (no secret) that you pre-register; the server fetches nothing. You
choose each `client_id`, and enter the same value in the Claude client.

A `redirect_uri` in a request must equal a configured one exactly. The exception is loopback: for a
configured `http://localhost/...` or `http://127.0.0.1/...` URI, the port in the request is ignored.

Worked example, one entry for a claude.ai connector and one for Claude Code. The ids are
placeholders; choose your own.

```json
[
  {
    "client_id": "odonian-claude-ai",
    "name": "Claude (claude.ai)",
    "redirect_uris": ["https://claude.ai/api/mcp/auth_callback"]
  },
  {
    "client_id": "odonian-claude-code",
    "name": "Claude Code",
    "redirect_uris": ["http://localhost/callback", "http://127.0.0.1/callback"]
  }
]
```

claude.ai's callback is `https://claude.ai/api/mcp/auth_callback`. Claude Code uses a loopback
redirect, `http://localhost:PORT/callback` or `http://127.0.0.1:PORT/callback`. Because the port
of a loopback URI is ignored, the Claude Code entry lists both hosts without a port and matches
whatever port Claude Code picks.

Full set of variables, for example:

```bash
export ODONIAN_MCP_ADDR=:8081
export ODONIAN_MCP_PUBLIC_URL=https://odonian-mcp.example.ts.net
export ODONIAN_MCP_GITHUB_CLIENT_ID=<github oauth app client id>
export ODONIAN_MCP_GITHUB_CLIENT_SECRET=<github oauth app client secret>
export ODONIAN_MCP_GITHUB_USER_IDS=<numeric id>,<numeric id>
export ODONIAN_MCP_CLIENTS='[{"client_id":"odonian-claude-ai","name":"Claude (claude.ai)","redirect_uris":["https://claude.ai/api/mcp/auth_callback"]},{"client_id":"odonian-claude-code","name":"Claude Code","redirect_uris":["http://localhost/callback","http://127.0.0.1/callback"]}]'
```

## 4. Add the connector

In Claude (claude.ai, desktop or mobile), add a custom connector with the URL
`<public url>/mcp` and, in the connector's settings, the client id configured for it. You are sent to
GitHub to sign in, and back.

In Claude Code:

```
claude mcp add --transport http --client-id <client id> odonian <public url>/mcp
```

`--callback-port <port>` fixes the loopback port if you need a known one; the server ignores the
port either way. Then complete sign-in from `/mcp` in Claude Code.

Sign-in shows a consent page naming the client and the redirect host. Approve it, then sign in with
GitHub. A GitHub account whose id is not allowlisted is shown a refusal page.

## 5. Check the connection

Call the `whoami` tool from each client. It returns the signed-in GitHub login and numeric id.
Call it again after an hour to confirm refresh works (access tokens last 1 hour).

## Sign-in lifetime

Each sign-in creates a grant. A grant ends 30 days after it was created, however often it is
refreshed; then you sign in with GitHub again. Access tokens last 1 hour. Refresh tokens are single
use: reusing one revokes the grant, so if a refresh response is lost and the client retries with the
old token, sign in again.

## Listing and revoking grants

```
odonian mcp grants list
odonian mcp grants revoke <grant id>
```

These use `ODONIAN_URL` and `ODONIAN_TOKEN`, and call `GET /mcp/grants` and
`DELETE /mcp/grants/{id}` on the REST API. The list shows the grant id, GitHub login and id, client,
created time, last refresh, expiry and revoked time; never a token. Revoking ends all the grant's
tokens at once. `--json` prints JSON.

## What removing a user or client does

At startup the server revokes every grant whose GitHub user id is no longer in
`ODONIAN_MCP_GITHUB_USER_IDS` or whose client id is no longer in `ODONIAN_MCP_CLIENTS` (reason
`no longer configured`) and logs how many. Adding the id back later does not bring those grants
back; the person signs in again. The configuration is read once at startup, so a removal
takes effect at the next restart.

## Public route

- `ODONIAN_MCP_PUBLIC_URL` must be `https` and only an origin, with no path (other than `/`),
  query, fragment or userinfo. The issuer, the resource URL (`<public url>/mcp`), callback URLs and cookie attributes come only
  from it. Requests whose `Host` is not its host get `421`.
- The route must send `/` to the MCP port unchanged. Do not route by path prefix: the discovery and
  OAuth paths must arrive unchanged.
- The route must be reachable from the public internet on port 443: claude.ai connects from
  Anthropic's network. Claude Code connects from your machine.
- Point the route at the MCP port only, never at the REST port.
- The design's route is a Tailscale Funnel ingress: the Tailscale operator with
  `ingressClassName: tailscale` and the annotation `tailscale.com/funnel: "true"`. The hostname is a
  `*.ts.net` name, and `ODONIAN_MCP_PUBLIC_URL` is exactly that origin. The proxy needs Funnel
  permission in your tailnet policy. Funnel has bandwidth limits that cannot be configured and
  promises no timeouts, so the server's own limits are the protection.
- Add a NetworkPolicy that allows only the Tailscale proxy to reach the MCP port. That is what makes
  `ODONIAN_MCP_TRUST_FORWARDED_FOR=true` safe.
- TLS may end at the proxy; the hop to the server is plain HTTP.
- Set `ODONIAN_MCP_TRUST_FORWARDED_FOR=true` only when nothing but your proxy can reach the MCP
  port; otherwise a caller can choose the address it is rate limited under.
- Listener limits, for every route: read-header timeout 5 s, read timeout 30 s, write timeout 60 s,
  idle timeout 120 s, request bodies capped at 1 MB, at most 16 requests in flight (`503` beyond
  that). `/oauth/authorize` and `/oauth/token` also allow 30 requests per minute per address
  (`429` with `Retry-After`).
- A request to `/mcp` that carries an `Origin` header gets `403`.

Routes served on the MCP listener: `GET /healthz`, `GET /.well-known/oauth-protected-resource`,
`GET /.well-known/oauth-protected-resource/mcp`, `GET /.well-known/oauth-authorization-server`,
`GET` and `POST /oauth/authorize`, `GET /oauth/github/callback`, `POST /oauth/token` and
`POST /mcp`.

## Tool reference

These are the 11 tools the server registers (`internal/mcptools/server.go`). Every tool except
`whoami` runs through the same adapter, which adds the following. Each call has a 30 s deadline; a
call that runs past it gets a `TIMEOUT` error. A result over 256 KB is cut off and returned as
`truncated: true` with the text kept under `partial`. A REST error comes back as a tool result with
`isError: true` and the REST error body (`code`, `message` and any details). Tool input has no actor
field: the tools that record an actor (`update_task`, `set_task_priority`, `move_task_to_front`)
record `mcp:<login>`. Each call is logged with the login, numeric id, tool name, project or task id,
status and duration, never the arguments. `whoami` is answered from the sign-in itself, without the
adapter: it has no 30 s deadline and its calls are not logged.

The list tools ask for one row more than `limit` and return `has_more: true` when there are more.
A `limit` outside 1 to 200 is refused with `INVALID_LIMIT`.

Read tools (all marked read-only):

| Tool | Inputs | Limits and notes |
|---|---|---|
| `whoami` | none | Returns `login` and `id`. Not logged and has no 30 s deadline (see above). |
| `list_projects` | `limit` (optional) | `limit` 1 to 200, default 100. Returns `projects` and `has_more`. |
| `list_documents` | `project_id`, `limit` (optional) | `limit` 1 to 200, default 100. Returns `documents` and `has_more`. |
| `list_tasks` | `project_id`, `state`; optional `kind` (`implement`, `review` or `merge`), `model`, `assignee`, `include_archived`, `include_superseded`, `limit` | `state` is required: without it the call is refused with `INVALID_STATE`. `limit` 1 to 200, default 50. Returns `tasks` as summaries, without spec bodies, and `has_more`. |
| `get_task` | `task_id` (the id or a unique prefix) | Returns the task in full, including its spec, dependencies and links. |
| `get_task_events` | `task_id` (the id or a unique prefix), `limit` (optional), `full` (optional) | Newest first. `limit` 1 to 200, default 50. Returns `events` and `has_more`. Unless `full` is true, each event's `note`, `findings` and `disputes` are cut to 2,000 characters with a marker saying so; findings and disputes that are cut come back as text rather than JSON. |

Write tools:

| Tool | Inputs | Limits and notes |
|---|---|---|
| `create_document` | `project_id`, `kind`, `title` (optional), `ref` (optional), `commit` (optional) | Marked not destructive. `kind` is `design` or `feature_spec`; `ref` is where the document lives, for example a path in the repository. |
| `create_tasks` | `project_id`, `tasks` | Marked not destructive. At most 10 tasks per call; more is refused with `TOO_MANY_TASKS` and nothing is created. Each task takes `key`, `title`, `spec`, `document_id`, `depends_on` (task ids, or keys of tasks in the same batch), `model`, `review_models`, `agent_merge`, `escalate` (default true), `track` (default `build`), `await_checks`, `branch` and `priority` (1 to 1000, default 500). Returns `tasks`. There is no idempotency key: if the response is lost, list the document's tasks before retrying, or the batch can be created twice. |
| `update_task` | `task_id` (the id or a unique prefix); at least one of `review_models`, `depends_on`, `await_checks` | Marked destructive. Without `task_id` or any field the call is refused with `INVALID_INPUT`. A field left out is unchanged; `depends_on` replaces all dependencies and `[]` clears them; `review_models` retires active reviewers; `await_checks: false` turns it off. |
| `set_task_priority` | `task_id`, `priority`, `action_key`, `reason` | Marked not destructive. `priority` 1 to 1000. `task_id`, `action_key` and `reason` are required (`INVALID_INPUT` otherwise); you choose the key, reuse it when retrying the same action, and use a new one for a new action. |
| `move_task_to_front` | `task_id`, `action_key`, `reason` | Marked not destructive. Moves the task's topic to the front of the queue. `task_id`, `action_key` and `reason` are required (`INVALID_INPUT` otherwise); reuse the key when retrying the same action. |

The design also lists `promote_task`, `transition_task`, `hold_task` and `release_task`. They are
not registered yet, so this reference does not describe them.

## Status

The server is implemented. It has not yet been deployed or checked with real Claude clients;
treat the Claude-specific steps above as unverified until that check is done.
