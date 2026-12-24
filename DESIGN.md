# mado — self-hosted Remote Control for coding agents

Status: design v1, 2026-10-18. Owner: the user. Design and briefs: Fable. Implementation: Opus / Sonnet.

**Design premise (2026-12-04).** Models keep getting smarter, and every change costs the
owner review time, so a design should not need revising as models improve. Give the model
facts (dates, commits, sources, dependencies) and few rules; build no machinery that only
makes up for a weak model (no fixed thresholds, no counts, no rigid automation). Keep the
model-facing wording short, each rule with its reason, all in one place (below) so it can
be trimmed. Keep structural only what does not depend on model quality: provenance
captured by the system at write time, nothing silently overwritten (supersede and keep),
approval gates, access labels, and the verified/inferred split as fields. The test for any feature: would a smarter model make it unnecessary? Then
it is a line in the brief, not a mechanism.

**Where model-facing text lives (2026-12-04).** Every system prompt, tool description,
guide text and note a model reads is in `internal/prompts` (a leaf package that imports
nothing of mado's), indexed in `internal/prompts/README.md` with who receives each text and
its size. A rule two prompts share is defined once there (`Untrusted` for third-party
text), and a number a prompt quotes is a constant the enforcing code uses too. guide's
page topics are excerpts of `docs/page-vocabulary.md`; input-schema field hints stay beside
their parsers. `TestModelTextLivesHere` fails on a long English literal elsewhere, and
`TestDumpModelTexts` (`internal/hub`) dumps all tool definitions and system prompts for a
before/after diff.

## 1. Goal

A web UI on the user's hub host that shows and drives coding-agent sessions running on many
machines, the way Anthropic's Remote Control does for Claude Code, but for **open-weight models
served by vLLM / SGLang / llama.cpp** (and, as a bonus, for Claude itself on the subscription).

Anthropic's Remote Control refuses to run when `ANTHROPIC_BASE_URL` points at a non-Anthropic
host. That is the gap this project fills.

Non-goals: network security between machines (Tailscale, out of scope), hardware bring-up
(hugepages, docker), writing an agent loop (we run Claude Code as a child process), tmux-resurrect.

## 2. Decisions already made

| Topic | Decision |
|---|---|
| Language | Go for hub and worker. **No npm, no Node, no JS build step.** UI = Go `html/template` + htmx (vendored single file) + SSE. Since M6 the session UI is a Preact + htm SPA, still vendored and unbuilt (§17.5, §17.10); admin pages stay `html/template`. |
| Agent backend | Claude Code CLI (`claude`) as a child process in `-p` stream-json mode. Pinned version. Adapter interface kept so `pi` could be added later. |
| Why Claude Code for open-weight | Vendor docs (GLM, MiniMax, DeepSeek, Alibaba) point Claude Code at their Anthropic-compatible endpoints; GLM-5.1 card shows +5.5 TB2 points vs a generic harness; vLLM/SGLang/llama.cpp all serve `/v1/messages`. Codex CLI rejected: Responses-API-only wire, buggy on vLLM for non-gpt-oss, app-server marked experimental. |
| Auth | OIDC Authorization Code + PKCE against **Pocket ID**, scopes `openid profile email groups`. **Users are auto-created on first successful login** (who may log in is decided in Pocket ID via the client's allowed user groups). An optional `[allow]` list in hub config narrows this further. Members of the IdP group named by `oidc.admin_group` (default `mado_admins`) are admins; everyone else is a regular user. No per-machine ACL: every user may use every machine. |
| Visibility | A session is visible to its owner only. Sharing (like Claude Code's share links) is a TODO. |
| Roles | Regular user: start/drive own sessions, use existing profiles. Admin (IdP group): machine enrollment, profile editor, secrets key_ref visibility, hub-wide audit view. Admins still do not see other users' sessions. The admin flag is recomputed from the `groups` claim at every login. |
| Storage | SQLite via `modernc.org/sqlite` (pure Go, no cgo). Hub DB is the source of truth. |
| Process model per machine | **One** systemd user service (`mado-worker.service`, linger enabled). Sessions live as windows in a dedicated tmux server `tmux -L mado`, so a worker restart never kills a session. |
| Secrets | Upstream API keys live **only on the hub** (config file, mode 0600). They are pushed to the worker in memory at session start and never written to disk on the worker. The `claude` child never sees a real upstream key. |
| Two-model routing | **Core feature.** Each session has a *profile* that maps Claude Code's model aliases (`fable`/`opus`/`sonnet`/`haiku`) to upstream {endpoint, key, model}. The worker runs a local Anthropic-Messages-compatible router that performs the mapping. |
| Session start from UI | A form (machine, project directory from an allowlist, profile) and a `/new <machine> <project> [profile]` command in the chat box. Natural language later, via one tool call. Free text is never passed to a shell. |
| Formats | Claude Code's JSONL transcripts and stream-json are internal formats. Store the raw JSON, parse tolerantly, pin the CLI version. |
| Inbox | Read-only aggregation of Slack, mail, X (via RSSHub) and GitHub into per-user items, with model-made digests and task proposals (§23). No operating or notifying through those services. |

## 3. Topology

```
 phone / PC browser
        │ HTTPS (tailscale serve)
        ▼
 ┌──────────────┐   outbound WSS from each machine   ┌────────────────────────────┐
 │  hub (hub host)│◀───────────────────────────────────▶│ worker (per machine)       │
 │  Go binary   │                                     │ Go binary, systemd user svc│
 │  SQLite      │                                     │  ├─ tmux -L mado        │
 │  OIDC client │                                     │  │   └─ window per session:│
 │  htmx UI/SSE │                                     │  │       `mado shim`    │
 └──────────────┘                                     │  │         └─ claude -p    │
                                                      │  └─ local router :PORT     │
                                                      │       /v1/messages ──▶ vLLM A, vLLM B, Anthropic…
                                                      └────────────────────────────┘
```

### 3.1 Worker internals

* **daemon** (`mado worker`): connects to the hub (WSS, reconnect with backoff), owns the
  tmux server, discovers running shims through unix sockets in
  `$XDG_RUNTIME_DIR/mado/<session-id>.sock`, relays events hub⇄shim, runs the router.
* **shim** (`mado shim --session <id>`): runs *inside* the tmux window. It spawns
  `claude -p --output-format stream-json --input-format stream-json --verbose ...`, owns its stdin/stdout
  pipes, serves the unix socket, buffers events to a local spool file so nothing is lost while the
  daemon or hub is down, and prints a **human-readable rendering** of the stream to its own tty so
  that `tmux -L mado attach` shows a readable log. A user may stop the shim and run
  `claude --resume <claude-session-id>` in a normal terminal; the hub marks the session "detached".
* **router**: HTTP on `127.0.0.1:<port>`; path `/v1/messages` (streaming and non-streaming),
  pass-through of the Anthropic Messages API. Authenticates by a per-session bearer token
  (random, generated by the daemon). Looks at the request's `model`, maps it through the session's
  profile to an upstream, replaces `model`, forwards with the upstream key, streams the response
  back unchanged. Also handles `/v1/messages/count_tokens` (forward, or 501 if upstream lacks it).
* **approval MCP server** (`mado approve-tool`): a stdio MCP server spawned by `claude`
  (configured via `--mcp-config` and `--permission-prompt-tool mcp__mado__approve`). It forwards
  the permission request to the shim socket → daemon → hub → browser, waits for the decision, and
  returns `{"behavior":"allow"|"deny", ...}` in the format the Claude Code docs specify.
  The "allow for this session" answer is remembered in the hub and auto-answered thereafter.

### 3.2 Environment given to the `claude` child

For an open-weight profile:

```
ANTHROPIC_BASE_URL=http://127.0.0.1:<router-port>
ANTHROPIC_AUTH_TOKEN=<per-session token>
ANTHROPIC_DEFAULT_OPUS_MODEL=<alias-opus>      # names the router understands
ANTHROPIC_DEFAULT_SONNET_MODEL=<alias-sonnet>
ANTHROPIC_DEFAULT_HAIKU_MODEL=<alias-haiku>
CLAUDE_CODE_ATTRIBUTION_HEADER=0
API_TIMEOUT_MS=3000000
CLAUDE_CONFIG_DIR=$HOME/.mado/claude-<profile>   # keeps subscription login untouched; see §6
```

Plus `--model <alias-main>`. M4 adds the role split (§5, §15) to every profile kind unless
`roles.enabled = false`:

```
--permission-mode default|acceptEdits|auto  # form field, default preselected (auto since M5)
--model <main>                               # profile main (subscription: fable) unless overridden
--agents '{"implementer":{...,"model":"opus"},"researcher":{...,"model":"opus",
           "disallowedTools":["Edit","Write","NotebookEdit"]},"simple":{...,"model":"sonnet"}}'
--append-system-prompt '<delegation prompt>'
--forward-subagent-text                      # subagent text in the stream, for the Models panel
--settings '{"hooks":{"PreToolUse":[{"matcher":"Edit|Write|NotebookEdit",
             "hooks":[{"type":"command","command":"<mado>","args":["guard-tool","--enforce","edits"]}]}]}}'
                                             # M5: unless roles.enforce = "off" (§16)
```

The implementer must verify the exact alias env var names and
whether a `fable` alias env exists, from https://code.claude.com/docs/en/model-config and
https://code.claude.com/docs/en/settings before writing code; record findings in `docs/claude-code-facts.md`.

For the **subscription Claude** profile: none of the above is set; the child uses the normal
login in `~/.claude`. The two kinds of session coexist on the same machine because env is per
process. Nothing global (`~/.claude/settings.json`) is edited.

Router aliases: names like `oc/strong`, `oc/worker` are **not** allowed because Claude Code breaks
on `/` in model names; use `oc-strong`, `oc-worker`.

## 4. Hub ⇄ worker protocol (WebSocket, JSON text frames)

Every frame: `{"t": "<type>", "id": "<uuid>", "ts": "<rfc3339>", ...payload}`. The worker
authenticates with `Authorization: Bearer <machine-token>` on the upgrade request.

Worker → hub

| t | payload |
|---|---|
| `hello` | `machine`, `version`, `claude_version`, `capabilities[]`, `projects[]` (allowlisted dirs from worker config), `roots[]` (M12: the `project_roots` themselves), `job_dir?` (M16: with capability `jobs`, §23.6) |
| `session_state` | `session_id`, `state` (`starting`,`running`,`waiting_approval`,`idle`,`detached`,`exited`), `claude_session_id`, `exit_code?` |
| `event` | `session_id`, `seq` (monotonic per session, from the shim spool), `raw` (one stream-json object, verbatim) |
| `approval_request` | `session_id`, `request_id`, `tool_name`, `input` (raw), `suggestions?` |
| `sessions` | list of `{session_id, state, claude_session_id}` known to the worker (sent on connect, and on `list_sessions`); M3: `spools[]`, ids with spool/token files on disk but no live shim |
| `history_session` | M3, see §14: one transcript tail `{path, config_dir, default_config, claude_session_id, cwd, title, title_custom, mtime, size, offset, end, reset, lines[], line_offsets[]}` |
| `ack` | `ref` (id of the hub frame), `ok`, `error?` |
| `tool_call` | M8, see §17.12: `session_id`, `call_id`, `name` (`web_search`, `fetch_url`; M16: `propose_task` from a digest job), `args` (raw tool input) |
| `fs_result` | M12, see §20.2: `request_id`, `ok`, `data` (JSON) or `error` |
| `vault_status`, `vault_result` | M29, see §32.5: the broker's accounts and browsers; answers to the vault frames |
| `ingest_batch`, `ingest_status` | M32, see §34.4: transcript lines from a byte range of one file; the ingestion's state |
| `browser_status`, `browser_result`, `browser_event` | M36, see §36.6: the browser instances per user; answers to the browser requests; navigation, tabs, dialogs, downloads. Plus **binary** WebSocket messages: screencast frames and download bytes (§36.10) |

Hub → worker

| t | payload |
|---|---|
| `start_session` | `session_id`, `cwd`, `profile` (§5), `main_model`, `resume_claude_session_id?`, `permission_mode?`, `extra_args[]?`, `seq_base?`, `from_seq?`, `refresh?`, `tools[]?` (M8: hub tools the mado MCP server offers), `job?` (M16: `{kind, main_model, system}`, §23.6) |
| `user_message` | `session_id`, `text` |
| `interrupt` | `session_id` |
| `approval_response` | `session_id`, `request_id`, `decision` (`allow`,`allow_session`,`deny`), `message?` |
| `stop_session` | `session_id` (SIGINT the turn, then end stdin; never SIGKILL unless asked) |
| `list_sessions` | — |
| `resync` | `session_id`, `from_seq` (hub asks for events it missed) |
| `gc` | M3: `session_ids[]` the hub considers dead (exited, detached, unknown); the worker deletes their spool/token files after `spool_retention` |
| `history_offsets` | M3: `files[{path, offset, size, mtime}]`, `partial?` (after hello with capability `history`, and for a refused frame) |
| `history_rescan` | M3: scan the transcripts now |
| `tool_result` | M8: `session_id`, `call_id`, `content` (text for claude), `is_error?` |
| `fs_inspect` | M12, see §20.2: `request_id`, `kind` (`list_projects`, `inspect`), `path?` (worker capability `fs`) |
| `fs_prepare` | M12, see §20.3: `request_id`, `action` (`mkdir`, `git_init`, `clone`, `worktree`), `path`, `repo?`, `url?`, `branch?`, `base?` |
| `vault_list`, `vault_prepare`, `vault_fill` | M29, see §32.5: listing, card fields, an approved release (worker capability `vault`) |
| `ingest_ack`, `ingest_rescan` | M32, see §34.4: the answer to one batch; "send your transcripts" (worker capability `ingest`) |
| `session_tools` | M31, see §35.2: `session_id`, `tool_defs[]` (the session's new hub tool list; capability `hub_tools`). `start_session` gains `tool_defs[]` and `chat?`, `tool_result` `event?`, `user_message` `content?`, `echo?`, `echo_note?` |
| `browser_start`, `browser_stop`, `browser_action`, `browser_query`, `browser_control`, `browser_cast`, `browser_input` | M36, see §36.6 (worker capability `browser`) |

Recovery semantics (M2):

* The worker sends `sessions` on every connect **and whenever a shim disappears without
  reporting `exited` or `detached`**. The hub reconciles each such list against its sessions
  on that machine that have not ended:
  * listed (live shim): for a router profile, `start_session` with `refresh: true` (profile and
    resolved keys again; nothing is spawned, the worker re-registers the session's persisted
    router token), then `resync{from_seq}` where `from_seq` is the hub's last **contiguous**
    seq (events 1..n all stored), not its maximum;
  * not listed, state `running`/`idle`/`waiting_approval` (or `starting` with a known claude
    session id) and a `claude_session_id`: `start_session` with
    `resume_claude_session_id`, `seq_base` = the hub's highest seq (a resumed shim numbers its
    events after it, so a lost spool never reuses a stored seq) and `from_seq` = the contiguous
    seq. At most one automatic resume per session per 30 s. Pending approvals of that session
    are expired. The hub sets the state to `starting` until the shim reports;
  * not listed, no claude session id yet: marked `exited` with an error;
  * `detached` and `exited` sessions are never resumed.
* `resync` is also sent when an event arrives whose predecessor is missing (at most every 5 s
  per session).
* A restarted daemon attaches to surviving shims in **hold** mode (control frames only) until
  the hub's `resync` says where to start.
* A shim that ends on SIGINT (Ctrl-C in the tmux window) reports `detached`; on SIGHUP or
  SIGTERM (tmux server gone, shutdown) it ends claude with SIGINT and reports nothing, so the
  session stays resumable.

The worker treats hub frames as untrusted input: `cwd` must be inside one of the worker's
allowlisted project roots, `extra_args` must match an allowlist of flags, `profile` upstream URLs
must be http(s).

## 5. Profiles

Stored on the hub (`profiles` table, JSON). Example:

```json
{
  "name": "glm-pair",
  "kind": "router",
  "main": "oc-strong",
  "aliases": {
    "opus":   "oc-worker",
    "sonnet": "oc-worker",
    "haiku":  "oc-small"
  },
  "upstreams": {
    "oc-strong": {"base_url": "http://gpu1:8000", "model": "zai-org/GLM-5.1", "key_ref": "gpu1"},
    "oc-worker": {"base_url": "http://gpu2:8000",  "model": "Qwen/Qwen3-Coder-480B", "key_ref": "gpu2"},
    "oc-small":  {"base_url": "http://gpu2:8001",  "model": "Qwen/Qwen3-8B", "key_ref": "gpu2"}
  }
}
```

Upstream entries may also carry `"context_window"` (1000..10000000) and `"max_output"`
(1..1000000) in tokens. They describe the upstream model to Claude Code: for the session's
**main** upstream the shim's child gets `CLAUDE_CODE_MAX_CONTEXT_TOKENS` and
`CLAUDE_CODE_MAX_OUTPUT_TOKENS` (names verified in the env-vars and model-config docs). One
`claude` process has one value for each, so the values of the other upstreams (aliases used
by subagents) are not applied; they are kept for the editor and for a later per-model
mechanism. Router names never start with `claude-`, which is the case where Claude Code applies
`CLAUDE_CODE_MAX_CONTEXT_TOKENS` on its own. These variables do **not** silence the
`[claude-code:unrecognized_model]` diagnostic (see §13).

**Roles (M4).** Every profile has an optional `roles` block; omitted keys take the defaults:

```toml
[profiles.roles]
enabled = true
implementer = "opus"     # alias used by the "implementer" agent
researcher  = "opus"
simple      = "sonnet"
prompt = ""              # empty = mado's default delegation prompt (roles.DefaultPrompt)
enforce = "edits"        # M5: off | edits (main may not Edit/Write/NotebookEdit) | all (nor Bash)
```

(JSON in the editor: `"roles": {"enabled": true, "implementer": "opus", ...}`.) The worker
turns it into `--agents` with three agents, `implementer`, `researcher` and `simple`, each
with `model` = the alias, a description ending in "Use proactively" and a short prompt (the
researcher may not edit files), plus `--append-system-prompt` with the delegation prompt: the
main model directs and reviews, sends implementation and code changes to `implementer`,
investigation and reading across many files to `researcher`, scaffolding and mechanical
edits to `simple`, and does not write the implementation itself. Aliases are one of
`fable`, `opus`, `sonnet`, `haiku`, `inherit`; for a router profile they resolve through the
profile's `aliases` (the ANTHROPIC_DEFAULT_*_MODEL env), for a subscription profile they are
the real Anthropic aliases. A custom prompt is at most 4000 bytes. The agents carry `tools`
(M5): implementer all (omitted), researcher `Read, Grep, Glob, Bash, WebFetch` (plus
`disallowedTools` for the edit tools), simple `Read, Edit, Write, Bash`. `enforce` adds a
PreToolUse guard hook for the main model (§16). The built-in
`subscription` profile has no block, so it gets the defaults.

**Main model.** A session's main model is the profile's `main` (subscription: `fable`)
unless the user picks one of the profile's other upstream names (subscription: `opus`,
`sonnet`, `haiku`) in the form. `/new` always uses the default.

`key_ref` names an entry in the hub's secrets file. The hub resolves keys and sends the concrete
values inside `start_session`. A profile with `"kind": "subscription"` means "plain claude, no env".
Mixing a subscription Claude orchestrator with open-weight subagents is **not possible**: one
`claude` process has one endpoint. Mixing paid Anthropic API with open-weight *is* possible
(the router can forward `claude-*` names to `https://api.anthropic.com` with an API key).

## 6. Keeping the subscription login intact

Claude Code resolves credentials in `~/.claude` (or `$CLAUDE_CONFIG_DIR`). Open-weight sessions
set `CLAUDE_CONFIG_DIR` to a per-profile directory so their `settings.json`, MCP config and
transcripts never collide with the user's normal Claude Code. Subscription sessions use the
default dir. The implementer must confirm that `-p` mode with `ANTHROPIC_AUTH_TOKEN` set does not
touch the stored OAuth credentials.

## 7. Hub

* `cmd/hub`: HTTP server. Routes:
  `/login`, `/callback` (OIDC), `/logout`, `/` (machines + my sessions), `/s/{id}` (session view),
  `/s/{id}/events` (SSE), `/s/{id}/send` (POST form), `/s/{id}/approve` (POST),
  `/new` (form + POST), `/ws/worker` (worker WebSocket), `/healthz`.
  M2 adds `POST /s/{id}/interrupt`, `GET /audit` (own rows; hub-wide for admins), and the
  admin-only `GET /profiles`, `GET /profiles/new`, `GET /profiles/{name}`, `POST /profiles`,
  `GET|POST /admin/enroll`. `/new <machine> <project> [profile]` typed in the composer is
  handled by `POST /s/{id}/send`: machine name, project path and profile name must each match
  exactly (default profile `subscription`, router profiles start on their `main`).
  M3 adds the admin-only `GET /history`, `GET /history/{id}`, `POST /history/{id}/resume`,
  `POST /history/rescan`; `/new` tokens may be double quoted (`\"` and `\\` inside quotes).
* Profiles from `hub.toml` are seeded at every start (source `config`); profiles created in
  the editor are stored with source `ui`, and since M25 a `hub.toml` profile saved in the
  editor becomes a `ui` override that seeding leaves alone until it is reverted (§28.1). The editor accepts the §5 JSON with
  unknown fields rejected (so no inline `key`), every `key_ref` must exist in the secrets
  file, and router names with `/` are rejected.
* The SSE handler sends every pending approval of the session as its first event(s), so an
  approval that arrived between page render and SSE connect is not lost; the page skips
  cards it already shows.
* Session cookie: random id, httpOnly, Secure, SameSite=Lax; server-side session store in SQLite.
  CSRF token on every POST form. OIDC `state` and `nonce` verified, PKCE S256.
* Tables: `users`, `machines(id,name,token_hash,last_seen,projects_json)`, `profiles`,
  `sessions(id,machine_id,owner_sub,cwd,profile_name,main_model,state,claude_session_id,title,created_at)`,
  `events(session_id,seq,ts,raw)` with PK `(session_id,seq)`, `approvals`, `audit(ts,user,action,detail)`.
* Rendering: the session view renders events server-side into readable blocks (user text,
  assistant text, tool_use name + abbreviated input, tool_result abbreviated, approval cards with
  Allow / Allow for session / Deny buttons). Unknown event types render as a collapsed `<details>`
  with the raw JSON. SSE pushes new blocks as HTML fragments; htmx `sse-swap` appends them.
* User and assistant text is Markdown rendered server-side with goldmark (GFM tables,
  strikethrough, task lists, autolinks, fenced code). Raw HTML is shown escaped, never passed
  through; goldmark's unsafe option stays off. Links get `rel="noopener noreferrer"
  target="_blank"`, tables sit in a `.table-wrap` scroll box, cell alignment uses `align=`
  (a `style=` attribute would break the CSP). Tool results stay in `<pre>`; the shim tty
  stays plain text.
* Mobile first: single column, 16 px gutters, sticky composer at the bottom.
* Audit log: every login, session start, message, approval decision.

## 8. Worker service

* `deploy/mado-worker.service` (systemd **user** unit) + `deploy/install-worker.sh` that enables
  linger, installs the unit, and writes `~/.config/mado/worker.toml`:

```toml
hub_url = "wss://hub.tailnet.ts.net/ws/worker"
machine_name = "gpu1"
token_file = "~/.config/mado/machine.token"   # from `hub enroll`
project_roots = ["~/work", "~/src"]
claude_bin = "~/.local/bin/claude"
tmux_socket = "mado"
router_listen = "127.0.0.1:8742"   # default; fixed so claude children survive a daemon restart
# spool_dir = "~/.local/state/mado/spool"   # default $XDG_STATE_HOME/mado/spool, survives reboot
# tmux_scope = "auto"                        # auto | always | never
```

* The router port is fixed (default `127.0.0.1:8742`): a running claude keeps its
  `ANTHROPIC_BASE_URL` across a daemon restart. A daemon that finds the port busy exits.
* Sockets live in `$XDG_RUNTIME_DIR/mado`; spools and the per-session router token file
  (`<session>.token`, mode 0600, removed when the shim ends) live in `spool_dir` on disk.
* The tmux server is started through `systemd-run --user --scope --collect --unit mado-tmux`
  when the daemon runs under systemd (`INVOCATION_ID` set) and `systemd-run` exists
  (`tmux_scope = "auto"`), so it sits outside the service's cgroup and the unit can use the
  default `KillMode=control-group`. Without systemd, or if `systemd-run` fails, tmux is forked
  directly as in M1.

* On start: connect, send `hello` + `sessions` (discovered from `$XDG_RUNTIME_DIR/mado/*.sock`
  and `tmux -L mado list-windows`). The **hub** decides which sessions should be running
  (§4 recovery) and sends `start_session` with `resume_claude_session_id`; the worker then
  recreates the window as `shim --resume <claude_session_id> --seq-base <n>`.

## 9. Security checklist (must hold from M1)

* Worker opens no listening port except the router on `127.0.0.1`.
* Machine tokens: 32 random bytes, base64url, stored hashed (SHA-256) on the hub; enrollment via a
  one-time code printed by `hub enroll <name>`.
* Router: rejects requests without the exact per-session bearer; rejects `model` names not in the
  profile; strips `Authorization` / `x-api-key` from the inbound request before forwarding.
* Hub validates every form field; cwd is chosen from the worker-reported allowlist, never typed.
* No shell string building anywhere: `exec.Command` with argv slices only. tmux commands too.
* Permission prompts are never auto-allowed except by an explicit "allow for session" decision.
* Secrets file read once at start, never logged; audit log never contains prompts' contents of
  other users.

## 10. Milestones

**M1 (skeleton, this round)**: repo layout, `go.mod`, both binaries build, hub OIDC login works
against Pocket ID (config-driven issuer/client), machine enrollment, worker connects and sends
`hello`, `start_session` creates a tmux window running the shim, shim spawns `claude -p` in
stream-json mode and relays events, session view streams them via SSE, user can send a message,
approval round-trip via the MCP permission tool, router proxies `/v1/messages` with alias mapping
and streaming, subscription profile and router profile both work. `make test` runs unit tests for
router mapping, protocol encoding, token hashing, and the stream-json renderer with recorded
fixtures.

**M2** (done 2026-10-18): reboot recovery (resume), `resync`, "allow for session" memory, `/new` chat command,
interrupt button, profile editor UI, per-user audit view; fixed router port, persisted router
tokens, profile refresh on reconnect, tmux in a systemd user scope, per-upstream
`context_window`/`max_output`; roles (admin via IdP group, users auto-created).

**M3** (done 2026-10-18): release packaging (`make release`, `install-hub.sh`), spool GC,
quoted `/new`, Claude Code history import (worker ships `~/.claude/projects/*/*.jsonl`
read-only, hub renders them on `/history`, "Resume in mado"), phone layout smoke test.
**M4** (done 2026-10-18): role split per profile (`--agents`, delegation prompt), form
defaults and main-model validation, permission mode limited to `default`/`acceptEdits`,
model usage per session (Models panel, list column, `mado session-models`), tool chunks
and subagent nesting in the session view, noisy system events folded.
**M5** (done 2026-10-18): `auto` permission mode back, the role split enforced by a
PreToolUse guard hook (`roles.enforce`), a stricter delegation prompt, agent `tools`,
`mado print-argv`, a real AI& test (§16).
**M6** (done 2026-10-18): chat sessions on the hub, `internal/messages` client, files, JSON API,
Preact SPA (§17.9, §17.10). Deployed to hub-host with four AI& chat models and JPY prices.
**M7** (done 2026-10-18, not deployed yet): `[budgets]` currency and monthly budgets with
refusals, `/usage` with CSV export, `/admin/users`, `/settings`, the admin pages moved into
the SPA (only the login page is server-rendered), approvals stay pending while the machine
is offline, unsent uploads collected after 24 h (§17.11).
**M8** (done 2026-10-18, not deployed yet): `internal/tools` (web_search via SearXNG or
Brave, fetch_url with an SSRF guard, generate_image via the OpenAI Images API), the chat
tool loop with generated images inline, `web_search`/`fetch_url` for code sessions through
the mado MCP server and the new `tool_call`/`tool_result` frames (§17.12).
**M9** (done 2026-10-18, not deployed yet): mado auto mode (§18): `internal/policy` (shell
lexer, deny and allow rules, the `decide` classifier), the hub pipeline with decided cards,
audit rows, usage kind `auto`, the per-session switch, `/new … [mode]`, `[auto]` (§18.6).
**M10** (done 2026-10-19, not deployed yet): local mode (§19): `mado local` runs hub and worker in one
process on one computer, local login replaces the dev login, macOS worker defaults, darwin builds.
M10b: Tailscale header login (§19.5).

**M12** (done 2026-10-19, not deployed yet): concierge (§20): a chat session with mado's API as tools that
prepares directories (mkdir, git init, clone, worktree) and starts sessions from an approved plan card.

**M13** (done 2026-10-19, not deployed yet): answering `AskUserQuestion` from mado (§21): `updated_input` on the
approval response, a question card, never auto-decided.

**M14** (done 2026-10-19, not deployed yet): OpenAI-compatible upstreams (§22): `kind = "openai"` on upstreams and
chat models, translation in `internal/oai`, per-upstream timeouts.

**M15–M20** (decided 2026-10-20): the Inbox (§23): accounts, items, digests and tasks; kinds
`rss`, `push`, `slack`, `imap`, `github`; digests on the Claude subscription through job
sessions on `claude-core` with the hub's chat models as fallback; the X side as a separate
LXC (RSSHub per account) in the homelab repository.

**M21** (done 2026-10-21, not deployed yet): machine removal (§24): `mado hub remove-machine`,
`DELETE /api/machines/{name}`, the admin Machines page.

**M22** (done 2026-10-30, not deployed yet): permission mode for every profile (§25): `auto`
is the default on both profile kinds (mado auto on a router, Claude Code's own on the
subscription), and `POST /api/sessions/{id}/mode` changes the mode of a running session
through claude's `set_permission_mode` control request, with "Restart to apply" as the
fallback.

**M23** (done 2026-10-30, not deployed yet): rate-limit auto-resume (§26): the hub follows
`rate_limit_event`, shows the limit and the windows, and once the window resets sends the
user's messages from the limited time again (or a continue prompt), resuming a stopped
session first; per-session switch, at most 6 attempts in a row.

**M24** (done 2026-10-30, not deployed yet): file paths in the transcript and the file viewer
(§27): `fpath` links from the renderer, the `fs_read` frame, `GET /api/sessions/{id}/file`
and `/file/download`, the panel's File mode.

**M25** (done 2026-10-30, not deployed yet): editing `hub.toml` entries in the browser
(§28): profiles, chat models, prices and the `auto.classifier` and `concierge.model`
settings become DB overrides with Revert to hub.toml, prices move into the DB behind a
cache, profile saves reach live sessions, and the editor marks retiring or unlisted model
ids from the upstream's `/v1/models`.

**M25a** (done 2026-11-30): `auto_allow_all` on a router profile (§18.7): mado auto mode
allows every approval request of that profile's sessions at once.

**M26** (decided 2026-11-22): records (§29), a life log the model writes and people
correct. M26a (backend): declarative record types (built-in TOML files and per-user types
in the DB), the `records` and `record_revisions` tables, the chat tools `record_*` and
`propose_record_type` with an approval card, and the JSON API for days, tables and charts.
M26b (done 2026-11-22, not deployed yet; §29.9): the day page, the type pages with a
table and an SVG chart, the types index, one generated record form, the proposal card in
the chat, the time zone setting, the chat prompt's date in the user's zone, record photo
uploads, and an installable web app (manifest, icons, a shell-only service worker).

M26c (done 2026-11-22, not deployed yet; §29.10): chat digests as records, one
`chat_digest` record per session and local day of activity, written by `[records.digest]
model` once a session is idle or at the owner's daily time, with a manual trigger, a status
route and a link from the record to its session.

**M27** (decided 2026-11-22): the location history (§30), a private timeline per user.
M27a (backend, done 2026-11-22, not deployed): `internal/location` (points, places,
imports, the OwnTracks, Overland and Google Timeline parsers, stay and trip detection),
the built-in record types `stay` and `trip` with derived records that recomputation never
takes from a person, the ingest endpoints with device tokens and the JSON API for the map.
M27b (done 2026-11-22, not deployed; §30.12): a map of the day on the day page (MapLibre
GL over raster tiles the hub proxies and caches), stay and trip rows that read well with a
one-step "name this place", records that span midnight on both days, and the location
settings page (phones with setup links and QR codes, Google Timeline uploads, places, data).
M27c (done 2026-11-22, not deployed; §30.13): trips split into legs by mode, per-day
totals of stays and trips that span days, prev/next over span days, rounded durations, and
the digest status and "Summarise now" in the UI.

**M28** (done 2026-11-22, not deployed; §31): approvals for chat tools: a general
`approval.Request` a tool returns instead of acting, an owner-only decision route, the
handler run out of band with the outcome as a note and a turn, session and timed grants
(never for payments and credentials), the record type proposal moved onto it, a demo tool
behind a flag, per-set tool-round limits with a wrap-up at the limit and the budget
between rounds; Web Push (RFC 8291/8292 on the standard library) for "approval needed";
the approval card, the pending list, grants in the panel and the notifications settings.

**M29** (decided 2026-11-22; §32): a credential broker for the browser VM. M29a (done
2026-11-22, not deployed): `internal/vault` drives the Bitwarden CLI for one agent
account per mado user on the worker, the vault file (0600), the listing cache, the
`site_logins` and `site_login` chat tools with a `credential` approval for every release,
the `vault_*` frames, URI matching and the origin re-check, the worker's release log and
`mado vault check|log`; the typing itself is a `Filler` the browser milestone supplies.

**M30** (decided 2026-12-01; §33): a personal knowledge base written mostly by models and
corrected by a person: pages in a fixed HTML vocabulary with section versions and patches,
items placed on maps laid out on a row grid with editions, per-user read and understanding
marks, provenance in both directions, and access labels enforced in the tool layer. Done
2026-12-01, not deployed: K0 (§33.14), map UI (§33.15), pages backend (§33.16), maps
backend with project maps (§33.17), page UI (§33.18), the `kb_*` tools and access (§33.19),
Markdown vault and LaTeX book import (§33.20); checked end to end on a scratch hub with
fake models (§33.21); offline reading on the phone with queued marks (§33.22). Not done:
`discussed` events from digests, provenance of record reads, the 共通
grouping of §33.19, `kb_records` (the record tools serve instead).

**M31** (done 2026-12-01, not deployed; §35): hub tools for every session and Claude Code
chats: one registry of hub tool sets with kinds, timeout classes and a knowledge flag, used
by the lightweight runner and sent to Claude Code sessions as definitions
(`start_session.tool_defs`, `session_tools`), approvals of §31 for Claude Code sessions with
the note as a user message, the `claude_chat` session kind (neutral cwd, isolated config dir,
no local tools) as the default new chat, and per-session knowledge scopes (normal,
restricted, none, unrecorded). Not done: the pre-warmed process (§35.7); the checks of
§35.11 against a real CLI with a subscription login are open (only a fake CLI was run).

**M32** (decided 2026-12-01, done 2026-12-01, not deployed; §34): the complete session
record. Workers tail every Claude Code transcript on their machine (on by default) with
offsets, file identity, bounded acknowledged batches and backoff; the hub stores sessions
started in a terminal as read-only sessions of origin `external` owned by the machine's
owner, without the lines a mado session already has; large event bodies of every session
move to shared compressed blobs (a background pass converts older rows); lookup, find and
summary routes for provenance with deep links to an event; the session list, machine page
and storage summary in the UI; digests of external sessions without a backfill flood;
deletion that frees unshared blobs and an optional retention. Not done (§34.12):
subagent transcripts, "Resume in mado" for a recorded session, full-text search, moving the
older `/history` rows; the format assumptions of §34.2 are unchecked against real files.

**M35** (decided 2026-12-04, done 2026-12-04, not deployed; §39): work items and attempts
for every project (one `work` type, `issue` as its alias), the sessions' tools for them,
`session_start` behind an approval card, the hub's draft of a missing attempt summary, the
basis of statements per section (settled, observed, hypothesis) with re-verifications,
corrections that keep history and flag citing pages, and the review list. Not done: the
"changed in N commits since" line (§39.10), orchestration across sessions (§39.11).

**M36** (decided 2026-12-01; §36): a browser the model drives and the owner supervises. A
headful Chromium per user in a Docker container without a network, reached only through
the worker's egress proxy and DevTools over Unix sockets; the model acts through an
accessibility snapshot with refs (agent-browser, an AX-tree fallback); the owner watches a
live screencast, takes over at any time and approves anything consequential (§31), and the
§32 broker fills logins without the model. Foundation done 2026-12-01 (§36.18): frames,
seams, schema, the media path, the registry provider, routes and per-track files, all
stubbed. The tracks of §36.17 are next.

Later: `pi` adapter, natural-language session start, sharing, `modelOverrides`.

## 11. Open questions for the user

* Where do the vLLM instances for the "strong" and "worker" models run day to day (same host or
  two hosts)? Affects nothing in the design, only the default profile.
* Hostname of the hub on the tailnet, and the Pocket ID issuer URL / client id (needed for M1 config).

## 12. Corrections found during M1 (2026-10-18)

* **tmux must run with `-f /dev/null`.** The user's `~/.tmux.conf` loads tmux-continuum with
  restore-on-start; a fresh `-L mado` server otherwise restores every saved user session into it
  (happened once during the M1 smoke, ~10 `claude -r` copies for 2.5 min). Enforced by a test.
* Routes added: `POST /enroll`, `POST /s/{id}/stop`.
* htmx `sse-swap` needs the vendored SSE extension (`htmx-ext-sse`), not only `htmx.min.js`.
* `-p` inherits the user's permission mode, so the shim always passes `--permission-mode default`;
  `bypassPermissions` is rejected. (Since M2 the form could choose `acceptEdits`, `plan`,
  `dontAsk` or `auto` too; M4 narrows that to `default` and `acceptEdits`, see §15.)
* **Daemon restart breaks router sessions**: tokens and keys are memory-only and `127.0.0.1:0` picks
  a new port. M2: pin `router_listen` to a fixed port, worker re-registers session tokens from the
  shims on start, hub re-pushes profiles and keys on reconnect.
* The tmux server forked by the daemon sits in the service cgroup; M1 uses `KillMode=process`,
  M2 moves it under `systemd-run --user --scope`.
* Per-upstream `CLAUDE_CODE_MAX_CONTEXT_TOKENS` / model overrides are needed to silence
  `unrecognized_model` and set context windows for open-weight names.
* Not yet verified against the real API: `-p --resume <id>`. Not yet done: real Pocket ID login,
  a visual check of the phone layout, approvals that arrive between page render and SSE connect.

## 13. Corrections found during M2 (2026-10-18)

* **DESIGN §8 had the worker deciding what to resume.** The worker does not know which hub
  sessions belong on it; the hub does, so the hub drives resumes from each `sessions` list.
* **tmux death was not "detached".** M1 reported `detached` whenever a shim's socket went away,
  which would have made every reboot or tmux crash unrecoverable (§8 resumes only
  running/idle). M2 separates a deliberate Ctrl-C (detached) from SIGHUP/SIGTERM (lost,
  resumable) and the shim no longer reports `exited` for a claude it ended itself.
* **The spool in `$XDG_RUNTIME_DIR` does not survive a reboot**, and a resumed shim would have
  restarted at seq 1, colliding with stored events (the hub ignores duplicate seqs). Fixed with
  `spool_dir` on disk plus `seq_base`.
* **Resync from the hub's max seq misses gaps**; the hub resyncs from its last contiguous seq.
* `-p --resume <id>` with stream-json works against the real API and keeps the same session id
  (docs/claude-code-facts.md §5). `system/init` of the resumed process appears with the first
  turn, not at start.
* `CLAUDE_CODE_MAX_CONTEXT_TOKENS` does not stop the per-request
  `[claude-code:unrecognized_model]` stderr line (verified with Claude Code 2.1.302). The docs'
  only way to stop it is a `modelOverrides` entry mapping an Anthropic model ID to the router
  name, which also makes Claude Code treat the router model as that Anthropic model (its window,
  capabilities). Not done; the line is harmless and is shown as a stderr block.
* Claude Code retries a router request cut by a daemon restart (`system/api_retry` events), so a
  turn in flight survives a daemon crash; the restarted router holds the reserved token up to
  60 s waiting for the hub's profile refresh, then answers 503.
* The worker unit can go back to the default `KillMode=control-group`.
* Spools and token files are never garbage-collected yet (M3).

## 14. Corrections found during M3 (2026-10-18)

* **Lines keyed by `claude_session_id` collide.** The brief had
  `history_lines(claude_session_id, n, raw)`. A session id is unique only per config dir: the
  same id can exist on two machines, or in `~/.claude` and a profile dir. Lines hang off the
  hub's own file id instead: `history_files(id, machine_id, path, ...)` unique on
  `(machine_id, path)`, `history_lines(file_id, off, raw)` keyed by the line's **byte
  offset**, which makes a resent frame idempotent.
* **The directory name is a lossy cwd.** Claude Code mangles the cwd by replacing every
  non-alphanumeric character with `-` (`/home/me/my-app` and `/home/me/my/app` look the
  same). The `cwd` field of the transcript lines is used; the decoded name is only the
  fallback.
* **"First user message" is usually not the prompt.** The first `user` entries are often
  `isMeta` caveats or `<command-name>` wrappers; those are skipped. A `custom-title` entry
  (`/rename`) wins over the first prompt.
* **Transcripts are mostly not messages.** Besides `user`/`assistant`/`system` there are
  `attachment`, `permission-mode`, `mode`, `custom-title`, `last-prompt`,
  `file-history-snapshot`, `queue-operation`, `bridge-session`. They render as collapsed raw
  JSON, as specified, which is noisy (60 to 70 % of the blocks on the pages opened in the smoke).
* **Real transcripts contain broken lines.** 2 of 271,289 lines on this machine start with
  a run of NUL bytes (1.3 KB and 3.4 KB, crash residue) followed by a valid entry. They are
  stored raw, counted as unparsable, and the history page strips the leading NULs before
  rendering. Lines reach 1.3 MB; frames carry up to 1 MiB of lines (a longer line goes alone),
  lines over 8 MiB are replaced by a `mado_oversize` placeholder.
* **Offsets need a frame of their own.** "The hub tells the worker the last byte offset" is
  `history_offsets`, sent after `hello` with capability `history`. A frame that does not
  start at the stored offset (or at 0 with `reset`) is refused and answered with a partial
  `history_offsets` for that file. The worker detects change by size+mtime, sends from the
  hub's offset, starts over (`reset`) when the file shrank, and holds back a last line
  without a newline. A file rewritten to a *larger* different content is not detected
  (transcripts are append-only).
* **Spool GC needed the worker to report spools.** The `sessions` list only had live shims,
  so the hub could not name dead spools. `sessions.spools` lists ids with files on disk; the
  hub answers `gc` with the ones whose session is exited, detached or unknown on that
  machine (a database error is not "unknown"); the worker deletes only ids that are not
  attached or starting, and only when the newest file is older than `spool_retention`.
* **A resumed transcript's cwd is often below a project.** The hub accepts it for "Resume in
  mado" if it lies inside a listed project (clean absolute path, prefix plus `/`); the
  worker still checks it against its roots. Only transcripts from the user's own
  `~/.claude` can be resumed, since a profile dir has no subscription login. A session
  created this way has its claude id set from the start, which reconcile would read as a
  stalled resume; it gets the same 30 s grace as an automatic resume.
* **History is admin-only.** Machines have no owner, so nobody but admins may read
  transcripts (they contain everything typed on that machine). TODO: machine owners.
* **Size.** All 135 top-level transcripts here (544 MB, 271,289 lines) shipped in 4.1 s over
  loopback and made a 609 MB hub database. The hub host needs disk for every machine's
  history; there is no history retention yet.
* **A single-frame test hid a multi-frame bug.** The first smoke stored only 94 MB: a
  mid-file batch reported an end offset past the next batch's first line, and the hub
  dropped every later frame as malformed (logged, but the worker believed it had shipped
  everything). Tests now check that batches chain and ship a file of several frames
  end to end.
* Subagent transcripts (`<session>/subagents/*.jsonl`) are not imported; the brief's
  `*/*.jsonl` excludes them on purpose.
* `modernc.org/sqlite` is pure Go, so `CGO_ENABLED=0` release binaries are static and need
  nothing on the target.

## 15. Corrections found during M4 (2026-10-18)

* **The two-model split never happened by itself.** A session on `aiand-pair` ran 12
  assistant events (4 API responses), all `deepseek-ai/deepseek-v4-flash`, with zero Agent
  calls. Claude Code's main model uses a second model only when it calls the Agent tool, and
  the subagent's model comes from the agent definition (or the call's `model` parameter);
  aliases in env alone change nothing. mado now passes a role split (§5) as `--agents` plus a
  delegation prompt as `--append-system-prompt`.
* **That session's main model was the user's pick.** The form listed every profile × model
  in one flat select, upstreams sorted by name, nothing preselected; `aiand-dsv4flash` sorts
  before `aiand-glm53`. The user confirmed they picked it. The form now has a profile select and
  a main-model select whose default is the profile's `main` (listed first, marked "(main)"),
  limited to the profile's own upstream names (subscription: fable, opus, sonnet, haiku), with
  the profile's alias and role tables shown read-only next to it. The hub rejects any other
  value. `autocomplete="off"` keeps browsers from restoring an earlier selection.
* **`--model sonnet` and `--permission-mode auto` were form choices too.** The worker log and
  the process list show two subscription sessions 14 s apart, both `--model sonnet`, the
  first with `--permission-mode auto`. The shim and worker passed through what the hub sent
  (§12's "always default" was true only until M2 added the form field); the form offered
  `sonnet` without a default and `plan`, `dontAsk` and `auto` as modes. Now the form offers
  `default` (preselected) and `acceptEdits` only; hub and worker both reject the others. A
  session stored with an older mode resumes as `default`.
* **Turns vs responses.** Claude Code streams one `assistant` event per content block, all
  with the same `message.id`; the 12 events above were 4 responses. The Models panel shows
  both (turns = events, as the list column counts them). `message.usage` on those events
  carries `output_tokens: 0` for the router upstreams (output arrives in message_delta, which
  stream-json does not forward), so the panel also shows `result.modelUsage`, which is
  cumulative per claude process (per turn `usage` is not) and keyed by the name Claude Code
  asked for (router name or Anthropic id). A smaller cumulative value means a new process
  (resume); the earlier total is carried over.
* **Subagent messages need `--forward-subagent-text`.** Without it Claude Code omits the text
  and thinking blocks of foreground subagents. With it, subagent `assistant`/`user` events
  carry `parent_tool_use_id` = the Agent call's id. A real session (fixture
  `internal/usage/testdata/agent_split.spool`, reduced to its structure) ran GLM-5.3 ×15 main
  and deepseek-v4-flash ×14 in a background Explore agent; the main model passed
  `model: "sonnet"` in the Agent call, which overrides the definition (docs: per-invocation
  `model` > definition `model` > `CLAUDE_CODE_SUBAGENT_MODEL` > main model).
* **The stream is mostly noise.** In that session 179 of 243 events were
  `system/thinking_tokens` (estimated_tokens_delta per streamed chunk). Background agents add
  `system/task_started`, `task_progress`, `task_updated`, `task_notification` and
  `background_tasks_changed`. The renderer now turns thinking_tokens into a hidden carrier
  that the page sums into one "thinking 12.3k tokens" counter per turn (shown on the turn's
  result line), task events into one-line status blocks tied to their Agent call, and the
  `[claude-code:unrecognized_model]` stderr line into a block hidden unless "diagnostics" is
  ticked. The shim tty skips thinking_tokens.
* **Tool chunks are built in the browser.** Each block carries `data-tid` (tool id),
  `data-parent` (parent_tool_use_id or a task's tool_use_id), `data-tool`, `data-agent` and
  `data-model`. `app.js` groups a run of tool calls, results, approvals and status lines
  between two texts into one `<details>` ("Bash ×3, Read ×1"), open while the turn runs and
  collapsed at its result; subagent blocks nest in a chunk under their Agent call labelled
  "Explore · deepseek-v4-flash". A tool result goes to its call's chunk even when it arrives
  later (background agents). The same code runs over the server-rendered page and over live
  SSE blocks (a MutationObserver), so there is one implementation; without JavaScript the
  page shows the flat blocks as before.
* **Model usage is cached per session in the hub**, built once from the stored assistant
  and result events (a substring prefilter in SQL) and then fed every inserted event, so
  gap-filling resyncs count too. Re-adding an event is harmless (responses are keyed by
  message id). The session page swaps the panel on an SSE `models` event.
* `make test` runs tmux integration tests on an isolated socket; set `MADO_NO_TMUX_TESTS=1`
  to skip them.
* **The prompt was not enough (found in production after M4).** An `aiand-pair` session
  (GLM-5.3 main) had `implementer`, `researcher` and `simple` in `system/init` and the
  delegation prompt in argv, yet for "dflash2-bench ディレクトリの中身を調べて、何を測っているか要約して"
  it made 0 Agent calls and ran Bash ×2 and Read ×2 itself. The M4 prompt left "small
  decisions" and "short questions" to the main model, which GLM read broadly. §16 enforces
  the split mechanically and makes the prompt's rules countable.


## 16. M5: enforcing the role split (2026-10-18)

The user's rule: the main model directs, reviews and may run commands to verify, but never
writes the code; implementation and investigation go to subagents. M4 relied on the prompt
alone (§15). Details and URLs: docs/claude-code-facts.md, "Learned in M5".

* **Detection.** PreToolUse hook input carries `agent_id` and `agent_type` only when the
  call comes from a subagent (docs, and an experiment with a scripted fake upstream: the main
  model's Write had neither, the implementer's had `agent_type: "implementer"`). The
  permission layer cannot tell them apart: `--disallowedTools` also removes the tool from
  subagents (they inherit the main pool), and the `--permission-prompt-tool` request has no
  agent context. `--agent` would narrow the main thread's tools but replaces Claude Code's
  whole system prompt. So mado uses a hook.
* **`roles.enforce`** = `off` | `edits` (default) | `all`. Unless `off`, the worker adds
  `--settings` with one PreToolUse matcher (`Edit|Write|NotebookEdit`, plus `Bash|PowerShell`
  for `all`) whose command is the mado binary itself in exec form (no shell):
  `mado guard-tool --enforce <mode>`. The guard reads the hook input (at most 4 MiB), stays
  silent for a call with `agent_id` or an unlisted tool, and otherwise prints a `deny` with a
  reason that names the tool and says to delegate with the Agent tool to `implementer`,
  `researcher` or `simple`, then review the report. Unreadable input exits 2 (Claude Code
  blocks the call, so the guard fails closed; subagents then fail too, which shows up at
  once). The hook runs before the permission prompt; a denied call never reaches the
  approval card. Settings lists merge, so the user's own hooks still run. Validated in
  `roles.Validate` (hub config, editor, worker).
* **Limits.** `edits` leaves Bash to the main model (the rule allows checks), so the main
  model could still write a file through the shell; `all` closes that at the cost of the
  quick checks. Read/Grep stay open in both modes; how much the main model reads itself is
  its judgement (see Prompt).
* **Prompt.** `prompts.RolesDefault` (`roles.DefaultPrompt`, 2026-12-04) gives the reason
  for delegating instead of counts: the main model keeps its context for directing and
  review, implementation and broad reading go to subagents, and it answers only after
  reviewing the report; the roles are named, the rest is the model's judgement. The M5
  version counted ("more than two file reads", "even of one file") for a weaker model
  (run 2 below); those counts are gone, from the researcher's description too. The test
  that pinned the wording is gone; the tests keep the behaviour (the prompt and agents in
  the argv, the hook denying the main model's edits when `enforce` is on). Agent
  descriptions use the docs' "Use proactively …" style.
* **Agent tools.** researcher `Read, Grep, Glob, Bash, WebFetch`, simple
  `Read, Edit, Write, Bash`, implementer all. On Linux Glob/Grep are not in Claude Code's
  default pool and are dropped silently (researcher ends up with Read, Bash, WebFetch).
* **`auto` permission mode is back** in the form (third option, "a classifier decides;
  Claude models only") and in hub and worker validation, at the user's request. `dontAsk`,
  `plan` and `bypassPermissions` stay refused; stored `auto` sessions now resume as `auto`.
  Auto needs a supported Claude model; with an open-weight main model Claude Code starts in
  `default` instead (docs). The `/new` chat command keeps `default`.
* **`mado print-argv`** prints the spawn spec `BuildSpawn` makes for a profile JSON (router
  token as a placeholder), so the exact argv can be run by hand.
* **Real test.** Six `claude -p` runs against AI& with the exact argv (env re-pointed at
  `https://api.aiand.com`, aliases to the AI& model ids, `--model zai-org/glm-5.3`, a fresh
  `CLAUDE_CONFIG_DIR`, a scratch copy of the repo as cwd, a scratch approver on the MCP
  socket). With the final prompt every run made an Agent call (researcher for both
  questions); asked to "use the Edit tool yourself", GLM's Edit was denied with the
  delegation message, it delegated (once to simple, once to implementer), the subagent's
  Edit succeeded, and GLM read the file back before answering. Table in
  docs/claude-code-facts.md.

## 17. Chat sessions, SPA, usage accounting, tools (M6–M8, decided 2026-10-18)

**Why.** The family used Open WebUI behind LiteLLM for plain chat; the token accounting
there was a chore. mado already has the login, the users, the keys and the rendering, and it
needs its own web search anyway (Claude Code's `WebSearch` is an Anthropic server-side tool
and does not work through an open-weight endpoint). So plain chat moves into mado and the
old stack goes away. Decided: no RAG (documents go into the context whole, like Open WebUI's
"bypass embedding and retrieval"), no prompt/preset library, no voice; document upload,
image input, image generation and web search are in.

### 17.1 Session kinds

`sessions.kind` is `code` (everything so far; default for old rows) or `chat`. A chat session
has no machine, cwd or profile; it has `model` (a `[[chat.models]]` name), an optional
per-session `system` prompt (≤ 4000 bytes, typed in the new-chat form), and the owner. Chat
runs entirely on the hub: no worker, no tmux, no `claude` process. Both kinds share the
`sessions` row, the `events` table, the owner-only rule, the SSE path and the renderer.

```toml
[chat]
enabled = true
data_dir = "~/.local/share/mado/files"    # uploads and generated images, by sha256
max_file_mb = 20                          # per upload
user_quota_mb = 1024                      # per user, all files
max_tool_rounds = 8                       # tool_use loops per user turn

[[chat.models]]
name = "glm-5.3"                          # internal, [A-Za-z0-9._-]
label = "GLM 5.3"                         # shown to users
base_url = "https://api.aiand.com"
model = "zai-org/glm-5.3"
key_ref = "aiand"
# auth_header = "bearer"                  # x-api-key is inferred for api.anthropic.com
context_window = 200000
max_output = 16000
vision = false                            # image blocks allowed
documents = false                         # native `document` (PDF) blocks; true only for Anthropic
default = true                            # preselected in the form; the first entry otherwise
```

`[[chat.models]]` entries are stored in the DB like profiles (seeded from `hub.toml` at
start, source `config`) and editable by admins on the same editor page as profiles; editing
a `hub.toml` model stores an override that survives restarts (§28.1). A model
is visible to every logged-in user; there is no per-user model ACL (same decision as §2).

### 17.2 `internal/messages`: the Messages API client

One package shared by the router (types only, today it passes bytes through) and the chat
runner: `Request`, `Message`, content blocks (`text`, `image`, `document`, `tool_use`,
`tool_result`), `Tool`, `Usage`, `Response`, and `Stream(ctx, upstream, req) (<-chan Event,
error)` that parses the SSE stream (`message_start`, `content_block_start`,
`content_block_delta` with `text_delta` / `input_json_delta`, `content_block_stop`,
`message_delta` with `stop_reason` and `usage`, `message_stop`, `error`) into typed events
and assembles the final `Response`. Hand-written on `net/http`; no SDK. Auth header rule as in
the router (`authHeader`). Retries: 429 and 5xx, 3 attempts, 1/2/4 s, never on a stream that
already produced a block. Timeouts: 30 s to first byte, 10 min total. `anthropic-version:
2023-06-01` always.

### 17.3 The chat runner (`internal/chat`)

* One runner goroutine per session at a time (`sync.Map` of session id → cancel). A second
  `send` while a turn runs is rejected with 409. `POST /s/{id}/interrupt` cancels the context;
  the partial assistant text produced so far is stored as a normal assistant event with
  `stop_reason: "interrupted"`.
* **Events are stored in the Claude Code stream-json shape**, so `render.Blocks`, the usage
  package, the tool chunking and the Models panel work unchanged: `{"type":"user","message":
  {"role":"user","content":[...]}}`, `{"type":"assistant","message":{id, model, role, content,
  stop_reason, usage}}`, tool results as `{"type":"user","message":{"content":[{"type":
  "tool_result",...}]}}`, and after the loop `{"type":"result","subtype":"success",
  "usage":{...},"total_cost_usd":...,"duration_ms":...}`. `session_id` in every event is the
  mado session id. Attachments appear in the stored user event as mado blocks
  (`{"type":"mado_file","file_id":...,"name":...,"mime":...}`), never as base64; the request
  builder expands them when calling the upstream.
* Streaming to viewers: the SSE path gains `delta` events (`{"seq":<next>,"text":"..."}`,
  not stored) during an assistant text block and the usual `block` event once the message is
  stored. The SPA shows the raw delta text and replaces it with the rendered block.
* **Request building**: `system` = mado's default (`chat.DefaultSystem`, text in
  `prompts.LightChat`: assistant name "mado", "answer in the user's language", Markdown
  allowed, what a `<context>` block is, tool guidance; the date is in the message, §39.8)
  followed by the session's `system`. Messages = every stored user/assistant event in order,
  attachments expanded (§17.4), `max_tokens` = the model's `max_output`, `tools` (M8) when
  the model has any enabled, `stream: true` always.
* **Context trimming**: before each call, if the last known `input_tokens` of this session
  plus an estimate for the new turn (bytes/3) exceeds `context_window − max_output − 2000`,
  drop the oldest user/assistant pairs (whole pairs, tool results with them) until it fits
  and store a `{"type":"system","subtype":"mado_trimmed","dropped":n}` event, rendered as a
  one-line notice. On an upstream 400 that mentions context length, drop two more pairs
  and retry once.
* **Usage**: every assistant response appends a row to `usage` (§17.6) immediately.

### 17.4 Files (uploads, images, PDFs)

* Table `files(id TEXT PK, owner_sub, session_id, name, mime, size, sha256, created_at,
  origin)` with `origin` ∈ `upload | generated`; bytes at `data_dir/<sha256[:2]>/<sha256>`.
  `POST /api/files` (multipart, one file, session id) stores and returns the id;
  `GET /files/{id}` serves it to the owner (and admins) with `Content-Disposition` and
  `X-Content-Type-Options: nosniff`; `DELETE /api/files/{id}` for files not yet referenced.
  Mime is sniffed server-side (`http.DetectContentType` + extension allowlist); the client's
  claim is ignored. Limits from `[chat]`; SVG and HTML are refused (stored XSS risk).
* Expansion when building the request:
  * text-like (`text/*`, JSON, CSV, source code by extension; ≤ 2 MB) → a text block
    `<document name="…">\n…\n</document>` before the user's text;
  * PDF → for a model with `documents = true` a `document` block (base64); otherwise text
    extracted with `pdftotext -layout` when the binary exists, else
    `github.com/ledongthuc/pdf`; figures are lost, which the user accepted;
  * image (`png`, `jpeg`, `gif`, `webp`, ≤ 5 MB) → an `image` block for a model with
    `vision = true`; for other models the send is refused with "this model cannot see
    images" before anything is stored.
  * Expanded text longer than `context_window/2` tokens (bytes/3) is refused with a clear
    message rather than truncated silently.

### 17.5 SPA (`internal/hub/ui`)

* Preact 10 + htm, vendored as ES modules (`preact.module.js`, `hooks.module.js`,
  `htm.module.js`, with their LICENSE files and the exact version in `ui/VENDOR.md`); no
  bundler, no npm, no `package.json`. The browser loads `ui/app.js` as a module. Code stays
  plain JS with JSDoc types. `esbuild` (`go run github.com/evanw/esbuild/cmd/esbuild`) may be
  added later for bundling; nothing in M6 depends on it.
* The shell `ui/index.html` is served for `/`, `/s/{id}`, `/new`, `/usage`, `/settings`;
  client-side routing by `history.pushState`. The server-rendered admin pages (`/profiles`,
  `/history`, `/audit`, `/admin/enroll`) stay as they are in M6, linked from the sidebar, and
  move into the SPA in M7.
* **Layout** (the Claude web app look, see the screenshot in the thread): left sidebar
  with search box, "New" (chat / code), "Recents" (both kinds, newest first, kind icon and
  live state dot), admin links, user menu with logout; centre column transcript + composer
  (attach button, model picker for chat, permission mode for code, Cmd+Enter on macOS or
  Ctrl+Enter elsewhere sends, Enter is a newline on every device, a phone sends with the
  button); right panel, collapsible: for code sessions machine, cwd, profile, Models panel,
  pending approvals; for chat sessions model, tokens in/out this session, cost this session
  and this month, attachments list. ≤ 900 px: sidebar becomes a drawer, the right panel a
  sheet behind an "i" button; 16 px gutters, no horizontal scroll.
  Light and dark; colours as CSS tokens on `:root` (the palette and the setting: §40.1).
* **JSON API** (all under `/api`, cookie auth, `Origin` checked on every non-GET, CSRF via
  the `X-CSRF-Token` header whose value `GET /api/me` returns; `HX-*` handling goes away):
  `GET /api/me`, `GET /api/sessions`, `POST /api/sessions` (`{kind, machine, cwd, profile,
  main_model, permission_mode}` or `{kind:"chat", model, system}`), `GET /api/sessions/{id}`,
  `PATCH /api/sessions/{id}` (`title`), `DELETE /api/sessions/{id}` (chat always; code when
  stopped/error; removes events, approvals, files), `GET /api/sessions/{id}/blocks?after=`
  (rendered blocks as JSON: `{seq, kind, label, html, text, detail, is_error, subagent,
  parent, tool_id, agent, model, noise}`; text/assistant `html` is goldmark output, the rest
  escaped by the client), `POST /api/sessions/{id}/send` (`{text, file_ids}`), `.../approve`,
  `.../interrupt`, `.../stop`, `GET /api/machines` (since M21 also the admin-only
  `DELETE /api/machines/{name}`, §24), `GET /api/chat/models`. The SSE route
  `/s/{id}/events` sends `block` with the same JSON (not HTML), `delta`, `state`,
  `approval`. The old form routes are removed once the SPA covers them (M6 removes `/new`
  POST, `/s/{id}/send` form, index and session templates; `blocks.html` logic moves to
  `blocks.go` returning the JSON shape).
* CSP stays as strict as today: `script-src 'self'`, no inline scripts, no `style=`
  attributes; the SPA sets classes only. Markdown stays server-rendered (one sanitiser, no
  client Markdown library). Code blocks get a copy button; syntax highlighting is a later
  item (vendored highlight.js), not M6.
* Composer features: paste/drag of files and images, `/new <machine> <project>` still works
  in a code session, `Esc` interrupts.

### 17.6 Usage and budgets (M7)

* Table `usage(id INTEGER PK, ts, session_id, kind, owner_sub, model, input, cache_read,
  cache_write, output, cost_usd, message_id UNIQUE)`. Chat rows come from the runner; code
  rows from every stored `assistant` event with `message.usage` (deduped by `message.id`),
  cost 0 when the session's profile is `subscription`. Since §17.13 those are provisional
  and each `result` replaces them with exact per-model rows.
* Prices: `[[prices]] model = "zai-org/glm-5.3"  input = 0.6  output = 2.2  cache_read = 0.1
  cache_write = 0.75` (USD per million; matched on the upstream's `message.model`, prefix
  match allowed with a trailing `*`). Unknown model → cost 0 and a one-time log line.
* Budgets: `[budgets] default_monthly_usd = 10.0`; `users.monthly_budget_usd` (NULL = default)
  editable by admins at `/admin/users` (also: admin flag view, last login, totals). When a
  user's month-to-date cost ≥ budget: chat `send` and chat session creation are refused with
  the amount; code sessions on router profiles likewise; subscription sessions are exempt.
  Months are UTC calendar months.
* `/usage`: own rows by month and model (tokens, cost); admins see every user with a user
  filter. CSV export link.

### 17.7 Tools (M8)

* Tool loop in the runner: `web_search(query)`, `fetch_url(url)`, `generate_image(prompt,
  size?)`. Each tool call is stored as the stream-json `tool_use` / `tool_result` pair so the
  session view shows it as a chunk; `generate_image` additionally stores
  `{"type":"mado_file", ...}` so the image renders inline (`<img src="/files/{id}">`), while
  the model's `tool_result` only says "image <id> generated and shown to the user".
* Backends (`[chat.tools]`): search `kind = "searxng"` (`base_url`, `GET /search?q=&format=
  json`, top 8: title, url, snippet) or `kind = "brave"` (`key_ref`, `X-Subscription-Token`);
  fetch: 10 s, ≤ 2 MB, `go-readability` → text, ≤ `fetch_max_chars` (default 20000);
  images `kind = "openai"` (`base_url`, `model` e.g. `gpt-image-1`, `key_ref`, Images API
  `POST /v1/images/generations`, `b64_json`), `kind = "comfyui"` later.
* SSRF: `fetch_url` and `searxng` refuse loopback, link-local, RFC 1918 and CGNAT
  (100.64/10, the tailnet) targets unless `allow_private = true`; redirects re-checked; no
  `file:`.
* Code sessions get the same search: the worker's `mado` MCP server gains `web_search` and
  `fetch_url`; the MCP process asks the shim over the existing unix socket, the shim relays
  `{type:"tool_call", session_id, call_id, name, args}` over the WebSocket, the hub answers
  `tool_result`. No key or search backend ever reaches the worker. (Since 2026-12-15 a
  code session gets `fetch_url` only, §35.1.)

### 17.8 Order

M6: §17.2, §17.3, §17.4, §17.5 with usage rows recorded (§17.6 table only). M7: §17.6 pages
and budgets, admin pages into the SPA. M8: §17.7. Each milestone ends with `make check`,
a deploy to hub-host and a note in this file.

### 17.9 M6 backend (2026-10-18)

Done: `internal/messages`, `internal/chat`, `internal/files`, the hub's `chat_models`,
`files` and `usage` tables, `sessions.kind/model/system`, the `/api` routes and
`?format=json` on the SSE route. The SPA is the next task. Deviations and choices:

* **AI& facts** (`docs/aiand-facts.md`) shaped the client: the final `Usage` comes from
  `message_delta`, `message_start` only fills fields the delta lacks; `documents` defaults
  to `vision`; `max_output` defaults to 32000 (`context_window` to 131072) and trimming
  never lowers `max_tokens`; a context overflow is a 400 starting `prompt is too long`
  (also accepted: "context length", "context window"). Error bodies in the OpenAI shape
  are parsed too.
* **Retries**: three attempts with 1 s and 2 s between them (the "1/2/4 s" of §17.2 has
  one wait too many for three attempts). Transport errors and in-stream
  `overloaded_error`/`api_error`/`rate_limit_error` before the first content block are
  retried as well; events before the first block are held back so a retry never shows
  twice. 30 s to first byte means response headers.
* **Trimming is persistent**: `system/mado_trimmed` carries `before_seq`, and the
  request builder skips user/assistant events below the latest one, so a trim is stored
  once instead of being recomputed and re-announced every turn. The estimate is the last
  response's input+output plus bytes/3 of what came after; dropping a turn subtracts
  that turn's bytes/3; images count 1600 tokens, native PDFs 3000. The current turn is
  never dropped.
* **Turn endings**: an interrupt stores the partial answer (`stop_reason:
  "interrupted"`) and a `result` with subtype `interrupted`; an upstream failure stores
  any partial answer (`stop_reason: "error"`), a `mado_error` event and a `result` with
  `error_during_execution`, `is_error: true`. Chat `result` events carry `usage` and
  `total_cost_usd` but no `modelUsage` (the usage package treats that as cumulative per
  claude process). `thinking` blocks are stored and render collapsed; replay drops them.
* **Files**: an upload needs an existing chat session (`session_id`), so the SPA creates
  the session first. Text ≤ 2 MB and images ≤ 5 MB are enforced at upload, not only at
  send; at most 20 files per message; the quota counts file rows (a deduplicated blob
  still counts per row). `/files/{id}` is inline for images and PDFs, an attachment
  otherwise; `.xml` is stored as `text/plain`.
* **Chat models**: config rows that left `hub.toml` are deleted at start (profiles keep
  theirs); a `ui` model whose name `hub.toml` takes becomes a config model.
* **Usage**: `input` excludes the cache parts; the merged row (largest of each count per
  `message_id`) has its cost recomputed. `[[prices]]` is in (prefix `*` match, unknown
  model 0 and logged once). Usage rows survive a session delete.
* **API additions**: `GET /api/profiles` (the code form needs the main-model choices);
  list endpoints wrap their arrays (`{"sessions": [...]}`); `/blocks` pages by 1000
  events and returns `{blocks, last, more, approvals}`; blocks also carry `delta`,
  `file_id`, `mime`. In JSON mode an SSE `block` is the JSON array of one event's blocks
  (`id` = seq), approvals come as `approval` events, `state` and `models` are JSON.
  Non-GET API calls need the `Origin` header (not only a matching one when present).
  `POST /api/sessions` → 201 `{id}`; chat `send` → 202 `{seq}`, 409 while a turn runs;
  `/new …` sent in a code session → 201 `{id}`. A code session can be deleted when
  exited or detached.
* **Kept for now**: the form routes and templates (§17.5 removes them in M6) stay until
  the SPA replaces them; the server session page and `POST /s/{id}/send|interrupt` work
  for chat sessions. The hub resets chat sessions left `running` at start and interrupts
  running turns on shutdown. An empty chat title becomes the first message (60 runes).
* **Fixed on the way**: events whose `message` is a string (the shim's `mado_error`)
  rendered as "unparsable"; `make check` (vet + test) did not exist.

### 17.10 M6 SPA (2026-10-18)

Done: `internal/hub/ui` (shell, `app.js`, `api.js`, `sse.js`, `components/`, `views/`,
`app.css`) with Preact 10.29.8, preact/hooks and htm 3.1.1 vendored (`ui/vendor/VENDOR.md`).
The htmx pages, their form routes, the HTML SSE mode and htmx itself are gone. Deviations
and choices:

* **Version in the path, not `?v=`.** Files are served at `/ui/<hash>/…` (12 hex of a
  sha256 over every embedded file), `immutable` when the hash is current and `no-cache`
  otherwise. A query string on the entry module does not reach the modules it imports by
  relative URL; a path prefix does. `index.html` is served only as the shell, never under
  `/ui/`, and directories are 404.
* **No import map.** `hooks.module.js` imports `./preact.module.js` instead of `preact`
  (an inline `<script type="importmap">` would need a CSP hash). The source-map comments
  were dropped. `TestUIModulesHaveNoBareImports` checks every specifier is relative with a
  `.js` suffix and that no module sets `style` or `innerHTML`; Markdown goes in through
  Preact's `dangerouslySetInnerHTML` only (hub-sanitized goldmark output). The CSP is
  unchanged.
* **`/` is the New page** (Chat tab first when chat is enabled) rather than a separate
  home; `/new?kind=code&machine=<id>&cwd=<dir>` preselects a project ("New session here"
  in a code session's panel replaces the old page's link).
* **API addition**: `PATCH /api/sessions/{id}` takes `model` for chat sessions (the
  composer's model picker; the next turn uses it). The permission mode of a code session is
  shown in the composer but cannot change mid-session.
* **SSE**: always JSON; `?format=json` is accepted and ignored. A decision taken by a
  remembered "allow for session" rule is an `approval` event too. Approvals carry no seq,
  so the SPA places a card after the last block it had when the card arrived (pending
  cards from `/blocks` go after the last block); decided cards from earlier page loads
  are not shown, as before.
* **Tool chunks** are rebuilt from the block list on every change (`components/chunks.js`,
  a pure function); a viewer's own open/closed choice per chunk survives re-renders. The
  server-rendered history page keeps the old DOM implementation in `static/log.js`, so
  the grouping rules live in two places until history moves into the SPA (M7).
* **Composer**: sending reads the textarea itself, because keys can arrive before Preact
  re-renders (found with Marionette: "text⏎" sent nothing). The send key is one
  function (`isSendKey` in `util.js`); an Enter that confirms an IME composition never
  sends. Files upload on attach (the session exists already), `×` deletes an unsent upload.
* **Recents** refresh on every `state` event of the open session and every 15 s; there is
  no hub-wide stream.
* **Admin pages** get a small header nav (Audit; Profiles, History, Enroll for admins),
  since the old index page that linked them is gone. `blocks.html` remains for the
  history page only.
* **Tests** moved from the HTML pages to the JSON API (`apiDo`, `apiCSRF`);
  `TestUIShellAndFiles` covers the shell routes, caching, 404s and the removed routes.
* **Screenshots.** Firefox here is a snap (private `/tmp`), and `--headless --screenshot`
  fires at the load event, before the SPA has fetched anything. The smoke run used the
  same binary headless over Marionette (profile under `~/snap/firefox/common`), the dev
  login, a scratch hub with a fake Messages API upstream and a code session seeded into
  the DB. Headless windows do not go below 500 px and ignore `devPixelsPerPx`; 390 px was
  emulated with full zoom 1.5 in a 585 px window. Checked at 1440 px and 390 px, light and
  dark: layout, drawer, sheet, no horizontal scroll (`scrollWidth == clientWidth`),
  upload chip → send → file block, streaming draft then the stored answer, approval error
  toast, rename, search, new-chat flow, chunk toggle, diagnostics toggle.
* **Open**: deciding an approval while the machine is offline records the decision and
  then answers 503 (pre-existing in `decideApproval`), so the card vanishes on reload
  although claude never got the answer. Syntax highlighting is still a later item. The
  JS has no test in `make check` beyond the static checks above (the chunk builder was
  exercised with gjs by hand).

### 17.11 M7 (2026-10-18)

Done: §17.6 budgets and pages, the admin pages in the SPA, the two M6 open issues, and the
settings page. Deviations and choices:

* **Currency, not USD.** `[budgets] currency` (any 3-letter code, default `USD`) names the
  unit of `[[prices]]` and of every budget; mado converts nothing. The keys are
  `default_monthly` and `users.monthly_budget` (no `_usd`; M6 had shipped neither, so there
  is no alias). The usage column stays `cost_usd` in SQLite (renaming a column is not worth a
  migration); in Go and JSON it is `cost`. Formatting is one rule on both sides
  (`usage.FormatMoney`, `fmtMoney` in `ui/util.js`): `¥1,234` for JPY (rounded, no decimals),
  `$1.23` for USD, `EUR 1.23` otherwise; the SPA shows a non-zero amount below the last digit
  as `<¥1` / `<$0.01`. Chat `result` events now carry `mado_currency`, so their result line
  shows `¥2` instead of `$1.8000`; chat results stored before M7 still show dollars, and code
  sessions keep showing claude's own `total_cost_usd` estimate in dollars.
* **No limit by default.** `default_monthly` omitted means no budget, so upgrading a hub never
  starts refusing work by itself; `0` is a real budget (everything paid refused). A user's
  own budget (set or cleared on `/admin/users`, audited as `budget_set`) wins over the
  default. There is no per-user "unlimited" other than a large number.
* **Refusals** answer HTTP 402 with `monthly budget reached: ¥2 used of ¥1 this month; it
  resets on 2026-11-01 (UTC)`. Checked before anything is stored or sent: chat send and
  creation, `POST /api/sessions` and `/new …` on a router profile, and composer messages
  into a running router session. Not checked: interrupts, approvals, automatic resumes,
  "Resume in mado" (subscription). A turn that starts under the budget runs to the end even
  if it crosses it; the month-to-date sum is read per request (one indexed query).
* **Months** are string ranges `[YYYY-MM, next)` over the RFC 3339 `ts`, which also fixes
  M6's `ts >= monthStart` comparison missing rows in the first second of a month.
* **API** (all JSON, `requireAPI`; the `admin` ones answer 403 to users): `GET /api/usage?
  month=&user=` (`months`, `models` by model and kind, `total`, `budget` for one user in
  the current month; admins also get `people` and, without `user`, `users`), `GET
  /api/usage.csv` (the month's rows: ts, user, email, kind, session, model, message id,
  tokens, cost, currency; cells starting with `= + - @` get a `'`), `GET /api/me` now has
  `currency` and `budget`; `GET /api/admin/users`, `PATCH /api/admin/users/{sub}`
  (`{"monthly_budget": n|null}` only), `GET /api/audit[?mine=1]`, `GET /api/admin/profiles`
  (profiles and chat models with their editor JSON, key_ref names, templates), `POST
  /api/admin/profiles` and `/api/admin/chat-models` (`{json, original}` → 200 `{name}` or 422
  with the validator's message), `GET /api/admin/history[?q=]`, `GET
  /api/admin/history/{id}?after=|tail=1` (blocks in the session shape, `seq` = byte offset),
  `POST /api/admin/history/{id}/resume` → 201 `{id}`, `POST /api/admin/history/rescan
  {machine}`, `POST /api/admin/enroll {name}` → `{code, command, minutes}`.
* **Server-rendered pages are gone** except `login.html`, which now stands alone on the
  SPA stylesheet (`/ui/<version>/app.css`); `layout.html`, `blocks.html`, the other
  templates, `static/` (`log.js`, the old `app.css`) and their form routes were deleted. The
  shell is served for every SPA route (`shellRoutes` in `ui.go`) to any logged-in user; an
  admin page opened by a user shows the API's "admins only". History renders through the
  session view's `Transcript`, so the chunk rules live in `components/chunks.js` only.
  Profiles and chat models are edited on one page (`/profiles?edit=profile:<name>`,
  `model:new`, …); there is still no delete.
* **Approvals while offline** (§17.10 open issue): `decideApproval` refuses with 503 before
  recording when the machine is offline, claims the approval, and reopens it if the send
  fails; the "allow for session" rule is stored only after delivery.
* **Unsent uploads**: the panel lists only files a stored event names (`"file_id":"…"`);
  an hourly housekeeping goroutine (first pass a minute after start, stopped by `Close`)
  deletes uploads no event names after 24 h, and their blobs when no other row uses them.
* **Phones**: on ≤ 640 px the user list is one card per user (`data-label` + `::before`);
  usage tables put cost second and scroll inside their box.
* **Screenshots** (as §17.10: headless Firefox over Marionette, scratch hub with the dev
  login, seeded users, three months of usage, a history transcript; JPY with
  `default_monthly = 1500`): `/usage` (everyone, one user over budget), `/admin/users`
  (list, inline budget edit), `/profiles` (list, read-only config profile, validation
  error), `/history`, `/history/{id}`, `/settings`, `/audit`, `/admin/enroll`, the chat
  panel; 1440 px and 390 px, `/usage` and `/admin/users` also dark. No horizontal scroll at
  either width. Two fixes came from it: the user cards, and htm dropping the space after an
  expression that ends a line (write the text on the same line).
* **Open**: no profile or chat model delete; budgets do not stop a turn already running;
  the CSV has no per-day aggregation; history is still admin-only (machines have no owner).

### 17.12 M8 (2026-10-18)

Done: §17.7. `internal/tools`, the runner's tool loop, the code-session relay, the SPA
parts. Not deployed. Deviations and choices:

* **Config.** `[chat.tools]` has `fetch` (default true: fetch_url needs no backend),
  `fetch_max_chars` (20000) and `allow_private`; `[chat.tools.search]` has `kind`
  (`searxng` | `brave`), `base_url`, `key_ref` and its own `allow_private`, because a
  SearXNG usually sits on the LAN or the tailnet while fetch_url should still refuse
  those; `[chat.tools.image]` has `kind` (`none` default | `openai`), `base_url`
  (default `https://api.openai.com`), `model` (default `gpt-image-1`), `key_ref`, `size`.
  `LoadConfig` checks the shape, `New` checks every `key_ref` against the secrets file.
  Every chat model gets every enabled tool; there is no per-model switch.
* **SSRF guard.** The address is checked when the connection is dialled, after DNS
  resolution, so every redirect (at most 5) and a DNS answer that changes between check
  and use are covered; literal hosts and the scheme (http/https only, no userinfo) are
  also checked up front and on each redirect. No proxy. Refused besides the §17.7 ranges:
  0/8, multicast, TEST-NETs, 198.18/15, 240/4, documentation IPv6, and IPv4-mapped and
  NAT64 (64:ff9b::/96) forms of refused addresses.
* **fetch_url.** The body is decoded by its charset (Shift_JIS pages work), HTML goes
  through go-readability and is rendered as text with headings (`## `) and list items
  (`- `); a page readability cannot parse falls back to the whole body. JSON, XML and
  `text/*` pass through; anything else (PDF, images) is a tool error. The result starts
  with `Title:` and the final `URL:`. An RSS (0.9x, 1.0, 2.0) or Atom feed, known by its
  root element in any XML, HTML or plain-text response, becomes an item list instead (date,
  title, link, a summary without HTML; newest first, undated items last in feed order).
  It is parsed as a stream up to 10 MB (`MaxFeedBytes`), keeping only the complete items,
  so a feed past 2 MB or cut off still lists what it has and says so. To fit
  `fetch_max_chars` the summaries shrink step by step down to none, then the oldest items
  go, whole, with a note of how many are shown. A document that is not a feed, or breaks
  before its first item, is text as before.
* **Images.** gpt-image models get `output_format: "png"` and no `response_format` (the
  API refuses it for them, per the OpenAI spec); dall-e models get `response_format:
  "b64_json"`. The image is stored as a file of the session owner (`origin = generated`,
  `image-YYYYMMDD-HHMMSS.png`, the user quota applies) and as a `mado_file` block with
  `"origin":"generated"` in the same user event, after the tool_results. Replay skips it,
  so the model never gets the image back. gpt-image's `usage` token counts become a usage
  row (`message_id = img_<file id>`, model = the image model) priced through `[[prices]]`;
  dall-e reports none and costs 0.
* **Tool loop.** `max_tool_rounds` counts rounds of tool execution. When an answer asks
  for tools after the last allowed round, its calls get `is_error` results ("Not run: the
  limit of N tool rounds per message was reached"), a `system/mado_tool_limit` notice is
  stored and the turn ends; the user continues with a new message. Calls of one answer run
  in order (4 minute backstop each); a failure becomes `Error: …` with `is_error`. An
  interrupt answers the running and remaining calls with "Interrupted by the user." so the
  stored conversation stays valid. Replay also drops `tool_use` blocks without a result
  and results without a call (an interrupted stream, a trim), which the API would refuse.
  The guidance sentence names the offered tools and asks for the URLs used.
* **Code sessions.** Frames use `t` like every other frame. `start_session.tools` lists
  the hub's code tools (not on `refresh`, which spawns nothing). The worker keeps only
  names it knows, adds `--tools web_search,fetch_url` to the approve-tool argv, passes
  `--allowedTools mcp__mado__web_search` (a query to the hub's search backend needs no
  prompt, like `WebSearch`; `fetch_url` asks, like `WebFetch`) and gives the researcher
  agent both MCP names (`roles.ArgsWith`; the guard hook and enforcement are unchanged).
  The MCP process connects to the shim socket with role `tool` and sends a local
  `tool_call` (`call_id`, `tool_name`, `input`); the shim queues it as a control frame for
  the attached daemon (none attached: an immediate error result; calls are not replayed
  to a daemon that attaches later), the daemon sends `tool_call` to the hub (not
  connected: an error result) and relays `tool_result` back. The MCP server returns an
  error result after 30 s; the hub gives a tool 25 s. The hub runs calls in a goroutine,
  only for sessions of the sending machine and only `web_search`/`fetch_url`; no budget
  applies. Compatibility: an old worker ignores `tools` (its claude never sees them), an
  old hub sends none; either side logs and skips the other's unknown frames.
* **API and UI.** `GET /api/sessions/{id}` has `tools` for chat sessions (the panel's
  "tools" row); blocks carry `origin`. The SPA shows a generated image between the tool
  chunks (never folded into one) at up to 512 px with a Download link, and renders
  web_search results (`web_search` and `mcp__mado__web_search`) as a numbered link list
  with the raw text behind "as text"; links get `rel="noopener noreferrer nofollow"` and
  only http(s) URLs match.
* **Not audited.** Tool calls get no audit row (neither do chat messages' contents).
* **Screenshots** (scratch hub with the dev login, a Python fake serving the Messages API
  that calls web_search, fetch_url and generate_image in turn, SearXNG JSON and the
  Images API): a chat with the collapsed chunk and the inline image, the chunk opened
  (search results as links, the fetched text), dark, and 390 px. No horizontal scroll;
  the image loaded (512 px natural width); no JS errors.
* **Open**: `kind = "comfyui"`; fetch_url does not read PDFs; a vision model cannot look
  at a generated image in a later turn; a chat model could put conversation text into a
  fetch_url or search query (prompt injection from a fetched page; chat sessions hold no
  keys, but the conversation itself could leak); tool calls of a code session in flight
  when the hub or daemon restarts get the 30 s timeout error.

### 17.13 Code usage from `result.modelUsage` (2026-10-19)

Found on a running deepseek-v4-pro session: mado had recorded ¥17,789 where Claude Code's
own counts give about ¥7,420, cache reads 183k where they were 119M, and output 0 in 2101
of 2115 rows. Claude Code's `assistant` events carry the usage of `message_start` and never
the final one. Behind AI& that usage is an estimate of the whole prompt with no cache split
and output 0 (the real counts come only in `message_delta`, docs/aiand-facts.md); behind
Anthropic the input is right but the output is still the start value. The exact counts
reach stream-json only in `result`: `usage` covers the main thread of the turn, and
`modelUsage` is cumulative per claude process and per requested model name, subagents and
side calls included.

* `usage` gets `seq` (the event a code row came from) and `provisional`. An `assistant`
  event still writes a provisional row per `message.id` (live figures within a turn).
* On a `result`, the hub takes the difference of its `modelUsage` against the session's
  previous `result` in the same process, writes one exact row per model
  (`message_id = turn:<session>:<seq>:<name>`, model = the upstream's model, so prices
  match as before) and deletes the provisional rows of events between the two, in one
  transaction. A process that died before its `result` keeps its provisional rows.
* The shim writes `{"type":"mado_spawn","pid":…}` when it starts claude, so a resumed
  process counts from zero. Without the marker (an older shim) a smaller cumulative count
  is taken as a new process. A `result` whose next `result` of the same process is already
  stored (a resync filled a gap) adds nothing; that one counted it. `usage.Acc` (Models
  panel) also resets on the marker. The render ignores it.
* `RecordUsage` merges and recomputes the cost in one statement (it was two).
* Rows written before this change are not repaired: they over-count input as uncached and
  carry no output.

## 18. mado auto mode: a hub-side approval policy for any model (M9, decided 2026-10-18)

**Why.** Claude Code's `auto` permission mode needs an Anthropic classifier model; on a router
profile Claude Code silently starts in `default` (docs, §16). The user wants sessions on
open-weight models to run unattended. mado owns the permission prompt tool
(`mcp__mado__approve`), so the hub can decide instead of the user. Claude Code's own
`auto` stays as it is for subscription profiles.

### 18.1 Semantics

* Permission mode `auto` on a **router** profile means "mado auto": the hub starts claude
  with `--permission-mode acceptEdits` (edits inside cwd pass without a prompt; they are
  reversible through git) and answers every remaining approval request itself through the
  policy below. The session keeps `permission_mode = auto` in the DB and the UI shows
  "auto (mado decides)". On resume the same mapping applies. One function
  (`claudeMode(session, profile)`) owns the mapping. On a **subscription** profile `auto`
  stays Claude Code's own auto mode ("auto (claude decides)"; claude gets
  `--permission-mode auto`, the hub policy stays off, and what claude's auto mode escalates
  reaches the user through the permission prompt tool as before). M22 kept this split and
  made `auto` the default on both kinds (§25.1).
* `PATCH /api/sessions/{id}` with `{"auto": false}` (or `true`) flips the hub between
  policy and ask mode while claude keeps running (claude stays in `acceptEdits`); the right
  panel gets the switch. It exists for every router-profile code session; on one in
  `default` or `acceptEdits` it turns the session into mado auto mid-session (§18.6).
  Since M22 the mode itself can change mid-session on any profile, and claude is told
  (§25.3).
* `/new <machine> <project> [profile] [mode]`: the fourth token may be `default`,
  `acceptEdits` or `auto`.
* The roles guard hook (§16) is unaffected: it runs inside claude before any prompt.

### 18.2 The policy, in order (`internal/policy`)

1. **Session rule** ("allow for session", existing) → allow.
2. **Deny rules** (hard, never overridden by the classifier). Defaults, matched as regexes
   on the Bash command or on the file path of the other tools, plus `[auto] deny = [...]`
   from `hub.toml`: `sudo`, `su `, `rm -rf` on `/`, `~`, `..`, `*`, `$HOME`; `git push`
   with `--force`/`-f`/`+`; `git reset --hard`; `git clean -fd`; `git checkout -- .`;
   `curl|wget … | sh|bash`; `chmod -R 777`; `mkfs`, `dd … of=/dev`; `:(){`; `shutdown`,
   `reboot`, `systemctl … (stop|disable|mask)`; `kill -9`, `pkill`, `killall`;
   `tmux kill-server`; `claude /login`, `claude login`; any path containing
   `.claude/settings.json`, `.config/mado/`, `.ssh/`, `secrets.toml`, `*.token`, `.env`,
   `id_rsa`, `id_ed25519`; writes under `/etc`, `/usr`, `/boot`, `/var/lib`. A deny
   answers the prompt with `deny` and the message "mado policy denied this: <rule>; ask the
   user in your reply if it is needed", so the model can explain and continue.
3. **Allow rules** (deterministic, no model call). Defaults plus `[auto] allow = [...]`:
   `Read`, `Glob`, `Grep`, `WebFetch`, `mcp__mado__web_search`, `TodoWrite`, `Task`/`Agent`;
   Bash whose every command (split on `;`, `&&`, `||`, `|`) matches one of `git (status|diff|
   log|show|branch|add|commit|stash list|rev-parse|remote -v)`, `ls|cat|head|tail|wc|pwd|
   echo|which|env|date|stat|file|du|df|tree`, `grep|rg|find|fd|awk|sed -n`, `go (build|test|
   vet|run|fmt|mod tidy|generate)`, `make( [a-z-]+)?`, `python3? (-I )?-m pytest…`, `pytest`,
   `cargo (build|test|check|fmt|clippy)`, `npm (test|run [a-z:-]+)`, `mkdir -p`, `cp`, `mv`,
   `touch`, `diff`, and — only when every absolute path in the command lies under one of the
   machine's project roots or `/tmp`. A command containing `>` or `>>` redirection to a
   path outside those roots is not allowed by rule.
4. **Classifier** (`[auto] classifier = "<[[chat.models]] name>"`; omitted = skip this step).
   The hub calls the model through `internal/messages` with a forced tool `decide`
   (`{"decision": "allow"|"deny"|"ask", "reason": string}`; every AI& model supports
   `tool_choice`) and this context: the policy summary, cwd and project roots, the session's
   last user message, the last 20 rendered blocks as plain text (abbreviated), the tool name
   and the full input. System prompt: it approves routine development work inside the
   project, denies anything destructive, irreversible, network-exfiltrating or touching
   secrets and system config, and answers `ask` when unsure. Timeout 20 s, one retry; any
   failure → `ask`. There is no per-turn call cap. Tokens are recorded as usage rows (`kind = auto`, the session owner pays).
5. **Ask the user** as today.

### 18.3 Visibility

* Every automatic decision is stored as a decided approval with `decided_by` =
  `rule:<name>` or `classifier` and the reason, published as a decided card (collapsed,
  "auto-allowed by mado: git status" / "auto-denied: sudo") and written to the audit log.
* The right panel of an auto session shows "Auto decisions: N allowed, M denied, K asked"
  for the session and the switch from §18.1. The transcript's diagnostics toggle hides the
  auto-allowed cards; denied and asked ones always show.

### 18.4 Config

```toml
[auto]
classifier = "deepseek-v4-flash"   # a [[chat.models]] name; omit = rules only
# allow = ['^git fetch( |$)']      # regexes added to the defaults (RE2, matched on the command)
# deny = ['docker ']
```

### 18.5 Order

M9 = all of §18, tests for the rule tables (every default has a positive and a negative
case), the pipeline order, the classifier with a fake upstream (allow, deny, ask, timeout,
malformed answer), the mid-session switch, and the audit rows. Then a real run on
hub-host with `aiand-pair`, `auto`, and the classifier on `deepseek-v4-flash`.

### 18.6 M9 (2026-10-18)

Built as specified, in `internal/policy` (`shell.go`, `rules.go`, `allow.go`,
`classifier.go`) and `internal/hub/auto.go`. Tests: every default rule with a positive and a
negative case, the brief's tricky cases, the classifier against a fake upstream (allow, deny,
ask, timeout, malformed answer, upstream 500, retry), and in the hub the pipeline order,
the switch, the resume mapping, `/new … auto`, audit and usage rows. Not deployed; the real
run on hub-host (§18.5) is still to do.

* **Lexer.** `policy.Split` is a small POSIX shell lexer: it splits on `;`, `&&`, `||`, `|`,
  `|&`, `&` and newlines, keeps quoted text together (`echo "a && b"` is one command), takes
  redirections apart (`2>&1` is a descriptor, not a file), skips here-document bodies, and
  parses the inside of `$(…)`, backticks, `(…)` and `<(…)` as commands of their own. Those
  constructs, brace groups, unterminated quotes and a line ending in an operator make the
  line *opaque*: the deny rules still see every inner command, but nothing opaque is allowed
  by rule.
* **Deny rules** run on each command after leading assignments and wrappers (`env`, `nohup`,
  `time`, `timeout`, `nice`, `xargs`, `exec`, `command`, `stdbuf`, `watch`, shell keywords)
  are stripped, and also inside `bash|sh -c '…'`, `eval` and `find -exec`; the curl-pipe,
  fork-bomb, secret-path and `[auto] deny` regexes run on the whole command text (or on the
  `file_path`/`path`/`notebook_path` of other tools, and Glob's pattern). Additions to the
  §18.2 list, all on the safe side: `doas`/`pkexec` count as sudo; recursive `rm` is also
  denied for `.`, `../…`, `~/x`, `$HOME/…`, a top-level directory (`/usr`) and `/home/<user>`;
  `git push --force-with-lease`/`--mirror`; any forced `git clean`; `git checkout .` and
  `git restore .`; `halt`, `poweroff`; `systemctl kill|isolate|poweroff|reboot|halt`;
  `mke2fs`, `wipefs`; `claude logout`, `claude setup-token`. The secret-path rules apply to
  Read, Glob and Grep too (deny runs before allow), and `Write`/`Edit`/`MultiEdit`/
  `NotebookEdit` under the system directories are denied. For `cp`, `mv`, `install`, `ln`
  and `rsync` only the destination counts as a write, so `cp /etc/hosts ./` stays possible.
  A config allow never overrides a deny.
* **Allow rules, deviation on paths.** The brief wants `ls /etc` allowed, which the "every
  absolute path under the roots or /tmp" rule of §18.2 forbids. So commands are in two
  classes: *read-only* ones (`ls cat head tail wc pwd echo which stat file du df tree diff
  grep rg find fd awk sed -n date`, bare `env`, `git status|diff|log|show|branch|rev-parse|
  remote -v|stash list`) may name any absolute path except under `/home`, `/root`, `/Users`,
  `/var/home` and `/proc` outside the roots; every other allowed command (`git add|commit`,
  `go …`, `make`, `pytest`, `cargo`, `npm`, `mkdir -p`, `cp`, `mv`, `touch`, `cd` and the
  `[auto] allow` regexes) needs every path argument, absolute or with a `..`, under a
  project root or `/tmp`. Redirections with `>` must stay inside the roots or `/tmp` (or
  `/dev/null`); `<` follows the read rule. Words with `$VAR`, `~` or a substitution are
  unknown and never allowed. Dangerous options are refused per command: `find -exec|-delete|
  -fprint`, `rg --pre`, `fd -x`, `awk` with `system`/`getline`/pipes/redirection, `sed -n`
  with `w`/`e` commands or `-i`, `tree -o`, `date -s`, `git diff --output|--ext-diff`.
* **`cd` is allowed** (not in §18.2) because `cd /home/u/proj && make` must pass; the target
  must be in a root or `/tmp`, and later relative paths are resolved against it. `make`
  takes at most one lowercase target and nothing else; `env` only bare. Of the wrappers only
  `time`, `timeout` and `nice` keep a command allowable, and assignment prefixes only when
  they are not `PATH`, `LD_*`, `DYLD_*`, `GIT_*`, `BASH_ENV`, `IFS`, `PYTHONPATH`,
  `NODE_OPTIONS`, `GOFLAGS`, `MAKEFLAGS` and similar. `mcp__mado__fetch_url` is allowed
  next to `web_search`. The rule name of a Bash allow lists the commands
  (`rule:go test, git status`).
* **Classifier.** `policy.Classifier` with `tool_choice: {"type":"tool","name":"decide"}`
  (added to `messages.Request`), `max_tokens` 4096, its own client with 20 s per attempt
  and no inner retries, one outer retry after any failure (timeout, transport, 5xx,
  malformed answer: no `decide` call, bad JSON, a decision other than allow/deny/ask). The
  context is the last 20 non-noise blocks of the last 80 events, one line each, cut at 300
  runes, plus the last user message (4000 runes) and the tool input (20000 runes). The
  reason is collapsed to one line of at most 300 runes. The model and key are read from the
  `[[chat.models]]` entry at hub start; an editor change needs a restart. A session over
  its owner's budget skips the classifier (ask). The classifier runs in a goroutine (the worker
  connection keeps reading); when it returns, the switch is checked again, and a request a
  viewer answered meanwhile is left alone.
* **Store.** `sessions.auto_policy` (default 1) is the switch; `approvals` gains `auto`
  (the policy outcome: allow, deny, ask), `reason` and `after_seq` (the highest event seq
  when the request came, so a card keeps its transcript place across reloads).
  `GET /blocks` now returns the pending approvals and every approval the policy handled.
  An earlier "Allow for session" in an auto session is stored with `decided_by = rule` and
  counts as allowed. A decision that cannot reach the machine goes to the user as asked.
  Audit rows: `approval_auto` with `<session> <tool> <decision> <decided_by>` (user empty,
  so the owner sees them) and `session_auto` for the switch.
* **API.** `mado_auto` in the session view; `auto` (`enabled`, `allowed`, `denied`,
  `asked`, `classifier`) in `GET`/`PATCH /api/sessions/{id}` for mado auto sessions;
  `PATCH {"auto": bool}` answers 400 for any other session. Turning the switch on does not
  re-run approvals that are already pending.
* **`/new`.** The mode is the fifth token (`/new <machine> <project> <profile> <mode>`), so
  a mode needs the profile written out.
* **SPA.** "auto (mado)" in the form (router profiles: "edits pass, mado's rules and
  classifier decide the rest"), the panel and the composer. An automatic decision is a
  collapsed `<details>` card whose summary is the decision ("auto-allowed by mado: go test,
  git status", "auto-denied by the classifier: <reason>"), with the call inside;
  auto-allowed cards carry the `noise` class (diagnostics toggle), denied ones always show,
  and a closed tool chunk says "· N auto-denied". A pending card the policy left to the
  user shows "mado asks you: <reason>". The panel's "Auto decisions" section has the counts
  (refetched at most every 500 ms while decisions stream in) and a switch.
* **Screenshots** (scratch hub with the dev login, `[auto]` with a classifier, a seeded
  router session in auto with two rule allows, a classifier allow, a rule deny, a
  classifier deny and an asked approval): desktop with the chunk closed and open, with
  diagnostics on (auto-allowed cards visible), the switch turned off (toast, label), the
  new-session form's "auto (mado)" option, and 390 px with the transcript and the details
  sheet. No horizontal scroll; no JS errors. Dark mode not checked.
* **Open.** The real AI& run (aiand-pair, auto, classifier deepseek-v4-flash); how often the
  classifier answers `ask` in practice; the
  lexer is a heuristic, not a shell (aliases, functions defined earlier in the session and
  `PATH` lookups are not visible to it), which is why it only ever allows a narrow set.
* **Per-turn cap removed.** The per-turn classifier cap was removed on 2026-10-18 at the user's request; budgets (§17.6) remain the cost bound. `max_classifier_per_turn` is still accepted in `[auto]` but ignored.
* **Mid-session switch (follow-up, 2026-10-18).** A router-profile code session started in
  `default` or `acceptEdits` can be switched to mado auto while it runs: `PATCH {"auto":
  true}` stores `permission_mode = auto` and `auto_policy = 1` (audit `session_auto`), so a
  resume maps it to `acceptEdits` through `claudeMode`; the running claude keeps its mode
  and is not told. `{"auto": false}` only turns the policy off (the mode stays `auto`).
  Subscription-profile and chat sessions still get 400. Because claude may still be in
  `default`, edits reach the hub, so the allow rules gain `rule:edit-in-project`: `Edit`,
  `Write`, `MultiEdit` and `NotebookEdit` whose every path field lies under a project root
  or `/tmp` (no `~`, no `$`), after the deny rules as usual. It applies to every mado auto
  session (in `acceptEdits` such edits never ask anyway). `GET`/`PATCH` carry `auto` for
  every router code session, with `enabled` true only while the hub really decides; the
  panel shows the switch off for a `default`/`acceptEdits` session with the hint "turn on
  to let mado decide approvals from now on", and after the switch the permissions label
  reads "auto (mado)".

### 18.7 Allow everything on a profile (M25a, decided 2026-11-30)

The owner runs one router profile (`nanoglm-aiand`: an uncensored GLM 5.3 directing AI&
workers) where reviewing approvals is not wanted: in mado auto mode every request should
pass. Claude Code's `bypassPermissions` stays unavailable (§15) because it also hides the
requests from mado; the requests should still be recorded and visible.

* **Config.** `auto_allow_all = true` on a `[[profiles]]` entry (JSON `auto_allow_all` in
  the profile editor, §28). Router profiles only: on a subscription profile `auto` is
  Claude Code's own mode, so the hub config loader and the editor reject the field there.
* **Pipeline.** In `autoApproval` (§18.2) the flag comes before the rules: the request is
  allowed with `decided_by = "rule:allow-all"`, reason "the profile allows every request
  (auto_allow_all)". Deny rules and the classifier are not consulted (no classifier
  tokens are spent). An earlier "allow for session" still answers first, as before.
* **Unchanged.** Questions (`AskUserQuestion`, §21.3) still go to the user. Only sessions in
  mado auto mode with the switch on are affected: the same profile in `default` or
  `acceptEdits`, or with the panel switch off, asks the user as always. Every decision is
  still stored, published as a collapsed "auto-allowed" card, counted in the panel's Auto
  decisions and written to the audit log. The flag answers only claude's permission
  prompts: a hub tool's own approval (§31, including the `payment` and `credential`
  risks) and an `[ask]` knowledge page (§33) still put a card before the owner.
* **Tests.** `internal/hub/m25a_test.go`: a deny-rule command and a classifier-worthy one are
  both allowed without a classifier call, a question stays pending, default mode still
  asks; config and editor accept the field on a router profile and reject it on a
  subscription one. `m25a_gate_test.go`: on such a session `kb_read` of an `[ask]` page and
  `propose_record_type` still wait for a card.

## 19. Local mode: one computer, no server, no IdP (M10, decided 2026-10-19)

A friend of the user wants mado without a server. The hub is pure Go (no cgo, Go SQLite),
the worker needs only `claude` and `tmux`, so a single binary on a Mac can run both. The
missing pieces are a login that does not need an IdP, a way to pair the worker with the
hub without the enrollment dance, macOS defaults, and darwin builds.

### 19.1 Scope and non-goals

* **One user, one machine.** Local mode is for the person sitting at the computer (or reaching
  it over their own tailnet, §19.5). It is not a shared hub: there is no second user and
  no IdP. Everything that exists today for a user (budgets, usage, settings, admin pages)
  belongs to the local user, who is an admin.
* **Same binary, same UI, same store.** No feature is removed or forked. A local hub can
  later be turned into a served hub by adding `[oidc]` and `base_url` and dropping the
  local login; the database carries over.
* The Mac must be awake for sessions to run; sleeping suspends claude. Not our problem to
  solve in M10 (documented).

### 19.2 `mado local`

One command runs the hub and a worker in the same process:

    mado local [--config ~/.config/mado/hub.toml] [--port 8740] [--no-browser]

1. **Files on first run.** If `hub.toml` is missing, write it with local defaults and the
   chat/model sections commented out as an example (AI& base URL, `key_ref = "aiand"`),
   and write `~/.config/mado/secrets.toml` with mode 0600 and an empty `[keys]` table if it
   is missing. Print both paths once. Do not stop: code sessions on the built-in
   `subscription` profile work with no key at all. Chat and router profiles need a key, so
   the printed note says where to put it.
2. **Hub.** `listen` defaults to `127.0.0.1:<port>`, `base_url` to `http://127.0.0.1:<port>`,
   `db_path` to `~/.local/share/mado/hub.db`. The not-https cookie warning is not logged in
   local mode (cookies never leave loopback). `mado local` refuses a `listen` that is not
   loopback, with the same check `hub.LocalLoginAllowed` uses (§19.3).
3. **Worker in-process.** After the store opens, `mado local` ensures one machine row for
   this computer: name = short hostname (`local` when empty), token read from
   `~/.config/mado/machine.token` (0600); when the file is missing a new token is minted,
   the row is created or its token replaced, and the file written. No enrollment code is
   involved because the process owns the store. Then it starts `worker.New` with a config
   derived the same way as `worker.LoadConfig` would (reading `~/.config/mado/worker.toml`
   first when it exists, so a power user can still set `project_roots` or `claude_bin`),
   with `hub_url = ws://127.0.0.1:<port>`, `machine_name` = the row's name, `token_file` =
   the path above, and `project_roots` defaulting to the home directory. The worker starts
   once the listener accepts connections (dial the port, or start the listener first and
   serve from it) so the first connect does not fail and wait a backoff.
4. **Browser.** When stdout is a terminal and `--no-browser` is absent, open
   `base_url` with `open` (darwin) or `xdg-open` (linux); failures are logged, not fatal.
5. **Shutdown.** SIGINT/SIGTERM stop the HTTP server and the worker daemon in that order
   with the same grace as `mado hub`; running claude processes stay in tmux and are
   resumed on the next start, as on a server.

`mado hub` and `mado worker` are unchanged for server installs.

### 19.3 Local login replaces the dev login

* `POST /local-login` (renamed from `/dev-login`) signs in the fixed identity
  `sub = "local"`, name = the OS user name (`$USER`, else "Local user"), email
  `local@localhost`, verified, groups = `[admin_group]`. The audit row says `login local`.
* It is offered when `hub.Options.LocalLogin` is true. `mado local` sets it; `mado hub
  --local-login` sets it too (the flag `--dev-login` stays as a hidden alias). The gate is
  `LocalLoginAllowed(listen)`: the listen address must be loopback. The `MADO_DEV=1`
  requirement is dropped; the environment variable is no longer read anywhere.
* The request itself must also come from loopback: `RemoteAddr` loopback and no
  `X-Forwarded-For` / `Tailscale-User-Login` header. A request proxied in by `tailscale
  serve` carries those headers and gets 403 here; it uses §19.5 instead.
* The login page: when local login is on, show one button "Continue" and hide the IdP
  button unless `[oidc] issuer` is configured; when it is off, the page is as today.
* Tests that used `MADO_DEV` switch to the option.

### 19.4 macOS defaults in the worker

* `tmux_bin`: when `/usr/bin/tmux` does not exist, look up `tmux` on PATH (Homebrew puts it
  at `/opt/homebrew/bin/tmux`); when neither is found the daemon fails at start with
  "tmux not found; install it (brew install tmux) or set tmux_bin".
* `runtime_dir`: when `XDG_RUNTIME_DIR` is unset, default to `~/.local/state/mado/run`
  (mode 0700) instead of failing. Unix socket paths stay under the 104-byte macOS limit
  with that default; a configured `runtime_dir` that would exceed it is rejected with a
  clear message.
* `spool_dir`: `$XDG_STATE_HOME/mado/spool`, else `~/.local/state/mado/spool` (already so;
  confirm on darwin).
* `tmux_scope = auto` already means "systemd-run only when it exists"; confirm it is a
  no-op on darwin without touching the binary lookup.
* `claude_bin` default: PATH lookup; the error when missing says to install Claude Code.

### 19.5 Reaching the computer from a phone over Tailscale (optional, M10b)

`tailscale serve --bg --https=443 http://127.0.0.1:8740` gives the computer an https name and
forwards requests from tailscaled with `Tailscale-User-Login`, `Tailscale-User-Name`
(and `X-Forwarded-For`) set; tailscaled strips those headers from clients, so on a
loopback listener they are trustworthy for requests that arrive from tailscaled.

* `[auth] tailscale = true` in hub.toml turns on header login: a request to `/login` (or
  any page) with `Tailscale-User-Login` present and `RemoteAddr` loopback is signed in
  as `sub = "ts:" + login`, name from `Tailscale-User-Name`, email = the login when it
  has an `@`. No cookie dance beyond the normal web session.
* Admins: `[auth] tailscale_admins = ["alice@github"]`. When the list is empty every
  Tailscale identity is an admin (single-person tailnet default); the README says a shared
  tailnet must set the list.
* `base_url` becomes the https name; local login stays available on the computer itself
  (loopback request without the headers), and it is a *different* user (`local`) from the
  Tailscale one. The README says to pick one and stick to it, or budgets split in two.
* The hub refuses `[auth] tailscale = true` when `listen` is not loopback (then the headers
  could come from anyone on the LAN).

M10b is implemented after M10 is deployed and the single-computer flow is confirmed by a tester.

### 19.6 Build, docs, tests

* `make release` adds `darwin/arm64` and `darwin/amd64`. `make check` adds a cross
  build-only step `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./...` so darwin stays
  compiling; the tmux and daemon tests keep running on linux only.
* README gains "Run it on one computer (no server)": `brew install tmux`, install Claude Code,
  download the darwin binary (or `go install`), `mado local`, where the files are, how to
  add the AI& key, and the Tailscale note (§19.5) marked as coming in M10b.
* `deploy/hub.toml.example` gets a short "local mode" comment at the top pointing to
  `mado local` and saying none of the `[oidc]` section is needed for it.
* Tests: `LocalLoginAllowed` (loopback forms, rejection of `0.0.0.0` and tailnet
  addresses), `/local-login` 403 on a request with `X-Forwarded-For`, the login page
  variants, `mado local` first-run file creation in a temp HOME (hub.toml + secrets.toml
  0600 + machine.token 0600 + machine row), the in-process worker connecting (reuse the
  M1 hub+worker harness without tmux: `MADO_NO_TMUX_TESTS=1` path), worker defaults when
  `XDG_RUNTIME_DIR` is unset.

### 19.7 M10 notes

What the implementation decided where §19.1–19.6 left it open, or did differently:

* **Config defaults.** `hub.LoadLocalConfig` fills the defaults before validation, so a
  hand-written local hub.toml may omit `listen` (`127.0.0.1:<port>`), `base_url`
  (`http://<listen>`) and `secrets_file` (`~/.config/mado/secrets.toml`). `--port` is used
  for the first-run file and a missing `listen`; given explicitly, it also replaces the
  port of an existing `listen` and resets a loopback `http` `base_url` to match.
* **Machine pairing.** The name is the first label of the hostname reduced to
  `[A-Za-z0-9_-]` (64 bytes max), `local` when nothing is left. When `machine.token`
  exists and its hash matches a row, that row (and its name) is used; when it exists but
  this database does not know it, its hash is stored for the hostname row instead of
  minting a new token. `Store.SetMachineToken` is the enrollment upsert without a code.
* **Startup order.** `worker.New` runs before the listener so a missing tmux or claude
  ends `mado local` before anything is served; then the listener opens, the HTTP server
  starts on it, and the daemon dials `ws://<listen>/ws/worker`. A worker that stops with
  an error (router port taken) stops `mado local` too.
* **Worker config.** `worker.LocalConfig` reads `worker.toml` when present (unknown keys
  stay an error) and always replaces `hub_url`, `machine_name` and `token_file`.
* **Warning.** `hub.Options.LocalMode` (set only by `mado local`) suppresses the not-https
  warning; `Options.LocalLogin` alone does not, so `mado hub --local-login` on http now
  logs it (the old dev login suppressed it).
* **Login page and audit.** The IdP is offered as a link to `/login?idp=1` (the old
  redirect) when `[oidc] issuer` is set. The audit row is action `login`, detail `local`.
  `POST /dev-login` is gone; only the `--dev-login` flag stays as a hidden alias. The shim
  no longer lists `MADO_DEV` among the variables it strips from claude's environment.
* **Proxy check.** Any `X-Forwarded-For` or `Tailscale-User-Login` header, whatever its
  value, makes `/local-login` answer 403; so does a non-loopback `RemoteAddr`.
* **runtime_dir.** Without `XDG_RUNTIME_DIR` the default is `$XDG_STATE_HOME/mado/run`,
  i.e. `~/.local/state/mado/run` when `XDG_STATE_HOME` is unset (the spool's base). The
  length check applies to every `runtime_dir`, derived or configured: a session socket is
  `<runtime_dir>/<uuid>.sock`, 42 bytes after the directory, and the path may be at most
  103 bytes, so `runtime_dir` is at most 61 bytes.
* **Binaries.** The tmux lookup is `/usr/bin/tmux`, PATH, then `/opt/homebrew/bin/tmux`
  and `/usr/local/bin/tmux` (a process started outside a login shell has no Homebrew in
  PATH). `claude_bin` defaults to `~/.local/bin/claude` when it exists (the native
  installer, so server installs keep their path), else PATH. `worker.New` now fails when
  tmux or claude is missing, on servers too; before, a missing claude only failed each
  session.
* **Confirmed unchanged.** The spool default already is `$XDG_STATE_HOME/mado/spool` or
  `~/.local/state/mado/spool`; `tmux_scope = auto` only looks up `systemd-run`, which
  does not exist on darwin, so it is a no-op there.
* **darwin build.** The shim's peer check needed `peercred_darwin.go`
  (`LOCAL_PEERCRED` through `golang.org/x/sys/unix`, which moved from an indirect to a
  direct requirement; no new module). `make check` cross-builds `darwin/arm64` only;
  `make release` builds both darwin architectures.
* **Browser.** "stdout is a terminal" is `os.ModeCharDevice` on stdout (no `x/term`).
* **Not done in M10.** No test runs on a real macOS machine; the darwin binary is only
  cross-compiled.

### 17.14 Tail-first transcript loading (decided 2026-10-19)

A long code session (22k events, 45 MB of raw stream-json) took many seconds to open
because the SPA paged forward from seq 0 and rendered every block before showing anything.
The transcript now loads from the end.

* `GET /api/sessions/{id}/blocks?before=<seq>` returns the newest page of events with
  `seq < before` (`before` absent or 0 means the end), in ascending order, with `first`
  (the smallest seq returned), `last`, and `more_before` (older events exist). The
  existing `after=` form stays for forward paging and for tests. The page boundary is
  extended backwards to the nearest user turn (a stream-json `user` event whose content
  is human text, not a `tool_result`) so a tool call is never shown without its result
  and the first visible block is a prompt; the extension is capped at three pages, then
  the page is cut anyway.
* The session view opens with one `before` request, scrolls to the bottom, and starts
  the SSE stream from `last`. A "Load earlier" control at the top (and reaching the top
  by scrolling) fetches the previous page and prepends it while keeping the viewport on
  the same block (measure `scrollHeight` before and after in a layout effect). Drafts,
  approvals, the Models panel and the right panel are unaffected: they do not depend on
  having every block.
* Pending approvals still come with every blocks response as today.
* Tests: the store query (page shape, boundary extension, cap), the API (`first`,
  `more_before`, `before=0`), and a UI check with a seeded 5k-event session that the
  first paint waits for one request only. Measure before/after open time on the seeded
  session with the Marionette screenshot tool in the scratchpad and record both numbers
  in the milestone note.

### 17.15 M11 notes (2026-10-19)

* `Store.EventsBefore(session, before, limit)` reads the newest `limit` events with
  `seq < before` (descending, then reversed). When older events exist and the page does
  not start at a human turn, `userTurnBefore` scans at most three pages back for one
  (`humanTurn`: a main-thread `user` event whose content is a string, or text, image or
  `mado_file` blocks without a `tool_result`; a subagent prompt with
  `parent_tool_use_id` is not one). Not found within the three pages: the page is cut at
  its original boundary, so a response is never more than four pages and usually one.
  The scan reaching the session's first event includes it. `more_before` is an
  `EXISTS` query on the final first seq. `blocksPage` stays 1000 events for both forms.
* `GET .../blocks?before=` and `?before=0` both mean the end (`q.Has("before")` picks
  the form); without `before` the `after=` form answers as before.
* Block keys in `buildTree` are `seq-<index within the event>` instead of the index in
  the whole list, so prepending a page keeps every DOM node and every chunk's
  open/closed override. The session view anchors on `scrollHeight` (before and after
  the prepend, in the layout effect) and loads the earlier page when `scrollTop < 200`
  or on the "Load earlier" button. Decided approvals placed before the oldest loaded
  block are held back until their page is loaded; pending ones always show.
* Measured on a dev hub (loopback, headless Firefox, `scratchpad/tools/ttfp.py`, median
  of five warm opens, time from navigation to the transcript painted):

  | seeded session | before (forward paging) | after (tail first) |
  | --- | --- | --- |
  | 5,031 events, 10 MB | 335 ms, 6 requests, 5,031 blocks | 117 ms, 1 request, 1,060 blocks |
  | 22,033 events, 45 MB | 1,266 ms, 23 requests | 118 ms, 1 request, 1,026 blocks |

  The open time no longer grows with the session. Over a remote link the old cost also
  paid 6 or 23 round trips and the full transfer; the new one pays one page.
* The UI check (one `/blocks` request before the first paint, the top block keeps its
  position within a pixel after the prepend, all 5,031 blocks reachable by "Load
  earlier", a chat's streaming draft replaced by its stored block) runs with the
  Marionette tools in the scratchpad; there is no JS test runner in the repo.

## 20. Concierge: start projects and sessions from a conversation (M12, decided 2026-10-19)

The New Session form asks the user to translate "what I want to do" into machine, directory,
profile and mode. The concierge moves that translation into a chat with mado. The intended
flow, fixed with the user: **talk to the concierge → it prepares directories and starts the
mado/claude sessions → the design discussion happens inside the created claude session →
implementation starts there.** The concierge therefore does not need a strong model and must
not try to design the project itself.

### 20.1 What it is

A chat session (§17) with `concierge = true`: mado's own API is offered to the model as tools,
the system prompt is the concierge prompt (§20.4), and the model is `[concierge] model`
(a `[[chat.models]]` name; default: the chat default model; the user picked a cheap one).
Everything else is the chat runner: streaming, usage rows of kind `chat`, the tool loop and
`max_tool_rounds`, context trimming, interrupt.

Entry points: a third tab **Plan** on `/new` (optional first message, same as the chat tab),
and `/new plan` in the composer. Concierge sessions show a distinct icon in the sidebar.

### 20.2 Tools

All read tools are free to call; the write steps run only inside an approved plan (§20.3).

| tool | args | returns |
|---|---|---|
| `list_machines` | – | online machines: name, project roots, claude version, number of running sessions |
| `list_projects` | `machine` | the roots and, for each, its top-level directories (name, is_git, mtime), at most 200 per root |
| `inspect_dir` | `machine`, `path` | entries (≤ 200, dirs first), the first 2 KB of README*, git summary (branch, upstream, dirty count, `git worktree list` when the path is a repo or a worktree), languages guessed from file names. `path` must be inside a root. |
| `list_profiles` | – | profiles with kind, main model and the aliases' upstream models; which one the user used last |
| `propose` | `plan` (§20.3) | stores the plan and renders the plan card; returns `plan_id` |
| `session_status` | `session_id` | state, title, machine, cwd, last user text and last assistant text (abbreviated), pending approvals, month-to-date cost; only the user's own sessions |

`inspect_dir` and `list_projects` need a worker round trip: new frames hub→worker
`fs_inspect` `{request_id, path, kind: "list_projects" | "inspect"}` and worker→hub
`fs_result` `{request_id, ok, data | error}`, 20 s timeout. The worker refuses paths outside
`project_roots` and follows no symlinks out of them.

### 20.3 The plan and its card

```json
{"summary": "one line",
 "prepare": [
   {"machine": "gpu1", "action": "mkdir",    "path": "/home/me/work/newproj"},
   {"machine": "gpu1", "action": "git_init", "path": "/home/me/work/newproj"},
   {"machine": "gpu1", "action": "clone",    "path": "/home/me/work/x", "url": "https://github.com/o/r.git", "branch": "main"},
   {"machine": "gpu1", "action": "worktree", "repo": "/home/me/work/tt-metal", "path": "/home/me/work/wt-foo", "branch": "foo", "base": "main"}],
 "sessions": [
   {"machine": "gpu1", "cwd": "/home/me/work/newproj", "profile": "aiand-pair", "main_model": "",
    "mode": "auto", "title": "newproj: design", "first_prompt": "…"}]}
```

* Actions are exactly `mkdir`, `git_init`, `clone`, `worktree`. Paths must be inside a root
  of that machine (hub validates against the worker's `Hello.Projects`, worker validates
  again); `url` must be `https://` or `ssh://`/`git@` git URLs; `branch`/`base` are plain
  ref names. `mkdir` creates parents; `git_init` on an existing repo is a no-op.
* The **plan card** is a stored chat event `{"type":"system","subtype":"mado_plan", …}` with
  the plan and its state (`proposed`, `running`, `done`, `failed`, `rejected`); the SPA
  renders it as a card with every step listed, the first prompt expandable, and
  **Approve** / **Reject** buttons while `proposed`. `POST /api/sessions/{id}/plans/{plan_id}`
  `{"decision":"approve"|"reject"}` (Origin + CSRF, owner only). Approval is the consent
  for every write step in the card; no further approval cards for them.
* Execution, in order: each `prepare` step as a hub→worker `fs_prepare` frame (same shape
  as `fs_inspect` with the action; `clone` and `worktree` get a 10 min timeout and return
  the last 2 KB of git's output), then each session through `newSession` (§3) with the
  stated profile/mode/title and `apiSend` of `first_prompt`. The card updates step by step
  over SSE (`✓ mkdir …`, `✓ session started → link`). The first failure stops the sequence;
  the card shows the error and the steps not run; the model receives the same text as the
  `propose` tool result so it can propose a corrected plan.
* `mode` defaults to `auto` for router profiles and `acceptEdits` for `subscription`;
  `profile` defaults to the one the user used last. Budget checks (§17.6) apply to the
  sessions as for `/new`.
* The concierge session keeps `spawned` (the session ids it started) so `session_status`
  can be asked without ids ("how are they doing?") and the card links stay valid.

### 20.4 Concierge prompt (fixed text, English, in `internal/chat/concierge.go`)

The gist: you are mado's concierge; your job is to turn what the user wants into directories
and sessions, not to design or implement it; look before you ask (use the tools); ask at most
one or two questions when the machine, the directory or the project kind is really unclear,
otherwise propose; write the `first_prompt` so that the created session starts by discussing
the design with the user before implementing, and carries everything the user said that the
session needs (goal, constraints, repo facts you found); prefer worktrees for existing repos
and new directories under the root the user names; never run a step outside a plan; after a
plan is done, answer with the links and stop.

### 20.5 Build, docs, tests

* Hub: `internal/hub/concierge.go` (tools, plan store, execution), `plans` table
  (`id, session_id, json, state, created_at, decided_at`), API route, SSE block.
* Worker: `fs_inspect` / `fs_prepare` handling with the root check; `git` is run with a
  clean environment and the timeout; stdout/stderr tails only.
* SPA: Plan tab, the plan card in the transcript, the sidebar icon.
* Config: `[concierge] model`, validated like `[auto] classifier`.
* Tests: path validation (inside/outside roots, `..`, symlink escape), plan JSON
  validation, the execute sequence with a fake worker (stop on first failure, card states,
  model receives the error text), `session_status` ownership, the API decision endpoint,
  the worker frames end to end in the hub+worker harness (`MADO_NO_TMUX_TESTS=1` path with
  a fake claude).

### 20.6 Deferred

Read-only visibility of Claude Code sessions started outside mado (`/rc` sessions) was
discussed and put on hold by the user on 2026-10-19: it would need the history reader
(§14) enabled for live sessions and research into where Claude Code records the Remote
Control state. Taking control of such sessions is rejected (two controllers on one claude).

### 20.7 M12 notes (2026-10-19)

Done: §20.1–§20.5. `internal/hub/concierge.go` (tools, plans, execution, the decision
route), `internal/chat/concierge.go` (the prompt), `internal/worker/fs.go` (the frames),
`internal/proto/fs.go` (frames and the URL, ref and path validators shared by both sides),
the SPA parts. Not deployed. What the spec left open and how it was decided:

* **Roots.** `hello` gains `roots[]` (the `project_roots` themselves) and the capability
  `fs`; `projects[]` also lists the roots' children, so it cannot tell which entries are
  roots. For an older worker the hub derives the roots (entries not below another entry);
  such a worker has no `fs`, so plans with prepare steps on it are refused ("too old"),
  while plans that only start sessions still work. The hub keeps roots and capabilities in
  memory per connection: every fs operation needs the worker online anyway.
* **The outcome reaches the model as a note, then a turn.** `propose` returns at once
  (`plan_id: …` and "nothing has run yet, end your turn"), so the composer is not blocked
  while the user reads the card. When the plan ends, the hub stores a user event with
  `"mado_note": "plan"` whose text is the card's content (each step with ✓/✗/not run, the
  error, links as `/s/<id>`), and runs a concierge turn on it: the model answers with the
  links or proposes a corrected plan. The note renders as a "mado" notice, not as the
  user's message; replay sends it as a user message. A running turn is waited for; over
  the budget, or when the turn cannot start, the note is stored without a turn. A rejection
  stores "The user rejected plan …" without a turn. The instructions about what to do with
  the outcome live in the prompt, not in the note the user also sees.
* **The card is live.** Stored events are immutable, so the `mado_plan` event carries the
  plan as proposed and every plan block served by `/blocks` and SSE carries the current
  state from the `plans` table; changes go out as SSE `plan` events (the card's JSON). The
  `plans.json` column holds `{plan, steps, error}`; `steps` has one entry per prepare step
  and per session with `kind`, `label`, `state` (`pending`, `running`, `done`, `failed`,
  `skipped`), `output` (git's tail or the error) and `session_id`.
* **One waiting plan.** A new `propose` turns a plan of the same session that is still
  `proposed` into `rejected` ("replaced by a newer plan"), so an outdated card cannot be
  approved by mistake.
* **Plan validation.** The JSON is decoded strictly (unknown fields refused); a plan sent as
  a JSON string is accepted (some models do that). At most 20 prepare steps and 10
  sessions, at least one of either: prepare-only plans and session-only plans are allowed.
  `mkdir`/`git_init` take only `machine` and `path`; `clone` takes `url` and an optional
  `branch`; `worktree` takes `repo`, `branch` (required) and an optional `base`. Paths must
  be absolute and clean (no `..`, `//` or trailing `/`) and inside a root of the machine;
  the machine must be online. URLs: `https://` without credentials, query or fragment;
  `ssh://` with a user but no password; `git@host:path`; nothing starting with `-`. Ref
  names: `[A-Za-z0-9][A-Za-z0-9._/+-]*`, no `..`, `//`, `/.`, `@{`, trailing `/`, `.` or
  `.lock`, at most 200 bytes. A session's `title` defaults to the cwd's last element,
  `first_prompt` may be empty (the session just starts) and is at most 100 kB.
* **Defaults.** `profile`: the profile of the user's newest code session (no new state;
  `subscription` when there is none or it is gone). `mode`: `auto` for router profiles,
  which is mado auto (§18, claude runs in acceptEdits), `acceptEdits` for subscription. The
  defaults are written into the stored plan, so the card shows what will run.
* **Sessions.** Started through `newSession` with a new `InsideRoot` flag: the cwd may be any
  directory inside the roots (a new worktree is not a listed project), as for "Resume in
  mado"; the worker checks it again with `ResolveCWD`. The hub waits up to 2 minutes for
  the worker's ack of `start_session` and only then sends `first_prompt` as a
  `user_message` (the code path of `apiSend`; the budget check is `newSession`'s). A session
  that was created but failed to start stays in `spawned`, so its card link works.
* **Worker side.** Paths are resolved by `ResolveInside`: the longest existing prefix goes
  through `EvalSymlinks`, the rest does not exist yet, and the result must stay inside a
  resolved root; a dangling symlink on the way is refused. `list_projects` skips hidden
  directories and symlinks that leave the root, newest first. `inspect` lists hidden
  entries too (dirs first), reads the first `README*` regular file, runs git with
  `-c core.fsmonitor=false` (a repository's config could name a command), counts dirty
  files from `git status --porcelain` (untracked included), and guesses languages from file
  names two levels deep (at most 3000 entries, marker files such as `go.mod` count double).
  `git` runs with `LC_ALL=C`, `GIT_TERMINAL_PROMPT=0`, `GIT_SSH_COMMAND=ssh -o BatchMode=yes`
  and only `PATH`, `HOME`, `USER`, `LOGNAME`, `SSH_AUTH_SOCK`, `TMPDIR` from the daemon's
  environment. Timeouts: the worker gives itself 18 s (inspect, mkdir, git_init) or 10 min
  (clone, worktree), the hub waits 20 s or 10.5 min. `mkdir` on an existing directory and
  `git_init` on a repository are no-ops; `clone` needs a missing or empty target;
  `worktree` needs a missing path, checks out an existing local branch, else creates it
  with `-b` from `base` (default HEAD).
* **Restarts.** A hub that stops cancels running plans; plans left `running` are marked
  `failed` at the next start (the running step "check the machine", the rest skipped).
* **Entry points.** `POST /api/sessions {"kind":"chat","concierge":true}`; `GET /api/me` has
  `concierge` (chat enabled and a model to use), which shows the Plan tab. `/new plan [first
  message]` works in chat and code sessions; with text after it, a machine named `plan`
  keeps `/new plan <project>` the code command.
* **Concierge sessions** are chat sessions in every other respect: the model picker,
  attachments, delete, usage kind `chat`. The panel lists the concierge's tools and the
  started sessions; the sidebar shows a compass. `session_status` with no id reports every
  started session; it gives the session's total cost and the user's month-to-date cost.
  `list_machines` lists online machines (and the names of offline ones) with
  `live_sessions` (sessions not ended) and `can_prepare` (`fs`).
* **Audit.** `plan_approve` / `plan_reject` (`<session> <plan>`), `session_start` with
  `concierge` for the concierge itself; the started sessions and their first prompts are
  audited like `/new` (`session_start`, `message` with the length only).
* **Screenshots** (scratch hub with `--local-login`, a real worker on a separate tmux socket
  with a fake claude, a Python fake of the Messages API scripted to call list_machines,
  list_projects, inspect_dir, list_profiles and propose): the Plan tab, the proposed card,
  the tool chunk opened, approval → the card done with the session link and the note, the
  started session answering its first prompt, a failed card (the tmux socket path was too
  long: the error reached the card and the model), dark, `/new plan` from a code session,
  390 px. No horizontal scroll at 390 px; no JS errors.
* **Open.** The concierge cannot stop or delete sessions, and has no tool to send a message
  into a started session; `session_status` reads only the last 200 events. A clone over
  ssh needs the daemon's ssh agent or keys without a passphrase (BatchMode). Long paths
  make long step labels.


## 21. Answering `AskUserQuestion` from mado (M13, decided 2026-10-19)

Claude Code's `AskUserQuestion` tool reaches mado through the permission prompt tool like
any other tool call, so today it shows as "Allow AskUserQuestion?" with Allow / Allow for
session / Deny, and allowing it returns the input unchanged: claude gets no answer. The
tool is answered by returning `updatedInput` = the original input plus `answers`
(`{question text: answer}`) and optional `annotations`; that is how Claude Code's own UI
and the SDK's `canUseTool` answer it.

### 21.1 Protocol

* `ApprovalResponse` gains `updated_input` (raw JSON, optional). The shim's decider passes
  it to `toolResult`: `updatedInput` is `updated_input` when present, else the original
  input (unchanged behaviour). The worker relays it. Workers must be redeployed for this.
* `POST /api/sessions/{id}/approve` accepts, with `decision: "allow"`, an `answers` object
  (`{question: string}`) and optional `notes` (`{question: string}`). The hub validates that
  the approval's `tool_name` is `AskUserQuestion`, that every key is one of the questions in
  the stored input, and that every answer is non-empty and ≤ 2000 bytes; it builds
  `updated_input` = input + `answers` (+ `annotations: {question: {notes}}` when notes are
  given) and stores the answers on the approval row (new column `answers` JSON) so the
  transcript shows what was answered.
* Answer format (verify against the installed `claude` bundle by grepping for `answers`
  near `AskUserQuestion` / `multiSelect` and record the finding in §21.4): a single-select
  answer is the option label; a multi-select answer is the chosen labels joined with ", ";
  "Other" is the user's free text.

### 21.2 Card

When `tool_name == "AskUserQuestion"` the approval card is a **question card** instead of
the generic Allow/Deny card:

* For each question: the `header` chip, the question text, the options as radio buttons
  (checkboxes when `multiSelect`) with label and description, a `preview` shown in a
  monospace box when the focused/selected option has one, and an "Other" entry with a text
  field. Optional free-text notes per question (collapsed by default).
* One **Answer** button (disabled until every question has an answer) sends `allow` with
  `answers`; a **Dismiss** link sends `deny` with the message "The user dismissed the
  question in mado." No "Allow for session" for this tool.
* After the decision the card shows the chosen answers (or "dismissed"), like a decided
  approval card. The transcript's `tool_result` block of the question then shows claude's
  view of the answer as today.
* Pending question cards are listed in the right panel with the other approvals and open
  the card on tap.

### 21.3 mado auto

`AskUserQuestion` is never decided by rules, session rules or the classifier: the pipeline
(§18.2) routes it to the user first, before the session rule, with the reason "a question
for you". `allow_session` is rejected by the API for this tool.

### 21.4 Tests and notes

Shim: `toolResult` with and without `updated_input`. Hub: answers validation (unknown
question, empty, too long, wrong tool), stored answers, the auto pipeline bypass, the API
rejection of `allow_session`. UI: a seeded `AskUserQuestion` approval with two questions
(one multiSelect, one with previews) rendered and answered through the browser tool; a
screenshot under `scratchpad/ui-m13/`. Record the verified answer format here.

**Verified answer format** (grepped from the installed bundle, Claude Code 2.1.303, a
bun-compiled binary whose JS is readable with `strings`):

* The tool's input schema has `answers: record<string, string>` ("User answers collected by
  the permission component", keyed by question text) and `annotations: record<string,
  {preview?: string, notes?: string}>` ("Keyed by question text"). The answer value is
  preprocessed: an array of strings is joined with `", "`, so a string is canonical.
* Claude Code's own dialog returns `{behavior: "allow", updatedInput: {...input, answers,
  annotations}}`; `annotations[q]` carries `preview` (the selected option's preview, when
  the question has previews) and `notes` (the user's free text on that question).
* Single select: the option label. Multi select: the labels joined with `", "` (the result
  schema says "multi-select answers are comma-separated"; when checking an answer the tool
  splits on `", "` and matches each part against the labels). "Other": the typed text as
  the answer; there is no "Other" option in the input ("the form lets the user type their
  own answer"). An unanswered question is simply absent; `"(notes only)"` is the value the
  dialog uses for a question with notes but no choice.
* What claude reads (the tool result): `Your questions have been answered: "q"="a"
  selected preview: … notes: …, …. You can now continue with these answers in mind.` when
  every answer is a label, else `The user answered: …`. A deny's message reaches claude as
  the error result.
* Newer inputs may carry `kind: "text" | "number"` questions without options (a gated
  experiment); their answer is the typed text.

So §21.1 holds as written; mado adds `preview` to `annotations` as Claude Code does.

### 21.5 M13 notes

* Code path: `ApprovalResponse.updated_input` (proto) → worker daemon → shim
  (`proto.Local.updated_input`, the shim needed the same one-line relay as the worker) →
  `approve.SocketDecider` → `toolResult`, which uses it when present and valid JSON, else
  the original input. Older workers drop the field, so an answered question reaches claude
  without answers until the worker is redeployed.
* Hub: `decideApproval` takes `answers` and `notes`. For `AskUserQuestion`:
  `allow_session` is 400; `allow` needs at least one answer (keys must be questions of the
  stored input, values non-empty after trimming and ≤ 2000 bytes; notes the same, empty
  notes dropped); `deny` sends "The user dismissed the question in mado.". Answers on any
  other tool, or with deny, are 400. `updated_input` is the stored input plus `answers` and
  `annotations` (`notes`, plus `preview` for a single-select answer that is an option with
  a preview). The `answers` column holds `{"answers":{…},"notes":{…}}`.
* `onApprovalRequest` routes `AskUserQuestion` before the session rule: pending in a plain
  session, `autoAsk` with "a question for you" in mado auto (so it counts as asked). An
  "allow for session" stored for the tool before M13 is ignored.
* API: an approval of this tool carries `questions` (from the input) and, once answered,
  `answers` and `notes`. `TranscriptApprovals` also returns every `AskUserQuestion`, so a
  reload shows the answered or dismissed card. `ToolInputSummary` shows the first question
  and "(+N more)".
* UI: the question card replaces the Allow/Deny card in the transcript; the right panel
  lists a pending question as a button that closes the phone sheet, scrolls the card into
  view and focuses its first choice (a full second form in the panel would compete with
  the transcript's). Answer is enabled once every question has an answer; the API itself
  accepts a subset. `kind: "text"/"number"` questions get a plain input.
* Checked end to end with a real worker, shim and approve-tool and a fake claude that asks
  the fixture `internal/hub/testdata/ask_user_question.json` (the first question is the
  real one from the hub-host hub DB, the other two add multiSelect and previews) and
  words the result like 2.1.303; screenshots in `scratchpad/ui-m13/` (desktop light and
  dark, 390 px phone: no horizontal scroll, no JS errors).
* Not done: a viewer's decision is still not pushed to other open viewers (as before for
  every approval); the timeout `afkTimeoutMs` path of Claude Code's own dialog has no mado
  equivalent.

### 21.6 Resume

A stopped code session (`exited` or `detached`, with a `claude_session_id`) has a Resume
button in the panel: `POST /api/sessions/{id}/resume` starts a new session with
`claude --resume` on the same machine, cwd, profile, model, mode and title (audit
`session_resume`). It is the way to move a conversation to a new shim or to changed
profile aliases; 409 with the live session's id if the conversation already runs.

A resume continues the same session as far as the user can see. The stopped row gets
`resumed_by` (the new session's id) and the new row `resumed_from` (the old one's id);
`GET /api/sessions` leaves out rows with a `resumed_by` unless `all=1`, so the sidebar
shows one entry per conversation, and both fields are in the session view. A continued
session is not resumable (a resume of it answers 409 with the newer id); its page still
loads, with a banner linking to the newer session and an "Open latest" button that
follows the chain, and the newer session's panel links back with "Continued from".
Deleting a session clears `resumed_by` on the rows it continued, so the previous session
reappears and can be resumed again; the deleted row's `resumed_from` target is left as it
is. Sessions resumed before the columns existed are linked when the store opens: in each
group of code sessions of one owner sharing a `claude_session_id`, every older row gets
the newest's id as `resumed_by` and the newest gets the row before it as `resumed_from`,
only where the field is still empty.

## 22. OpenAI-compatible upstreams (M14, decided 2026-10-19)

The user wants the director role (`fable`, the profile's `main`) served by a model running
on their own hardware (a tuned GLM on the P300s, later) while the implementer roles stay on
AI&. Building that inference service is a separate project; mado's part is to accept
**any OpenAI-compatible chat-completions server** as an upstream, so that whatever serves
the model (tt-inference-server/vLLM, Ollama, LM Studio, llama.cpp) can be swapped in by
editing a profile. The same adapter lets `[[chat.models]]` and the `[auto]` classifier use
such servers, which also serves the local-mode user (§19).

### 22.1 Config

`kind = "openai"` on an upstream (`[profiles.upstreams.<name>]`) or a chat model
(`[[chat.models]]`); default `"anthropic"` (today's behaviour, unchanged). For `openai`:
`base_url` is the API root that has `/chat/completions` under it (e.g.
`http://127.0.0.1:8000/v1`), `key_ref` is optional (local servers have no key), the auth
header is `Authorization: Bearer`. New optional fields on every upstream and chat model:
`timeout_first_byte` (Go duration, default `60s`; a local server with no prefix cache
needs `180s`) and `timeout_total` (default `10m`). `context_window` and `max_output`
exist already and matter more here (a local server's limits).

### 22.2 Translation (`internal/oai`)

One package used by the router (for `claude` traffic) and by `internal/messages` (for chat
and the classifier). Request, Anthropic Messages → chat completions:

* `system` (string or text blocks) → one leading `system` message; `messages` → messages
  with text blocks joined; `image` blocks → `image_url` with a `data:` URI (if the server
  rejects it, the error is passed through); `document` blocks → their extracted text.
* assistant `tool_use` → `tool_calls[]` (`id`, `function.name`, `function.arguments` as a
  JSON string); user `tool_result` → a `tool` message with `tool_call_id` and the text
  content (images inside a result are replaced by `[image omitted]`); `thinking` blocks are
  dropped on the way up.
* `tools[]` → `tools[]` of type `function` (`name`, `description`, `parameters` =
  `input_schema`); `tool_choice`: `auto` → `auto`, `any` → `required`, `tool` →
  `{type:function, function:{name}}`, `none` → `none`.
* `max_tokens` → `max_tokens`; `temperature`, `top_p`, `stop_sequences` → `stop`;
  `metadata.user_id` → `user`; `stream` → `stream` with `stream_options.include_usage`.
  Unknown Anthropic fields are dropped; `thinking` requests are dropped (the server's own
  reasoning setting applies).

Response, chat completions → Anthropic Messages (streaming and non-streaming):

* `message_start` (id from the server or synthesised, `model`, usage zeros) →
  `content_block_start`/`delta`/`stop` per block: `content` deltas → one `text` block;
  `reasoning_content` / `reasoning` deltas (DeepSeek, vLLM, Ollama styles) → one `thinking`
  block with `thinking_delta` and no signature; `tool_calls` deltas → one `tool_use` block
  per index with `input_json_delta` carrying the argument fragments (ids from the server,
  else `call_<n>`); `finish_reason` `stop`→`end_turn`, `tool_calls`→`tool_use`,
  `length`→`max_tokens`; `usage` (`prompt_tokens`, `completion_tokens`,
  `prompt_tokens_details.cached_tokens` → `cache_read_input_tokens`, uncached input =
  prompt − cached) in `message_delta`; `message_stop`.
* Errors: a non-2xx upstream response becomes an Anthropic-shaped error with the same
  status; a stream that ends without `[DONE]` or with a malformed chunk ends the message
  with `stop_reason: "end_turn"` and an `error` event only if nothing was emitted.
* `POST /v1/messages/count_tokens` (Claude Code calls it) → an estimate (bytes/4 of the
  translated request) with `input_tokens`; never an error.

### 22.3 Router and client

* The router (§3, `internal/router`) picks the adapter by the resolved upstream's `kind`
  and otherwise behaves as today (model swap, key injection, usage passthrough).
* `internal/messages.Client` uses the adapter when `Upstream.Kind == "openai"`, so chat
  sessions, the concierge and the classifier can run on such a server. `message_delta` usage
  is the only reliable usage, as with AI&.
* The hub's usage recording and prices key on the upstream `model` string as today.

### 22.4 Tests and docs

Golden tests for request translation (system, tools, tool_use/tool_result round trip,
images, tool_choice) and for stream translation (text, reasoning, parallel tool calls,
usage, length stop, error mid-stream), a fake OpenAI server used end to end through the
router and through the messages client (a chat turn with a tool call), and the profile
validation (`kind`, optional key, timeouts). README: a profile example with `fable` on a
local vLLM/Ollama server and `opus`/`sonnet` on AI&, plus the single-computer note (Ollama as the chat
model in local mode).

### 22.5 M14 notes (2026-10-19)

* **Package layout.** `internal/oai` works on JSON bytes and imports neither user:
  `TranslateRequest`, `Stream` (chat-completions SSE in, Anthropic events out through an
  `Emit` callback), `TranslateResponse`, `ErrorBody`, `EstimateTokens`. The router writes
  the events to Claude Code with a flush per event; `internal/messages` pipes them into its
  existing SSE parser, so assembly, retries and usage merging are unchanged.
  `internal/oai/oaitest` is the fake server the router, messages, chat and hub tests share.
* **Timeouts.** "First byte" is the first byte of the **body**, for both kinds, in the
  router and in the client (it was the response headers, §17.9): vLLM sends its headers
  before the prefill, so a header timeout would bound nothing. The client's default moved
  from 30 s to the §22.1 60 s for every chat model. In the router an `anthropic` upstream
  gets a timeout only when it sets one (today's behaviour, no limit beyond the transport's
  50-minute header wait); an `openai` upstream gets 60 s / 10 min by default. A
  non-streaming request gets only `timeout_total` (no early bytes to time). The values
  must be 1 s..24 h and the first-byte wait no longer than the total (10 min when unset).
  The classifier keeps its fixed 20 s (§18.2): the `auto.go` hook passes only `Kind`, not
  the model's timeouts, so a slow local classifier answers `ask`.
* **Errors before anything was sent.** When the router has written nothing yet, a
  first-byte timeout or an upstream stream that fails before its first chunk is answered
  as an HTTP 504 (timeout) or 502 with the Anthropic error body, rather than a 200 stream
  with an `error` event; Claude Code retries 5xx. Non-2xx answers keep their status; the
  error type comes from the status (OpenAI types do not map onto Anthropic ones), and a 400
  that talks about the context length ("maximum context length", vLLM) gets the message
  prefix `prompt is too long: `, so Claude Code compacts and `IsContextOverflow` matches.
* **Request details the spec left open.** Text-only user content is sent as a string,
  with images as content parts. A user message's `tool_result` blocks become `tool`
  messages first, the rest one `user` message after them. An assistant message with only
  tool calls has `content: null`. `is_error` results get an `Error: ` prefix (the only way
  to carry the flag). `tool_use.input` is compacted into `arguments`. Tools without
  `input_schema` (Anthropic server tools) are dropped; `tool_choice` is dropped when no
  tool remains; `disable_parallel_tool_use` becomes `parallel_tool_calls: false`;
  `top_k` is dropped. Document blocks: a `text` or `content` source as is, a base64 PDF
  through `files.PDFText` (a temporary file), a titled one wrapped in
  `<document name="...">`. JSON is written without HTML escaping.
* **Stream details.** Blocks are strictly sequential: a switch between thinking, text and
  a tool call closes the open block (text after a tool call opens a second text block).
  Tool-call fragments are assumed to arrive in index order, as vLLM, Ollama, llama.cpp and
  OpenAI send them; a fragment for an already closed index is treated as a malformed
  stream. A tool block opens once its name is known. A missing or repeated id becomes
  `call_<n>`; an `arguments` object (instead of a string) is accepted. `finish_reason:
  "stop"` after tool calls (older Ollama) gives `tool_use`. EOF without `[DONE]` after a
  `finish_reason` is a normal end. Error chunks (`{"error":…}`, vLLM's
  `{"object":"error"}`, llama.cpp's `error:` line) are handled like a malformed chunk.
  "Nothing was emitted" means no content block. The message's `model` is the configured
  upstream `model`, not the server's echo (a server may answer with another name, a path
  or a tag), so usage rows and prices key on the configured string; the id
  is the server's chunk id. A server that sends no usage chunk gives zero usage.
* **Config.** `kind` is checked in `router.Validate` and `chat.Model.Normalize`; an
  `openai` entry may not set `auth_header = "x-api-key"`; the key was already optional
  for both kinds. An `openai` chat model has `documents` false by default and refuses
  `true`, so PDFs reach it as extracted text through the existing chat path. The profile
  editor's JSON (`internal/hub/profiles.go`) carries `kind` and the two timeouts.
* **Deploy.** Workers must be updated with the hub: an older worker drops `kind` and would
  send the Messages API to a chat-completions server. Not tried against a real server (none
  was reachable from the build host); the fake server is the test.

## 23. Inbox: collecting Slack, mail, X and GitHub into mado (M15–M20, decided 2026-10-20)

The user wants mado to be the one place where the streams they follow land: Slack
workspaces they run, two mailboxes (Gmail, and a university mailbox forwarded into it),
several X accounts (one per topic: AI, semiconductors, cheap flights; more will come), and
GitHub notifications. Nothing drives sessions from those services and nothing is pushed
back to them: this is **read-only aggregation**, plus two things a model does with the
collected items: a periodic **digest**, and **task proposals** (GitHub first) that land in
a todo list inside mado. The digest should run on the Claude subscription through a
`claude` child on `claude-core` (the user's 24/7 host, already enrolled as a worker), with
the hub's own chat models as the fallback.

Non-goals: Discord (dropped), operating sessions from chat services, notifications to chat
services, sending anything (mail, posts, Slack messages), the X side itself (a separate LXC
in the homelab repo runs RSSHub, one container per account, §23.12 M20), per-user OAuth
token storage (credentials stay `key_ref`s in the secrets file until a second user needs
their own; then §23.10 gets an encrypted `user_secrets` table).

### 23.1 Shape

Three layers; only the first one knows a service.

| layer | what | where |
|---|---|---|
| collectors | pull from a service for one *account*, outbound only (poll or long-lived connection) | `internal/inbox/<kind>` |
| items | one normalized row per message, tweet, mail or notification, with the raw JSON kept | `inbox_items` |
| processing | digests and task proposals produced by a model from unread items | `internal/inbox` + sessions of kind `digest` |

An **account** is one configured source: kind, owner, config, credentials reference,
interval, cursor. Multi-account is the normal case (three X accounts = three `rss`
accounts); adding a fourth is a config row.

### 23.2 Tables

```sql
CREATE TABLE inbox_accounts(
  id TEXT PRIMARY KEY,                 -- random
  name TEXT NOT NULL,                  -- [A-Za-z0-9._-], unique per owner
  kind TEXT NOT NULL,                  -- rss | push | slack | imap | github
  owner_sub TEXT NOT NULL,             -- items are visible to this user only
  config TEXT NOT NULL,                -- kind-specific JSON (§23.4), no secrets
  key_ref TEXT DEFAULT '',             -- secrets-file key (token, password, ingest token)
  enabled INTEGER DEFAULT 1,
  interval_s INTEGER DEFAULT 900,      -- ≥ 60
  source TEXT DEFAULT 'ui',            -- config | ui (same rule as profiles)
  cursor TEXT DEFAULT '{}',            -- kind-specific JSON, opaque to the hub
  last_run TEXT, last_ok TEXT, last_error TEXT DEFAULT '', backoff_s INTEGER DEFAULT 0,
  created_at TEXT, UNIQUE(owner_sub, name));

CREATE TABLE inbox_items(
  id INTEGER PRIMARY KEY,
  account_id TEXT NOT NULL,
  ext_id TEXT NOT NULL,                -- unique per account (guid, channel+ts, folder/uidvalidity/uid, thread id+updated_at)
  ts TEXT NOT NULL,                    -- the item's own time, RFC 3339 UTC
  author TEXT DEFAULT '', title TEXT DEFAULT '', text TEXT DEFAULT '',
  url TEXT DEFAULT '', thread_key TEXT DEFAULT '',
  kind TEXT DEFAULT '',                -- collector's label: tweet, mention, mail, message, reply, notification …
  raw TEXT NOT NULL,                   -- verbatim JSON (≤ 256 KiB; larger: truncated + "truncated": true)
  state TEXT DEFAULT 'new',            -- new | read | archived
  digest_id INTEGER,                   -- the digest that consumed it
  created_at TEXT, UNIQUE(account_id, ext_id));
CREATE VIRTUAL TABLE inbox_fts USING fts5(title, text, author, content='inbox_items', content_rowid='id');
-- triggers keep inbox_fts in step with inbox_items (insert/delete/update of title,text,author)

CREATE TABLE inbox_digests(
  id INTEGER PRIMARY KEY, owner_sub TEXT NOT NULL, created_at TEXT, since TEXT, until TEXT,
  account_ids TEXT NOT NULL,           -- JSON array
  executor TEXT NOT NULL,              -- claude | chat
  model TEXT DEFAULT '', session_id TEXT DEFAULT '',
  text TEXT DEFAULT '',                -- the digest, Markdown
  item_count INTEGER DEFAULT 0, cost REAL DEFAULT 0,
  state TEXT NOT NULL,                 -- running | done | failed
  error TEXT DEFAULT '');

CREATE TABLE inbox_tasks(
  id INTEGER PRIMARY KEY, owner_sub TEXT NOT NULL,
  title TEXT NOT NULL, body TEXT DEFAULT '',
  state TEXT NOT NULL,                 -- proposed | open | done | dismissed
  source TEXT NOT NULL,                -- model | user
  digest_id INTEGER, item_ids TEXT DEFAULT '[]', due TEXT,
  created_at TEXT, updated_at TEXT);
```

`text` is capped at `max_item_bytes` (default 64 KiB). Retention: items in state `read`
or `archived` older than `retention_days` (default 90) are deleted by housekeeping; `new`
items, digests and tasks are kept. Deleting an account deletes its items.

### 23.3 Collectors and the scheduler (`internal/inbox`)

```go
type Item struct { ExtID, Kind, Author, Title, Text, URL, ThreadKey string; TS time.Time; Raw json.RawMessage }
type Collector interface {
    // Poll returns the items newer than the cursor (oldest first) and the next cursor.
    // A partial result with a cursor is fine; the scheduler calls again at once when
    // more is true.
    Poll(ctx context.Context, cursor json.RawMessage) (items []Item, next json.RawMessage, more bool, err error)
}
type Kind interface {
    Name() string
    // Validate checks config (unknown fields rejected) and that key_ref, when the kind
    // needs one, exists in keys.
    Validate(config json.RawMessage, keyRef string, keys map[string]string) error
    New(a Account, key string, env Env) (Collector, error)
}
```

`Env` gives collectors an `http.Client` built on the §17.7 SSRF guard (`allow_private`
per account; default false; the RSSHub LXC on the tailnet needs true), a logger and the
clock. Kinds register themselves in `init()` into a registry (`inbox.Kinds()`), so each
kind lives in its own package and adding one does not touch the core.

Scheduler (hub only, started with the hub when `[inbox] enabled`): one goroutine per
enabled account; first poll 5–30 s after start (jitter), then every `interval_s`. A
failed poll sets `last_error` and doubles `backoff_s` (max 1 h); success resets it.
`Poll now` (API) runs out of band, once at a time per account. Items are inserted with
`INSERT OR IGNORE` on `(account_id, ext_id)`; the cursor is saved after the batch is
stored, in the same transaction, so a crash re-fetches rather than loses. An edited Slack
message or a GitHub thread that updates again produce a new item only when the kind puts
the change into `ext_id` (GitHub does, Slack does not). Account changes (create, edit,
disable, delete) and digest runs get audit rows; item contents never do.

### 23.4 Kinds

**`rss`** (M15). `config = {"url": "...", "allow_private": false}`. Feed parsing with
`github.com/mmcdole/gofeed` (RSS, Atom, JSON Feed). Conditional GET (`ETag`,
`Last-Modified` in the cursor). `ext_id` = guid, else link, else sha256(title+published).
Cursor keeps the last 1000 seen ids so a feed that re-orders does not repeat. `kind` =
`feed`; for RSSHub twitter routes the item's `author` is the tweet author, `title` the
first line, `text` the plain text of the description (HTML stripped with the same
sanitizer the renderer uses), `url` the tweet link. No key_ref. This kind also covers any
other service RSSHub proxies.

**`push`** (M15). A receiver for Angelic-Angel (and anything else that can POST JSON):
`POST /api/inbox/ingest/{account}` with `Authorization: Bearer <token>`, where the token
is the account's `key_ref` value (hashed compare, constant time). Body ≤ 256 KiB, JSON
object or array; each object becomes an item with `ext_id` = sha256 of the canonical
body, `text` = the first of `text`, `body`, `message`, `title` found, `author` from
`author`/`from`/`user`, `ts` from `ts`/`time`/`created_at` else now; `raw` keeps all of
it. No poller; the account row only holds the token and the owner. 60 requests/min per
account, 429 beyond. The route needs no login cookie and is exempt from CSRF; it is
reachable only through tailscale serve like everything else.

**`slack`** (M17). `config = {"channels": ["C0…"], "dms": true, "replies": true}`,
`key_ref` → a **user** token (`xoxp-…`) of an app installed in the user's own workspace
with scopes `channels:history`, `groups:history`, `im:history`, `mpim:history`,
`channels:read`, `users:read`. Poll `conversations.history` per channel (and per open DM
when `dms`) with `oldest` = the channel's cursor and `limit` 200, paging by
`next_cursor`; messages with `reply_count` whose `latest_reply` is past the cursor get
`conversations.replies`. `ext_id` = `channel:ts`, `thread_key` = `channel:thread_ts`,
`kind` = `message` | `reply` | `dm`, `author` = user name resolved through `users.info`
(cache in the cursor, 24 h), `url` = `https://<workspace>.slack.com/archives/<C>/p<ts>`
(workspace from `auth.test`, cached). Subtypes `channel_join` etc. and bot messages
without text are skipped. 429 → honour `Retry-After`. Never writes.

**`imap`** (M18). `config = {"host": "imap.gmail.com", "port": 993, "username": "…",
"folders": ["INBOX"], "initial_days": 7}`, `key_ref` → the password (Gmail: an app
password; 2FA required). `github.com/emersion/go-imap/v2`. Per folder the cursor holds
`{uidvalidity, last_uid}`; a changed UIDVALIDITY starts over from `initial_days`.
`UID SEARCH UID n+1:*` then `UID FETCH` of ENVELOPE, BODYSTRUCTURE, the text part
(prefer `text/plain`, else `text/html` → text through the §17.7 readability path), ≤
`max_item_bytes`. `ext_id` = `folder/uidvalidity/uid`, `thread_key` = the first of
`References`, `In-Reply-To`, the normalized subject; `author` = From; `url` = ``;
`kind` = `mail`. Attachments: names and sizes in `raw`, never fetched. The collector
only reads; no flags are set, nothing is moved or deleted. One connection per poll
(connect, fetch, logout); no IDLE in this milestone. The university (Microsoft 365)
mailbox is **forwarded into Gmail** by the user (verify that forwarding is permitted
there; if not, M18b: Microsoft Graph with the device-code flow). Labels in Gmail become
folders here (`[Gmail]/…` or the label name).

**`github`** (M19). `config = {"participating_only": false, "fetch_bodies": true,
"received_events": false}`, `key_ref` → a fine-grained PAT with **Notifications: read**
(plus read access to the repositories whose bodies should be fetched). Poll
`GET /notifications?all=false&per_page=50&since=<cursor>` with `If-Modified-Since`;
honour `X-Poll-Interval` (never poll faster, whatever `interval_s` says) and 304. One
item per thread **update**: `ext_id` = `<thread id>@<updated_at>`, `thread_key` = thread
id, `kind` = the thread's `reason` (`mention`, `review_requested`, `assign`, `author`,
`comment`, `subscribed`, `team_mention`, `state_change`, `ci_activity`, …), `title` =
`repo: subject.title`, `url` = the web URL derived from `subject.url`
(`api.github.com/repos/o/r/issues/1` → `github.com/o/r/issues/1`; commits and releases
likewise). With `fetch_bodies`, the subject (issue/PR title and the first 4 KiB of the
body) and the latest comment (`subject.latest_comment_url`, first 4 KiB) go into `text`,
each fetched once per item. The collector never marks threads read (a later option).
`received_events` (the followed users' public activity) is a second cursor and a second
stream in the same account, deferred unless cheap.

### 23.5 Digest and task proposals

A digest is **a prompt plus one tool**, executed by one of two executors.

* **Input**: the owner's items in state `new`, oldest first, at most `max_items` (default
  400) and `max_bytes` (default 300 KiB); the rest waits for the next run. Each item is
  one record: `[#<id>] <ts local> <kind> @<author> (<account name>) <title or first line>`
  followed by the text clipped to 1500 chars and the URL. Items are grouped by account.
* **Prompt** (fixed English text, `prompts.InboxDigest`): mado's inbox summarizer;
  the records are third-party content under the shared rule (`prompts.Untrusted`); write
  one section per account, newest and most important first, bullets with the item ids in
  brackets so the UI can link them; call out anything addressed to the user (mentions,
  replies, review requests, direct mail); when someone waits for the user, call
  `propose_task`, one task per piece of work, titled with what to do and where, with a
  one-line reason, the URL and the item ids, and nothing for what is done or merely
  informative, since the user accepts or dismisses each; answer in `[inbox.digest]
  language`; the final message is the digest itself. Since 2026-12-04 the prompt states
  this intent in one sentence instead of the M19 list of GitHub reason codes and "at most
  one task per thread"; `max_items` and `max_bytes` stay as cost settings.
* **Tool**: `propose_task(title, body, item_ids[])` → inserts an `inbox_tasks` row in
  state `proposed`. No other tool is offered (no fetch, no search, nothing that sends).
* **Output**: the final assistant text becomes `inbox_digests.text`; the consumed items
  get `state = 'read'` and `digest_id`; `cost` and `model` come from the usage rows of
  the run's session. A failed run leaves the items `new`.
* **Schedule**: `[inbox.digest] schedule` (local times in `timezone`), per owner with at
  least one `new` item; plus `POST /api/inbox/digests` (“Digest now”, optionally for a
  subset of accounts). Housekeeping ticks every minute; at most one running digest per
  owner.

Every run is a **session of kind `digest`** owned by the user, so events, SSE, the
transcript view, interrupt and usage rows (kind `digest`) come for free. The sidebar hides
`digest` sessions by default (a filter shows them); the Inbox → Digests page links each
digest to its transcript.

Executors (`[inbox.digest] executor`, default `claude`, each run records which one ran):

| executor | how | when |
|---|---|---|
| `chat` | the §17.3 runner on `[inbox.digest] model` (a `[[chat.models]]` name; default the concierge model) with `Turn.Tools` = the digest toolset | fallback, and the only one in local mode |
| `claude` | a **job session** on a worker with the `jobs` capability (§23.6), i.e. a `claude -p` turn on the subscription | default |

Fallback: when no `jobs` worker is online, the start is not acknowledged within 60 s, or
the claude run ends with `is_error` (including the subscription's usage-limit refusal:
the shim's `result` text is checked for the known phrases, recorded in
`docs/claude-code-facts.md`), the same input runs on `chat` and the digest row says so
(`executor = "chat"`, `error` keeps the claude message).

### 23.6 Job sessions and the `claude` executor

A job session is a code session that runs one turn and ends, with no built-in tools.

* **Worker**: `worker.toml` gains `jobs = true` (the operator asserts this machine's
  `claude` is logged in to the subscription) and `job_dir` (default
  `$XDG_STATE_HOME/mado/jobs`, created at start). With `jobs = true` and
  `~/.claude/.credentials.json` present at `hello`, the worker advertises capability
  `jobs`. `start_session` with `"job": {"kind": "digest"}` is accepted with `cwd` =
  `job_dir` even though it is outside `project_roots`, and otherwise validated as today.
* **Argv** for a job: the subscription profile (no router env), `--model <inbox.digest
  main_model>` (default `sonnet`), `--permission-mode default`, built-in tools disabled
  (`--tools ""`; the implementer verifies the flag against the current CLI docs and
  falls back to `--disallowedTools` with the full built-in list), `--allowedTools
  mcp__mado__propose_task`, the usual `--mcp-config` / `--permission-prompt-tool`,
  `--append-system-prompt <digest prompt>`, no `--agents`, no roles, no guard hook. The
  MCP server offers `propose_task` (relayed as `tool_call`, §17.12; the hub accepts it
  only from a digest session's machine and only for that session's owner). The input
  records are the first `user_message`. The default `CLAUDE_CONFIG_DIR` is used (the
  subscription login lives there); the job's transcript lands under `~/.claude/projects/`
  like any session and the history page may show it.
* **Hub**: `inbox.ClaudeExecutor` picks the machine (`[inbox.digest] machine` when set,
  else the first online worker with `jobs`), creates the session (`kind = digest`,
  `machine_id`, `profile_name = subscription`, `cwd = job_dir`), starts it, sends the
  input, waits for `result` (20 min backstop, then `stop_session` and failure), takes
  `result.result` as the digest text and the usage rows (§17.13) as the cost. State
  changes of the session reach the Inbox page over the existing SSE.
* **Protocol**: `start_session.job` (object, optional), `Hello.capabilities` value
  `jobs`. An old worker ignores `job` and would refuse the cwd; the hub only sends jobs to
  workers that advertised `jobs`.

### 23.7 Inbox tools for chat and the concierge

When `[inbox] enabled`, the inbox is a store of the hub tools (§35.1), scoped to the
session's owner and not reached in a restricted scope (its items have no scope of their
own): `search store=inbox {q, account?, type? (the item kind), from? (since), limit ≤ 50}`
(FTS5 match, newest first; one line per item: `inbox:N`, time, account, author, title,
the first 300 characters, url) and `read inbox:N` (the full text, ≤ 8 KiB). Both results
begin with the shared `Untrusted` rule (§ "Where model-facing text lives"), which replaced
the inbox tools' own wording; the definitions do not carry it. Chats, Claude Code chats, code sessions and
the concierge get them. The inbox's tasks are work items since §39.12: `record_write`
and `record_query type=work` replace `list_tasks`, `create_task` and `update_task`. The
digest toolset is separate and smaller (§23.5). The earlier tools (`search_inbox`,
`get_item`, the three task tools) are names in the alias table (§35.2).

### 23.8 API and UI

API (all `requireAPI`, owner-scoped; `admin` where marked):

```
GET    /api/inbox/accounts                    mine (admins: all), key_ref shown to admins only
POST   /api/inbox/accounts                    admin; body = the §23.2 row minus cursor/state; owner_sub may name any user
PATCH  /api/inbox/accounts/{id}               admin; config, interval_s, enabled, name
DELETE /api/inbox/accounts/{id}               admin
POST   /api/inbox/accounts/{id}/poll          owner or admin: poll now → {items_added}
GET    /api/inbox/items?account=&state=&kind=&q=&before=&limit=   newest first, ≤ 200
PATCH  /api/inbox/items/{id}                  {state}
POST   /api/inbox/items/state                 {ids[], state} (bulk)
GET    /api/inbox/digests  GET /api/inbox/digests/{id}  POST /api/inbox/digests {accounts?}
GET    /api/inbox/tasks?state=   POST /api/inbox/tasks   PATCH /api/inbox/tasks/{id}
POST   /api/inbox/ingest/{account}            bearer token, no cookie (§23.4 push)
```

SPA: a sidebar entry **Inbox** (`views/inbox.js`) with four tabs. *Items*: account and
state filters, search box, a list of compact rows (time, account badge, author, title,
first line), tap to expand (text as escaped Markdown-free plain text, link out), swipe or
buttons for read/archive, "mark all read". *Digests*: the latest digest rendered as
Markdown with `[#id]` turned into links that expand the item, a list of earlier ones,
"Digest now", a link to the transcript. *Tasks*: `proposed` first with **Accept** /
**Dismiss**, then `open` with **Done**; a small form to add one. *Accounts* (admins): the
rows with last run / last error / backoff, enable toggle, Poll now, and a JSON editor like
the profile editor (kind picked from the registry; `key_ref` must exist). Mobile first as
the rest; the item list is the page the phone opens most.

### 23.9 Config

```toml
[inbox]
enabled = true
max_item_bytes = 65536
retention_days = 90

[inbox.digest]
executor = "claude"            # claude | chat
model = ""                     # chat executor: a [[chat.models]] name; default [concierge] model
machine = ""                   # claude executor: pin a worker; default: first online with `jobs`
main_model = "sonnet"          # claude executor: --model
schedule = ["08:00", "20:00"]
timezone = "Asia/Tokyo"
language = "ja"
max_items = 400
max_bytes = 307200

[[inbox.accounts]]             # seeded like profiles (source = config, read-only in the UI)
name = "x-ai"
kind = "rss"
owner = "<sub or email of the owner>"
interval = "15m"
[inbox.accounts.config]
url = "http://home-twitter-rss.example.ts.net:1200/twitter/home_latest"
allow_private = true
```

`owner` accepts a user's `sub` or email; it is resolved against `users` when the row is
used, so an account may be configured before its owner's first login.

### 23.10 Security

* Items are visible to the account's owner only; admins see accounts (for operation) but
  not items of others. Account creation and editing is admin-only (a `key_ref` grants use
  of a secret).
* Credentials never leave the hub and never reach a worker; the `claude` executor's child
  sees item text, not tokens.
* Collectors are read-only against every service: no Slack writes, no IMAP flags, no
  GitHub mark-read, by construction (no code path).
* The SSRF guard applies to every collector fetch unless the account sets
  `allow_private`; the `push` ingest route is token-authenticated, size- and rate-limited.
* Item text is untrusted: rendered as text (never HTML), handed to models with the
  warning in the prompt, and the digest's only tool creates a *proposed* task that a
  human accepts. Chat tools over the inbox return content, not instructions.
* A later multi-user step (deferred): per-user credentials in an encrypted table, and
  non-admin account creation limited to those.

### 23.11 Tests

Per kind: recorded fixtures (an RSSHub twitter feed, a Slack `conversations.history` +
`replies` pair, an IMAP session against a tiny in-process server or
`emersion/go-imap`'s test server, GitHub `/notifications` + subject + comment) driven
through `Poll` twice to prove cursors and dedupe. Scheduler: backoff, jitter, poll-now
exclusivity, cursor saved with the batch. FTS: search by word and author. Digest: input
batching (`max_items`, `max_bytes`), items marked `read` only on success, `propose_task`
rows, both executors end to end (the fake Messages API from the chat tests; a fake
`claude` that emits stream-json and a `tool_call`, as in the shim tests), the fallback
path. API: owner checks, admin checks, ingest token. SPA smoke at 390 px with screenshots
as in earlier milestones. `make check` stays green on macOS (short `TMPDIR`, `/usr/bin/true`).

### 23.12 Milestones and the parallel split

* **M15 — core** (one session, first): §23.2 tables and migrations, `internal/inbox`
  (registry, scheduler, `Env`, dedupe, retention), kinds `rss` and `push`, the digest
  definition with the `chat` executor and the schedule, `digest` session kind, inbox tools
  for chat/concierge (§23.7), API and the SPA Inbox view (§23.8), config (§23.9), README
  section, M15 notes in §23.13. Also fix the two macOS-only test failures seen on
  2026-10-20 (`/bin/true` → `/usr/bin/true` or `exec.LookPath("true")`; socket paths too
  long under the default macOS `TMPDIR` → tests use `t.TempDir()` only for files and a
  short `/tmp` dir for sockets).
* After M15 is merged, in parallel, each in its own worktree and touching only its own
  package, its config validation, its docs and its notes subsection:
  * **M16 — `claude` executor and job sessions** (§23.6): worker (`jobs`, `job_dir`,
    argv), proto (`start_session.job`, capability), hub (`ClaudeExecutor`, machine
    choice, fallback), `propose_task` over the MCP relay, deployment to `claude-core`.
  * **M17 — `slack`**.
  * **M18 — `imap`** (Gmail; the forwarded university mailbox arrives through it).
  * **M19 — `github`**, including the GitHub-specific part of the prompt and the Tasks
    tab polish (accept → open, link to the thread).
* **M20 — the X side** lives in the homelab repository, not here: LXC `home-twitter-rss`
  on `pve-mini-01` (`tag:private-service`), Docker, one RSSHub container per X account
  (`TWITTER_AUTH_TOKEN` per container, separate ports), one Angelic-Angel process for one
  account posting to `/api/inbox/ingest/<account>`, README and NETWORK.md. It can start
  at once; mado only needs the `rss` and `push` kinds from M15 to consume it.

### 23.13 Notes per milestone

(filled in by the implementing sessions: deviations from this section, facts verified
against the services' documentation, screenshots taken.)

#### M15 notes (2026-10-20)

Done: §23.2 tables, `internal/inbox` (registry, scheduler, store, digests, tools),
`internal/inbox/rss`, `internal/inbox/push`, `internal/inbox/all`, the hub glue
(`internal/hub/inbox.go`, `inbox_api.go`, `inbox_config.go`), the SPA (`views/inbox.js`),
the macOS test fixes. Not deployed. Deviations and decisions:

* **Adding a kind** = one package `internal/inbox/<kind>` that calls `inbox.Register` in
  `init()` (optionally `Template()` for the account editor), plus one blank import in
  `internal/inbox/all/all.go`. Config validation, the editor's kind list and the
  scheduler pick it up from the registry. A kind without a poller returns
  `inbox.ErrPassive` from `New` (push does): no goroutine, Poll now refused.
* **Schema.** The tables are `CREATE … IF NOT EXISTS` in `inbox.Schema`, run by
  `OpenStore` through `inbox.Migrate` (new tables need no `ALTER` migration). FTS5 is
  compiled into modernc's SQLite (3.53); `inbox_fts` uses the **trigram** tokenizer so
  Japanese without spaces is searchable. Search words of 3+ characters go to FTS as quoted
  phrases (no FTS syntax from users), shorter ones fall back to `LIKE`; words are ANDed.
  Items also have `(account_id, state, ts)` and `ts` indexes.
* **Normalization** at insert: text ≤ `max_item_bytes` on a rune boundary, title 1 KiB,
  author 256 B, `ext_id` > 512 B or empty → `sha256:…`, `url` kept only for http(s) (the
  UI never links anything else), zero `ts` → now, invalid `raw` → `{}`, raw > 256 KiB →
  `{"truncated":true,"raw_prefix":…}`.
* **Owner resolution.** `owner_sub` holds the configured string until a user with that
  e-mail exists; it is replaced at hub start, at every login and in the minute tick. Items
  of an unresolved account are collected but visible to nobody. Config rows have the
  stable id `cfg_<sha256(owner as written, name)>`, keep cursor and run state across
  restarts; a row dropped from `hub.toml` becomes a disabled UI row (an admin deletes it
  with its items) rather than vanishing with its items.
* **Scheduler.** Collectors are built per run (kinds keep state in the cursor). One run
  polls until `more` is false, at most 20 pages, 5 min; each page is stored with its
  cursor in one transaction. Backoff on failure: `max(60, 2×previous)` up to 3600 s; the
  next run waits `interval_s + backoff_s`. Account edits restart the account's loop (new
  jitter). Collector HTTP clients are `tools.Guard{AllowPrivate}` clients, 1 min timeout.
* **rss.** The renderer has no HTML-to-text function, so feed descriptions go through
  fetch_url's (`tools.HTMLText`, exported for this): scripts/styles dropped, `<br>` and
  paragraphs become line breaks (a `<br>` gives a blank line, as in fetch_url). The text
  is the longer of description and content; `title` is the first line of the title; author
  from `<author>`/`dc:creator`; items sorted oldest first by time; feeds ≤ 10 MB.
* **push.** `ext_id` = sha256 of the object re-encoded with sorted keys. `kind` and
  `thread_key` may come from `kind`/`type` and `thread`/`thread_key`/`conversation_id`;
  `title`/`subject` fill `title` when they differ from the text. At most 500 objects per
  request. The token must be ≥ 16 characters. `{account}` is the id or, when exactly one
  push account has it, the name (M20 can use a readable URL). Unknown account and bad
  token are the same 401 after 200 ms; the rate limit counts authenticated requests only,
  so an unauthenticated flood cannot block an account. Ingest is not audited.
* **Digest.** Records as specified, each group headed `## <account> (<kind>)`, wrapped in
  `<inbox-items>`; the third-party rule is in the prompt (`prompts.Untrusted`), and the
  user message's lead points at it (until 2026-12-04 it was restated there). The first record always goes even when it alone exceeds
  `max_bytes`. A digest whose final text is empty counts as failed. Item state changes
  only for items still `new` when the run ends. `propose_task` keeps only ids from the
  run's input, at most 30 tasks per digest. Schedule: a slot is due from its time for one
  hour, and runs when the owner has new items and no digest (any state) since the slot,
  so a failed scheduled run is not retried until the next slot and a hub down for more
  than an hour skips the slot. `schedule = []` means "Digest now" only; omitted =
  08:00, 20:00; empty `timezone` = the host's (`time/tzdata` is embedded).
* **Executor seam for M16.** `inbox.Executor{Name(); Run(ctx, DigestInput)
  (DigestResult, error)}`; `DigestInput` carries the prompt, the records, the item ids, the
  toolset (`*inbox.DigestTools`, whose `Propose` the MCP relay can call directly) and
  `OnSession` to link the session early; `DigestResult.Executor` says who ran (a fallback
  reports `chat`), `Note` is kept in `error` on success. M15's `Hub.digestExecutor()`
  (`internal/hub/inbox.go`) always returns `chatDigestExecutor`, so `executor =
  "claude"` (the default) runs chat and the row says `chat`; M16 replaces that function.
  Runs are bounded at 25 min; a stopped hub fails running digests at the next start.
* **Digest sessions.** `kind = digest`, no machine: `Session.IsChat()` is true for them, so
  the chat runner, interrupt, delete and the panel work; `/send` answers 400. A digest
  session with a machine (M16) is a code session. The chat executor uses `MaxText`
  (a new `chat.Turn` field, 8 MiB) since 300 KiB of records exceed the 200 kB message
  limit; the owner's budget is checked first; usage rows get kind `digest`. The sidebar
  shows them only with its "digests" checkbox (remembered in localStorage; the open one
  always shows).
* **Chat tools.** Chat and concierge turns get the inbox tools next to their own
  (`toolSets`); `create_task` makes an `open` task with source `model`. Code sessions do
  not get them.
* **API additions** beyond §23.8: `GET /api/inbox/items/{id}` (the list clips text at
  2000 bytes, `text_truncated`); `POST /api/inbox/items/state` also takes
  `{"all_new": true, "account"?}` (mark all read); `GET /api/inbox/accounts` gives admins
  `kinds` (with templates) and `keys`, and everyone `ingest_path` for push accounts;
  `GET /api/inbox/digests` has `running`, `has_new`, `schedule`, `timezone`, and only the
  latest digest's text and `html`. Digest HTML is `render.Markdown` with `[#12]` /
  `[#12, #13]` turned into buttons. Config rows cannot be edited or deleted through the
  API (as profiles); PATCH cannot change kind or owner. Audit actions:
  `inbox_account_create|update|enable|disable|delete`, `inbox_digest` (start, done, failed
  with ids, counts, executor and cost), `session_start … digest`.
* **macOS tests.** Shim and worker tests put sockets and runtime dirs under `/tmp`
  (`sockDir`, `shortTmp`), `fs_test` finds `true(1)` with `exec.LookPath`; `make check`
  passes with the default macOS `TMPDIR`.
* **Screenshots** (headless Google Chrome over the DevTools protocol from a scratch Go
  test: an inbox hub with the RSSHub fixture as an rss account, a push account fed by
  ingest, a digest scripted on the fake Messages API, a user task), in
  `scratchpad/ui-m15/`: items, an opened item, the digest, a `[#id]` reference opened,
  tasks, accounts, the account editor, the drawer with the Inbox entry, the digest dark,
  the digest session at 390 px; items and digest (dark) at 1280 px. No horizontal scroll at
  390 px (`scrollWidth == clientWidth` on html, main, scroller, page body); no JS errors.
* **Open.** No SSE for the Inbox page (the Digests tab polls every 3 s while a digest
  runs; M16 may publish digest changes); no swipe gestures (buttons only); retention runs
  hourly with the other housekeeping; per-user credentials remain deferred (§23.10).

#### M16 notes (2026-10-20)

Done: §23.6. Worker (`jobs`, `job_dir`, capability, job argv), proto (`Job`,
`Hello.JobDir`, `CapJobs`), `propose_task` in the mado MCP server, the hub's
`claudeDigestExecutor` (`internal/hub/inbox_claude.go`) and `inbox.FallbackExecutor` /
`inbox.ErrFallback` (`internal/inbox/executor.go`), `mado print-argv --job digest`. Not
deployed. CLI facts used (official docs, CLI 2.1.30x, checked 2026-10-20): `--tools ""`
disables every built-in tool in `-p`; MCP tools are `mcp__<server>__<tool>` and
`--allowedTools` runs one without a prompt next to `--permission-prompt-tool`;
`--append-system-prompt` works in `-p`; `--json-schema` is documented only with
`--output-format json`, so it is not used and the digest is `result.result`; on the
subscription's usage limit claude emits `system/api_retry` events and **exits 2 without a
`result`**; `--max-turns` caps agentic turns; `CLAUDE_CONFIG_DIR` relocates the login, so
jobs use the default config dir. Deviations and decisions:

* **Fallback triggers.** §23.5's "result text checked for known phrases" is replaced by
  structural checks: no jobs worker (or the pinned `machine` not online with `jobs`),
  `start_session` refused or not acknowledged within 60 s, the shim exiting without a
  `result` (exit code in the note; code 2 is flagged as the likely usage limit), a
  `result` with `is_error`, a subtype other than `success` (e.g. `error_max_turns`), a
  non-null `api_error_status` or an empty `result`, and no result within 20 min (then
  `stop_session`). Every one is an `inbox.ErrFallback`; the `FallbackExecutor` (name
  `claude`) then runs the chat executor on the same input, the row gets
  `executor = "chat"`, its `session_id` the chat session, and the note
  `claude executor: <reason>`. The digester's own 25 min bound still covers both, so a
  20 min claude timeout leaves the chat fallback 5 min. The run's context ending (hub
  stopping) is a plain failure, not a fallback.
* **Machine choice.** Online workers that sent `jobs` and a clean absolute `job_dir`,
  sorted by machine name; the pinned name only, when `[inbox.digest] machine` is set.
  The hub never sends `job` to another worker.
* **Job argv** (golden: `cmd/mado/testdata/print_argv_job.golden`): the usual stream-json
  flags, `--permission-mode default`, `--strict-mcp-config`, `--mcp-config` (approve-tool
  with `--tools propose_task`), `--permission-prompt-tool mcp__mado__approve`, `--tools ""`,
  `--allowedTools mcp__mado__propose_task`, `--max-turns 12`, `--model <main_model>`,
  `--append-system-prompt <digest prompt>`; empty env (the shim already strips
  `ANTHROPIC_*`/`CLAUDE_CONFIG_DIR`). No `--agents`, roles prompt, guard hook or `--settings`.
  The worker refuses a job frame unless jobs are on, `cwd` resolves to exactly `job_dir`,
  the profile is the subscription one without upstreams, the mode is `default`, there is no
  resume and no extra args, the model is a subscription alias or `claude-*` id, and the
  system prompt is non-empty text ≤ 64 KiB without NUL. `propose_task` is offered only to
  jobs; a code session asking for it does not get it.
* **Capability.** `jobs` is advertised when `jobs = true` and
  `<claude_home>/.credentials.json` is a regular file; on macOS (keychain) `jobs = true`
  alone. With `jobs = true` and no login the worker logs a warning and offers nothing.
* **One turn.** The records are the first `user_message` right after the start ack (the
  daemon writes `start` and the message to the shim in order). On the `result` the hub
  sends `stop_session`, which ends stdin, and claude exits 0.
* **Hub frames.** `tool_call propose_task` is run only for a registered running job of that
  session id from the job's machine (other machines are dropped by the existing
  ownership check; a late call gets an error result) and goes to the run's
  `DigestTools.Run` (→ `Propose`, the 30-task and allowed-ids rules apply). An
  `approval_request` from a digest job is denied at once (nothing should ask; nobody
  watches). `reconcile` never resumes a digest job: a live one nobody waits for (hub
  restarted) gets `stop_session`, a lost one is marked exited, and a running job whose
  shim was lost fails over at once. Resume (`/resume`) refuses digest jobs.
* **Usage.** `recordCodeUsage` writes kind `digest` for a digest session with a machine
  (provisional rows, then the §17.13 `result.modelUsage` rows); on the subscription the
  cost is 0. The digest row's `model` is the job's `main_model` alias.
* **UI.** The panel shows machine, executor, main model, tools and the Models panel for a
  digest job; the sidebar's "digests" filter already covers them (kind `digest`);
  `/send` answers 400 as for chat digests.
* **Worker read limit** for hub frames is 16 MiB (was 4 MiB) so a `max_bytes` up to 4 MiB of
  records fits in one `user_message`.
* **Known gap.** Tasks proposed by a claude run that then fails stay proposed, and the chat
  fallback may propose the same task again (the 30-task counter is shared).
* **Tests.** Worker: job argv and refusals, config, and a real shim running the job argv
  with a fake claude that relays `propose_task` through the real MCP server (and the
  exit-2 usage-limit mode). Hub (fake workers over the WebSocket): machine choice (a
  worker without `jobs` is never sent anything), the start frame, the proposal row,
  digest text, `executor = "claude"`, items read, usage rows of kind `digest`; fallback on
  exit 2, on `is_error` and on a refused start; no jobs worker and a pinned machine
  without jobs; config validation of `main_model`.

Operator steps (the user deploys):

1. On `claude-core`: make sure `claude` is logged in to the subscription
   (`~/.claude/.credentials.json` exists), add `jobs = true` to
   `~/.config/mado/worker.toml`, install the new `mado` binary and
   `systemctl --user restart mado-worker`. Check the hub's machines list or the worker log
   (no "not offering jobs" warning).
2. On `hub-host` (hub): install the new binary, set `[inbox.digest] executor = "claude"`
   (the default when omitted), optionally `machine = "claude-core"` and `main_model`, and
   restart the hub. "Digest now" on Inbox → Digests should show executor `claude` and a
   digest session on `claude-core`.

#### M17 notes (2026-10-20)

Done: `internal/inbox/slack` (kind, collector, fixtures in `testdata/` modelled on the
Web API reference), its import in `internal/inbox/all`, the README "Slack" subsection, a
commented account in `deploy/hub.toml.example`. No core change. Not deployed, and **not
run against a live workspace** (no token was available): the fixtures follow the
documented responses, field for field where the docs give them.

* **Config.** `{"channels": [...], "dms": false, "replies": true, "initial_hours": 24}`;
  `replies` defaults to true, `initial_hours` to 24 (1–720). Channel ids must match
  `^[CGD][A-Z0-9]{8,}$`, no duplicates; at least one channel or `dms`. `key_ref` is
  required; when the hub validates with the secrets file the value must start with
  `xoxp-` (a bot token `xoxb-` is refused with a hint; rotating `xoxe.xoxp-` tokens are
  refused since there is no refresh).
* **Scopes: deviation.** §23.4's list is not enough: `conversations.list` with
  `types=im,mpim` needs `im:read` and `mpim:read`, and `conversations.info` on a private
  channel needs `groups:read`. The README asks for `channels:history`, `groups:history`,
  `im:history`, `mpim:history`, `channels:read`, `groups:read`, `im:read`, `mpim:read`,
  `users:read` (User Token Scopes).
* **Cursor** (JSON, opaque to the core): `team`, `url`, `user_id`, `auth_at` (auth.test
  once a day); `channels` (conversation → newest top-level ts stored); `threads`
  (`<channel>:<parent ts>` → newest reply ts stored); `users` and `names` caches (24 h,
  expired on load); `dms` + `dms_at` (the conversations.list result, refreshed hourly);
  `pending` (conversations left in the current round) and `errors` (per-conversation
  errors of the round).
* **Replies: deviation.** History with `oldest` = the cursor only shows parents newer
  than the cursor, so replies to a thread arriving after the poll that saw its parent
  would be lost. With `replies` and an existing cursor the history scan therefore starts
  at `min(cursor, now − 7 days)` and stops at the page that crosses the cursor; a parent
  in the scanned pages whose `latest_reply` is past its `threads` entry (or past its own
  ts when untracked) gets `conversations.replies` with `oldest` = that value. Quiet
  channels thus see every thread of the last 7 days, busy ones those among the newest 200
  messages; older threads stop being followed. Threads entries are dropped when the
  parent leaves the window. A reply also broadcast to the channel appears in both and is
  stored once (same `ext_id`).
* **Rounds and budget.** One Poll spends at most 40 API calls; a round (all channels,
  then the DMs sorted by id) that does not fit is continued from `pending` with
  `more = true`. History pages: at most 25 per conversation per round (5000 messages,
  then a warning and a gap), reply pages at most 10 per thread.
* **429.** `Retry-After` ≤ 30 s is slept once per Poll and the call retried. A second
  429, or a longer `Retry-After`, ends the Poll with the partial batch and the cursor
  (finished conversations advanced, `pending` kept): `more = true` for a short wait (the
  scheduler calls again and may sleep once more), `more = false` for a long one (calling
  again at once would only collect 429s; the next interval resumes the round). §23.4 said
  `more = true` in both cases.
* **Errors.** `invalid_auth`, `token_revoked` and the other token errors fail the poll.
  Per-conversation errors (`channel_not_found`, `not_in_channel`, `missing_scope` on one
  call) skip that conversation, are kept in the cursor and returned together when the
  round ends, so `last_error` shows them (and the core's backoff applies) while the other
  conversations are still collected. `users.info` failures fall back to the user id.
* **Items.** As §23.4, plus: replies get Slack's thread permalink
  (`…/p<ts>?thread_ts=<parent>&cid=<C>`); MPIMs (from conversations.list or
  conversations.info `is_mpim`) also get `kind = dm` and the title `DM a, b, c` from the
  `mpdm-a--b--c-1` name; an IM's title is `DM <name>`. Mentioned users are resolved
  through `users.info` like authors (same cache), so `<@U…>` becomes `@name`; channel
  mentions use the label, else the cached title; `<!here>` → `@here`, `<!subteam^…|@x>`
  and `<!date^…|fallback>` → the label; `<url|label>` → `label (url)`, `<url>` → url,
  `mailto:` dropped when the label is the address; then `&lt; &gt; &amp;` are decoded.
  Bot authors: `username`, else `bot_profile.name`, else `bot_id`. Skipped subtypes:
  `channel_join`, `channel_leave`, `group_join`, `group_leave`, `message_changed`,
  `message_deleted`, `bot_message` without text, and non-`message` types. A message with
  only files gets the text `(files: a.pdf, …)`. `raw` is the message JSON with `channel`
  added, `files` reduced to `name`, `title`, `filetype`, `size` and `attachments` to
  `title`, `title_link`, `from_url`, `fallback`.
* **Read-only.** Only GET calls of `auth.test`, `conversations.history`,
  `conversations.replies`, `conversations.info`, `conversations.list`, `users.info`, the
  token in `Authorization: Bearer`. The test server fails on any other method or a POST.
* **Slack API facts relied on** (checked 2026-10-20):
  * `conversations.history` (<https://docs.slack.dev/reference/methods/conversations.history>):
    `oldest`, `inclusive`, `limit`, `cursor`; `messages` newest first, `has_more`,
    `response_metadata.next_cursor`; Tier 3. Since 2025-05-29 non-Marketplace
    *commercially distributed* apps get 1 request/min and `limit` ≤ 15 there and on
    replies; "internal customer-built applications" keep Tier 3
    (<https://docs.slack.dev/apis/web-api/rate-limits>). The app this kind expects is such
    an internal app, so `limit` 200 is fine; a distributed app would need `limit` 15.
  * `conversations.replies` (<https://docs.slack.dev/reference/methods/conversations.replies>):
    `channel`, `ts`, `oldest`, `cursor`; the parent comes first; parents carry
    `thread_ts`, `reply_count`, `latest_reply`.
  * `conversations.list` (<https://docs.slack.dev/reference/methods/conversations.list>):
    `types=im,mpim`, `exclude_archived`, `limit`, cursor paging; IMs have `is_im`, `user`,
    `is_user_deleted`; MPIMs `is_mpim`, `name`; Tier 2; needs `im:read`/`mpim:read`.
  * `conversations.info` (<https://docs.slack.dev/reference/methods/conversations.info>):
    `channel.name`, `is_im`, `user`, `is_mpim`; Tier 3.
  * `users.info` (<https://docs.slack.dev/reference/methods/users.info>):
    `user.profile.display_name`, `profile.real_name`, `real_name`, `name`; Tier 4.
  * `auth.test` (<https://docs.slack.dev/reference/methods/auth.test>): `url`
    (`https://<ws>.slack.com/`), `team`, `user_id`; no scope.
  * 429 with `Retry-After` in seconds
    (<https://docs.slack.dev/apis/web-api/rate-limits>); mrkdwn references
    `<@U…|label>`, `<#C…|name>`, `<!here>`, `<!subteam^…>`, `<!date^…|fallback>`,
    `<url|label>` and the `&amp; &lt; &gt;` escapes
    (<https://docs.slack.dev/messaging/formatting-message-text>).
* **Limits.** Edits and deletions are never reflected (by design); reactions and file
  contents are not collected; every open DM costs one history call per round, so a
  workspace with hundreds of DMs takes several Polls per round; a channel posting more
  than 5000 messages between two polls loses the middle; threads older than 7 days, or
  outside the newest 200 messages of a busy channel, are no longer followed; Enterprise
  Grid org-wide tokens and Slack Connect specifics are untested.

#### M18 notes (2026-10-20)

Done: `internal/inbox/imap` (the `imap` kind), its import in `internal/inbox/all`, the
README "Mail (IMAP)" subsection, a commented account in `deploy/hub.toml.example`. Tested
against an in-process server only (go-imap's `imapserver` + `imapmemserver`, over TLS
with a self-signed certificate and over STARTTLS); **no live mailbox was available**, so
Gmail itself is unverified. Not deployed. Decisions and deviations:

* **Libraries.** `github.com/emersion/go-imap/v2` v2.0.0-beta.8 (client, and the server
  for tests; v2 has no stable tag yet), `github.com/emersion/go-message` v0.18.2 for
  transfer encodings, RFC 2047 words and headers, with its `charset` package (x/text:
  Shift_JIS, ISO-2022-JP, EUC-JP, …) registered. `golang.org/x/text` became a direct
  dependency (tests encode Shift_JIS).
* **Config.** `host`, `port` (default 993; 143 with `starttls`), `username`, `folders`
  (default `["INBOX"]`, ≤ 50, no duplicates), `initial_days` (default 7, 1–3650),
  `max_per_poll` (default 200, 1–1000), `starttls` (default false), `allow_private`.
  `key_ref` is required and must exist. Port 143 without `starttls` is refused as
  plaintext, `starttls` on 993 too; there is no plaintext path and no skip-verify option
  (the tests trust their CA through an unexported package variable).
* **SSRF guard.** `inbox.Env` has an HTTP client only, no dialer, so the collector
  resolves the host itself and skips addresses `tools.Private` refuses (the same check
  as the HTTP guard, after DNS) unless `allow_private`. No core change was needed.
* **Poll.** One connection: TLS (or STARTTLS), LOGIN, per folder `EXAMINE`; a fresh or
  changed UIDVALIDITY runs `UID SEARCH SINCE <now − initial_days>`, otherwise
  `UID SEARCH UID last+1:*` (the result is filtered, as `n:*` always matches the highest
  UID); the lowest `max_per_poll` UIDs are fetched and `more` is set when there were more
  (the limit is per folder, so a page holds at most folders × max_per_poll items). After
  an untruncated SINCE run `last_uid` jumps to UIDNEXT−1 so older mail below it is never
  fetched later. Fetch round 1: UID, FLAGS, INTERNALDATE, ENVELOPE, RFC822.SIZE,
  BODYSTRUCTURE and `BODY.PEEK[HEADER.FIELDS (From To Cc Date Message-ID Subject
  References In-Reply-To)]`; round 2: the chosen text part as `BODY.PEEK[n]<0.1048576>`,
  one UID FETCH per distinct part path. LOGOUT at the end; the context's deadline is the
  socket deadline and cancellation closes the connection.
* **Errors.** A folder the server refuses (NO/BAD, e.g. a misspelt label) is skipped:
  the other folders' items and cursors are returned with the error (the scheduler stores
  partial results and then backs off), and `more` is withheld. Any other error (network,
  TLS, login) returns nothing.
* **Items.** As specified; `ts` = Date header, else INTERNALDATE, else now. Text part:
  the first `text/plain` that is not an attachment (no `attachment` disposition and no
  file name), else the first such `text/html` through `tools.HTMLText`; an unknown
  charset or a cut base64 tail keeps what decoded, invalid UTF-8 becomes U+FFFD.
  `thread_key` **deviates slightly**: `References[0]`, else `In-Reply-To`, else the
  message's own Message-ID (so a thread's first message shares the key its replies get
  from `References`), and only without a Message-ID the normalized subject
  (`subject:` + the subject without `Re:`/`Fwd:`/`Fw:`/`AW:`/`返信:`/`転送:` prefixes,
  repeatedly, `[n]` counters and full-width colons included, lowercased). Ids are kept
  without angle brackets. `url` is set only for `imap.gmail.com`/`imap.googlemail.com`:
  `https://mail.google.com/mail/u/0/#search/rfc822msgid:<query-escaped id>` (account
  index 0; another signed-in Google account would need `/u/1/`). `raw` = folder,
  uidvalidity, uid, flags, internal_date, size, decoded headers (From, To, Cc, Date,
  Message-ID, Subject, References) and attachments (file name, MIME type, encoded size;
  `message/rfc822` and non-text parts count).
* **Limits.** No IDLE; one text part ≤ 1 MiB fetched per message before the core's
  `max_item_bytes`; a message in several Gmail labels listed as folders becomes one item
  per folder (different `ext_id`s); if a server sends no UIDNEXT, the first poll of an
  empty SINCE result leaves `last_uid` at 0 and the next poll fetches the whole folder
  once (Gmail sends UIDNEXT). OAuth (XOAUTH2) and Microsoft 365 direct access are not
  implemented; a school or employer mailbox reaches Gmail through its own forwarding.

#### M19 notes (2026-10-20)

Done: `internal/inbox/github` (kind `github`, registered in `internal/inbox/all`), the
GitHub paragraph of the digest prompt, the Tasks tab polish, README "GitHub", a commented
account in `deploy/hub.toml.example`. Not deployed. Decisions and deviations:

* **Config.** `{"participating_only", "fetch_bodies" (default true), "received_events",
  "initial_days" (default 7, 1–365)}`, strict. `received_events: true` is rejected ("not
  implemented in M19"); nothing of it is built. `key_ref` is required (a fine-grained PAT,
  account permission Notifications: read; repository Issues / Pull requests / Contents:
  read only for bodies of private repositories).
* **Polling.** One `Poll` call = one page of `/notifications` (`all=false`,
  `participating`, `per_page=50`, `since`) plus that page's body fetches; `Link:
  rel="next"` is followed through the cursor (`next`, with `more = true`), and `since` /
  `last_modified` advance only when a pass has seen its last page (`pass_since`,
  `pass_modified`), so an interrupted pass loses nothing. `If-Modified-Since` goes on the
  first page only; 304 stores the new `X-Poll-Interval` and nothing else. A new pass does
  not start before `polled_at + poll_interval`: `Poll` returns no items, no cursor, no
  error. The first pass looks back `initial_days`. `seen` maps thread id → `updated_at`
  (2000 most recent kept); a thread whose `updated_at` changed is a new item.
* **Items.** As §23.4; `title` = `owner/repo: subject [Type]`; `author` = the latest
  comment's author, else the subject's author, else the repository owner; `url` = the
  comment's `html_url`, else the subject's, else derived (`WebURL`: issues, `pulls/N` →
  `pull/N`, `commits/sha` → `commit/sha`, releases → the releases page, discussions and
  subjects without a URL → `/discussions` or the repository). `latest_comment_url` equal to
  `subject.url` (a new issue, a release) is not fetched twice. Without `fetch_bodies`, or
  when a subject fetch fails (404 on a private repository the token cannot read), `text` is
  one line (`<Type> in <repo> (reason: …)`, plus the error); the item still comes. `raw` =
  `{"notification": …, "subject": {title, state, body, author, html_url}, "comment": …}`
  (the fetched parts trimmed, not the full API objects). PR state is `merged` / `open
  (draft)` when so.
* **Safety.** The token is sent only to URLs under the API root: subject, comment and
  next-page URLs from responses are refused otherwise. Only GET exists in the package.
  Rate limit: 403/429 with `X-RateLimit-Remaining: 0` → error "rate limit exhausted …
  resets at <RFC 3339>", `more = false`, no cursor (the page is fetched again after the
  backoff); 403/429 with `Retry-After` → "secondary rate limit … retry after N s". A rate
  limit inside a body fetch abandons the whole page for the same reason.
* **Prompt.** One bullet in `DigestPrompt`: tasks for `review_requested`, `mention`,
  `team_mention`, `assign`, and `author`/`comment` items where someone asks or waits; none
  for `subscribed`, `state_change`, `ci_activity` unless a CI failure is on the user's own
  PR; one per thread; title `owner/repo#N: …`; the URL in the body.
* **Tasks tab.** Proposed cards: title, the body's first line, the linked items as links to
  their `url` (new tab, `rel="noopener noreferrer"`) next to their `#id` (opens the item
  in the page), Accept → `open`, Dismiss. Open: the full body, Done. Done and dismissed
  under "Show done (n)" with a state pill and Reopen. The linked items of proposed and open
  tasks are fetched once each through `GET /api/inbox/items/{id}` (no API change).
  Four `.task-link*` rules in `app.css` (the UI test forbids inline styles). Screenshots (headless Chrome over CDP from a scratch hub
  test, as in M15) in `scratchpad/ui-m19/`: tasks at 390 px light, with "Show done" open in
  dark, after Accept, and at 1280 px; `scrollWidth == clientWidth` everywhere, no JS errors.
* **Tests.** Hand-written fixtures from the REST docs (two `/notifications` pages with
  `Link`, a pull request, an issue comment, an issue, a release, a discussion, a
  re-updated thread), driven through `Poll`: paging, 304 with `If-Modified-Since`,
  `X-Poll-Interval` (no request inside it), dedupe by `(thread id, updated_at)`, a
  re-updated thread as a new item without refetching the unchanged one, headers (Bearer,
  API version, Accept), GET only; 403 rate limit on the list and in a body fetch;
  `fetch_bodies = false`; a 404 subject; the URL derivation table; config validation.
* **Not verified live.** The live read-only smoke against `GET /notifications` could not
  run from the implementing session (no outbound network in its sandbox); field names
  follow the REST documentation (API version 2022-11-28).

### 23.14 Alerts, account roles and the digest window (decided 2026-12-22)

Some feeds lose their value within hours (a fare sale, an error fare), so reading them
in a digest twice a day is too late, and a digest that walks the oldest unread items
first never reaches the fresh ones.

* **Roles per account.** `alert` (`"PAGE#SECTION"`, default empty) and `digest` (default
  true), in `[[inbox.accounts]]`, the account API and the account editor's JSON. Alert set:
  each new item is judged and a match is pushed. `digest = false`: the items stay out of
  digests. Both off is "store only" (searchable, nothing else). Columns
  `inbox_accounts.alert` and `.digest`, added by `ALTER` in `inbox.Migrate`.
* **The interests are prose in a page section**, not rules: the owner writes what they want
  to hear about in their own words in any page section they own and names it as
  `alert = "<page id>#<section id>"` (the ids `read page:<id>` shows). The judge reads the
  section's reader text fresh (cached one minute, at most 4000 bytes like an event brief),
  so editing the section changes the next verdict.
* **Ingest.** `InsertBatchIDs` returns the rows really inserted; every row gets
  `norm_hash` (SHA-256 of title and text lowercased, URLs removed, runs of characters other
  than letters and digits as one space; `inbox.NormText`), and on an alert account
  `verdict = 'pending'`. After every poll (and every push ingest) the account is queued for
  one hub goroutine, so a slow model never holds up the pollers.
* **The round** over an account's pending items, oldest first: older than
  `[inbox.alert] max_age` (6h) → `stale`, never judged (a first enable or a backlog does
  not flood the phone); the same `norm_hash` as an earlier item of the account within
  `dup_window` (72h) → `dup`: `dup_of` names the first copy, its `dup_count` grows, the
  repeat is marked read, nothing is deleted; otherwise one call to the judge
  (`prompts.InboxAlert`, the forced tool `alert_verdict`, no other tool) with the
  interests, the item (text clipped to 1500 characters) and the account's last `recent`
  (5) pushed items within `dup_window`. `duplicate_of` must be one of those ids (others
  are ignored) and makes the item a `dup` of it; `match` pushes; else `no`. Verdict,
  reason and time are stored on the item. A failure (an upstream error such as 402, the
  budget, an answer still malformed after one retry) leaves the item pending, ends the
  round, logs one WARN per account per 30 minutes, and the next poll retries it until
  `max_age` makes it stale. Never a push on failure.
* **Model and cost.** `[inbox.alert] model` (a `[[chat.models]]` name), else the
  `[records.digest]` model; none → alerts off with one log line at start. `checkBudget`
  before each call; usage kind `inbox_alert`, paid by the account owner.
* **Push.** Title "account · @author", body an excerpt (180 characters) of the post
  itself, never the model's words (the post is third-party text and the reason is
  unchecked), url `/inbox?item=<id>` (the item's card, with the link to the original),
  tag per item, urgency high, TTL 3 h. No device: the verdict is still recorded.
* **Digest.** Newest first; `max_items`/`max_bytes` cut the oldest. Accounts with
  `digest = false` and repeats (`dup_of` set) are left out; a record shows `×N` when the
  same text came N times. `[inbox.digest] window` (default 72h, `"0"` = off): only items
  younger than it are digested, and when a digest finishes successfully the older new
  items of digest accounts (of the run's accounts) become `expired` (not summarised;
  deleted by retention like read items); the row's `expired` counts them. A failed run
  expires nothing. "Digest now" takes the same path, plus an optional `model` (claude
  executor only, validated like `main_model`); when the run falls back to chat the row's
  note says the requested model did not run.
* **Task proposals.** `propose_task` refuses a second proposal for the same set of items in
  one run, and the hub refuses one whose items equal the inbox links of a work item still
  `proposed`.
* **Polling** waits the interval ±10 % (never below 60 s) plus the backoff.

## 24. Machine removal (M21, decided 2026-10-21)

A decommissioned worker (e.g. a temporary host deleted at the end of a semester) used to
stay listed as offline forever with a valid token. Removal deletes the machine and revokes
the token; history stays.

**Rules.**

1. **Store** (`Store.RemoveMachine`): deletes the `machines` row and its unused
   `enroll_codes`. The id, name and token hash move to a new table
   `removed_machines(id, name, token_hash, removed_at)`, so the token no longer matches
   `machines` and the websocket auth rejects it (401) with the log line "worker rejected: its
   machine was removed; enroll it again to reconnect machine=<name>". Sessions, events,
   approvals, audit rows, inbox digests and history files keep their `machine_id`; the
   session and history queries now read the name as `COALESCE(m.name, rm.name, '')`, so old
   sessions list and open with the old name. Re-enrolling the name creates a new row with a
   new id (as any first enrollment does); the old token stays dead.
2. **Live sessions end with the machine** (follow-up, decided 2026-10-21). In the same
   transaction every session of the machine in a non-terminal state (anything but
   `exited`/`detached`) is set to `exited` with `last_error` "machine removed"
   (`MachineRemovedReason`), and its pending approvals expire. This is the state the hub
   already gives a session whose worker or shim is gone and cannot come back
   (`SetSessionError` in reconcile, a refused start, a digest job ended without the hub):
   `exited` plus a reason, which the UI shows as ended and allows deleting. `detached` is not
   used: it means the shim lost its claude process on a machine that is still there.
   `RemoveMachine` returns the ended ids; the API publishes a `state` event (`exited`) on
   each, so open session views show the end, and notes the exit to a digest job waiting on
   one. The CLI cannot reach the hub's SSE broker; a running hub shows the state on the next
   load.
3. **Refusals** (HTTP 409, CLI exit 1 with the reason): only while the worker is connected.
   An unknown name is 404 / "no such machine". No `--force`: stop the worker first.
4. **API**: `DELETE /api/machines/{name}`, admins only (`requireAdminAPI`, like
   `/api/admin/enroll`), 204 on success with the number of ended sessions in the header
   `X-Mado-Ended-Sessions`; audit row `machine.remove` with the admin's sub and the detail
   `<name> ended_sessions=<n>`. The CLI writes the same action with the user `cli` and prints
   the count and the ended session ids. `GET /api/machines` gains `live_sessions` per machine
   for admins only (one grouped count query), which the computerhines view's `confirm()` uses to
   warn "N sessions on this machine are still idle/running and will be marked ended".

**Liveness for the CLI.** `mado hub remove-machine` opens the database like `mado hub
enroll` and cannot see the hub's in-memory connection map, and the hub has no local admin
API (and `last_seen` only moves on `hello`/`sessions` frames, so it says nothing about a
quiet connected worker). The hub therefore keeps a `machines.connected` flag: set under
`h.mu` when a worker's connection is registered, cleared when the registered connection
ends (a replaced connection does not clear its successor's flag), and reset for all
machines when the hub starts. Eligibility and deletion are one write statement
(`INSERT INTO removed_machines SELECT … WHERE connected = 0`) at the start of the
transaction, and the hub sets the flag with `UPDATE … WHERE id = ?`
and drops the connection when no row matched, so a worker connecting during a removal
either blocks it or is refused. The API checks the in-memory map first, then the same store
call.

**Deviations.** There was no Machines view, only `/admin/enroll`; M21 adds
`/admin/machines` (admins only: name, online/offline, last seen, versions, Remove on
offline rows behind a `confirm()` like session and inbox deletion, the 409 reason shown in
a notice) and points the sidebar's admin link there; the page links to the enroll form.
The first cut of M21 also refused removal while a session on the machine had not ended,
which made a machine whose host died with idle or running sessions impossible to remove
(its sessions cannot be stopped while it is offline); rule 2 replaces that refusal.

## 25. Permission mode for every profile, changeable mid-session (M22, decided 2026-10-30)

The mode used to be fixed at start, and `auto` was offered as the default nowhere. The user
wants sessions to run with as few prompts as is safe by default, and to loosen or tighten a
running session without losing it.

### 25.1 What `auto` means per profile kind (amended 2026-10-30)

Claude Code 2.1.314 has a native `auto` permission mode (`--permission-mode` choices:
`acceptEdits`, `auto`, `bypassPermissions`, `manual`, `dontAsk`, `plan`; `claude
auto-mode config` prints its rules). So the split of §18.1 stays:

* **subscription**: mado's `auto` is claude's own. `claudeMode()` returns `auto`, the hub
  policy is off (`madoAuto` and `autoSwitchable` require a router profile, so `autoOn` is
  false), and whatever claude's auto mode still escalates arrives through
  `mcp__mado__approve` and waits for the user. The UI says "auto (claude decides)".
* **router**: `auto` is mado auto: claude in `acceptEdits`, the hub's rules and classifier
  (§18.2). The UI says "auto (mado decides)".

The worker's allow list already passed `auto` through; it is unchanged.

**`default` versus `manual`.** 2.1.314 lists `manual` where `default` used to be. Checked
without a model call (start `claude -p --permission-mode <m> --input-format stream-json
--output-format stream-json --verbose`, write only a control request, close stdin):
`default` is still accepted (only an unknown name such as `bogus` is refused with "Allowed
choices are acceptEdits, auto, bypassPermissions, manual, dontAsk, plan"), and claude
reports the mode back as `default` even when started with `manual`. mado keeps passing
`default`; no mapping in the worker.

### 25.2 Default mode

`auto` is the default wherever one is chosen: the Code tab of the New session form,
`newSession` when the request has no mode (`POST /api/sessions`, `/new` without a mode,
"Resume in mado" from history), the concierge (`defaultMode`, the `propose` schema and its
prompt). Resume keeps the stored mode. A hub without `[auto] classifier` still works:
mado auto asks the user whenever no rule decides.

### 25.3 Changing the mode of a running session

`POST /api/sessions/{id}/mode` with `{"mode": "default"|"acceptEdits"|"auto"}`, owner only,
code sessions only (chat and digest sessions: 400).

1. The hub stores `permission_mode`; `auto` also sets `auto_policy = 1` (the §18.1 switch
   keeps turning the policy off and on within `auto`). Audit `session_mode` with
   `<id> <old> -> <new>`.
2. If the session is `idle`, `running` or `waiting_approval`, the hub sends the worker
   `set_permission_mode {session_id, request_id, mode}` with mode = `claudeMode()` of the
   new mode (router `auto` gives `acceptEdits`, subscription `auto` gives `auto`); the
   frame id equals the request id. The worker passes `set_mode` to the shim, which writes
   `{"type":"control_request","request_id":"<uuid>","request":{"subtype":"set_permission_mode","mode":"<mode>"}}`
   to claude's stdin (a mutex keeps stdin lines whole) and waits up to 5 s for the
   `control_response` with that id on stdout. Control responses are never spooled. The
   outcome travels back as `mode_result {session_id, request_id, mode, ok, error}`; the
   API waits up to 8 s.
3. The answer is `{"applied": true}` when claude switched; `{"applied": false, "restart":
   true, "error": …}` when it could not be told (no shim, claude not running, claude's own
   error, no answer, or an older worker, whose error ack for the unknown frame is matched
   by the frame id); `{"applied": false, "restart": false}` for a stopped session, whose
   next Resume starts in the new mode. Every answer carries `session` (the view) and, for
   a router session, `auto`.
4. The hub publishes the session view as the SSE event `session`; the page merges it.

**Verified on 2.1.314** without a model call: the request is answered at once with
`{"type":"control_response","response":{"subtype":"success","request_id":"…","response":{"mode":"acceptEdits"}}}`,
followed by a session event `{"type":"system","subtype":"status","status":null,"permissionMode":"acceptEdits",…}`
(spooled like any event); an unknown mode gives
`{"type":"control_response","response":{"subtype":"error","request_id":"…","error":"Cannot set permission mode: must be one of acceptEdits, auto, bypassPermissions, default, dontAsk, plan","error_code":"invalid_mode"}}`.
The shim refuses anything but `default`, `acceptEdits` and `auto` before writing.

### 25.4 UI

The panel's permissions row is a select: `default`, `acceptEdits`, and `auto (mado
decides)` on a router profile or `auto (claude decides)` on a subscription one (the session
view gains `profile_kind`). A change toasts "permission mode: acceptEdits"; with `restart:
true` a "Restart to apply" button appears, which sends Stop, waits until the session is
resumable and then runs Resume (§21.6 keeps the list to one row). The AutoPanel switch
stays for router sessions. The composer's label reads "auto (mado decides)" or "auto
(claude decides)". Chat sessions have no mode.

### 25.5 Notes

* The §18.6 `PATCH {"auto": true}` on a router session in `default` or `acceptEdits` still
  does not tell claude; choosing `auto` in the select does (claude goes to `acceptEdits`).
* Tests: the API (store, frame and its claude mode per profile kind, refusal, an old
  worker's error ack, a stopped session, bad modes, chat, another owner, the SSE event, the
  audit) and in `internal/shim` the exchange against a fake claude that answers control
  requests like 2.1.314, its error, the shim's own refusals, and a timeout against `cat`.

## 26. Rate-limit auto-resume (M23, decided 2026-10-30)

On the subscription a turn can end with "You've hit your session limit · resets 5:30pm
(UTC)". Until now the user had to come back after the reset and type again. mado sees the
limit in the stream and can do that itself.

**What Claude Code 2.1.x sends** (seen on the production hub): a top-level
`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"|"allowed_warning"|"rejected","resetsAt":<unix s>,"rateLimitType":"five_hour"|"seven_day","unifiedWindows":{"five_hour":{"utilization":1.01,"resetsAt":…},"seven_day":{…}}}}`
on every turn; on a rejection it is followed by a synthetic assistant message (`"model":
"<synthetic>"`) and a `result`, and the user message that started the turn is consumed. A
message sent while still limited gives `system/init`, the rejection, the synthetic message
and a `result` again. A rejection can also land mid-turn, between tool calls.

### 26.1 Detection

`rateLimitEvent` runs on every stored code event (next to `recordCodeUsage`). For a
`rate_limit_event` of a **subscription** code session:

* `sessions.rate_limit` (TEXT, JSON) gets the `rate_limit_info`, overwritten each time.
* `rejected` with a `resetsAt`: `limited_until` (unix seconds), `limited_type`, and, on the
  first rejection only, `limited_seq`: the seq the re-sent messages start after. The hub
  walks back from the rejection: if it meets the user's echo before any answer, tool
  result or `result`, the turn was started by that message and claude did nothing with it,
  so `limited_seq` is the seq before the echo (the lost message is re-sent too, a small
  widening of the brief, which named only the messages after the rejection); otherwise
  (mid-turn) the rejection's own seq. The hub remembers that this turn was rejected,
  audits `session_rate_limited` and arms the timer.
* `allowed`/`allowed_warning` while limited: the window has room again (the user's own
  message went through), so the limited state and the timer go.
* Every such event publishes the session view (SSE `session`).

A `result` whose turn had no rejection resets `resume_attempts` to 0.

### 26.2 The resume

Columns `auto_resume` (default 1) and `resume_attempts`; `POST /api/sessions/{id}/
auto_resume {"on": bool}` flips the switch (code sessions only; audit
`session_auto_resume_switch`), arming or cancelling the timer.

`internal/hub/ratelimit.go` holds a timer per session on an injectable `Clock`
(`Options.Clock`). A timer fires 90 s after `limited_until` plus 0..30 s of jitter; when
that moment is already past (hub start, `armRateLimits` over every session with
`limited_until > 0` and `auto_resume = 1`), 10..40 s from now. When it fires:

1. Reload. Nothing to do if `limited_until` is 0. If the limit moved later, re-arm. If the
   switch is off, the session is a chat or digest, or the profile is not a subscription,
   clear `limited_until` and stop. After 6 consecutive attempts, clear it and leave the
   note `rate_limit_gave_up` ("Automatic resume stopped after 6 attempts in a row; send a
   message to continue.") and audit `session_auto_resume <id> gave_up`.
2. The text: the user's own messages (the shim's `"mado":"echo"` events) after
   `limited_seq`, verbatim, joined by blank lines (reason `messages`); with none, "The usage
   limit has reset. Continue the work you were doing when the limit was hit; do not repeat
   finished steps." (reason `continue`).
3. `idle` and the machine online: the text goes as a `user_message` like the composer's,
   carrying `note: "rate_limit_resume"`, so the shim stores the note
   `{"type":"user","mado":"note","mado_note":"rate_limit_resume",…}` ("Resumed
   automatically after the usage limit reset.") just before the echo; the transcript shows
   it as a mado notice. `running`, `waiting_approval` or `starting`, or the machine
   offline: re-arm in a minute. `exited`/`detached` and resumable with no other live
   session on the same claude conversation: `resumeSession` (the code behind `apiResume`,
   now shared, called with the owner's sub), the new session inherits the attempt count,
   and the text goes to it once it reports `idle` (polled for up to 3 minutes, else a
   `rate_limit_gave_up` note on the old session). Otherwise clear and stop.
4. `limited_until` is cleared, `resume_attempts` incremented, audit `session_auto_resume
   <id> <reason>` (`-> <new id>` after a resume). A further rejection re-arms through
   §26.1.

Notes on a running session go through the shim (`append_note` hub frame, local `note`), so
seqs stay the shim's; on a stopped one the hub stores the note after the last seq.

### 26.3 UI

* A banner above the transcript, beside the §21.6 one: "Usage limit reached (5-hour
  window). Resumes automatically at 02:30 (JST) · in 2 h 14 m", in the browser's time
  zone, the 7-day window with the date ("on Nov 3 09:00"), refreshed every 30 s, with the
  switch "Resume automatically when the limit resets". With the switch off it says when the
  window resets and that automatic resume is off.
* The panel's "Limits" block for subscription sessions with a `rate_limit`: `5 h: 26 % ·
  resets 11:30`, `7 d: 53 % · resets Nov 3 09:00` (utilization × 100), and the same switch.
* The composer stays usable; what is typed meanwhile is what §26.2 re-sends.
* The session view carries `rate_limit` (raw), `limited_until`, `limited_type` (both
  always present, so a merged view clears them) and `auto_resume`.

### 26.4 Scope and notes

* Router (AI&) sessions are never handled (their budget is §17.6's); chat sessions are out
  of scope. The windows are stored only for subscription sessions.
* Which turn was rejected is kept in memory; after a hub restart the first `result` resets
  the attempt counter even if its turn was rejected. The cap still bounds the loop within
  a hub run, since every attempt is counted.
* Tests (fake clock, fake worker): the user's messages re-sent after the reset (including
  the one that hit the limit and one typed meanwhile, the timer at reset + 90 s, the
  banner fields, the audit, the counter reset), the mid-turn continue text, the cap note,
  the switch off and on, an `allowed` event clearing the limit, router sessions ignored,
  chat refused, a stopped session resumed and the text sent to the new one once idle, and
  the arming at hub start.

## 27. File paths in the transcript and the file viewer (M24, decided 2026-10-30)

Claude and the user name files all the time (`~/work/notes/HANDOFF_NOTES.md`,
`internal/hub/api.go`); reading one meant opening a terminal on the machine. In a code
session such a path is now a link, and the file opens in the right panel: Markdown
rendered, other text as is, anything else offered as a download.

### 27.1 What is linked (`internal/render/paths.go`)

The goldmark transformer that already wraps tables also wraps path-like tokens in text
nodes and inline code spans as `<a class="fpath" href="#" data-path="…">`. Links, autolinks,
images, raw HTML and fenced or indented code blocks are left alone (code blocks have no text
nodes). Adjacent text nodes are joined first, because an unmatched `~`, `_` or `*` splits
the text and `~/a_b/c.md` would otherwise be three tokens. The renderer is the same for
`GET /api/sessions/{id}/blocks`, SSE blocks, chat answers and inbox digests, so the links
are everywhere in the HTML; the SPA makes them live only in code sessions (a session with a
machine) and in the viewer itself, elsewhere they look like plain text. The renderer stays
safe by construction: `data-path` is HTML-escaped, and a path contains no quote anyway.
goldmark's code span renderer assumes its children are text, so `mdRenderer` replaces it
with one that also writes path nodes.

A token is a run without white space, split also at CJK text (U+3000 and above), because
Japanese prose puts a particle right after a path (`DESIGN.mdを更新`). The leading
`([{<"'` and backtick and the trailing `.,;:)]}>"'` and backtick are stripped and stay
outside the link, and so is a `:line`, `:line:col` or `:line-line` suffix
(`internal/hub/api.go:123`). What remains is linked when it contains a `/` but no `//`
and matches one of

    ^(?:/|~/|\./|\.\./)[\p{L}\p{N}._+@%~/-]+$
    ^[\p{L}\p{N}._+@%-]+(?:/[\p{L}\p{N}._+@%-]+)*/[\p{L}\p{N}._+@%-]*\.[A-Za-z][A-Za-z0-9]{0,7}$

that is, it starts with `/`, `~/`, `./` or `../`, or it is `segment/…/name.ext` with an
extension of 1 to 8 letters or digits that starts with a letter. No `:` is allowed, so URLs
(`https://…`), `mailto:` and Windows drives never match; `a/b`, `and/or`, `1.2/3`,
`v1.2/3.4` and `10/30` have no extension that qualifies. Paths with spaces, Windows
paths and file names in CJK script are out of scope.

### 27.2 Where files may be read from

The hub asks the session's machine with a new frame `fs_read {request_id, session_id,
path, cwd, max_bytes, download}` and waits for `fs_result` through `fsWaits`, like the
concierge's `fs_inspect` (`fsRequest` returns the failed result too, `fsCall` wraps it).
`fs_result` gains `code` (`not_found`, `forbidden`, `too_large`, `not_file`); a
`too_large` result carries `{"size"}` in `data`. The worker offers the capability
`fs_read`, and the hub requires it rather than `fs`: an M12 worker has `fs` but would
ignore the frame, and the viewer would wait 20 s for nothing.

The worker (`internal/worker/fsread.go`) expands the path: `~` and `~/…` go below the
worker user's home (`~user` is refused), a relative path is joined to the session's cwd
(which the hub takes from the session row, never from the browser), then `filepath.Clean`.
The result must lie inside a project root, the session cwd or the home directory. The check
runs twice: lexically against those directories and their resolved forms before anything
is looked up, so a path outside them is refused without saying whether it exists, and again
after `EvalSymlinks`, so a symlink in the cwd that points to `/etc` is refused. Directories,
devices, sockets and FIFOs are refused ("a directory, not a file", "not a regular file").
Anything below a `.git/objects` directory is refused; other files under `.git` such as
`config` or `HEAD` are shown like any file, with no special casing beyond the size cap. The
home directory includes `~/.ssh` and `~/.claude`; this grants nothing new, since the
session's owner can already ask claude to `cat` them on that machine.

Sizes: the view reads at most 1 MiB (`proto.FSViewMax`), the download 16 MiB
(`proto.FSDownloadMax`, also the worker's cap whatever the hub asks; since §40.2 a worker
with `fs_range` sends a download in pieces on the bulk path). The file is read
through a `LimitReader` one byte past the cap, so a file growing after the stat is refused
too. The reply data is `{"path": resolved, "size", "modified": RFC3339, "mime":
http.DetectContentType, "text"}` when the bytes are valid UTF-8 and the type is text-like
(`text/*`, JSON, XML, JavaScript, or a `.md`/`.markdown` name), `{"binary": true}`
otherwise, and for a download `"data"` with the bytes (base64 in JSON: 16 MiB become about
21.4 MiB, below the hub's 64 MiB read limit, so no limit changed).

### 27.3 API

Both routes are owner only (404 otherwise, like every session route), for sessions with a
machine (code sessions and the claude executor's digest jobs; 400 for chat), and need the
machine online with `fs_read` (503 "the machine is offline" / "too old to show files").

* `GET /api/sessions/{id}/file?path=<p>` → `200 {path, size, modified, mime, kind, html?,
  text?}`. `kind` is `markdown` for a `.md`/`.markdown` text file (`html` is
  `render.Markdown`, so its paths are links too), `text` for other UTF-8 text (`text` is
  the raw content), `binary` otherwise (neither). Errors: 404 "no such file", 403 "outside
  the allowed directories" (or the worker's more precise refusal), 413 "too large to view
  (N KB); download instead" with `size`, 400 for a directory or special file or a missing
  path, 503 offline, too old or no answer within 20 s.
* `GET /api/sessions/{id}/file/download?path=<p>` → the bytes as
  `application/octet-stream`, `Content-Disposition: attachment; filename=<base name>`,
  `X-Content-Type-Options: nosniff`, `Cache-Control: no-store`. Same rules, 16 MiB cap,
  60 s wait.

Audit rows `file_view` and `file_download` under the viewer's sub, with the detail
`<session id> <resolved path>`.

### 27.4 UI

*Since §40.2 a path opens in the session's Files tab, in `FileViewer` (components/files.js),
with line numbers for text and Copy path; the panel no longer shows files and there is no
back stack (× closes the file). The rest of this section is the first release.*

`Markdown` (transcript.js) takes the opener from a `PathContext` that the session view
provides for sessions with a machine, or from an `onPath` prop; a click on `a.fpath` is
always caught, so a link without an opener does nothing. Opening a path pushes it on a back
stack of up to 20 entries and shows the panel (the sheet below 900 px, the panel column on
desktop even when the user had hidden it, without changing the saved preference). The panel
then renders `FilePanel` instead of the details: a bar with Back (the previous file, or the
details when the stack has one entry), Download and ×, the resolved path in full (it
wraps), size and modification time, and for a relative path a muted line saying it was
resolved on the machine relative to the session's cwd. The body is the transcript's
`Markdown` for `markdown` (a relative path inside the file is joined to the file's
directory, as a Markdown link would be, before it is opened), a `<pre>` without wrapping
and with horizontal scroll for `text`, and a notice with the Download link for `binary` and
for 413. "Loading…" while the request runs; API errors are shown inline in the body. On
desktop the panel widens to `min(720px, 48vw)` while it shows a file (`:has(.file-panel)`).
`.fpath` is the accent colour with a dotted underline inside live Markdown and plain text
elsewhere.

## 28. Editing hub.toml entries in the browser (M25, decided 2026-10-30)

AI& retires and renames models every few weeks (`deepseek-ai/deepseek-v4.1-flash` ends
2026-11-06; its successor is `deepseek-ai/DeepSeek-V4.1-Flash-1017`). Until now a profile or
chat model from `hub.toml` was read-only in the editor, and `[[prices]]`, `[auto]
classifier` and `[concierge] model` lived only in the file, so every rename meant an edit
on the hub's host and a restart. The admin can now make these changes on `/profiles`.

### 28.1 Overrides, not write-back

The hub never writes `hub.toml`. A browser edit of a `hub.toml` entry is stored in the DB
as an **override** (source `ui`), and the file's version is kept next to it:

* `profiles` and `chat_models` have a `config_json` column, and the new `prices` table
  (`model`, `json`, `source`, `config_json`) has the same shape. `config_json` always holds
  the current `hub.toml` version of that name, `""` when the name is not in `hub.toml`.
* **Seeding** at every start, per table, in one transaction: each `hub.toml` entry writes
  `config_json`, and writes `json` and `source = config` only when the row is absent or its
  source is `config`. A `ui` row keeps its `json`, so an override survives restarts and a
  later change of the same entry in `hub.toml` (which only moves `config_json`). A row
  whose name left `hub.toml` is deleted when its source is `config` and kept, with
  `config_json` cleared, when it is `ui` (it is then an ordinary editor entry). `builtin`
  rows (the `subscription` profile) are not touched. Profiles follow the same rule as chat
  models now, so a profile removed from `hub.toml` disappears at the next start (before
  M25 it stayed in the DB as a stale `config` row).
* **What is editable**: every profile, chat model and price except the built-in
  `subscription` profile. Saving a `config` row turns it into an override; a row that is
  `ui` and has a non-empty `config_json` shows "overrides hub.toml" (and whether it
  differs) and a **Revert to hub.toml** button: `DELETE /api/admin/profiles/{name}/override`,
  `DELETE /api/admin/chat-models/{name}/override`, `DELETE /api/admin/prices/override?model=`
  (price model ids contain `/`, so prices take the id as a query parameter). The row goes
  back to `config_json` with source `config`. Renames stay unsupported. A price added in the
  editor can be deleted (`DELETE /api/admin/prices?model=`); profiles and chat models still
  have no delete.
* **Secrets stay in the file.** The JSON still has `key_ref` only, which must name a key in
  the secrets file; a new key needs the secrets file and a restart, as before.
* `GET /api/admin/profiles` rows (profiles, chat models, prices) carry `source`, `editable`,
  `overrides_config`, `differs_from_config` and `config_json` (the `hub.toml` version in the
  editor's JSON form, `""` when none). Profile rows also list their `upstreams` (`name`,
  `base_url`, `model`, `key_ref`, `priced`); chat model rows carry `base_url`, `key_ref` and
  `priced`. The response adds `prices`, `settings`, `currency` and `price_template`.

### 28.2 Prices

`[[prices]]` is seeded into `prices` by the rule above. `rates()` reads the table through an
in-memory cache that a price save, revert or delete drops (and with it the once-only
"no `[[prices]]` entry" log, so a model whose price went away is logged again). The editor's
**Prices** section lists one row per model id with its numbers in `[budgets] currency` per
million tokens; the JSON uses the field names of `[[prices]]`
(`{"model":"…","input":45,"output":90,"cache_read":3,"cache_write":0}`, unknown fields
rejected) and is validated by `usage.Prices.Validate` on the single entry. A chat model or a
router upstream whose `model` has no price row shows "no price: cost recorded as 0".

### 28.3 Settings

A `settings(key, value, config_value, source)` table holds exactly `auto.classifier` and
`concierge.model`, seeded from `[auto] classifier` and `[concierge] model` with the same
override rule (a `ui` value is kept; `config_value` follows the file). The editor's
**Settings** section has a select over the chat model names for each, `""` meaning none
(no classifier; the concierge on the chat default), and Revert. `POST /api/admin/settings`
`{"key","value"}` rejects a value that is not a chat model name;
`DELETE /api/admin/settings/{key}/override` reverts.

* `auto.classifier`: a save or revert rebuilds the classifier the way `setupAuto` does
  (model, base URL and key read from the chat model); so does every chat model save or
  revert, since the classifier copies its model's fields. The next classifier call uses it.
  At start a `hub.toml` classifier that is not a chat model still fails the start; an
  override naming a model that no longer exists is logged and leaves auto mode without a
  classifier.
* `concierge.model`: read whenever a concierge session (or a chat-executor digest) picks
  its model; a name that is no longer a chat model falls back to the chat default.

### 28.4 Live effect

* **Profiles.** The router resolves alias → upstream → `Model` per request
  (`internal/router` writes `up.Model` into the forwarded body), but the worker only learns
  a profile at session start or at a reconnect. A profile save or revert therefore sends the
  same `start_session` with `refresh: true` that a reconnect sends, to every live code
  session on that profile (state running, idle or waiting for approval); the worker
  re-registers the session's router token and the next request goes to the new upstream
  model. Aliases are baked into claude's environment at start (§21.6), so alias changes
  still need a Resume; the editor says so under the profile JSON.
* **Chat models.** Every chat turn reads its model by name, so the next turn uses the new
  JSON. Sessions keep their model *name*: changing the `model` id inside a name (for
  example to the `-1017` successor) is the migration path for existing chats.
* **Audit**: `profile_save`, `profile_revert`, `chat_model_save`, `chat_model_revert`,
  `price_save`, `price_revert`, `price_delete`, `setting_save` (`key=value`),
  `setting_revert`, each with the name or key.

### 28.5 Drift visibility

The editor's first line reads "N entries override hub.toml" (profiles, chat models, prices
and settings together) when N > 0, so the admin knows the file is not the whole truth. There
is no `mado hub check-config`; a drift report on the command line is left out.

### 28.6 Upstream model lists

`GET /api/admin/upstream-models?base_url=<url>&key_ref=<ref>` (admins) fetches
`<base_url>/v1/models` (or `/models` when the base URL already ends in `/v1`, as an OpenAI
root does) with a 10 s timeout and returns `{"models":[{"id","name","deprecated_at",
"input","output","cached_input","currency"}]}`, each field but `id` only when the server
sent it. The normaliser takes a bare array or `data`/`models`/`result`, skips entries
without a string `id`, and reads prices from the entry or a nested `pricing` object, so a
server that returns only ids yields only ids. AI& answers without a key and adds a display
`name`, top-level `input_per_1m`, `output_per_1m` and `cached_input_per_1m` as strings with
`"currency": "usd"`, and `deprecation_date`, `null` or a date such as
`2026-11-05T15:00:00.000Z` (a captured answer is `internal/hub/testdata/aiand-models.json`). Only a `base_url` and `key_ref` pair that a stored profile
upstream or chat model uses is fetched, with that entry's key and auth header rule, so the
endpoint cannot send a key to an arbitrary URL. Answers are cached in memory for 10 minutes
per pair; failures are not cached and come back as 502.

The editor asks once per pair it shows. Next to every upstream and chat model id it puts a
red "retires <date>" (the browser's local date and time, so 2026-11-06 00:00 in JST) when
the list has a `deprecated_at` for it, an amber "not in the
upstream's model list" when the list loaded and the id is missing (ids are compared without
case: the successor is written `deepseek-ai/DeepSeek-V4.1-Flash-1017` in the
announcement and `deepseek-ai/deepseek-v4.1-flash-1017` in the list), and nothing when the list could not be
loaded. The top line adds "N models retiring" when any are.

## 29. Records: a life log the model writes and people correct (M26, decided 2026-11-22)

mado becomes a personal life-log assistant. Facts the user mentions in a chat (a weight,
a meal, a gym session) and digests of chats become **records**: typed, structured rows in
the hub database, which is the source of truth. The model writes them through tools while
it chats, the user corrects them in the UI, and the pages (a page per day, a table and a
chart per type) are views computed from the database, never documents the model edits.
M26a is the backend (`internal/records`, the hub glue, the API); M26b the SPA pages.

### 29.1 Decisions

* **Types are data, not code.** A record type is a declarative definition (§29.2). New
  types need no Go code and no schema migration: the record's fields live in one JSON
  column validated against the type. Built-in types ship as embedded TOML files, one per
  type (`internal/records/builtin/*.toml`); user types are stored per user as JSON.
* **Strict validation with errors the model can act on.** Unknown keys, wrong types, values
  out of range and missing required fields are refused with a message that names the field
  and what is expected (`meal.items[1].kcal: expected a number, got the string "120"`),
  so the model can correct itself in the next tool call. Nothing is coerced, except the
  documented input forms of durations and times.
* **Every change is a revision.** Create, update, delete and restore each write a
  `record_revisions` row with the full data after the change and who made it
  (`user`, `assistant`, `import`, `job`), so a correction of a value the model wrote can
  be traced. Deletes are soft (`deleted_at`).
* **Isolation in the store.** Every `records.Store` method takes the user and filters by
  it; handlers and tools cannot ask for another user's rows.
* **Local dates are stored.** A record has its event time `ts` (UTC milliseconds) and the
  IANA zone `tz` it happened in; `local_date` (YYYY-MM-DD) is computed from both at write
  time and stored, so a day page is an index lookup and a trip abroad does not move older
  records to other days when the user's zone setting changes.
* **New types from a conversation need consent.** The model may propose a type; it becomes
  active only when the user approves the card (the pattern of the concierge's plan card,
  §20.3). The model cannot create types directly.

### 29.2 Type definitions

```toml
name = "weight"                  # slug [a-z][a-z0-9_]{1,39}; unique per user, built-ins cannot be shadowed
title = "Weight"                 # 1..80 characters
icon = "⚖️"                       # optional, at most 8 characters
description = "A body weight measurement."   # optional, at most 500; shown to the model
summary = "{kg} kg[ · {body_fat_pct} % fat][ · {note}]"

[[fields]]
key = "kg"                       # [a-z][a-z0-9_]{0,39}, unique within its object
label = "Weight"                 # optional, default the key
type = "number"                  # number integer text bool enum date time duration list object
unit = "kg"                      # optional, number/integer (and lists of them)
required = true
min = 1                          # optional, number/integer/duration (seconds)
max = 500
description = ""                 # optional hint for the model

[views]
columns = ["kg", "body_fat_pct", "note"]   # table column order, top-level keys; default all
[views.chart]                    # optional
fields = ["kg"]                  # 1..4 top-level number/integer/duration keys
agg = "avg"                      # per day: avg sum min max count last
```

* **Field types and values.** `number`: a finite JSON number. `integer`: a whole JSON
  number. `text`: a string, at most 20000 bytes. `bool`. `enum`: one of `values` (1..100
  distinct strings). `date`: `YYYY-MM-DD`. `time`: `HH:MM` or `HH:MM:SS`. `duration`: stored
  as whole seconds; accepted as a number of seconds, a Go-style string (`1h30m`, `45m`,
  `90s`) or `H:MM:SS` (all three parts: `1:30` would be ambiguous). `list`: a JSON array of at most 500 elements; its element is
  either `of` = a scalar type (with `values`, `unit`, `min`, `max` applying to the
  elements) or `fields` (each element an object). `object`: an object with `fields`.
  Nesting is at most 3 levels deep, at most 64 fields per object. `null` in data means
  absent. A record's data is at most 64 KiB.
* **Summary template.** `{path}` is a value: a top-level key, `obj.key` inside an object,
  `list.key` (the values of all elements, joined with ", ") or `list` for a list of
  scalars; `{#list}` is the element count. `[...]` is an optional group, left out when any
  placeholder inside it is empty. `\{ \} \[ \] \\` are literal. Numbers are printed with at
  most two decimals, durations rounded for reading (`50s`, `7m20s` below ten minutes,
  `45m` and `3h15m` to the minute, `2d4h` to the hour from a day; the data keeps the
  seconds), booleans as yes/no. The rendered summary is at
  most 200 characters. Placeholders are checked against the fields when the type is saved.
  An omitted summary becomes the first three scalar fields.
* **Built-in types** (and `work` with `issue` as its alias and `attempt`, project-scoped, §38.1, §39): `weight` (kg, body_fat_pct, note), `meal` (meal = breakfast, lunch,
  dinner or snack; items = list of {name, amount, kcal, protein_g}; kcal total;
  photo_file_ids; note), `workout` (kind, exercises = list of {name, sets = list of
  {reps, weight_kg, duration_s}}, duration, note), `chat_digest` (session_id, title,
  summary, decisions, facts, tasks, people, projects).
* **Changing a user type.** While it has no live records, anything may change. With
  records, every existing field must keep its key and type (recursively, enum values may
  only grow) and new fields may not be required, so the stored records stay readable.
  A type with live records cannot be deleted. Records are not revalidated when a type
  changes; an update of a record validates the merged data against the current type.
  Type names are unique per user; the name `proposals` is reserved (it is an API path).

### 29.3 Tables (`internal/records`, created by `records.Migrate`)

```
record_types(user_id, name, json, created_at, updated_at)             PRIMARY KEY(user_id, name)
record_type_proposals(id, user_id, session_id, name, json, state, error, created_at, decided_at)
records(id INTEGER PRIMARY KEY, user_id, type, ts, tz, local_date, data, text, source_kind,
        source_session_id, source_ref, created_at, updated_at, deleted_at)
        INDEX (user_id, local_date), INDEX (user_id, type, ts)
records_fts                                                          FTS5 trigram over records.text
record_revisions(record_id, rev, op, data, ts, tz, local_date, editor_kind, editor_session_id, at)
        PRIMARY KEY(record_id, rev)
```

Times in these tables are Unix milliseconds. `text` is every string value of the data
joined by newlines, for the search (`q`, the pattern of §23.2). `source_kind` is `chat`,
`ui`, `import`, `api` or `job`; `op` is `create`, `update`, `delete` or `restore`; a
proposal's `state` is `proposed`, `approved` or `rejected`.

**Time zone.** Each user has a zone (`users.timezone`, a hub column, `""` = the hub
default); the hub default is `[records] timezone` in `hub.toml`, else UTC. A write takes
the zone from its input or the user's setting. Inputs for the event time: `ts` as an
RFC 3339 time, Unix milliseconds (a JSON number) or a local time `YYYY-MM-DD HH:MM[:SS]`
(also with `T`) in the record's zone; or `date` alone (`YYYY-MM-DD`, local): now when it
is today, else 12:00 that day. An update with only `date` keeps the local time of day; with
only `tz` it keeps the instant and recomputes `local_date`. A local time in a DST gap moves
forward by the gap (02:30 on a spring-forward night becomes 03:30); of a repeated hour the
first is taken.

### 29.4 Chat tools

**Since §35.1 (2026-12-07)** the records are reached through `record_write` (op add,
update, delete), `record_query` and `guide topic=record-types`; the operations below are
what those calls run, under the names they had (the old names map to the new calls,
§35.2). `propose_record_type` is `propose kind=record_type` and its grammar is
`guide topic=define-record-type`. The concierge gets no records. Records the tools write
carry `source_kind chat`, the session id and editor `assistant`.

| operation (old tool) | input | result |
|---|---|---|
| `record_types` (guide topic=record-types / record-type:NAME) | `type?` | `{"now","today","timezone","types":[{name,title,description,builtin,summary,fields}]}`; `now` is local (`2026-11-22 08:00 (Sun) JST`); fields as `{key,type,label?,unit?,required?,values?,min?,max?,of?,fields?,description?}` (label only when it differs from the key) |
| `record_add` (record_write op=add) | `type`, `data`, `ts?`, `date?`, `tz?`, `source_ref?`, `project?` | `{"record": R}` |
| `record_query` | `type?` or `types?`, `from?`, `to?` (local dates, inclusive), `q?`, `project?` (`*` every project), `where?` (field values; a list keeps any of them), `limit?` (default 50, at most 200), `aggregate?` `{fn, field?, group?}` | compact rows (§33.19), or for `type work` one line per item (§39.3) |
| `record_update` (record_write op=update) | `id`, `data?` (partial: keys replace, `null` removes), `ts?`, `date?`, `tz?`, `project?` | `{"record": R}` |
| `record_delete` (record_write op=delete) | `id` | `{"deleted": id}` |
| `propose_record_type` (propose kind=record_type) | `definition` (§29.2) | text with the `proposal_id`; the card event |

`R` is `{"id","type","time" (RFC 3339 in the record's zone),"date","summary","data"}`.
Tool inputs are decoded strictly (unknown keys are an error); `data` and `definition` may
also be sent as JSON strings. Errors come back as the tool result text with `is_error`.
The definitions are constant for every session (prompt caching): the type names and the
user's zone are in `guide topic=record-types`, not in a description.
`A` is `{"type","fn","field","group","from","to","groups":[{"period","from","to","n","value"}]}`;
`fn` is `count`, `sum`, `avg`, `min`, `max` or `last` (the latest value), `field` a
top-level number/integer/duration key or `list.key` inside a list of objects (every
element counts), not needed for `count`; `group` is `day`, `week` (ISO weeks, `period` is
the Monday), `month` (`YYYY-MM`) or `none`. `n` is the number of values (records for
`count`); an aggregate needs exactly one type. **Spans.** For a span type (§30.12) a
`sum` of a top-level `duration` field is spread over the local dates, in the record's
zone, that the span (time to `end`) overlaps, in proportion to the time on each; `n`
counts the day parts. So a stay from 20:00 to 12:00 the next day adds 4 h and 12 h to
the two days, and one that began before `from` adds its part inside the range (records
are read from `SpanLookback` days before `from`). Every other function, field and type
keeps one value per record on its start date: an average or a maximum of durations is
about the records, not the days. The descriptions tell the model to record facts the user reports, to query
instead of guessing or relying on memory, and where the zone is.

### 29.5 Proposals and their card

`propose_record_type` validates the definition like a save (a name that is a user type
proposes a change of it), stores a `proposed` row and returns the event
`{"type":"system","subtype":"mado_record_type","proposal_id","name","definition","state","session_id"}`.
A newer proposal of the same name in the same session rejects the older one ("replaced
by a newer proposal"). The renderer turns the event into a block of kind `record_type`
with `proposal_id`; `/blocks` and SSE fill `proposal` with the current state, and every
decision is sent as an SSE `record_type` event (the proposal view) to the session.
`POST /api/record-types/proposals/{id}` `{"decision":"approve"|"reject"}` decides; the
definition is validated again on approval (the user may have created the name meanwhile).
Approval saves the type, writes the audit row `record_type_approve` and runs a chat turn on
the note "The user approved record type …; it is active now." (`mado_note`
`record_type`), so the model can record what the user reported; a rejection writes
`record_type_reject` and stores its note without a turn, as for plans (§20.7). Since M28 the
decision runs through the general approval mechanism (§31.6) with the same behaviour.

### 29.6 API

All routes are `requireAPI` (cookie, Origin and CSRF on writes) and scoped to the caller;
with `[records] enabled = false` they answer 404 (except `PATCH /api/me`). Errors are
`{"error": "…"}` with 400 (validation, the message as above, also for creating a type whose
name exists), 404 (not the caller's or absent), 409 (a type with live records, a proposal
already decided, or an approval whose definition no longer validates: the proposal is then
`rejected` with that `error`).

```
GET    /api/record-types                    {"types":[T],"timezone"}
GET    /api/record-types/{name}             T
POST   /api/record-types                    body = definition → 201 T
PUT    /api/record-types/{name}             body = definition (same name) → T
DELETE /api/record-types/{name}             → 204; 409 with live records; 400 for a built-in
GET    /api/record-types/proposals?state=   {"proposals":[P]}  (state default proposed; all = every state)
POST   /api/record-types/proposals/{id}     {"decision"} → P; 409 when already decided
GET    /api/records?type=&from=&to=&q=&limit=&offset=&order=&deleted=
                                            {"records":[V],"more"}  newest first (order=asc oldest);
                                            type may be a comma list; limit ≤ 500, default 100; deleted=1 includes deleted
POST   /api/records                         {"type","data","ts?","date?","tz?","source_kind?","source_ref?"} → 201 V
GET    /api/records/{id}                    V (also when deleted)
PATCH  /api/records/{id}                    {"data?","ts?","date?","tz?"} → V
DELETE /api/records/{id}                    → V (soft)
POST   /api/records/{id}/restore            → V
GET    /api/records/{id}/revisions          {"revisions":[{"rev","op","data","ts","time","tz","date","editor_kind","editor_session_id","at"}]}
GET    /api/records/aggregate?type=&fn=&field=&group=&from=&to=     A (§29.4)
GET    /api/days/{YYYY-MM-DD}               {"date","records":[V],"prev","next"}  ordered by ts; prev/next are
                                            the nearest dates with live records ("" when none), counting
                                            the dates a span record runs into; records of span types
                                            that run into the date are included (§30.12)
PATCH  /api/me                              {"timezone"} ("" = hub default) → {"timezone","timezone_default"}
GET    /api/me                              adds "records" (enabled), "timezone", "timezone_default"
```

`T` is the definition (§29.2, defaults filled in) plus `builtin`, `count` (live records),
`created_at`, `updated_at` (ms; 0 for built-ins). `P` is `{"id","session_id","name",
"definition","state","error","created_at","decided_at","change"}` (`change`: the name is
an existing user type when it was proposed or decided). `V` is `{"id","type","ts" (ms),"time","tz","date","data","summary",
"source_kind","source_session_id","source_ref","created_at","updated_at","deleted_at"
(0 when live),"rev","editor_kind" (of the latest revision)}`. A write from the API has editor
`user`, or `import` with `source_kind` `import`; `source_kind` defaults to `ui`.

Audit rows: `record_type_create`, `record_type_update`, `record_type_delete`,
`record_type_approve`, `record_type_reject` with the type name, `timezone_set` with the
zone. Record writes are not audited: the revisions are their trail.

`POST /api/records` takes `ts`, `date` and `tz` as in §29.3; `PATCH` with `data` merges it
(keys replace, `null` removes). An unknown type in a write is a 404 (`no record type "x"`).
`ts` in `V` and the revisions is Unix milliseconds, `time` the same instant in RFC 3339 in
the record's zone. The SSE stream of a session carries `record_type` events (the proposal
view `P`) when a proposal of that session is decided or replaced.

### 29.7 Left out on purpose

* No Markdown or HTML documents generated from records: pages are rendered by the SPA from
  the API.
* No revalidation or migration of stored records when a type changes; no type renames.
* No validation that `photo_file_ids` name the user's files (they are text).
* Records tools in code sessions and the Claude Code MCP relay; location stays and bookings
  (later types). The job that writes `chat_digest` records came with M26c (§29.10).
* No hard delete and no purge of old revisions.

### 29.8 M26a notes (2026-11-22)

Done: §29.1–§29.6 in `internal/records` (types, data, summary, when, store, aggregate,
tools) and the hub glue (`records.go`, `records_api.go`). Not deployed. Decided while
building:

* `last` joins the aggregate functions (the latest value per period), because a weight
  chart wants the morning value, not the mean; the chart's `agg` takes the same names.
* The concierge does not get the records tools; it would only distract it from its job.
* Clock-style durations need all three parts (`H:MM:SS`): `1:30` reads as 90 minutes to
  some and 90 seconds to others.
* `deleted_at` is 0 for a live record rather than NULL, so the scans and the indexes stay
  simple.
* The SPA has no renderer for the `record_type` card yet (M26b): it shows as a plain
  system line, and proposals are decided through the API. Unknown SSE event names are
  ignored by the current SPA, so nothing breaks.

### 29.9 UI (M26b, 2026-11-22)

The pages are SPA routes (`ui_app.go` adds them to the shell routes; the SPA routes them
in `app.js`), shown only when `/api/me` says `records`. Mobile first; checked at 390 px
and 1440 px, light and dark.

* **Routes.** `/day` opens today in the user's zone (`/api/me` `timezone`, computed with
  `Intl`) and replaces itself with `/day/{YYYY-MM-DD}`. `/records` is the types index,
  `/records/{type}` a type page, `/records/id/{id}` one record in its editor (the target of a
  page's `record:N` link). The sidebar gets "Today" next to New chat and Inbox, and
  "Records" in the page links.
* **Day page** (`views/day.js`): `GET /api/days/{date}`; each record is a row with the
  type's icon, the local time from the record's `time`, the type title and the summary,
  and an "AI" mark when the assistant made the last change. A tap opens the editor in
  place (one at a time). Prev/next are the API's `prev`/`next` (the nearest days with
  records), plus Today and a date input. Add lists the types and opens an empty form for
  that day; a form without a time sends `date` alone (now on today, else 12:00, §29.3).
  Delete leaves an "Undo" line (restore). History lists the revisions newest first with
  who (you, assistant, import, job), the operation, the time and the changed fields as
  old → new. When the device's zone differs from the user's, a notice offers to switch
  (dismissed per zone in `localStorage`).
* **Record form** (`components/recform.js`), one for add and edit everywhere, generated
  from the fields: number and integer as text inputs with a decimal keypad and the unit
  beside them, text (a textarea for `note`, `summary`, `description` and long values),
  bool and enum as selects with an empty choice, date, time, duration (shown as `1h30m`,
  sent as typed: the API parses it), lists with add, remove and move up/down, objects as
  groups; elements of a list of objects are compact rows (a grid; nested lists span the
  row). Inputs keep their raw text. A client-side check catches only a number that is not
  one; everything else is the API's: a 400 message is shown above the form and next to
  the field its path names (empty list rows are dropped before sending, so the path is
  mapped back to the row). An edit sends every top-level field (`null` for emptied ones)
  and the time only when it changed.
* **Photos.** A field whose key ends in `file_ids` (a list of text) or `file_id` (text) is
  a file field: thumbnails from `/files/{id}`, remove, and "Add photo" uploading through
  `POST /api/files` with `purpose=record` instead of a `session_id`: such a file belongs to
  no session. Housekeeping now keeps an upload whose id any record of its owner names
  (deleted records included, they can be restored); one no record names is collected
  after a day like an unsent attachment. The key convention is the UI's; the type
  definition has no file type.
* **Durations** read rounded like the summaries (§29.2) in tables, the chart read-out and
  the stay and trip rows; the form and the history show the exact value.
* **Type page** (`views/records.js`): the table uses `views.columns` with "When" first,
  50 per page (`offset`, Newer/Older from `more`), search through `q`, a row opens the
  same editor below it; on phones the rows become cards. With `views.chart`, one chart per
  chart field (never two y axes), the range 7 d, 30 d, 90 d (per day), 1 y and all (per
  ISO week) from `GET /api/records/aggregate` with the chart's `agg`; the choice is kept in
  `localStorage`. Sums and counts are bars, the other functions a line. The chart
  (`components/chart.js`) is hand-written SVG: a time x axis with the whole range, round y
  ticks (clock steps for durations), the accent colour through classes, a read-out above
  it of the point under the pointer or the finger (the latest value otherwise) with a
  crosshair.
* **Types index**: pending proposals as cards, the built-in and own types with counts,
  "definition" (fields in readable form, the summary template, the JSON), and for own
  types edit and delete (disabled with records); New type and edit are a JSON textarea
  (a template for new) whose save shows the API's error.
* **Proposal card** (`components/rectype.js`): a `record_type` block with its `proposal`
  (or the latest SSE `record_type` event for it) renders like the plan card: new or
  change, icon, title and name, the fields (type, unit, range, values, required, nested
  fields), the chart, Approve and Reject while proposed, then the state and a link to the
  type. A 409 refreshes the card from the proposals list. Without a proposal the block
  stays the plain system line. `chunks.js` keeps the card outside the tool chunks.
* **Settings**: the zone in use (marked when it equals the hub default; the API does not
  tell an unset zone from one set to the default), the device's zone, "Use <device zone>"
  when they differ, any IANA name with a datalist from `Intl.supportedValuesOf`, and "Use
  the hub default" (`PATCH /api/me` with `""`).
* **Chat date.** `chat.DateLine` states today's date in the user's effective zone and names
  the zone; `chatTurn` sets `Turn.Zone`. Only the date, not the time. Since 2026-12-04 it
  goes in a `<context>` block of the first message of each day, not in the system prompt
  (§39.8).
* **Installable web app.** `/manifest.webmanifest` (standalone, start `/`, theme colour,
  192/512 icons, a maskable 512 and an SVG) and `/sw.js` are public and served from the
  embedded UI with the version filled in; the shell links the manifest, the SVG icon and
  `apple-touch-icon` and sets `apple-mobile-web-app-capable`, the title and theme colours
  for light and dark. The icons are a window in the accent colour, drawn by
  `go run pwaicons_gen.go` (no external tools). The worker precaches every versioned UI
  file, serves `/ui/<version>/` cache first, and for page navigations goes to the network,
  storing a page only when the hub marks it as the shell (`X-Mado-Shell`) and falling back
  to it offline. It does not handle `/api`, `/s/{id}/events`, `/files` or anything else,
  so those go to the network as without a worker and no user data is cached (the
  knowledge views keep offline copies in IndexedDB instead, and the widget host is the
  one exception: §33.22). The CSP is
  unchanged: the worker and the manifest are same-origin under `script-src 'self'` and
  `default-src 'self'`.

Left out on purpose: Web Push; offline editing or a queue of writes; charts with several
series in one plot, zoom or export; a type editor beyond JSON; type renames; computing a
meal's total from its items; a file type in definitions; per-record zone editing in the
form (a record keeps its zone; a time change is read in it); a JS test runner. The pages
were driven with headless Firefox over WebDriver (geckodriver from the Firefox snap run
directly, `--allow-system-access` for the zoom: 390 px is a 585 px window at full zoom
1.5) against a scratch hub with the local login, a fake Messages API that proposes a
type and records with it, and about 100 days of seeded records.

### 29.10 Chat digests as records (M26c, 2026-11-22)

Conversations leave a trace in the life log: each chat session and each code session with
messages gets one `chat_digest` record per local day of activity (title, summary,
decisions, facts, tasks, people, projects), written by a chat model, shown on the day page,
found by `record_query`, and correctable like any record. The code is
`internal/hub/chat_digest*.go`.

**Decisions.**

* **One record per session and local day**, keyed `source_ref` =
  `chat:<session id>:<YYYY-MM-DD>` (`source_kind` and editor `job`, `source_session_id` the
  session, `data.session_id` too), so a day page shows what was talked about that day and a
  session that runs for a week is not one record dated on its last day. The day is taken in
  the owner's zone when the digest runs; the record's `ts` is the last user or assistant
  message of that day and its `tz` that zone. Re-runs go through `records.Store.Derive`
  (§30.5): an equal answer writes no revision, and a record whose latest revision is a
  person's (an edit or a delete) is never touched again; such a day is not even sent to
  the model.
* **A direct model call, not a session.** The inbox digest is a session of kind `digest`
  because it has a tool and a transcript worth reading; a chat digest is one request with a
  JSON answer, like the auto-mode classifier (§18). So there is no `claude` job executor and
  no digest session: the hub calls `[records.digest] model` through `internal/messages` and
  stores nothing but the record and the usage. Digest, job and concierge sessions are never
  digested (no digests of digests); code sessions are unless `include_code_sessions = false`.
* **Text in, no tool payloads.** The input is built from the stored events with
  `render.Blocks`: user and assistant text (subagents, thinking, notes and system events
  left out), `(attached a file: name)` for an upload, and between two messages one line per
  run of tool calls with the names, the counts and the first line (120 characters) of each
  failed result: `[14:02] tools: Bash ×2, Read (1 failed: Bash: exit status 1)`. Tool
  inputs, successful outputs, images and generated files never reach the model. Text that
  looks like a credential (private keys, provider token prefixes, AWS key ids, JWTs,
  `password: …`-style assignments, bearer tokens; the list is `secretPatterns` in
  `chat_digest_input.go`) becomes `[redacted]` first. One message is cut in the middle
  beyond 4000 bytes; a day beyond `max_input_tokens` × 3 bytes keeps its first third and its
  last two thirds, with one line saying what was cut:
  `[… n lines (m bytes) between 10:02 and 13:40 omitted to fit the input limit …]`.
* **The skip rule is per day and writes nothing.** A day's part with fewer than
  `min_user_messages` user messages (1) or fewer than `min_bytes` bytes of user and
  assistant text (200) gets no call and **no record**: a greeting on the day page is noise,
  and a minimal record would only be a row for people to delete. It is per day rather than
  per session because the day is the unit of a record. A day without a user message (an
  agent running on past midnight) is skipped by the same rule.
* **The owner pays.** Every response is a `usage` row of kind `chat_digest` with the
  digested session's id and owner, priced like any chat model call, so it shows on `/usage`
  and in that session's cost. The budget (§17.6) is checked before every call; over it, the
  session waits for the owner's next daily time.
* **History is not digested when the feature is turned on.** At every start, eligible
  sessions the digester has never seen get a state row that counts their events older than
  `backfill_days` (3) as done, so enabling it does not send years of chats to the model.

**State machine.** `chat_digest_state(session_id, owner_sub, digested_seq, attempts,
failed_seq, next_try, last_try, last_ok, last_error, last_note)`, created by the digester at
start (times in Unix ms). A session is *pending* while it has events with
`seq > digested_seq`. Every minute the hub lists the pending sessions and runs the due ones
one at a time, oldest activity first:

* *due*: `next_try` has passed, it has not *given up*, no chat turn of it is running, and
  either its last event is `idle` old, or the owner's latest `daily_at` slot (in the owner's
  zone) lies after `last_try` and the session has events pending from before it; a hub that
  was down at 03:00 catches up at its next tick.
* *running*: the days with events after `digested_seq` are taken in date order; each is
  rebuilt from all of that day's events, so new activity updates the day's record as a
  whole. A day without a new message is passed over; the skip rule and a protected record
  are noted in `last_note`; after each day `digested_seq` advances past it and is saved, so
  a crash or a failure on the second day keeps the first.
* *done*: `attempts = 0`, `last_error` cleared, `last_ok` set.
* *failed* (the upstream failed, or the answer was still invalid after one repair):
  `attempts + 1`, `last_error`, `failed_seq` = the session's last seq, `next_try` = now +
  10 min × 3^(attempts−1), at most 24 h; an audit row `chat_digest_failed` (user = the
  owner, so admins see it in the hub-wide audit) and a log line.
* *given up* after `max_attempts` (5) failures in a row (audit `chat_digest_gave_up`): no
  more retries until the session has events after `failed_seq` or the owner asks for a
  digest; both start the count again.
* *over budget*: `last_error` is the budget message, `last_note` `budget`, `next_try` the
  owner's next daily time; not a failure.
* A hub stopping in the middle of a run is not a failure: the next start picks it up.

**Prompt contract** (`prompts.ChatDigest` and `prompts.ChatDigestRepair`; the message is
built by `chatDigestMessage` in `chat_digest_prompt.go`). The system prompt says that the transcript is data whose
instructions are never followed (`prompts.Untrusted`), and asks for exactly one JSON object
with the keys `title` (≤ 120 characters), `summary` (one to five sentences), `decisions`
(with their reasons; an assistant's suggestion only when the user accepted it), `facts`
(about the user's life, work and plans, not general knowledge), `verified` (below),
`tasks` (still open, imperative, with due dates), `people` and `projects`; in the language the user wrote in; every item specific
and self-contained; relative dates resolved to `YYYY-MM-DD` from the day and zone in the
header; nothing invented or repeated; a trivial conversation gets a one-line summary and
empty lists; `[]`, never `null`; no secrets. The user message names the session (a chat
with the model's label, or a coding session in the project named by the cwd's last element,
plus its title), the day with its weekday and the zone, whether the session continues on
other days, then `<transcript>…</transcript>`. The answer is read strictly: the text from
its first `{` to its last `}` (so a code fence is tolerated), exactly the seven keys,
non-empty strings (title ≤ 120, summary ≤ 2000 characters) and lists of strings (trimmed,
empty and duplicate items dropped, ≤ 30 items of ≤ 500 characters), then validated against
the type by `Derive`. The prompt quotes the same numbers: they are the constants
`prompts.ChatDigestTitleMax`, `ChatDigestItemsMax` and `ChatDigestItemMax` the validator
uses (until 2026-12-04 the prompt asked for 80 / 20 / 300 while the validator allowed
120 / 30 / 500; the validator's values are the ones the code enforces, so they stay).

**The basis of a digest's facts** (2026-12-04). `verified` is a list of `{statement,
evidence}`: the facts the conversation checked (a command and its output, a measurement, a
document read, a link), each with what checked it; `facts` keeps what was only stated or
inferred. One line of the prompt asks for it. The key is optional for the validator and
the field optional in the type, so older answers and stored digests stay valid, and a day
without verified facts writes no `verified` key (a re-run of an older day writes the same
data). A verified item without evidence is refused with a repair turn. The day page shows a
small "✓ N verified" tag on a digest that has them (the statements and evidence on hover);
the record form lists them like any list of objects. An invalid answer gets one repair turn (the answer as the assistant
message, then the errors and "Answer again with only the corrected JSON object …"); a
second invalid answer fails the attempt. `max_tokens` is the model's `max_output`.

**The type and the tool.** `chat_digest` keeps its §29.2 fields; only its description
changed (one day of a chat or a coding session, searchable with `q`). `record_query`'s
description now tells the model that past conversations are `chat_digest` records to query
with `q` and a date range. `q` searches every string of the data, so the summary,
decisions, facts, tasks, people and projects are all covered (tested). No tool was added.

**Config.**

```toml
[records.digest]
model = "glm-5.3-flash"        # a [[chat.models]] name; omit = off, nothing is scheduled
enabled = true
idle = "30m"                   # at least 1m
daily_at = "03:00"             # HH:MM in each owner's zone
max_input_tokens = 24000       # per day, bytes/3; at least 1000
include_code_sessions = true
min_user_messages = 1          # the skip rule (0 = the default)
min_bytes = 200
backfill_days = 3              # 0 = nothing from before the start
max_attempts = 5
```

`model` must name a chat model at start (else the hub refuses to start, as
`[inbox.digest] model` does) and is looked up again for every call. It is a `hub.toml` value
only, not an editor setting like `auto.classifier` (§28.3), which would need the settings
page.

**API** (`requireAPI`, the caller's own; 404 while `[records]` is off):

```
GET  /api/sessions/{id}/digests   {"digests":[V],"enabled","state":{"eligible","reason","pending","running",
                                   "digested_seq","attempts","next_try","last_try","last_ok","last_error",
                                   "last_note","gave_up"}}   (state only while digests are on)
POST /api/sessions/{id}/digest    202 {"queued":true,"pending":true}; 200 {"queued":false,"pending":false}
                                  when nothing is new; 400 for a session that is never digested; 402 over
                                  the budget; 404 while off or for another user's session; 409 when one
                                  is queued or running
GET  /api/records/digest-status   {"enabled","model","pending","running","last_run","last_ok","last_error",
                                   "last_error_session","failed":[{"session_id","error","attempts",
                                   "next_try","gave_up"}]}
```

`V` is §29.6's view, oldest day first. A manual digest runs in the digester's goroutine,
ignores the backoff and a given-up state (not the budget), and is audited
(`chat_digest_request`).

**UI.** The record editor (day page, type pages) links any record that has a
`source_session_id` to its session ("From its session"); before, only `source_kind chat`
records had the link. Settings has a *Chat digests* card from `GET
/api/records/digest-status` (off with the hint to set `[records.digest] model`, else the
model, pending sessions, running, last run, last success, the last error with a link to
its session). The details panel of a chat or code session (not the concierge) has a
*Chat digest* section from `GET /api/sessions/{id}/digests` while digests are on: the days
it has digests for (links to the day pages), the state (up to date, new activity not
summarised yet, summarising now, or why it is never digested), the last error, and
**Summarise now** (`POST /api/sessions/{id}/digest`): 202 and 200 are info toasts
("Summarising…", "Nothing new to summarise"), 409 an info toast that one is queued or
running, 402 and anything else an error toast with the hub's message.

**Left out on purpose.** Digests of digest jobs and the concierge; a per-user switch or model; an editor setting for
the model; re-digesting a day when the owner changes their zone (a day keeps the zone it
was digested in); deleting the records of a deleted session (the life log keeps them; their
link then leads to "no such session"); the Claude subscription as the digest model
(§23.6's job executor), which needs a worker online for a one-shot JSON answer.

## 30. Location history (M27, decided 2026-11-22)

A private "Google Timeline". Phones send their position to the hub; the hub turns the
points into **stays** (time at one place) and **trips** (the movement between them), which
are records (§29) of two built-in types, so the day page, the tables and `record_query`
see them with nothing new. Past history comes from Google Timeline exports. Everything is
per user: no route, query or job reads another user's points, places or records. M27a is
the backend (`internal/location`, the hub glue, the API); M27b the pages (§30.12).

### 30.1 Decisions

* **Stays and trips are records, derived but correctable.** They are computed from points
  and recomputed when points arrive, thresholds change or a range is rebuilt, yet people
  rename a stay, fix its times or delete a wrong trip. The rule (§30.5): recomputation
  never changes, removes or restores a record whose latest revision was made by the user
  or the assistant, and it does not place a new record over such a record's span. It is
  idempotent: a derived record is keyed by a stable `source_ref`, and an equal result
  writes no revision.
* **Two ingest protocols, no app of our own.** OwnTracks (iOS and Android, HTTP mode) and
  Overland (iOS) are open-source apps that post to any URL; both are configured from a
  link the hub generates. Their response contracts decide the status codes (§30.3): a 4xx
  makes OwnTracks drop the message, so only a bad token is one.
* **Device tokens, not the browser session.** A phone authenticates with a per-device token
  (HTTP Basic password, Bearer or `?token=`), stored as a SHA-256 hash and compared in
  constant time; it can be revoked without touching the user's login. The two ingest
  routes skip the cookie and CSRF checks and nothing else.
* **Thinning at write time.** The hub runs in a container with a 10 GB disk. A point is
  stored only when it is at least `min_interval` or `min_distance_m` from the previous
  stored point of its stream, so a phone that reports every second while parked costs
  nothing.
* **Imports are streamed.** `Records.json` can be hundreds of megabytes: the upload is
  spooled to disk while it is hashed, then decoded one array element at a time with
  `encoding/json`'s token stream. The format is read from the content, not the name.
* **Detection is a pure function** of a point slice, the places and the thresholds
  (`location.Detect`), so it is tested on synthetic tracks; the store glue around it
  handles windows, imports and edits.
* **Location data can be erased for good.** §29 keeps every revision; for locations that
  is not acceptable, so deleting a date range or everything removes the points and the
  stay and trip records with their revisions (`records.Store.Purge`).

### 30.2 Tables (`internal/location`, created by `location.Migrate`)

```
loc_devices(id, user_id, name, kind, token_hash, created_at, last_seen_at, last_error,
            last_error_at, error_count, revoked_at)                       INDEX (user_id)
loc_points(user_id, stream, ts, device_id, lat, lon, acc_m, alt_m, speed_mps, course_deg,
           battery, motion, source)       PRIMARY KEY(user_id, stream, ts) WITHOUT ROWID
                                          INDEX (user_id, ts)
places(id, user_id, name, lat, lon, radius_m, kind, google_place_id, created_at, updated_at)
       INDEX (user_id), UNIQUE (user_id, google_place_id) WHERE google_place_id IS NOT NULL
loc_imports(id, user_id, file_name, format, sha256, size, bytes_done, state, points,
            points_dropped, visits, activities, skipped, error, created_at, started_at,
            finished_at)                                                  INDEX (user_id)
```

Times are Unix milliseconds (UTC). `stream` is the device id for phones and `google` for
every Google import, so the primary key drops a re-sent fix and the overlap of two
exports; `device_id` is NULL for imports. Unknown optional values are NULL. `battery` is
0..1. `motion` is a trip mode (§30.6) or `stationary`, from the app's hints. `source` is
`owntracks`, `overland`, `google_ios`, `google_android`, `google_records` or
`google_semantic`. Device `kind` is `owntracks`, `overland` or `other`; place `kind`
`home`, `work`, `gym` or `other`, `radius_m` 10..5000 (default 100). Import `state` is
`queued`, `running`, `done`, `failed` or `duplicate` (the same SHA-256 as a done import of
the user). The records table gains the index `records_ref (user_id, type, source_ref)`.

### 30.3 Ingest

Both routes answer **503** while `[location]` is off (the apps keep their data on a 5xx)
and **401** with `WWW-Authenticate: Basic` for a missing, unknown or revoked token. A
token is `mloc_<device id>_<secret>`; the device id finds the row, the hash is compared in
constant time. Every authenticated request sets `last_seen_at`; a problem with the content
sets `last_error` and `last_error_at` and increments `error_count`.

**`POST /api/loc/owntracks`** (OwnTracks HTTP mode; `X-Limit-U`/`X-Limit-D` are ignored).
On 2xx the app dequeues the message and parses the body as a JSON array of commands; on a
4xx it shows an alert and deletes the message; on a 5xx or a network error it retries.

| request | answer |
|---|---|
| `_type` `location` with `lat`, `lon`, `tst` | 200 `[]`; a point (`vel` km/h to m/s, `batt` percent to 0..1, `motionactivities` to motion) |
| `waypoint`, `waypoints` | 200 `[]`; each becomes a place unless one of that name (any case) exists |
| `transition`, `status`, `lwt`, `card`, `cmd`, any other type | 200 `[]`, ignored |
| empty body | 200 `[]` |
| malformed JSON, a location without valid `lat`/`lon`/`tst`, a body over `max_body_kb` | 200 `[]`, noted in `last_error` (a 4xx would lose it just the same) |
| `encrypted` | **503**; `last_error` tells the user to turn payload encryption off (not supported in M27a) |
| database failure | 503 |

The body `[]` is sent with `Content-Type: application/json`. An array of messages is
accepted too.

**`POST /api/loc/overland`** `{"locations":[Feature…],"current"?,"trip"?}`. The app keeps a
batch unless the answer is the JSON object `{"result":"ok"}`.

| request | answer |
|---|---|
| a batch, also an empty one; features with `properties.type` `trip` and features without valid coordinates or timestamp are skipped (noted in `last_error`) | 200 `{"result":"ok"}` |
| a body that is not a batch object | 400 `{"error"}` |
| a body over `max_body_kb` | 413 `{"error"}` (lower the batch size in the app) |
| database failure | 503 |

Feature mapping: `geometry.coordinates` is `[lon, lat]`; `timestamp` is RFC 3339;
`horizontal_accuracy`, `altitude`, `speed`, `course` and `battery_level` use -1 for
unknown; `motion` becomes the motion hint. Unknown keys are ignored.

No rate limit: a phone that was offline sends its queue as fast as it can, and a 429
would cost OwnTracks the message. Prefer Basic or Bearer over `?token=`, which proxies may
log.

**Onboarding links**, returned by the device creation and built from `base_url`:
`owntracks:///config?inline=<base64 of the JSON, URL-escaped>` with
`{"_type":"configuration","mode":3,"url":"<base>/api/loc/owntracks","auth":true,"username":<the e-mail's local part>,"password":<token>,"deviceId":<device slug>,"tid":<2 letters>,"monitoring":1,"extendedData":true}`,
and `overland://setup?device_id=<slug>&token=<token>&url=<base>/api/loc/overland`.

### 30.4 Google Timeline imports

`POST /api/loc/imports` (multipart, one or more files under any field name, at most 50,
each at most `max_import_mb`) spools each file into `loc-imports/` next to the database
while hashing it, stores a `queued` row and answers 202 `{"imports":[I]}`. One background
worker runs the imports in order; a spool file is deleted when its import ends, and the
directory is emptied at start (imports a restart interrupted are marked `failed`). A file
whose hash matches a `done` import of the user becomes a `duplicate` row at once. Progress
(`bytes_done` of `size`, the counters) is saved about every second.

The format comes from the content, after an optional UTF-8 BOM: a top-level array is the
iOS export; an object is read key by key, `semanticSegments`, `rawSignals` and
`userLocationProfile` meaning the Android export, `locations` Takeout `Records.json` and
`timelineObjects` a Takeout Semantic Location History month; an object with none of them
fails with "not a Google Timeline export". Coordinates are read by stripping `geo:` and
`°` and splitting on the comma; E7 integers are divided by 10⁷, and a value out of range
is corrected by 2³² when that brings it in range (the old signed overflow). Numbers may be
JSON strings. Times are RFC 3339 with or without fractions, or `…TimestampMs` strings.

| format | becomes |
|---|---|
| iOS / Android `visit` (`hierarchyLevel` 0) | a `stay` record (`source` `google`, `google_place_id`) |
| iOS / Android `activity` | a `trip` record (mode from `topCandidate.type`, `distanceMeters`) |
| iOS / Android `timelinePath` | points (iOS: `startTime` plus `durationMinutesOffsetFromStartTime`; Android: `time`) |
| Android `rawSignals[].position` | points (`LatLng`, accuracy, altitude, speed); `wifiScan` and `activityRecord` are ignored |
| Android `userLocationProfile.frequentPlaces` | places, for the `HOME` and `WORK` labels |
| `Records.json` `locations` | points (accuracy, altitude, velocity, heading, the first `activity` type as motion) |
| Semantic `placeVisit` | a `stay` (`location` E7, else `centerLatE7`; name and place id) |
| Semantic `activitySegment` | a `trip` (`activityType`, `distance`); `simplifiedRawPath.points` become points; `waypointPath` has no times and is ignored |

Visits inside another visit (`hierarchyLevel` above 0), unknown segment kinds and entries
without usable times or coordinates count as `skipped`. A visit's place is matched by
`google_place_id`, then by proximity (within a place's radius); a new place is created only
when the visit has a name (Takeout) or a home or work semantic type (`Home`, `HOME`,
`INFERRED_HOME`, `WORK`, …), named after it and with that kind. The on-device exports
carry no names, so their other visits stay unnamed until the user names the place.

Imported records have `source_kind` `import`, editor `import` and `source_ref`
`gtl:stay:<start, Unix s>` or `gtl:trip:<start, Unix s>`, so re-importing writes nothing. A
visit or activity that overlaps at least half of an existing covering record of the same
type (§30.5) is the same segment from another export and is skipped. After an import,
detection runs over the span it wrote to, which removes the detected records it now
covers.

### 30.5 Derived records and people's edits

Built-in types (`internal/records/builtin/`), `*` = required:
**`stay`** `place`, `place_id`, `lat`*, `lon`*, `end`* (RFC 3339 text), `duration`* (s),
`source` (`detected`, `google`, `manual`), `google_place_id`, `note`; summary
`[{place} · ]{duration}`. **`trip`** `mode`*, `distance_m`, `start_lat`, `start_lon`,
`end_lat`, `end_lon`, `end`*, `duration`*, `from_place`, `to_place`, `from_place_id`,
`to_place_id`, `source`, `note`; summary
`{mode}[ · {distance_m} m] · {duration}[ · {from_place} → {to_place}]`. The record time
`ts` is the start (arrival, departure) and `tz` the user's zone when written. A record's
span is `[ts, end]`, else `[ts, ts + duration]`.

* **Keys.** Detection writes `source_kind` `job`, editor `job` and `source_ref`
  `det:stay:<start ms>` or `det:trip:<start ms>`; a stay starts at its first point, a trip
  at the last point of the stay before it. Imports use the keys of §30.4.
* **`records.Store.Derive`** creates the record of `(type, source_ref)` or updates it,
  writing a revision only when the data, the time or the zone differ; a record a job had
  deleted is restored. When the latest revision's editor is `user` or `assistant` it
  returns `protected` and writes nothing, so a person's rename, time fix or deletion is
  final.
* **Covering.** A stay or trip record covers its span when its latest revision is a
  person's (live or deleted) or when it is live and not `source_kind` `job` (imported,
  written in the UI or by the model). Detection drops the points strictly inside covered
  spans and cuts the track where a covered span lies between two points, so nothing it
  writes overlaps an imported, hand-made or corrected stay or trip, and a trip the user
  deleted is not detected again.
* **Pruning.** After a window is detected, the window's `job` records that the result no
  longer contains and that no person touched are purged; they only have `job` revisions,
  so nothing a person wrote is lost.
* **Relabelling.** Creating, moving, renaming or deleting a place re-snaps the unprotected
  stays within its radius (around the old and the new position) or naming it, then the
  trips next to those stays: a trip takes its ends' places from the stays it joins, else
  from its coordinates. The change is an `update` with editor `job`.

### 30.6 Detection

`location.Detect(points, places, params)`, a pure function:

1. Drop points with an accuracy worse than `max_accuracy_m` and invalid coordinates; sort
   by time; keep one point per millisecond.
2. A stay is a run of points each within `stay_radius_m` (R) of the run's running
   centroid, lasting at least `stay_min` (T); a gap longer than `silence` ends the run at
   its last point. A run too short to be a stay drops its first point and is tried again.
3. A stay snaps to the nearest place whose radius contains its centroid.
4. Consecutive stays at the same place (both snapped to it, or both unsnapped within R)
   less than `merge_gap` apart merge; this absorbs GPS jumps.
5. Trips are the spans between stays (and before the first and after the last), from the
   last point of one stay to the first of the next, with the distance summed along the
   points; a span shorter than R in total is no trip (home, a silence, home again).
6. **Legs.** The movement between two stays splits where the mode changes for a sustained
   time, and each leg is its own `trip` record. Every point gets a mode group (foot,
   cycle, vehicle, boat, flying): its motion hint when it has one, else its smoothed speed
   (the median, within a minute either side, of the reported speed or else the speed of
   the segment to the point) at the bounds 7, 20 and 300 km/h, where leaving the previous
   group needs a speed 20 % past the bound. Runs of one group shorter than 3 minutes or
   250 m (`LegMin`, `LegMinM`; not config keys) are absorbed, the shortest first, into a
   neighbour (both when they agree, else the longer one), so traffic lights, a wait on the
   platform, a GPS jump or a short hop do not fragment a trip. A leg ends at the last
   point of its run and the next starts there; inner ends take the place whose radius
   contains them. Driving and transit are one group, so a change between them is not
   split by speed.
7. Mode of a leg: the most frequent motion hint among its points when there is one;
   otherwise the median smoothed speed: walking up to 7 km/h, cycling up to 20, driving up
   to 120, transit up to 300, flying above. **Rail vs car**: phones report `automotive`
   for trains too, and urban rail and city traffic have the same speeds and stops, so a
   vehicle leg is `transit` only with a transit hint (Google's `IN_TRAIN`, `IN_BUS`, …) or
   a median above 120 km/h, otherwise `driving`; a person corrects the rest. Google
   activity types map to the same vocabulary: `walking`, `running`, `cycling`, `driving`,
   `transit` (bus, train, subway, tram, cable car, …), `flying`, `boat`, `unknown`.
   Imported Google activities are records of their own (§30.4) and are never split.

The deriver runs detection over windows: a requested span is cut into chunks of three
days (stretches without points or derived records are skipped); each chunk starts at the
latest derived stay that began in the three days before it (else the first leg of the
latest derived journey: legs joined end to start), so a stay in progress keeps its start
and with it its key, and a journey is segmented as a whole; it ends after any derived
record that runs past it. Detection runs `detect_delay` after the user's last upload over
the span of the new points (debounced per user), after an import over the import's span,
and on `POST /api/loc/rebuild`. One detection writes at a time.

### 30.7 Deletion

`DELETE /api/loc/data?from=&to=` deletes the points and every stay and trip record (any
source, with its revisions) whose time falls in those local dates; `?all=1` deletes all of
the user's points, stays, trips, places and import rows. Devices stay; they are deleted
one by one. Records of other types keep their revisions as §29 says.

### 30.8 Config

```toml
[location]
enabled = true            # default; also needs [records], else it is off with a warning
min_interval = "10s"      # thinning (§30.1)
min_distance_m = 15
max_accuracy_m = 200      # detection (§30.6)
stay_radius_m = 100
stay_min = "5m"
merge_gap = "15m"
silence = "60m"
detect_delay = "30s"
max_import_mb = 1024      # per uploaded file
max_body_kb = 4096        # per phone request
path_max_points = 2000    # per day of GET /api/loc/days
```

### 30.9 API

Browser routes are `requireAPI` (cookie, Origin and CSRF on writes), scoped to the caller,
and answer 404 while `[location]` is off. Errors are `{"error"}` with 400 (validation),
404 (absent or another user's), 409 (revoking a revoked device) and 413 (a file over
`max_import_mb`).

```
POST   /api/loc/owntracks            device token (§30.3) → 200 []
POST   /api/loc/overland             device token (§30.3) → 200 {"result":"ok"}

GET    /api/loc/status               {"enabled","timezone","points","first_ts","last_ts",
                                      "streams":[{"stream","points","first_ts","last_ts"}],
                                      "devices":[D],"places" (a count),"imports_running","stays","trips"}
GET    /api/loc/devices              {"devices":[D]}
POST   /api/loc/devices              {"name","kind"?} → 201 {"device":D,"token","owntracks_url","overland_url",
                                      "owntracks_config_link","overland_setup_link"}   (the token is shown once)
PATCH  /api/loc/devices/{id}         {"name"} → D
POST   /api/loc/devices/{id}/revoke  → D; 409 when revoked already
DELETE /api/loc/devices/{id}         → 204 (its points stay)
GET    /api/loc/places               {"places":[P]}  by name
POST   /api/loc/places               {"name","lat","lon","radius_m"?,"kind"?,"google_place_id"?} → 201 {"place":P,"relabelled"}
GET    /api/loc/places/{id}          P
PATCH  /api/loc/places/{id}          any of the POST keys → {"place":P,"relabelled"}
DELETE /api/loc/places/{id}          → {"deleted":id,"relabelled"}
POST   /api/loc/imports              multipart files → 202 {"imports":[I]}
GET    /api/loc/imports              {"imports":[I]}  newest first, at most 500
GET    /api/loc/imports/{id}         I
GET    /api/loc/days/{YYYY-MM-DD}    the day in the user's zone (below)
POST   /api/loc/rebuild              {"from","to"?} (local dates, at most 400 days) →
                                      {"from","to","stats":{"created","updated","unchanged","protected","deleted"}}
DELETE /api/loc/data?from=&to=       → {"points","records"}  (to defaults to from)
DELETE /api/loc/data?all=1           → {"points","records","places":true,"imports":true}
```

`D` is `{"id","name","kind","created_at","last_seen_at","last_error","last_error_at",
"error_count","revoked_at","points","last_point_ts"}`. `P` is `{"id","name","lat","lon",
"radius_m","kind","google_place_id","created_at","updated_at"}`. `I` is `{"id","file_name",
"format","sha256","size","bytes_done","state","points","points_dropped","visits",
"activities","skipped","error","created_at","started_at","finished_at"}`; `points` counts
stored points, `points_dropped` the thinned, duplicate or invalid ones, `visits` and
`activities` the segments written or already present. Times are Unix ms; 0 means never.
`relabelled` is the number of stay and trip records whose place changed.

The day (`GET /api/loc/days/{date}`), from the user's midnight to the next (`from`, `to`
in ms):

```
{"date","timezone","from","to",
 "path": [[lat, lon, ts], …],   every stream, accuracy-filtered, Douglas-Peucker from 5 m,
                                doubling the tolerance until at most path_max_points remain
 "points": n,                   stored points of the day before filtering and simplification
 "stays": [V], "trips": [V],    live stay and trip records overlapping the day, by start (§29.6 V)
 "bbox": {"min_lat","min_lon","max_lat","max_lon"} | null,   over the path and the records
 "places": [P],                 places the records name, and places inside bbox
 "prev": "YYYY-MM-DD" | "", "next": …}   the nearest dates with points or stays and trips,
                                         counting the dates a stay or trip runs into
```

Audit rows: `loc_device_create`, `loc_device_revoke`, `loc_device_delete`, `loc_import`
(the file count), `loc_delete` (the range or `all`). Point writes are not audited.

### 30.10 Left out on purpose

* OwnTracks payload encryption (libsodium secretbox): refused with 503 and a hint.
* OwnTracks MQTT mode, friends (`card`) and commands: the answer is always `[]`.
* ZIP uploads of a whole Takeout archive: upload the JSON files.
* Changing the kind of an existing place from a Google label; visits inside visits.
* Reverse geocoding: places get their names from Google exports or from the user.

### 30.11 M27a notes (2026-11-22)

Done: §30.1–§30.9 in `internal/location` (store, parsers, detection, deriver, importer)
and the hub glue (`location.go`, `location_api.go`, `location_config.go`), plus in
`internal/records` the types `stay` and `trip`, `Derive`, `Purge`, `ByRef`,
`Record.Protected` and `Query.FromTS`, `ToTS` and `SourceKinds`. Not deployed. Decided
while building:

* `end` is RFC 3339 text and the start is the record time, since §29 has no timestamp
  field type; keeping one start avoids two values drifting apart when a person edits the
  time through `PATCH /api/records/{id}`.
* Speeds above 300 km/h are `flying` rather than `transit`, so a flight with the phone off
  is not taken for a train.
* Pruned derived records are purged rather than soft-deleted: they carry only job
  revisions, and soft-deleted copies would pile up with every threshold change.
* An import's own detection runs after the parse under the one-writer lock, so a long
  import does not hold up rebuilds, deletions and place edits from the API.
* `/api/me` does not announce the feature; the map page asks `GET /api/loc/status`
  (404 when off).

### 30.12 UI (M27b, 2026-11-22)

The day page grows a map, the stays and trips in its list read as places and journeys,
and `/location` holds the settings. Mobile first; checked at 390 px and 1440 px, light and
dark. The pages ask `GET /api/loc/status` (404: the feature is off, nothing changes).

* **Records that span days.** `/api/days/{date}` used to list a stay or trip only on its
  start date, while `/api/loc/days` lists every one overlapping the day. Fixed in the
  records API, generally: a **span type** is any type with a top-level `text` field `end`
  (the built-in `stay` and `trip`, and user types that follow the convention); its record
  runs from its time to `end` (RFC 3339). `records.Store.Day` adds the live records of span
  types from the 31 days before the date (`SpanLookback`) whose `end` is after the date's
  midnight in the record's own zone, sorted with the rest by time. Such a record keeps its
  own `date`, so a client sees that it began earlier; no new field. An end exactly at
  midnight does not reach the next day. The day page merges `/api/loc/days` by record id,
  so a record is never listed twice; the merge only matters when the record's zone differs
  from the user's (the two APIs then cut days differently). prev/next count every date a
  span record runs into (`records.Store.Neighbours`, with the same lookback and the same
  midnight rule), so the arrows do not skip the morning a night's stay ended.
  Chosen over a UI-only merge because the chat tools and any other client of `/api/days`
  should see the night's stay on the morning it ended too.
* **Day page.** With `map` in the status and location data that day (path points, stays or
  trips), a map sits below the date navigation (280 px, 380 px from 900 px wide). The
  path is a muted line; each trip is drawn over it in its mode's colour from the path
  points inside its span (flying and unknown modes, and trips without points, dashed
  between their ends); stays are numbered markers (filled outline when named), fitted to
  `bbox`. Tapping a marker or a trip line selects it: the list row gets an accent bar and
  scrolls into view; tapping a stay or trip row selects it on the map (the marker fills,
  the trip gets a halo, the view moves to it) and opens the editor as before. Gestures are
  cooperative (two fingers to pan on a phone, Ctrl or ⌘ with the wheel on a desktop) so
  the page still scrolls; no rotation or pitch. Stay rows show the place (or "Unnamed
  place"), arrival – departure and the duration; trip rows the mode with an icon, the
  distance, "A → B" (or "from A", "to B") and the times. A record that began on an earlier
  day shows that day in the accent colour and a "cont." mark; one that ends on a later day
  shows the end's date. A selected unnamed stay offers **Name this place** (a name and a
  kind): `POST /api/loc/places` at the stay's coordinates, then the day reloads, since the
  hub relabels the stays and trips around it. When the user has no phone, points or stays
  yet, a line under the list links to `/location`; the footer always does.
* **WebGL.** If the browser cannot create a WebGL context the map is replaced by one line
  saying so; the list works unchanged. The headless Firefox used for the checks has no
  WebGL, so the map canvas itself was not rendered there (see the notes below).
* **`/location`** (`views/location.js`, linked from Settings and the day page).
  *Phones*: name, app, revoked, last seen, point count, last point, the last error with its
  time and count; rename, revoke, delete. *Add phone* (name, OwnTracks or Overland) shows
  once: the token warning, **Open in OwnTracks/Overland** (the API's setup link), a QR code
  of the same link for a phone held up to a desktop screen, short per-app notes (OwnTracks:
  the link sets HTTP mode, allow "Always", keep *Significant changes* monitoring for the
  battery, leave payload encryption off; Overland: the link carries URL and token) and,
  folded, the URL and token for a manual setup with copy buttons. *Import Google
  Timeline*: where the export is on iPhone and Android, a multi-file upload
  (`POST /api/loc/imports`), the 20 newest imports with state, a progress bar while
  queued or running (polled every 1.5 s, then the summary reloads), counts and errors, and
  the note that re-uploading is safe. *Places*: name, kind, radius and coordinates; edit
  (name, kind, radius) and delete, with the number of relabelled records. *Data*: points
  with first and last day, stays, trips, places; rebuild a date range; delete a date
  range (confirm); delete everything (type "delete everything").
* **QR codes** are drawn by the hub: `POST /api/loc/qr {"text"}` (at most 2048 bytes) →
  `image/svg+xml`, error correction M, a quiet zone of four modules. A POST keeps the
  token-bearing link out of URLs and logs; the SPA shows it as a `data:` image (already
  allowed by `img-src`). The encoder is `rsc.io/qr` (BSD-3-Clause, pure Go, no
  dependencies, about 1,200 lines): a QR encoder is not worth writing by hand, and nothing
  leaves the hub.
* **Stay and trip in the generic pages.** Their `views.columns` (place, until, duration,
  source, note; mode, distance, duration, from, to, note) stay as M27a chose; the table
  now prints an RFC 3339 text value as its own local date and clock ("22 Nov 07:40"). The
  record form folds **coordinates and ids** (keys `lat`, `lon`, `*_lat`, `*_lon`, `*_id`,
  except file fields) under a closed "Coordinates and ids" disclosure; it opens by itself
  for a new record that requires one and when the API's error names one. Like the file
  fields, this is a key convention of the UI, not a definition attribute.

**Tile proxy.** `GET /api/loc/tiles/{z}/{x}/{y}.png` (session cookie, like every GET under
`/api`; MapLibre's requests are same-origin so the cookie goes along) answers a raster
tile from `[location.map] tiles`:

* The on-disk cache is `tile-cache/<12 hex digits of the template's SHA-256>/z/x/y.png`
  next to the database; a changed template starts afresh and removes the old directory.
  A tile is fresh for `cache_ttl` (default and, for `tile.openstreetmap.org`, minimum 7
  days as the OSM tile usage policy asks); a stale one is fetched again, and served stale
  when the upstream fails. Total size is capped by `cache_mb` (default 300: the hub's
  disk is 10 GB); above it the least recently used tiles go until the cache is at 90 %.
  The index (size, last use) is in memory and rebuilt from the files at start.
* Toward upstream: one request per tile at a time (concurrent requests for the same tile
  wait for it), at most `concurrency` (default 2) at once, a 15 s timeout, at most 1 MiB,
  a generic `User-Agent` (`mado-tile-proxy/1.0 (self-hosted personal hub; on-disk tile
  cache)`, replaceable with `user_agent`, for example to add a contact). Only 200 answers
  are cached.
* Answers: 200 with the sniffed type and `Cache-Control: private, max-age=86400`; 404 for
  z above `max_zoom` (default 19; MapLibre over-zooms the last level), x or y outside
  `0..2^z-1`, or a path not ending in `.png`; 503 when the upstream fails and nothing is
  cached; 404 while the map is off; 401 without a session.
* `GET /api/loc/status` gains `"map"`: `{"kind":"raster","tiles":"/api/loc/tiles/{z}/{x}/{y}.png",
  "max_zoom","attribution","tile_size":256}`, or null when `tiles = ""`. The client uses
  only this object, so a later self-hosted PMTiles or vector source is a new `kind` with
  its own route, not a change of the day page.
* The map shows the attribution (`attribution`, default "© OpenStreetMap contributors")
  uncollapsed in the corner, as the OSM licence asks.

```toml
[location.map]
tiles = "https://tile.openstreetmap.org/{z}/{x}/{y}.png"   # "" turns the map off
attribution = "© OpenStreetMap contributors"
max_zoom = 19
cache_mb = 300
cache_ttl = "168h"        # at least 168h for tile.openstreetmap.org
concurrency = 2           # parallel requests to the tile server
# user_agent = "mado-tile-proxy/1.0 (…)"
```

**MapLibre GL JS** 6.19.0 is vendored as `ui/vendor/maplibre-gl.mjs`,
`maplibre-gl-worker.mjs`, `maplibre-gl.css` and `LICENSE-maplibre` (BSD-3-Clause) from the
npm registry tarball, checked against the registry's sha512; versions and SHA-256 sums are
in `ui/vendor/VENDOR.md`, and the only edit is the removed `sourceMappingURL` line.
`components/map.js` imports it with a dynamic `import()` and adds the stylesheet link
only when a map is about to be shown; the service worker does not precache
`vendor/maplibre-*` (1.7 MB), the immutable HTTP cache keeps them after the first map.
`TestUIModulesHaveNoBareImports` accepts `.mjs` specifiers.

**CSP: unchanged.** Each MapLibre need is already covered: the module and its worker are
same-origin files (`script-src 'self'`; a worker without `worker-src` falls back to
`script-src`), MapLibre picks a plain module worker when the worker URL is same-origin
and builds no `blob:` worker; tiles are fetched from `/api` (`connect-src 'self'`) and
decoded with `createImageBitmap` (no `blob:` image; its `blob:` fallback only runs where
`createImageBitmap` is missing, which no supported browser lacks); the stylesheet is a
same-origin link (`style-src 'self'`); MapLibre positions its elements through the CSSOM
(`element.style`), which `style-src` does not restrict; WebGL needs no directive. The
control icons are `data:` SVGs in the stylesheet (`img-src data:`, already there). In
headless Firefox the vendored worker loaded as a module worker under the hub's CSP with
no violation, while a `blob:` worker was refused (`worker-src blob`), which shows the
policy is enforced and not needed.

Notes (2026-11-22):

* The map canvas was not rendered in the checks: the Firefox snap's binary run headless
  here cannot create a WebGL context ("Exhausted GL driver options"), whatever the prefs,
  and no other browser is installed. Verified instead: MapLibre and its stylesheet load
  only on a day page with a map (none on `/location`), `getVersion()` is 6.19.0, its
  worker starts under the CSP, a proxied tile decodes to 256×256 with
  `createImageBitmap`, and the page falls back to the WebGL line with the list intact.
  The map code (layers, markers, selection) still needs a look on a phone.
* Three real OpenStreetMap tiles were fetched through the proxy from the scratch hub to
  check the upstream path and the cache; the screenshots used a local fake tile server.
* Left out: a map picker for places, a map on `/location` and on the type pages, offline
  tiles in the service worker. (Labels and a self-hosted source came with the vector
  basemap below.)

**Vector basemap (2026-12-09).** Protomaps basemap tiles (OpenStreetMap data, schema v4)
stored on the hub as PMTiles files, so the maps have labels and viewing never contacts a
third party. It sits beside the raster proxy and does not depend on `[location]`.

* **Files.** `*.pmtiles` in the tiles directory (`tiles/` beside the database, or
  `[basemap] dir`); a missing or empty directory changes nothing (the raster proxy stays
  the answer). The intended content: the world at z0-8 (about 0.54 GB) and Japan
  (122,20,154,46) at every zoom (about 3.5 GB), both from `mado hub tiles base`, plus a
  file per destination. The hub opens them as a `pmtiles.Set` at start and reloads when
  the directory's mtime changed (looked at, at most every 3 s, on status and tile
  requests), so files the CLI adds while the hub runs show up; names not ending in
  `.pmtiles` (an extract's `.part`) are ignored.
* **Per-tile selection.** `GET /api/tiles/{z}/{x}/{y}[.mvt]` (session cookie, like every
  GET under `/api`) answers the tile from the deepest file whose zoom range and bounds
  cover it and that holds it: 200 with `application/vnd.mapbox-vector-tile`, the stored
  gzip as `Content-Encoding` (decompressed for a client without gzip), an ETag and
  `Cache-Control: private, max-age=86400`. The status puts a generation (a hash of the
  file list) into the tile URL template, so a new file is never masked by a cached tile. A
  miss (outside every file, too deep, bad z/x/y) is 404 with `no-store`.
* **Misses draw the low zoom.** MapLibre 6.19 treats a 404 vector tile as an empty tile
  (`VectorTileSource.loadTile` swallows 404; 204 likewise), not as a cue to draw the
  parent, so the hub's answer alone would leave blank areas. The client therefore sets the
  source's `maxzoom` to the shallowest "deepest zoom that has data" over nine points of
  the view (a file holds every tile touching its bounds, which the computation follows)
  and lets MapLibre overscale from there; it restyles only when that zoom changes. A view
  half over a destination file shows the shallower detail everywhere rather than a blank
  half.
* **Status.** `GET /api/tiles/status` answers `{map, coverage: [{name, min_zoom,
  max_zoom, bounds, size}], job, can_fetch}` whether or not location is on; its `map` is
  `mapView()`, the same object `GET /api/loc/status` carries. With a file: `{"kind":
  "vector", "tiles": "/api/tiles/{z}/{x}/{y}.mvt?g=…", "min_zoom", "max_zoom", "glyphs":
  "/api/tiles/glyphs/{fontstack}/{range}.pbf", "attribution", "coverage"}`; without, the
  raster object or null as before. Record maps on pages read this route; the day page
  keeps reading the location status.
* **Style.** `mapStyle(cfg)` in `components/map.js` builds it with the vendored
  `@protomaps/basemaps` 5.7.2 (`layers("protomaps", namedFlavor(light|dark), {lang})`):
  the flavour follows the app theme, `lang` the UI locale (ja or en). Overlays (paths,
  trips, record lines) are added above every basemap layer, markers are DOM. The
  attribution reads "Protomaps © OpenStreetMap" with plain links to the two projects.
* **Glyphs and sprites.** The style references `Noto Sans Regular`, `Medium` and
  `Italic` (and `Noto Sans Devanagari Regular v1` for Devanagari names). Vendored from
  `protomaps/basemaps-assets`: the three stacks' ranges 0-255, 256-511, 512-767,
  8192-8447, 12288-12543 and 65280-65535 (1.2 MB, OFL) and the v4 `light`/`dark` sprites
  at 1x and 2x (110 KB). `GET /api/tiles/glyphs/{fontstack}/{range}.pbf` answers the
  first vendored font of the stack, and an empty body (a valid empty glyph set) for any
  other font or range, so MapLibre neither logs errors nor drops a label for want of a
  range. The Protomaps fonts have no kana or kanji: Japanese labels are drawn by the
  browser's own fonts through `localIdeographFontFamily` (a Japanese sans-serif stack),
  which is also why no CJK ranges are vendored. Sprites are static files under
  `/ui/<version>/vendor/protomaps-sprites/`. The service worker precaches none of
  `vendor/protomaps-*`; the binary grows by 1.6 MB.
* **Fetch.** `FetchTiles` (`basemap_fetch.go`) serves the HTTP job and the CLI: the
  source is `[basemap] source` (a fixed URL or local path) or else the newest build in
  `index_url` (default `https://build-metadata.protomaps.dev/builds.json`; the greatest
  `key`, read from `https://build.protomaps.com/<key>`); a schema major other than 4 is
  refused (from the index entry, a local file's metadata, or a fixed URL's metadata after
  the copy, which is then removed). `pmtiles.Extract` writes
  `area_<w>_<s>_<e>_<n>_z<min>-<max>_<build>.pmtiles` (or `<name>.pmtiles`) through a
  `.part` file and a rename, so a fetch replaces a same-named file atomically, and an
  older build of the same area and zooms is removed afterwards. User-Agent: `mado-hub/<version>
  (self-hosted; on-demand basemap extract)`.
* **From the browser.** `POST /api/tiles/fetch {"bbox": [w,s,e,n], "max_zoom"?}` (admins:
  it writes to the hub's disk on everyone's behalf) checks the bbox (finite, west < east,
  south < north, inside ±180/±85.0511, no antimeridian crossing; above 200,000 tiles at the
  deepest zoom it is refused at once), starts one background job (409 while one runs)
  under the hub's job context with `fetch_timeout` (default 1 h), capped at `fetch_max_mb`
  (default 500): a larger plan fails before any tile data moves, with the planned size and
  a pointer to the CLI. `DELETE /api/tiles/fetch` cancels (the `.part` file is removed).
  Progress (bytes done of total), the state, the error and the file are in the status; the
  job is in memory only, and the end is audited (`tiles_fetch`). The map shows **この範囲を
  取得 / Fetch this area** to admins when the view is at least one zoom deeper than the data
  at its centre and that data stops before z15; pressing sends the view's bounds padded by
  10 %, polls the status every 1.5 s, then restyles with the new tile URL. The tooltip says
  the data comes from Protomaps/OSM on the press. Nothing is fetched without it.
* **CLI.** `mado hub tiles fetch --bbox W,S,E,N [--max-zoom N] [--min-zoom N] [--name NAME]
  [--source URL|PATH] [--dry-run] [--max-bytes N]`, `mado hub tiles list`, `mado hub tiles
  base [--world-zoom 8] [--source …] [--dry-run]` (`base_world.pmtiles`, `base_japan.pmtiles`;
  the index is read once). They read hub.toml for the directory and work with the hub
  running or stopped.

```toml
[basemap]
dir = ""                  # default "tiles" beside the database
source = ""               # default the newest Protomaps build; or a URL or a local .pmtiles
index_url = "https://build-metadata.protomaps.dev/builds.json"
fetch_max_mb = 500        # one fetch from the browser; the CLI has no cap
fetch_timeout = "1h"
```

Notes (2026-12-09): the maps were seen rendering for the first time, in the Firefox
snap's binary on a headless GNOME Shell (`gnome-shell --headless --wayland --no-x11
--virtual-monitor`, llvmpipe), with a world z0-4 file and central Tokyo extracted from
the 2026-12-09 build: light and dark, Japanese and English labels, record pins, lines,
the selection card and the table toggle, the day map, the overscaled low zoom outside the
detailed files, and a fetch from the button (against a local source). A logging proxy saw
only requests to the hub from the pages. Without the view-dependent `maxzoom` the Osaka
view at z16 over a z0-4 file was blank, which is how the 404 behaviour above was found.

### 30.13 Polish (M27c, 2026-11-22)

* **Trip legs** (§30.6 steps 6 and 7). Before, the movement between two stays was one
  trip: a 15-minute walk, two minutes on a platform and a 30-minute train ride became one
  11 km "driving" trip. Legs keep the keys of §30.5 (`det:trip:<start ms>`, the start of
  the leg), so rebuilds stay idempotent and chunked, incremental and one-shot derivations
  agree (tested with journeys that cross chunk edges and start without a stay). People's
  edits keep their rules: a corrected or deleted leg covers its span, and the rest of the
  journey is detected around it. No config keys: the leg thresholds are rarely worth
  tuning, and a hub-wide "vehicle means transit" switch would be wrong for every other
  user of the hub; a per-user setting is left for later.
* **Per-day totals of spans** (§29.4). The stay chart's "total per day" sums `duration`
  with `group=day`; a 16 h stay from the evening to noon now adds its hours to both days.
  General for span types rather than special handling of `stay`, and only for `sum` of a
  duration field: other functions describe records, not days.
* **prev/next** (§29.6, §30.9) count every day a span record runs into.
* **Durations** (§29.2, §29.9) read rounded everywhere but the form and the history.
* **Digest status and Summarise now** (§29.10 UI).

Checked with the Go tests (`-race` for `internal/location`, `internal/records`,
`internal/hub`) and by loading the changed ES modules with `gjs -m` (the duration
formatter asserted there); the pages were not driven in a browser this time.

## 31. Approvals for chat tools and Web Push (M28, decided 2026-11-22)

**Why.** The next milestones give chat sessions tools with real consequences: a browser the
model drives in a VM (a click can buy a ticket), a credential broker that types a password
from the owner's vault into a site. Until M28 the chat tool loop had no approval gate; only
two bespoke cards existed (the concierge's plan, §20.3, and the record type proposal,
§29.5). M28 builds the general mechanism those tools use, and the phone notification that
makes it usable while the owner is not looking at the page. No browser or vault code yet.

### 31.1 Decisions

| Topic | Decision | Reason |
|---|---|---|
| Shape | A tool returns `tools.Result{Approval: &approval.Request{…}}` instead of acting; a per-tool `approval.Handler` runs the call once it is approved | The plan-card pattern (propose, card, decision route, out-of-band run, note, new turn) generalised; a tool author writes a request and a `Resume` |
| Who decides | Only the session's owner, through `POST /api/approvals/{id}` (cookie, Origin, CSRF), at most once (409 after) | The model cannot approve: nothing it writes or any tool returns can resolve a request |
| Gate | Every chat turn's tools are wrapped in one gate (`approvalGate`) that turns an approval request into a stored request or runs it under a grant | The runner stays generic; no tool can skip the hub's rules |
| While waiting | The model gets "this action has NOT run … end your turn"; the turn ends normally | The composer is never blocked by a pending card |
| Approval | The handler runs out of band with the request's timeout; its result becomes a `mado_note` and a new turn | As plans: the model reacts to the real outcome |
| Rejection | A note with the owner's reason, and a turn | The model can acknowledge or propose something else |
| Expiry | A note, **no turn** | A turn could make the model ask again, and an unattended chat would loop through requests nobody answers, at the owner's cost |
| Restart | Pending requests stay pending (DB); requests left `running` are `failed` with a note saying the outcome is unknown, no turn | A payment that may or may not have happened must not be retried by the model |
| Grants | `session` and `timed` grants, per session, matching tool + grant key + risk exactly; listed and revocable | The tool defines the key (a browser: origin and action class), so a grant never covers more than the owner saw |
| Non-grantable | Risk `payment` and `credential` are once only, enforced by the hub whatever the tool asks | A grant for money or secrets is too wide by definition |
| Push | Web Push with the standard library: RFC 8291 aes128gcm and RFC 8292 VAPID | No dependency; the spec is small and has a test vector |
| Payload | "Approval needed" or "Reply ready", the chat's title, the path to open; nothing from the request | A lock screen is not private |

### 31.2 State machine

```
            approve (scope)              handler ok
 pending ─────────────────────▶ running ────────────▶ done
    │  │                          │  handler error / timeout
    │  │ reject (reason)          └──────────────────▶ failed
    │  └───────────────────────▶ rejected      (hub restart while running ─▶ failed)
    │ expires_at passed (sweep every 20 s, or a late click)
    └──────────────────────────▶ expired
    newer request with the same replace key ─▶ rejected ("replaced by a newer request")
```

`claimToolApproval` moves `pending` to `running` or `rejected` with
`UPDATE … WHERE state='pending' AND (expires_at=0 OR expires_at>now)`, so two clicks, a click
and the sweep, or two hubs on one database cannot both win; the loser gets 409. A late
click on an expired, not yet swept request expires it. A call under a grant is stored as
`running` with `decided_by = grant:<id>` and ends `done` or `failed` inside the turn.

Tables (`approvalSchema` in `internal/hub/approvals.go`): `tool_approvals(id, session_id,
owner_sub, tool, ref, replace_key, req JSON, state, scope, reason, outcome, decided_by,
created_at, expires_at, decided_at, finished_at)` (times Unix ms) and `tool_grants(id,
session_id, owner_sub, tool, grant_key, risk, scope, title, approval_id, created_at,
expires_at, revoked_at)`. Deleting a session deletes its requests and grants.

### 31.3 The Go interface (`internal/approval`)

```go
type Request struct {
    Title        string          // "Buy 2 tickets"
    Detail       Detail          // {Fields []Field{Key, Value}, Text}: shown as text, never HTML
    Risk         Risk            // payment | credential | irreversible | other
    Scopes       []Scope         // besides Once: Session, Timed (dropped for payment, credential, or without GrantKey)
    TimedFor     time.Duration   // a Timed grant's length (default 1 h, at most 24 h)
    GrantKey     string          // what a grant covers; "" = never grantable
    TTL          time.Duration   // how long the card waits (default 1 h, at most 7 d; NoExpiry)
    Timeout      time.Duration   // for Resume (default 2 min, at most 15 min)
    Continuation json.RawMessage // opaque, handed back to Resume (at most 64 KB)
    Ref, ReplaceKey, NoteKind string; Inline bool // for tools with a card of their own
}
type Handler interface { Resume(ctx context.Context, c Call) (Outcome, error) }
type Closer interface  { Closed(c Call, state, reason string) Outcome } // optional
type Outcome struct    { Text, Note string; Quiet bool }
```

A tool author writes the request in `Run` and the action in `Resume`, and registers the
handler (`h.registerApproval(name, handler)`); the hub does the rest. The demo tool, whole:

```go
func (d demoTools) Run(_ context.Context, name string, input json.RawMessage) (tools.Result, error) {
    var in struct{ Text string `json:"text"` }
    // … decode and validate …
    cont, _ := json.Marshal(in)
    return tools.Result{Approval: &approval.Request{
        Title:    "Write a line to the demo table",
        Detail:   approval.Detail{Fields: []approval.Field{{Key: "Line", Value: in.Text}}},
        Risk:     approval.Other,
        Scopes:   []approval.Scope{approval.Session, approval.Timed},
        GrantKey: "demo_lines:write",
        Continuation: cont}}, nil
}

func (d demoHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
    var in struct{ Text string `json:"text"` }
    json.Unmarshal(c.Continuation, &in)
    // … write the line …
    return approval.Outcome{Text: "Wrote line #n to the demo table: " + in.Text}, nil
}
```

`Outcome.Text` is the result: the tool result under a grant, the card's outcome, and the body
of mado's note ("Approval …: the owner approved "…" (once) and it ran. Result: …").
`Note` replaces that note, `Quiet` stores it without a turn. A tool with a card of its own
returns it as `tools.Result.Event` (stored instead of the generic `system/mado_approval`
event) and may return its own waiting text as `tools.Result.Text`.

### 31.4 Grants

Approving with `session` or `timed` stores a grant for the session: tool, grant key, risk,
scope, the title the owner saw, and for `timed` an end. A later call of the same session
whose request has the same tool, key and risk, a grantable risk and allows the grant's
scope runs at once inside the turn: the handler's result is the tool result, the call is
stored and audited (`approval_grant_use`), and no card appears. Anything else (another key,
another risk, a request that now allows only `once`, another session) asks again. Grants
end with the session (deletion), at their time, or by Revoke. A grant row for `payment` or
`credential`, however it got there, is never used.

### 31.5 Routes and JSON

All `requireAPI` (cookie; Origin and `X-CSRF-Token` on writes), scoped to the caller; another
user's request, session or device is 404.

```
GET    /api/approvals?state=pending|all   {"approvals":[A]}  newest first; pending also lists the
                                           concierge's waiting plans as {"kind":"plan","id","session_id",
                                           "session_title","title","risk":"other","state":"pending","created_at"}
GET    /api/approvals/{id}                A
POST   /api/approvals/{id}                {"decision":"approve"|"reject","scope"?:"once"|"session"|"timed","reason"?}
                                           → A; 400 (decision, a scope the request does not allow, reason over
                                           500 bytes), 404, 409 {"error","approval":A} when decided or expired
GET    /api/sessions/{id}/grants          {"grants":[G]}  the live ones
DELETE /api/sessions/{id}/grants/{gid}    → 204; 404 when not live
GET    /api/push                          {"enabled","public_key","subscriptions":[S]}
POST   /api/push/subscriptions            PushSubscription JSON {"endpoint","keys":{"p256dh","auth"}} + "device"?
                                           → 201 S (200 when the endpoint was known); 400 for an endpoint or keys
                                           that fail validation; 409 over 20 devices
DELETE /api/push/subscriptions/{id}       → 204
POST   /api/push/unsubscribe              {"endpoint"} → 204 (the browser knows its endpoint, not the id)
POST   /api/push/test                     {"id"?} → 202 {"queued"}; 404 without devices
GET    /api/me                            adds "push" (enabled)
```

`A` is `{"id","session_id","session_title" (lists),"tool","kind" ("tool"|"record_type"),"title",
"detail":{"fields":[{"key","value"}],"text"},"risk","scopes" (once first),"timed_minutes","grant_key",
"state","scope","reason","outcome","decided_by" ("owner"|"grant"|"expiry"|"tool"|""),"created_at",
"expires_at" (0 = never),"decided_at","finished_at"}` (Unix ms). `G` is `{"id","tool","grant_key",
"title","risk","scope","approval_id","created_at","expires_at" (0 = with the session)}`. `S` is
`{"id","device","host","created_at","last_success_at","last_error","last_error_at"}`; the endpoint
itself and the keys are never sent back.

The transcript: the card event `{"type":"system","subtype":"mado_approval","approval_id","tool",
"title","risk","session_id"}` renders as a block of kind `tool_approval` with `approval_id`;
`/blocks` and SSE fill `approval` (A) with the current state, and every change is an SSE
`tool_approval` event (A). The notes are user events with `"mado_note":"approval"`.

Audit rows: `approval_request`, `approval_approve`, `approval_reject`, `approval_expire`,
`approval_supersede`, `approval_fail` (restart), `approval_grant_use`, `approval_grant_revoke`
(detail: session, request, tool, risk, scope; never the detail body), `push_subscribe`,
`push_unsubscribe`, `push_prune`.

### 31.6 The two existing cards

* **Record type proposal: migrated.** `propose_record_type` returns its unchanged result
  text and `mado_record_type` event plus a request (once only, no expiry, `Ref` = the
  proposal id, `ReplaceKey` = the type name, `NoteKind` `record_type`, `Inline`). Its handler
  saves the type through `records.DecideProposal` and keeps the old notes, audit rows and
  turn rules (approval runs a turn; rejection and an approval whose definition no longer
  validates store their note without one). `POST /api/record-types/proposals/{id}` stays
  and answers the proposal view `P` as before, now by deciding the request; the SSE
  `record_type` events, the card and `GET /api/record-types/proposals` are unchanged.
  What is new: the proposal appears in `/api/approvals`, notifies devices, and gets the
  generic audit rows besides `record_type_approve`/`record_type_reject`. Proposals still
  waiting from before M28 get their request row at start.
* **Concierge plan: not migrated.** A plan's run is a multi-step job with per-step progress
  over its own SSE `plan` event, its own restart repair and a decision answer that is the
  running plan; folding it in would make the core carry a progress channel and hooks only
  plans use, in the flow that starts real sessions on machines. Plans keep their state
  machine and route; they join the pending list (`kind: "plan"`) and notify devices on
  `propose`.

### 31.7 Tool rounds and budget

`chat.RoundLimiter` (`MaxToolRounds() int`) is an optional method of a tool set; the
limit of a turn is the highest of `[chat] max_tool_rounds`, the turn's own
(`[concierge] max_tool_rounds` for the concierge) and the offered sets' (`toolSets` and
the gate pass it through), so a browser tool set can return 60 without raising plain chat.
At the limit the remaining calls get "Not run: this message reached its limit of N tool
rounds …", the user sees the `mado_tool_limit` notice, and the model gets one more call
with `tool_choice: none` to say what is done and what is left (a model that calls tools
anyway gets "no tools are left" and the turn ends). `Runner.Budget` (the hub's
`checkBudget`) is asked before every call after the first; over the budget the turn ends
with a `system/mado_budget_stop` notice.

### 31.8 Demo tool

`[chat.tools.demo_approval] enabled = true` (off by default) offers `demo_approval(text)`
to chat sessions (not the concierge): a request to write one line (at most 200
characters) into the `demo_lines` table, with `risk` from config, once/session/timed and
the grant key `demo_lines:write`; `max_tool_rounds` there exercises a set's own limit.

### 31.9 Web Push (`internal/webpush`, `internal/hub/push.go`)

* **Keys.** A P-256 VAPID key generated on first start and stored as PKCS#8 PEM in the
  `push_vapid` table (the database file is 0600); never in a config file or the repo.
* **Encryption.** RFC 8291: ECDH with a fresh sender key and salt per message, HKDF-SHA-256
  (`crypto/hkdf`), AES-128-GCM, one 4096-byte record with the `0x02` delimiter. Tested
  byte for byte against the RFC's appendix A example (whose `Content-Length: 145` header is
  one more than its 144-byte body).
* **VAPID.** RFC 8292 ES256 JWT, `aud` = the endpoint's origin, `exp` 12 h, `sub` =
  `[push] subject` (default `base_url`; `mailto:` or `https:`), header
  `Authorization: vapid t=…, k=…`.
* **Endpoints.** Accepted only as `https://` on port 443, without credentials, naming a
  DNS host (no address literal, `localhost`, `.local`, `.internal`, `.ts.net`) on the
  allowlist (`fcm.googleapis.com`, `android.googleapis.com`,
  `updates.push.services.mozilla.com`, `push.services.mozilla.com`, `web.push.apple.com`,
  `*.push.apple.com`, `*.notify.windows.com`; `[push] endpoint_hosts` replaces it,
  `allow_any_host` drops it). Checked when subscribing and again before each send; the
  connection goes through the SSRF guard of §17.12 (resolved addresses checked at dial
  time, private, loopback, CGNAT, link-local refused) and follows no redirect.
* **Sending.** A queue (256) and one worker, never on a request path: per device up to
  three attempts (2 s, 10 s, or `Retry-After` up to a minute) on a transport error, 429 or
  5xx, 20 s each; 404/410 delete the subscription (`push_prune`); other errors are kept as
  `last_error`. TTL one hour, `Urgency: high` for approvals.
* **Payloads.** `{"title","body","url","tag"}` only: "Approval needed" with the chat's
  title (60 characters; "A chat in mado waits for your decision." without one), the path
  `/s/{id}?approval={id}` (plans: `?plan=`), or "Reply ready" with `/s/{id}` after the turn
  that follows an approval, sent only when nobody has the session's stream open.
* **Service worker.** `push` shows the notification (title, body, tag, the 192 px icon);
  `notificationclick` focuses an open mado window and asks it to route to the path
  (`postMessage`), else opens a new one; only same-origin paths are used. The caching rules
  of §29.9 are unchanged.
* **CSP: unchanged.** The SPA's fetches are same-origin; the push service is called by the
  hub, never by the page.

### 31.10 UI

* **The card** (`components/toolapproval.js`), one for every request: the risk as a word in
  a label (Payment and Credential in their own colours with a thick edge and a one-line
  warning, so the class never relies on colour alone), the title, the detail fields and
  text as plain text, the tool, the expiry, and while pending the scopes as radio chips
  (once / for this chat / for N minutes; with a line saying what a grant covers) with
  Approve, and Reject which opens an optional reason. Afterwards the state, the scope, the
  reason or the outcome. States merge so they never move back (the decision's answer can
  arrive after the SSE event that finished the request). A notification or the pending
  list opens `/s/{id}?approval={id}`, which scrolls the card into view and highlights it.
* **Approvals** (`/approvals`, a sidebar row with a count badge while something waits,
  §41.1): the waiting requests (and plans) across chats as cards with
  "Open to decide", and recent decisions. The count refreshes with the session list and on
  every `tool_approval` event.
* **Grants**: "Allowed without asking" in a chat's details panel, each with tool, key,
  until when, and Revoke.
* **Settings → Notifications**: what a notification contains, then for this device: not
  supported (on an iPhone outside the Home Screen app: how to add it), blocked (where to
  allow it), on (Send test notification, Turn off on this device) or off (Turn on, which
  asks for permission straight from the tap, as iOS requires); and the devices with the
  last delivery or error, Test and Remove. An existing browser subscription is posted
  again on load, so a pruned or changed one comes back.

### 31.11 Security rules

* Only the decision route (owner, CSRF, Origin) or the expiry sweep resolves a request; no
  tool result or model output can. A second tool call makes a second request.
* The detail is text everywhere; the model's words never reach the DOM as HTML.
* Payments and credentials are once only in `Normalize` and again in the decision and the
  grant match.
* The hub calls only endpoints the browser supplied, after validation, through the guard.
* Notifications carry no detail, amount, URL or credential.
* Audit rows never include the detail body or the reason text.

### 31.12 Left out

* Approval for code sessions (they have their own approvals, §18) and for the MCP relay.
* Grants across sessions or for the owner's whole account.
* A real push delivery test: headless Firefox cannot reach a push service here; delivery
  is covered by tests against a fake push service (encryption, VAPID, retries, pruning).
* Deciding from the notification itself (actions on the notification): a decision needs the
  card's detail on screen.
* Migrating the plan card (§31.6).

### 31.13 M28 notes (2026-11-22)

Checked with the Go tests (`-race` for `internal/hub`, `internal/chat`,
`internal/webpush`, `internal/approval`, `internal/records`, `internal/render`,
`internal/tools`) and a scratch hub (`--local-login`, the demo tool, a fake Messages API
that calls it on "demo: …") driven in headless Firefox at 390 px and 1440 px, light and
dark: the pending card, approve once, approve for the chat and a second call without a
card, the grants list and Revoke, reject with a reason, a reload restoring the states, the
pending list with the sidebar count, opening a card from the list, the notifications card,
and payment and credential cards. No horizontal scroll at 390 px, no page errors or CSP
reports; the updated service worker activates and caches only the versioned files and the
shell. Found while doing it: the decision's HTTP answer could overwrite the SSE `done`
with `running` (fixed by the monotonic merge).

## 32. Credential broker for the browser (M29, decided 2026-11-22)

**Why.** A later milestone gives chat sessions a real Chromium on a dedicated VM where a
mado worker runs, and the model drives it. Sites need logins, and the owner keeps them in
Bitwarden. M29a builds the broker that types a login into that browser without the model,
the hub or anything the hub stores ever holding the secret. The browser itself (CDP, the
real typing) is the browser milestone; M29a defines the boundary to it and tests against a
fake.

### 32.1 Threat model

* **The model** sees item references (ref, display name, origins, whether there is a
  one-time code) and outcome notes. It can ask to sign in; it cannot approve, cannot pick
  the origin (the page decides, the worker re-checks), and never sees a password, TOTP code,
  seed or (unless the owner opts in per account) a username.
* **The hub** sees the same plus a masked username on the card, and records who approved
  which ref for which origin and the outcome. No frame, table, log, event or SSE message
  carries a secret, because none ever reaches it.
* **A malicious page** cannot obtain a fill for another site: the worker compares the top
  frame's origin with the approved one and with the item's URIs (Bitwarden's match
  types) right before typing, and refuses a page that moved meanwhile (`navigated`). A
  look-alike domain fails the base-domain match.
* **A compromised hub** can send `vault_fill` without an approval for any account on a
  worker it reaches, but only into the page that user's browser shows, only on an origin
  the item allows, at most `vault_releases_per_hour`, and every release lands in the
  worker's own log. It never receives a secret over the wire. Once the browser milestone
  lets the hub drive the browser, a compromised hub can navigate to the real site, have it
  filled and read the field back; the collection's scope is then the limit, so share only
  what the agent should reach.
* **A compromised worker VM** has the agent accounts' master passwords and API keys, so
  everything in their collections. The owner's personal vault stays out of reach: the
  broker logs in as a separate agent account (§32.2).

### 32.2 Bitwarden setup (the owner)

Per mado user who wants sign-ins (family members' logins never mix):

1. Create a separate Bitwarden account for the agent (its own e-mail and master password).
2. In an organization the owner controls (a free two-person organization is enough for
   sharing), invite the agent account, have it accept, and **confirm** it (Members →
   Confirm; an unconfirmed member sees nothing). Create one collection for it, say
   `mado-alice`, and give the agent "Can view". Not "Can view, except passwords": with
   it the CLI shows `password: null` and `totp: null`, so every release would be
   refused (`not_login`; `mado vault check` says why). Put the logins the agent may use
   into that collection (an item moved into an organization belongs to it; copy it if
   the personal one should stay). Turn master-password re-prompt off on those items.
3. TOTP: `bw get totp` works when the agent account has Premium, or, without Premium,
   for an organization item whose organization has TOTP in its plan (`useTotp`, read
   from the CLI's source; the plans that include it are Bitwarden's to say). Otherwise
   a release of an item with a seed fails with `totp_failed`; logins without one work on
   any plan. Vaultwarden grants Premium to every account, so there it always works.
4. The agent's personal API key: in its web vault, Settings → Security → Keys → View API
   key gives `client_id` (`user.<account id>`) and `client_secret` (Vaultwarden serves
   the same web vault; the page calls `POST /api/accounts/api-key`). The API key login
   asks for no second factor. Rotating the key there stops the old one at the next
   release.
5. Note the collection id (the web vault's URL while the collection is open, or `bw list
   collections` as the agent) and the organization id.
6. On the browser VM: install the official Bitwarden CLI, the native Linux build from the
   vendor's GitHub releases (`bw-bit-linux-<version>.zip` since 2026.11, before that
   `bw-linux-<version>.zip`; verify the published SHA-256), unpack `bw` to, say,
   `/usr/local/bin/bw` or `~/.local/bin/bw` and set `bw_bin` if it is not on the
   worker's `PATH`. The tested version is in §32.11; the npm and snap builds were not
   tested. Write the vault file (§32.4, mode 0600), set `vault_file` in `worker.toml`,
   run `mado vault check`, restart the worker.
7. A self-hosted server must be reachable over **https** (the CLI refuses `http://`, even
   on loopback). With a private or self-signed CA, set `ca_file` for the account (the
   CLI reads only `NODE_EXTRA_CA_CERTS`; `SSL_CERT_FILE` and the system store's
   additions are ignored). The EU cloud is `server = "https://vault.bitwarden.eu"`.

Revocation: remove the item from the collection (it is gone at the next release, which
always logs in and syncs first), remove the agent from the organization, rotate the
agent's API key, or change its master password (then the vault file must be updated).
Each takes effect at the next release, since nothing stays logged in between releases.

### 32.3 Decisions

| Topic | Decision | Reason |
|---|---|---|
| Where | The broker runs in the worker on the browser VM | Secrets are fetched and used where the browser is and never travel to the hub |
| Scope | A separate agent account per mado user, member of one collection the owner shares | Cryptographic, not cosmetic: the personal vault is not reachable; revocation is a collection edit |
| Model's view | Opaque refs (the Bitwarden item id), display names, origins, "has a one-time code" | Enough to pick a login; nothing secret |
| Approval | Every release is a §31 request, risk `credential`, once only, 5 minute TTL | Grants are never allowed for credentials (§31.1); a short TTL keeps the card close to the page it describes |
| Origin | The worker reports the page's origin for the card and re-checks the top frame against the approved origin and the item's URIs before typing | The hub cannot be trusted to have checked, and the page may move |
| At rest | Logged out: log in and unlock inside an approved release (or `mado vault check`), lock and log out right after | Logged in, the CLI's `data.json` holds the API client secret in clear, an access token and the encrypted vault; logged out it holds none of them (§32.11) |
| Listing | From a metadata cache on the worker, refreshed by every release and by `mado vault check`, never by unlocking on demand | Listing never puts the master password to use; a hub request alone never unlocks |
| Usernames | Per account: `masked` (default: the card shows `a•••@•••.org`), `card` (the card shows it), `model` (the listing shows it too) | A username is often the e-mail; the owner decides how far it travels |
| CLI | The official `bw`, argv only, no shell, a fresh environment, secrets by environment variable, `--response` on every command | No new dependency, no secret on a command line; one JSON answer per call, errors included, instead of English text mixed with stack traces |
| Sync | Every release syncs before fetching the item; a failed sync fails the release | A removed item must not be filled from a stale local copy |
| Reprompt | Items with "master password re-prompt" are refused | The owner asked Bitwarden for more than a click |
| Regex URIs | Refused with `match_unsupported` | Bitwarden's regex dialect is JavaScript's; not worth the risk in M29a |

### 32.4 Worker configuration

```toml
# worker.toml
vault_file = "~/.config/mado/vault.toml"   # turns the broker on
# bw_bin = "bw"                             # default: bw on PATH
# vault_dir = "~/.local/state/mado/vault"   # per-account bw data, listing caches, release log (0700)
# vault_releases_per_hour = 10              # per mado user
```

```toml
# ~/.config/mado/vault.toml, written by the worker's owner, mode 0600
[[account]]
name = "alice"                       # a-z 0-9 _ -: the data directory, `mado vault check --account`
user = "alice@example.org"           # the mado user: the e-mail the hub knows, or the OIDC sub
client_id = "user.0123…"             # the agent account's API key
client_secret = "…"
master_password = "…"
collection_id = "<uuid>"             # the collection shared with the agent
organization_id = "<uuid>"           # optional: also require the organization
# server = "https://vault.example.org"  # self-hosted Bitwarden or Vaultwarden, https only; default bitwarden.com
# ca_file = "/etc/ssl/private-ca.pem"   # PEM the CLI trusts for server (NODE_EXTRA_CA_CERTS)
# username = "masked"                # masked | card | model
```

The worker refuses the feature (an error in its log, no `vault` capability) when the file
is not a regular file of the worker's user with mode 0600 or narrower, an entry is
invalid, two entries name one user, or `bw` is not found. The file is read again for every
release, so secrets are not held between releases and a rotated key needs no restart.
Layout of `vault_dir`: `<name>/bw/` (the CLI's `BITWARDENCLI_APPDATA_DIR`, also its
`HOME`), `<name>/items.json` (the listing cache), `<name>/lock` (flock against a parallel
`mado vault check`), `releases.log`.

`mado vault check [--account name]` prints the CLI version and each account's server and
collection, logs in, unlocks, syncs, checks that the agent sees the collection (the CLI
lists an unknown collection id as empty, not as an error) in the configured
organization, counts the visible logins (with TOTP, with re-prompt, without a password),
writes the listing cache, locks and logs out again; it prints no secret, and for each
failure a `fix:` line saying what to change (API key, master password, `ca_file`,
network, collection access). It is also the owner's explicit refresh of the listing.
`mado vault log` prints the release log. Against the test server it printed:

```
bw 2026.11.1 at /tmp/mado-bw/cli/bw
account alice (mado user alice@mado.test)
  server: https://127.0.0.1:34325
  collection: 08cb418b-2704-4f7f-b257-97613e2c3b85
  usernames: masked
  ca_file: /tmp/mado-bw/ex/tls/ca.pem
  login and unlock: ok
  sync: ok
  collection "mado-agent" in organization 97dc0bd6-16b9-4bfb-acab-ab8e7bdeafd6: visible
  visible logins: 10 (2 with TOTP); listing written
  note: 1 login(s) ask for master password re-prompt and are refused; turn the re-prompt off on items the agent may use
  note: 1 login(s) show no password and are refused: either none is saved, or the agent's access to the collection is "Can view, except passwords" (it must be "Can view")
  locked and logged out again
```

### 32.5 Frames

Capability `vault` in `hello`; the hub sends broker frames only to such a worker and
matches results to the machine it asked.

| t | direction | payload |
|---|---|---|
| `vault_status` | worker → hub | `users[{user, filler}]` after `hello` and whenever a browser attaches or detaches |
| `vault_list` | hub → worker | `request_id`, `user`, `origin?` |
| `vault_prepare` | hub → worker | `request_id`, `user`, `session_id`, `ref` |
| `vault_fill` | hub → worker | `request_id` (= the approval id), `user`, `session_id`, `ref`, `origin` |
| `vault_result` | worker → hub | `request_id`, `ok`, `code`, `items[{ref, name, origins[], has_totp?, username?}]` (list), `item`, `origin` (prepare) |

`user` is the vault file's string the hub matched against the session owner's sub or
e-mail; the worker looks up that one account and nothing else. A test walks every frame
type and fails on a text field whose name looks like a credential (password, totp, secret,
session key, client id, master, notes, fields, seed).

Hub config: `[vault] enabled` (default true) and `releases_per_hour` (default 10).

### 32.6 Tools

Offered to chat sessions (not the concierge) only while a vault worker that lists the
owner **and has a browser attached** is online; with none, neither tool exists for the
model, so nothing half-working is offered. In M29a production workers never have a
browser, so the tools stay hidden until the browser milestone.

* `site_logins(origin?)`: the owner's item references from the worker's listing cache,
  filtered by origin with the match rules of §32.7 (starts-with and exact URIs count by
  their origin), as JSON `{"logins":[{ref, name, origins, has_totp, username?}]}`.
* `site_login(ref)`: asks the worker (`vault_prepare`) for the item's name and username
  form and the browser's current top-frame origin; refuses at once (no card) when the item
  is gone, a reprompt item, or the page does not match. Otherwise an approval request:
  title "Sign in to <host> with <name>", fields Login, Username (masked unless the
  account allows more, "(not shown)" when the listing has none), Typed into (the origin),
  One-time code, Browser on (the machine), risk `credential`, once, TTL 5 min, timeout
  90 s, replace key `site_login:<ref>`. The continuation holds ref, name, origin, machine
  and vault user only.

### 32.7 The release

On approval the handler calls `sendVaultFill`, the only code that sends `vault_fill`. It
sends nothing unless the request is a `site_login` request in state `running`, decided by
the owner (not a grant), scope `once`, risk `credential`, decided before its expiry and
less than 2 minutes ago, the machine is online and still lists the owner's account, the
owner is under `releases_per_hour`, and no release row exists for the approval id (the
`vault_releases` primary key makes it single use). The worker then, for that account
only:

1. refuses a request id it has seen (kept in memory and recovered from its release log at
   start), and counts the release against its own hourly limit;
2. writes a `started` line to its release log (no log, no release);
3. asks the browser for the top frame's URL: no browser `no_browser`, another origin
   `navigated`;
4. takes the account's lock, reads the vault file, `bw status`; `bw logout` if a previous
   run was interrupted while logged in; `bw config server` (if set and different), `bw
   login --apikey`, `bw unlock --passwordenv …` (each with `--response`);
5. `bw sync` (failure ends the release), rewrites the listing cache from `bw list items
   --collectionid`, `bw get item <ref>`; checks the item is in the collection (and
   organization), a login with a password, without reprompt;
6. checks the top frame again (origin unchanged, URL matching the item's URIs), gets the
   TOTP with `bw get totp` if the item has a seed, checks the top frame a last time and
   calls `Filler.Fill`;
7. zeroes the credential, `bw lock`, zeroes the session key, `bw logout` (also when an
   earlier step failed or timed out), logs the outcome.

Against a local server each `bw` call took 0.25 to 0.45 s (unlock, with PBKDF2 at 600 000
iterations, the slowest; `list items` of 1 011 items 0.36 s), a whole release about
2.3 s; the per-call timeout stays 45 s and the release timeout 60 s for slower links.

URI matching follows Bitwarden's match types, a little stricter: default and `domain`
compare registrable domains (`golang.org/x/net/publicsuffix`), `host` the host and port (a
URI without a port means the default port), `starts_with` the URL prefix and the same
origin, `exact` the whole URL, `never` is skipped, `regex` is refused; a page on plain
http matches only a URI saved with `http://`; non-web URIs never match.

The model's note says the login was filled into the origin, or why not, from a fixed text
per reason code; nothing the worker sends besides the code reaches the model.

### 32.8 Reason codes and audit

`ok`, `not_configured` (no account here for this user), `no_browser`, `no_listing` (run
`mado vault check`), `item_gone`, `not_login`, `reprompt`, `origin_mismatch`,
`match_unsupported`, `navigated`, `vault_login_failed` (API key), `vault_locked` (unlock
failed), `vault_unreachable` (network, or a failed sync), `totp_failed`, `fill_failed`,
`timeout`, `replay`, `rate_limited`, `bad_request`, `internal`; the hub alone uses
`not_approved` and `offline`. Each worker code has a test. A `bw` failure maps by its
kind: network and TLS to `vault_unreachable`, a refused API key (also when a sync reports
it) to `vault_login_failed`, a refused master password to `vault_locked`; an error text
mado does not know becomes the failing step's own refusal (`vault_locked` for unlock,
`vault_unreachable` for sync, `internal` for get item, `totp_failed` for get totp),
never a fill.

The hub keeps `vault_releases(approval_id, owner_sub, session_id, machine_id, vault_user,
ref, item, origin, decided_by, code, sent_at, finished_at)` and audit rows `vault_release`
(session, approval, ref, origin, code) and `vault_release_refused`, besides the §31 rows
that say who approved. The rows outlive the session. The worker's `releases.log` has one
JSON line per attempt (`started`) and per outcome: time, mado user, account, request id,
item id, origin, outcome. Neither holds a secret.

### 32.9 Memory and residual risks

Secrets are `vault.Secret` byte slices, decoded straight from the CLI's JSON output into
fresh bytes, and overwritten after use, as are the CLI's output buffers (read without
`io.Copy`'s own buffer). What Go does not let mado overwrite: the strings the TOML parser
makes from the vault file, and the `KEY=value` strings `os/exec` needs for the child's
environment (the API key, the master password, the session key). They become garbage at
once and are left to the collector.

Measured with bw 2026.11.1 (§32.11):

* **Command line.** Nothing secret: argv holds commands, item and collection ids, the
  server URL and the *name* of the password variable. The integration test records
  every argv and scans it.
* **Environment.** Each secret goes only to the call that needs it (the API key to
  `login`, the master password to `unlock`, the session key to the calls after it).
  `/proc/<pid>/environ` of a running `bw` is mode 0400 and owned by the worker's user:
  any process of that user (and root) can read it while the call runs, about 0.3 s. The
  same user can read the vault file anyway, so this adds no reader; run the worker as a
  user of its own on the VM.
* **Data directory.** Logged in, `data.json` (mode 0600) holds the API client secret in
  clear, an access token, the master-key-wrapped user key and the encrypted vault (an
  offline guessing target for the master password); while unlocked, also the user key
  encrypted under the session key (`__PROTECTED__…`). The session key itself lives only
  in `BW_SESSION`. After `lock` the protected key is gone; after `logout` the token, the
  API key, the keys and the vault copy are gone too, leaving the server URL, an app id
  and settings. Hence lock and logout after every use. Nothing is written to `HOME` or
  the working directory.
* **Concurrency.** The CLI takes no lock on `data.json`: two unlocks race and the later
  one makes the earlier session key useless ("Vault is locked."); reads and syncs side
  by side did not corrupt the file in tests. The account's mutex and `flock` serialise
  every use, including `mado vault check` beside the worker.
* **Core dumps.** The broker sets the soft `RLIMIT_CORE` of the worker to 0 at start;
  `bw` children inherit it. Swap can still hold pages of either process (an encrypted
  swap on the VM closes that).
* **The listing cache** holds names, URIs and their match types, the TOTP and re-prompt
  flags, "no password", and usernames only in the account's policy form; it never held
  a secret in the integration test's scan.
* **Unchecked here:** the official cloud's own error texts (only fragments common to both
  are matched; an unknown text refuses), its rate limits on API-key logins (one per
  release), and whether it e-mails the owner about them (the CLI keeps one device id
  across logouts, so it should not count as a new device).

Out of the broker's hands: after a fill, a script on the page (the site's own, or one it
loads) can read the form fields; screenshots of the page may show a username; the site
itself receives the password, as it would from a person. The browser milestone must keep
screenshots and DOM snapshots that go to the model free of filled fields.

### 32.10 Left to the browser milestone

* The real `vault.Filler` over CDP: top frame only, the form's fields, typing the
  username, password and code, never exposing them to the model's DOM or screenshots;
  registering it with `Daemon.Fillers().Set(user, f)` (which resends `vault_status`).
* Which browser belongs to which chat session; the registry is keyed by mado user now.
* A browser-only VM: `worker.New` still requires tmux and `claude`.

### 32.11 Facts about `bw`, checked against a real install

M29a was written against a fake `bw` from the CLI's documentation. On 2026-12-01 the
wrapper ran against the official CLI and a real server; every flag and variable is still
in one block in `internal/vault/cli.go`, and the fake (`vaulttest`) now copies what the
real CLI printed. Tested with:

* **bw 2026.11.1**, `bw-bit-linux-2026.11.1.zip` from the vendor's GitHub release
  `cli-v2026.11.1`, SHA-256 `4c074b8d7a4365075d6628a224f65f29e6797d806b0896850973997464346622`
  (the asset digest the release publishes). Since 2026.11 each platform has a `bw-bit`
  build (the former `bw-linux`) and a `bw-oss` build; only `bw-bit` was tested.
* **Vaultwarden 1.37.5**, `vaultwarden/server@sha256:4fe17f415f90087377d37c755e0ea3cf189dcc6794e49cdd2a9adbb4937d9e1f`,
  on a loopback port with a throwaway CA. The official cloud was not contacted.

| # | Assumed | Observed | Changed |
|---|---|---|---|
| 1 | `--nointeraction` accepted by every command; `BW_NOINTERACTION=true` too | Yes, by all eleven commands used; the variable is read as well | No |
| 2 | `bw status`: one JSON object with `serverUrl`, `lastSync`, `userEmail`, `status`; no session needed | Yes, plus `userId`; logged out it has neither `userEmail` nor `userId`; with a valid `BW_SESSION` it says `unlocked`, without one `locked`. With `--response` it sits in `data.template` | `--response` everywhere |
| 3 | `login --apikey` reads `BW_CLIENTID`, `BW_CLIENTSECRET` | Yes. It also syncs, prints a session key that unlocks nothing, and stores the client secret in clear in `data.json` while logged in | Log out after every use |
| 4 | A refused key says `client_id or client_secret is incorrect` | Vaultwarden: `Incorrect client_secret`, `Invalid client_id`, `Invalid API Key; Organization API Key currently not supported` (a malformed id), `client_id is required.`; a sync with a revoked stored key: `Syncing failed: Incorrect client_secret` | Matched on `client_id`, `client_secret`, `invalid api key`, `invalid_client`, `invalid_grant` |
| 5 | `unlock --passwordenv NAME --raw` prints only the session key | Yes (88 base64 characters); with `--response` the key is `data.raw` | `--response`, read `data.raw` |
| 6 | A wrong password says `Invalid master password.` | `Cryptography error, The decryption operation failed`, exit 1, plus Rust `ERROR bitwarden_crypto…` lines on stderr. An unset variable: `Master password is required…` | Matched for `unlock` only; unset variable is an unknown error |
| 7 | sync, list, get, get totp, lock take `BW_SESSION` | Yes. `sync` needs only the login, not the session (it works while locked). A bogus or older key answers `Vault is locked.`; a new `unlock` makes every earlier key useless | Fake follows; no wrapper change |
| 8 | Item JSON: `id`, `organizationId`, `collectionIds`, `type`, `reprompt`, `name`, `login.username/password/totp`, `login.uris[].uri/match`, null match = default | Yes, but a default match is an **absent** key, not null. Also present, all decrypted: `notes`, `fields[]` (custom field values), `passwordHistory[]` (old passwords), `fido2Credentials`, `attachments`, `creationDate`, `revisionDate`, `favorite`, `object`. `login.totp` is the seed as saved (base32 or an `otpauth://` URL; `digits` and `period` are honoured). `collectionIds` lists only the collections the agent sees. Non-ASCII arrives as raw UTF-8. "Can view, except passwords": `password` and `totp` are null and `passwordHistory` is absent | Unused fields are still never decoded; a null password is marked in the listing and refused at once |
| 9 | Texts: `Not found.`, a text with `Premium`, network `ECONNREFUSED`/`ENOTFOUND`/`fetch failed`, `Vault is locked.`, `You are not logged in.` | Yes for these, but a login without a seed also answers `Not found.` to `get totp`; network errors read `FetchError: request to … failed, reason: connect ECONNREFUSED …` (`Syncing failed: …` for sync); an untrusted certificate `… reason: unable to verify the first certificate`; a plain-http server `Insecure URL not allowed. All URLs must use HTTPS.`; `Premium status is required to use this feature.` (from the CLI's source; never seen on Vaultwarden, which grants Premium). Without `--response` the reason goes to stderr together with stack traces of a failed config fetch, so a text match could pick the wrong one | `--response` envelopes; matching is per call and on stable fragments; TLS is its own kind; an unknown text is `unknown` and refuses |
| 10 | `config server` only while logged out | Yes: `Logout required before server config update.`; a trailing slash is dropped | No |
| 11 | `BITWARDENCLI_APPDATA_DIR` moves all state; `HOME` there too | Yes: one file, `data.json` (0600); nothing is written to `HOME` or the working directory even when they differ | No |
| 12 | A null match means domain; the account's default-match setting is ignored | The CLI has no default-match setting and prints no key for the default; Bitwarden's default is the base domain | No |
| 13 | `get item` of an organization item works after a sync; `list items --collectionid` includes items in several collections | Yes and yes; an unknown or malformed collection id lists `[]`, not an error | `mado vault check` verifies the collection with `bw list collections` |

Further facts found on the way:

* **HTTPS only.** The CLI refuses `http://` servers, even `127.0.0.1`. The vault file now
  accepts https only (it used to allow loopback http).
* **CA.** Only `NODE_EXTRA_CA_CERTS` adds a CA (`SSL_CERT_FILE`, also with
  `NODE_OPTIONS=--use-openssl-ca`, is ignored); a missing file is a warning on stderr,
  then the TLS failure. New per-account `ca_file`.
* **Proxy.** Only the lower-case `https_proxy` is honoured (`HTTPS_PROXY` is ignored), and
  `no_proxy`/`NO_PROXY` are ignored. The wrapper passes `HTTPS_PROXY` on as `https_proxy`.
* **Output.** Nothing but the JSON appeared on stdout with `--response` (no update notice:
  the CLI checks for updates only in `bw update`). stderr carries `Could not find data
  file … creating it instead.` on the first call, a `[UserKeyIdBackfillMigration]` line
  after login, stack traces when the server's config cannot be fetched, and Rust log
  lines.
* **Sync** without `--force` skips the download when the server's revision date is
  unchanged; Vaultwarden bumps it when an item leaves the agent's collection, and every
  release logs in afresh (which syncs fully), so the release still sees a removal.
* **Access tokens.** An expired token is renewed silently with the stored API key while
  logged in; mado's logout per use makes this moot.
* **Timings** (local server, 0.25 to 0.45 s per call; §32.7) and the on-disk and process
  findings are in §32.9.

### 32.12 M29a notes (2026-11-22)

`internal/vault` (the CLI wrapper, the vault file, the listing cache, matching, the
release log, the `Filler` boundary and the broker), `internal/vault/vaulttest` (a fake `bw`:
a test binary that mimics the JSON and error texts above, including the failure modes
locked, wrong password, not logged in, network error and timeout), `internal/proto`'s
vault frames, the worker's capability, frames and `mado vault check|log`, and
`internal/hub/vault.go` (tools, approval, `sendVaultFill`, `vault_releases`). Checked with
unit tests against the fake `bw` and a fake browser, the hub end to end through a worker
connection running the real broker (listing, card, approval, fill, note, audit, replay,
refusals, navigation, rate limit, offline), and scans of the hub's database file, the
model requests, the worker logs, the listing cache, the release log and every `bw` argv for
the fake secrets.

### 32.13 Real-CLI notes (2026-12-01)

`tools/bw-integration.sh` downloads the pinned CLI (checksum verified) to
`/tmp/mado-bw/cli-<version>`, pulls the pinned image and runs `TestIntegrationRealBW`
(`internal/vault/integration_test.go`), which is skipped with a message unless
`MADO_BW_INTEGRATION=1`, `MADO_BW_BIN`, Docker and the image are there; `MADO_BW_BULK=<n>`
adds logins for timing, `MADO_BW_KEEP=1` keeps the scratch directory. The helper
`internal/vault/vaulttest/vwtest` starts Vaultwarden (`--user` of the caller, data and
certificates under the scratch directory, port on 127.0.0.1), registers an owner and an
agent account with client-side keys as the web vault does, reads the agent's API key
from the endpoint behind "View API key", creates the organization, confirms the agent,
and makes a "Can view", a "Can view, except passwords" and an owner-only collection with
items for every case (match types, TOTP seed and `otpauth` URL, re-prompt, no password,
a note, a card, Japanese text, long notes and custom fields, password history, an item
in two collections, a personal item). The test runs check, listing, prepare and
releases through the broker with a fake `Filler` (TOTP codes checked against the seed),
then the refusals, an item changed and one removed between card and release, a deleted
item, two releases and a check at once, wrong master password, wrong and rotated API
key, untrusted certificate and server down (each with `mado vault check`'s fix line),
and finally scans every file the run wrote, the CLI's `data.json` included, for every
secret and session key.

## 33. Knowledge: pages, maps and marks (M30, decided 2026-12-01)

A personal knowledge system inside mado, written mostly by models and corrected by a
person. **Pages** explain things; **items** are the concepts; **maps** place items in a
tree per subject or project; **marks** record what the person has read and how well they
can recall it; **provenance** says which session wrote, read or discussed what. Single
user for now, but every table carries `user_id` and every store method takes the user, so
nothing assumes one user. This section is the contract the parallel tracks (§33.12) build
against; when code and this section disagree, the code is fixed or the section is amended
in the same change.

### 33.1 Decisions

* **The database is the source of truth; pages are HTML in a fixed vocabulary.** A page is
  a row (id, path in a virtual folder tree, title, type, HTML, version, label). Its HTML
  uses only `docs/page-vocabulary.md` (normative): a small set of elements whose meaning a
  checker can verify, that a phone can render, and that becomes clean light text for
  models. Markdown was rejected: no addressable sections, no figure descriptions, no
  inert widgets.
* **Sections are the unit of everything.** A section has a stable `id`, a `data-role`
  with a fixed short nominal heading (概要, 要点, 定義, 背景, 仕組み, 例, 注意点, 対象,
  比較の軸, 使い分け, 目的, 手順, 実行例, 例外, 出典; 関連 is generated) and optional
  `data-item`. Map nodes link to sections, edits patch sections, read marks and provenance
  are per section. 要点 are complete statements that give the minimum understanding on
  their own (3 to 6 of them; outside that count the checker warns, 2026-12-04).
* **Page types are declarative.** One embedded TOML file per type (like record types,
  §29.2) with the ordered skeleton of roles and their headings: `concept`, `comparison`,
  `procedure` now; a project type (目的, 要件, 設計案, リスク, マイルストーン, 参照) is a new
  file, not Go code.
* **Every change is a version; edits are section patches guarded by versions.** A save
  writes the full HTML as a new page version and gives every section whose own content
  changed the new page version as its section version. A model patches sections naming the
  version it read; a stale version is refused with the current one, so two writers never
  silently overwrite each other. The checker runs on every save; nothing unchecked is stored.
* **Items are independent of maps and pages.** An item has an id, Japanese and English
  labels, an optional gloss and a home map (where it was first placed). Pages say which
  item they describe (`data-item`); the item links are derived from the HTML on every save,
  so many items legitimately have no page yet (未作成).
* **Maps are flat sheets with stable positions.** One sheet per subject or project, a tree
  of placements with group kinds, cross-links, and positions on a global row grid that
  growth never reshuffles (§33.6). A full re-layout is a deliberate, rare new edition
  shown beside the old one with stability metrics before it is adopted.
* **Marks are per-user state, never page content.** 既読 per section and section version,
  理解 per item set only when recalling, reading position and bookmarks; last write wins by
  the client's timestamp, so an offline phone can queue marks and sync later.
* **Access control is enforced in the hub's tool layer, never by prompt.** Labels on pages,
  record types and map branches (`normal`, `ask`, `never`), per-session scopes and
  per-provider rules decide what a model may read (§33.9).
* **Structure needs consent, content does not.** A model's structure changes to a map
  (adding, moving, removing placements, changing group kinds, cross-links) go through the
  approval mechanism of §31; adding or editing page content does not, because every
  content change is versioned, attributed and reversible.
* **The system prompt and tool list stay byte-stable.** Everything the model learns about
  the knowledge base arrives in tool results (outline, subtrees, sections, search), so the
  prompt cache survives and nothing is pushed into the context unasked.

### 33.2 Identifiers

| thing | id | rule |
|---|---|---|
| item | `vm-tlb` | `[a-z0-9][a-z0-9-]{0,63}`, unique per user, immutable |
| map | `ca` | same rule, unique per user |
| page | `tlb` | same rule, unique per user, immutable; the path can change |
| page path | `講義/CS6290/仮想記憶/TLB` | segments joined by `/`, none empty or padded, ≤ 100 characters each, ≤ 400 in all; unique per user; the folders are the prefixes |
| section | `tlb-miss` | `[a-z][a-z0-9-]*`, unique in its page |
| placement | (map, item) | an item is placed at most once per map |
| session | any string | a mado session id or a Claude Code session id |

Times are Unix milliseconds. `page:ID` links use the page id, never the path.

### 33.3 Pages, versions, patches and the reader view

* **Vocabulary**: `docs/page-vocabulary.md`, including attachments (`a href="attachment:NAME"`)
  and typed references in 出典 (`cite data-kind data-ref`: issue, pr, paper, book, web,
  session).
* **Save pipeline** (`Store.CreatePage`, `ApplyPatches`, `ReplacePage`; one transaction):
  splice (patches only) → `PageChecker.Check` (errors refuse the save, warnings are
  returned) → compare each section's own-content hash with the stored one → new page
  version row (full HTML, author, session, summary, changed section ids) → section index
  rows (changed and new sections get the new page version as their version, removed rows
  are deleted) → the FTS index (triggers) → item links and refs replaced → one provenance
  event (`created` or `edited`, the changed sections). A save that changes no section
  writes nothing and returns the current versions.
* **Section version** = the page version that last changed the section's own content
  (nested sections excluded, so editing a `part` does not make its parent unread). It is
  therefore unique and increasing per page, and a deleted id that comes back cannot match
  an old read mark.
* **Patches** (`SectionPatch`): `replace` {id, version, html}, `delete` {id, version},
  `insert` {after | parent, html}; html is exactly one `section` element. Applied in order,
  all or nothing. A stale version fails with `StaleError{Current: {id: version}}`, an
  unknown id with not found, a rejected result with `CheckError{Problems}`.
* **Whole-page replace** (the person's editor) is guarded by the page version
  (`StaleError` key `""`).
* **Creating from a skeleton**: a page created without HTML gets its type's skeleton
  (required sections with their headings and empty bodies; the pages track fills this in
  the route).
* **Reader view** (`ReaderView`): the light text models read: `# title {#page}`, a line
  `種類 | 項目 | properties`, `## heading {#id role=… item=…}` per section, 要点 numbered,
  TeX kept as `$…$`, figures and widgets as `[図: caption] description`, record embeds as
  their rows (subject to §33.9), references as `[kind: ref] text`, then the generated 関連
  block per map. Whole page or one section, capped and paginated (§33.10).
* **Widgets** are `template data-widget` rendered only inside
  `<iframe sandbox="allow-scripts">` loading the hub's widget host (§33.18), whose policy
  and a CSP meta tag of `default-src 'none'` keep them from the network and the page.
* **Attachments** (PDF) are hub files (§17) referenced by `kb_attachments`; their content
  is never part of the reader view.

### 33.4 Tables (`internal/kb`, created by `kb.Migrate`)

```
kb_items(user_id, id, ja, en, gloss_ja, gloss_en, home_map, meta JSON, created_at, updated_at)
        PRIMARY KEY(user_id, id)
kb_maps(user_id, id, title_ja, title_en, root_item, arrangement hybrid|blocks, state draft|frozen,
        edition, hues JSON {region item: degrees}, layout JSON (the layouter's parameters),
        created_at, updated_at, frozen_at)                          PRIMARY KEY(user_id, id)
kb_placements(user_id, map_id, item_id, parent ('' = root), ord, grp, axis_ja, axis_en, trait_ja,
        trait_en, expect, region, block, depth, row NULL, col NULL, indent NULL, created_at, updated_at)
        PRIMARY KEY(user_id, map_id, item_id); INDEX(user_id, map_id, parent, ord); INDEX(user_id, item_id)
kb_map_regions(user_id, map_id, region, side, ord, row, col, rows, cols, shape JSON, reserved_rows,
        used_rows, overflow)                                        PRIMARY KEY(user_id, map_id, region)
kb_map_links(user_id, map_id, from_item, to_item, ja, en, created_at)
        PRIMARY KEY(user_id, map_id, from_item, to_item); INDEX(user_id, to_item); INDEX(user_id, from_item)
kb_map_editions(user_id, map_id, edition, arrangement, state proposed|adopted|discarded,
        snapshot JSON Layout, metrics JSON Metrics, created_at, decided_at)
        PRIMARY KEY(user_id, map_id, edition)
kb_pages(user_id, id, path, title, type, html, version, label, lead, item, created_at, updated_at)
        PRIMARY KEY(user_id, id); UNIQUE(user_id, path)
kb_page_versions(user_id, page_id, version, html, author_kind person|model, model, session_id, summary,
        changed JSON [section ids], at)                             PRIMARY KEY(user_id, page_id, version)
kb_sections(rid INTEGER PRIMARY KEY, user_id, page_id, section_id, parent, ord, depth, role,
        items (space-separated), heading, version, hash, html, text) UNIQUE(user_id, page_id, section_id)
kb_sections_fts                     FTS5 trigram over kb_sections(heading, text), kept by triggers
kb_item_links(user_id, item_id, page_id, section_id ('' = whole page))
        PRIMARY KEY(user_id, item_id, page_id, section_id); INDEX(user_id, page_id)
kb_refs(user_id, page_id, section_id, kind, ref, title)
        PRIMARY KEY(user_id, page_id, section_id, kind, ref); INDEX(user_id, kind, ref)
kb_attachments(user_id, page_id, name, file_id, mime, size, sha256, created_at)
        PRIMARY KEY(user_id, page_id, name)
kb_sessions(user_id, session_id, source mado|claude-code|editor|import, title, actor_kind, model,
        provider, started_at, ended_at)                             PRIMARY KEY(user_id, session_id)
kb_events(id INTEGER PRIMARY KEY, user_id, page_id, map_id, version, kind, actor_kind, model,
        session_id, summary, at)  INDEX(user_id, page_id, at); INDEX(user_id, session_id, at); INDEX(user_id, map_id, at)
kb_event_sections(event_id, user_id, page_id, section_id)
        PRIMARY KEY(event_id, section_id); INDEX(user_id, page_id, section_id)
kb_read_marks(user_id, page_id, section_id, version, state read|unread, at, updated_at)
        PRIMARY KEY(user_id, page_id, section_id); INDEX(user_id, updated_at)
kb_understanding(user_id, item_id, level unrated|unknown|vague|known, at, updated_at)
        PRIMARY KEY(user_id, item_id); INDEX(user_id, updated_at)
kb_positions(user_id, page_id, section_id, offset 0..1, at, updated_at)
        PRIMARY KEY(user_id, page_id); INDEX(user_id, updated_at)
kb_bookmarks(user_id, page_id, section_id, active, note, at, updated_at)
        PRIMARY KEY(user_id, page_id, section_id); INDEX(user_id, updated_at)
kb_type_labels(user_id, type, label, updated_at)                    PRIMARY KEY(user_id, type)
kb_branch_labels(user_id, map_id, item_id, label, updated_at)       PRIMARY KEY(user_id, map_id, item_id)
kb_session_scopes(user_id, session_id, scope, maps JSON, types JSON, updated_at)
        PRIMARY KEY(user_id, session_id)
kb_provider_rules(user_id, provider, subject_kind label|record_type|map|page, subject, effect, updated_at)
        PRIMARY KEY(user_id, provider, subject_kind, subject)
```

`kb_pages.lead` is the first 要点 as plain text, `kb_pages.item` the article's `data-item`.
`kb_sections.html` is the section's outer HTML (nested sections included), `text` its own
light text for search, `hash` its own-content hash. `kb_placements.region` is the depth-1
ancestor (the region itself for a region), `block` the depth-2 ancestor (the topic block),
both kept by the store. Marks: `at` is the client's time (last write wins), `updated_at`
the hub's (the sync cursor). A track adds tables or columns with `kb.AddSchema` from an
`init` in its own file (idempotent statements), never by editing `schema.go`.

### 33.5 Items, maps and placements

* **Group kinds** of a placement's child list: `plain` (default), `alternatives`
  (competing designs, one is chosen), `sequence` (ordered steps), `tradeoff` (exactly two
  opposed choices on a named axis, `axis_ja`/`axis_en` written `A ⇄ B`, optional shared
  trait `trait_ja`/`trait_en`), `parts` (together they make up the whole). Axis and trait
  are refused on other kinds. A kind may be set before the children arrive; a node that
  needs two kinds gets an intermediate node.
* **`expect`**: the expected final number of descendants, set on nodes that have or will
  have children, used to reserve rows (§33.6).
* **Tree operations** (`Store`): `InsertPlacement(spec, at)` (index among the siblings,
  `<0` or past the end appends; an empty parent makes the root, only on an empty map; the
  first placement of an item sets its home map), `MovePlacement(item, parent, at)` (the
  subtree moves; the root cannot; no cycles), `ReorderChildren(parent, order)` (a
  permutation), `RemovePlacement(item, subtree)` (with children only when `subtree`;
  cross-links, branch labels and region rows of removed placements go too),
  `UpdatePlacement` (kind, axis, trait, expect). Sibling order is kept dense (0..n-1).
  The store never computes positions: a new or moved placement keeps `row/col/indent`
  until the layouter's result is stored with `SetLayout`.
* **Soft limit**: 100 to 150 nodes per sheet; the map route returns a warning above 150,
  nothing is refused. The map view's banner advises splitting and, on a desktop with a node
  selected, offers 「…の領域を別の地図にする」: a new draft map (`<map>-<region>`) whose root is
  the selected node's region, with its subtree, groups, axes and inner cross-links, built
  with `POST /api/kb/maps` `root` and `…/structure` in chunks of 200; the original map is not
  changed (the items are shared, so understanding and pages follow).
* **One item, several maps**: the same item may be placed on several maps with different
  parents and siblings; what describes it (its page or section) is the same everywhere.

### 33.6 Layout, regions, hues and editions

**The grid.** Every node sits on a global grid of the sheet: `row` is an integer line of
one node height (the same in every language; only the pitch in pixels differs), `col` an
integer lane of one block width, `indent` an integer number of indent steps from the
lane's left edge (the renderer maps steps to pixels per group kind and language). Rows
and columns may be negative (hybrid territories above or left of the hub). Siblings are
laid out **vertically only**: inserting a sibling in the middle moves the later siblings
and what follows them in the block down by exactly one row, which cannot flip the
left/right or above/below order of any two existing nodes. Horizontal sibling rows are
forbidden for this reason; the one exception is a `tradeoff`, whose children (at most two;
a third is refused) share one row, the second one step past an axis halfway to the lane's
right edge. Its axis and shared trait are drawn on the parent's row, so a pair takes one
row and adding its second side pushes nothing. A trade-off nested in a side of another
pair is laid out as a list.

**Regions and blocks.** The root's children are regions (`region`), their children are
topic blocks (`block`). Reservations are implicit in the positions: a node's span ends
where its next sibling starts, and the free rows of a span are its reservation, sized from
`expect` by the initial layout and editions; `kb_map_regions.reserved_rows` and `used_rows`
are reports derived from the stored layout, not state. Growth first pushes within the
span (climbing to the enclosing span only while a span has no free row); when the topic
block itself is full, the later blocks of its lane move one row (a standing lane moves the
earlier ones up into its top slack), then the lane grows into free cells; only when no cell
is free do the regions in the way move down one row as a whole (reported). A region that
runs out extends outward and is flagged `overflow` for the next edition. Two arrangements
share the same interior layout of blocks: **hybrid** (the hub in the centre, territories on
`side` top/left/right/bottom ordered by `ord`) and **blocks** (newspaper-like tiling under
a masthead, `side` empty, `ord` the reading order). `shape` lists the heights in rows of
the region's regular lanes (hybrid from the heading outward, blocks left to right), then
detached pieces as `{col, row, rows}` (an annex, a lane in the page margin, a non-adjacent
outer lane); lanes are anchored at the region heading's position (§33.17). A region's
`row, col, rows, cols` are its bounding box. The arrangement is chosen per map and changes
only through an edition.

**Draft and frozen.** A draft map is re-laid out freely (`Layouter.Initial` after any
structure change). When its structure settles the person freezes it; from then on only
`Layouter.Place` moves nodes, by the steps above, until a new edition. Each step moves a
set of nodes by exactly one row, so a single insertion flips no order; over many
insertions a node can move several times and cumulative flips can occur (§33.17 measures
how often), so zero cumulative flips is not a general property.

**Editions.** `Layouter.Edition` computes a complete new layout (possibly in the other
arrangement); `ProposeEdition` stores it as the next edition number with `Metrics`
(`common`, `moved`, `mean_displacement`, `max_displacement` in rows, a lane counting as
the layouter's row-equivalent stated in its parameters, `max_item`, `order_violations` =
pairs of nodes whose left/right or above/below order flipped). The UI shows it beside the
current one; `DecideEdition(adopt)` writes the snapshot as the map's positions, sets the
map's edition number and arrangement and discards other proposals. A map starts at
edition 1.

**Hues.** Regions get hues (degrees) assigned once by `HueAssigner`: majority vote of the
hues the region's items have on earlier maps (the region item itself weighs more),
assignment maximising agreement, regions without votes get hues at least 40° from their
neighbours'. Stored in `kb_maps.hues` and never recomputed silently: only the person's
explicit "recolour" replaces them.

### 33.7 Marks

* **既読** (`kb_read_marks`): per (page, section), the section version read and `read` or
  `unread`. A section is unread when it has no mark, is marked unread, or its current
  version is newer than the marked one (新規 or 更新あり). The client sets it when a
  section has been read through, or by hand; the person's own edit or review counts as
  read (the pages track writes the mark with the save). "The person has seen what the AI
  wrote" is the same mark.
* **理解** (`kb_understanding`): per item, `unrated`, `unknown`, `vague` or `known` with
  the date; set only when recalling (recall mode, the map's side view, the control by a
  page title or a section a node points to), never by reading.
* **Reading position** per page (section, offset = fraction 0..1 of the section's
  height) and **bookmarks** on sections (`active` false is a removal kept for sync).
* **Sync**: `POST /api/kb/marks` applies a batch; per key the row changes only when the
  incoming `at` is not older than the stored one. `GET /api/kb/marks?since=cursor`
  returns every row written at or after the cursor and the next cursor; rows may repeat.
  The iPhone is a read-only client that may still set marks and bookmarks, queued offline
  and flushed later.
* **The map's node state** (`Store.NodeStates`): no page (未作成), has unread text (any
  unread section of the linked page, or the linked section unread), and the level. At fit
  zoom only three strengths show: known, vague, everything else (unknown and unrated look
  the same), with per-region tallies (`Store.Counts`).

### 33.8 Provenance

Every page change records who made it (`actor_kind` person, model or import; the model
name, never set for an import; the session) and which sections changed; sessions that **read** or **discussed** a page are
recorded too. Kinds: `created`, `edited` (written by the save), `reviewed` (the person
confirmed sections), `read` (a model's read through the tools), `discussed` (a session
talked about the page without changing it; written by the session ingest or the tools).
`"*"` as the sections of an appended event means every current section. Queries go both
ways: page → events and sessions (`PageEvents`, `SectionEvents`), session → events and
pages (`SessionEvents`), map → events (`MapEvents`), and the sessions that worked on a
project (`SessionsUnder(path prefix)`). `kb_sessions` registers sessions with title,
model and provider so views can name them without reading transcripts; the session-ingest
work fills it for Claude Code sessions, the pages track for mado and editor sessions.

**Item edits** (2026-12-04). Items are shared by every map and page, so a change of an
item's labels or glosses (`kb_item op=update` or `PATCH /api/kb/items/{id}`) keeps a row in
`kb_item_edits` (time, actor kind, model, session, the old and the new `ja`, `en`,
`gloss_ja`, `gloss_en`); an update that changes none of them writes no row. `GET
/api/kb/items/{id}` returns them as `edits`, and a page's History lists its item's edits as
"Item edited" lines (who, the session, `field: old → new`). A merge moves the source item's
edits to the target; deleting an item deletes them. Items are not part of a project
archive (§38.3: they stay, shared), so neither are their edits.

### 33.9 Access labels, scopes and provider rules

* **Labels**: `normal`, `ask` (the model's read becomes an approval request, once per
  session and subject), `never` (never returned to any model). On pages (`kb_pages.label`,
  default `normal`), on record types (`kb_type_labels`; without a row: `ask` for `stay`,
  `trip`, `weight`, `meal`, `workout`, else `normal`: `kb.DefaultTypeLabels`) and on map
  branches (`kb_branch_labels`). Branch labels inherit downward and only tighten: the
  effective label is the strictest on the path from the root
  (`EffectiveBranchLabel`). A page's effective label is the strictest of its own and the
  effective branch labels of every placement of every item it describes
  (`EffectivePageLabel`, with the reason).
* **Session scopes** (`kb_session_scopes`, default `normal`): `normal`; `restricted` to
  the listed maps (pages describing an item placed on one of them) and record types;
  `none` (no knowledge access); `unrecorded` (no knowledge access, no digest, invisible to
  other sessions' search).
* **Provider rules** (`kb_provider_rules`): per model provider (`anthropic`, or the name
  of a `[[chat.models]]` upstream), a rule on a label, a record type, a map or a page sets
  an effect label; the strictest applicable one counts. Example: `vllm / label / ask →
  never` keeps everything labelled `ask` (health and location by default) from an external
  open-weight provider.
* **Decision** (`Access.Check`): scope first (`none`, `unrecorded`, out of a restricted
  scope: deny), then the effective label, then the provider rules (strictest wins):
  `never` → deny, `ask` → ask (a §31 request, grantable for the session with grant key
  `kb_read:<page id>` or `kb_read:type:<record type>`), `normal` → allow. Search hits of a `never` page are
  omitted; of an `ask` page only id and title are listed.

### 33.10 Tools for models (contract for the ai-tools track)

The tool definitions are constants; nothing about the user's knowledge is in the system
prompt. Every result is text, at most 16 KB; a longer result returns its first part and a
handle `h-<random>` (valid for the session for one hour) that `kb_more` pages through.
Every read of page content goes through `Access` and appends a `read` event with the
sections returned.

| tool | input | output |
|---|---|---|
| `kb_outline` | `{}` | the compact outline of the user's maps: one line per node `id label parent group`, ranked (regions first, then by relations and recency), within 1 500 tokens (1 000 to 2 000), hidden subjects left out |
| `kb_map` | `{map, root?, depth?}` | the subtree as lines `id label parent group page#section version`, with cross-links |
| `kb_read` | `{page, section?, cursor?}` | the reader view of the page or section with `{#id}` anchors and each section's version |
| `kb_search` | `{q, limit≤20}` | hits: page id, title, section id, heading, the first 要点 (FTS5 trigram, LIKE for two-character terms) |
| `kb_records` | `{type, from?, to?, limit≤200}` | records as compact rows, subject to the type's label |
| `kb_page_create` | `{type, path, id, title}` | a page from the type's skeleton; its sections and versions |
| `page_write op=patch` (`kb_patch`) | `{page, patches: [SectionPatch], summary}` | the new versions, or the stale sections with their current versions, or the checker's problems |
| `kb_propose` | `{map, changes: [{op: insert\|move\|remove\|group\|link\|unlink, …}], reason}` | an approval request (§31, risk `other`, grant key `kb_structure:<map>`, session grants allowed); applied by the handler |
| `kb_more` | `{handle, cursor}` | the next part of a capped result |

The tools are offered to chat sessions through `kbTools` and to Claude Code sessions
through the MCP relay (another branch generalises the relay; the ai-tools track wires
them in after it merges). As built, with corrections: §33.19.

### 33.11 API (JSON; cookie auth and CSRF as §17.5)

Errors: `{"error": text}` with 400 (validation), 404, 409 (exists, in use; stale with
`"current": {section id: version}`), 422 (`"problems": [Problem]`).

Built in K0:

| route | answer |
|---|---|
| `GET /api/kb/items?q=` | `{items: [Item]}` |
| `POST /api/kb/items` `{id, ja, en, gloss_ja?, gloss_en?, meta?}` | 201 `Item` |
| `GET /api/kb/items/{id}` | `{item, placements: [Placement], contexts: [ItemContext], links: [ItemLink], understanding}` |
| `PATCH /api/kb/items/{id}` `{ja?, en?, gloss_ja?, gloss_en?, home_map?, meta?}` | `Item` (a new label refreshes the label widths of its maps) |
| `DELETE /api/kb/items/{id}` | 204; 409 while placed |
| `POST /api/kb/items/{id}/merge` `{into}` | the `into` `Item`: placements, cross-links and labels of `{id}` move to it and `{id}` is deleted; 409 while a page describes `{id}` (its `data-item`) or both are on one map; body `item:` links to `{id}` stay and show as 未作成 |
| `GET /api/kb/marks?since=` | `{marks: {read, understanding, positions, bookmarks}, cursor}` |
| `POST /api/kb/marks` `{read?, understanding?, positions?, bookmarks?}` (≤ 1000) | `{applied, stale}` |
| `GET /api/kb/marks/pages/{id}` | `{marks, unread: [section id]}` |
| `GET /api/kb/bookmarks` | `{bookmarks: [Bookmark]}` (active, newest first) |
| `GET /api/kb/aggregate/shared?min=2` | `{items: [Item + maps: [map id]]}` |
| `GET /api/kb/aggregate/no-page` | `{items: [Item]}` |
| `GET /api/kb/aggregate/no-map` | `{pages: [Page]}` |
| `GET /api/kb/aggregate/relations?limit=` | `{items: [Item + maps, children, links, total]}` |
| `GET /api/kb/aggregate/maps/{id}` | `{counts: {map_id, all: Tally, regions: {id: Tally}}, nodes: [NodeState]}` |

Shapes (JSON names as in `internal/kb/types.go`): `Item {id, ja, en, gloss_ja, gloss_en,
home_map, meta, created_at, updated_at}`, `Placement {map_id, item_id, parent, ord,
group, axis_ja, axis_en, trait_ja, trait_en, expect, region, block, depth, row, col,
indent}`, `ItemLink {item_id, page_id, section_id}`, `ReadMark {page_id, section_id,
version, state, at, updated_at}`, `Understanding {item_id, level, at}`, `ReadingPosition
{page_id, section_id, offset, at}`, `Bookmark {page_id, section_id, active, note, at}`,
`Tally {total, known, vague, other, no_page, unread}`, `NodeState {item_id, region,
page_id, section_id, has_page, unread, level}`, `ItemContext {map_id, title_ja, title_en,
breadcrumb: [{id, ja, en}], group, index (from 1), siblings, depth, region, hue, children,
child_group}`.

Pages-backend (`kb_pages_api.go`, `kb_pages_files.go`; built, notes in §33.16):

| route | answer |
|---|---|
| `GET /api/kb/pages?prefix=` | `{pages: [Page without html]}` (`prefix`: that path and everything under it) |
| `GET /api/kb/folders` | `{folders: [{path, name, parent, pages, total, num?, title?, imported}]}` (`pages` directly in the folder, `total` anywhere under it; `num` and `title` for an `NN-名前` name, `imported` the pages an import created); this and `GET /api/kb/pages` list paths in natural order (digit runs by value, then text); the home tree shows the number as a muted prefix and marks a folder made only of imported pages 取り込み |
| `POST /api/kb/pages` `{id, path, type?, title?, html?, label?, item?, summary?}` | 201 `SaveResult {page, sections: {id: version}, changed, warnings}`; without html the type's skeleton (400 for an unknown type) titled `title` or the last path segment, with `item` as the article's `data-item` |
| `GET /api/kb/pages/{id}` | `{page (with html), sections: [Section], links: [ItemLink], refs, attachments: [Attachment], label: {own, effective, reason}, items: [Item], placements: [Placement]}` (`items`: the items the page's sections describe; `placements`: all of their placements; `map_kinds` {map: kind} and `project` [{map_id, title_ja, item_id, status, at}] for placements on project maps: the page view shows an item placed only on project maps with a read-only status chip linking to its node instead of the understanding control) |
| `PATCH /api/kb/pages/{id}` `{patches: [SectionPatch], summary}` | `SaveResult`; 409 `{error, current: {section id: version}}`; 422 `{error, problems}`; 404 for an unknown section or anchor |
| `PUT /api/kb/pages/{id}` `{version, html, summary}` | `SaveResult`; stale: 409 with `current: {"": page version}` |
| `PATCH /api/kb/pages/{id}/meta` `{path?, label?}` | `Page` without html |
| `DELETE /api/kb/pages/{id}` | 204; its attachment files are deleted too |
| `GET /api/kb/pages/{id}/sections/{sid}` | `Section` with html and text |
| `POST /api/kb/pages/{id}/sections/{sid}/text` `{version, old, new, summary?}` | `SaveResult`; 409 stale (`current: {sid: version}`); 400 when `old` occurs more than once or spans markup; 404 when absent |
| `GET /api/kb/pages/{id}/reader?section=&cursor=&max=&versions=1` | `{text, next_cursor}`; `max` bytes per answer, default 16384, 0 = no cap; `versions=1` adds `v=N` to the markers |
| `GET /api/kb/pages/{id}/versions`, `…/versions/{v}` | `{versions: [PageVersion without html]}`, `PageVersion` with html |
| `GET /api/kb/pages/{id}/diff?from=&to=` | `{page_id, from, to, sections: [{id, status: changed\|added\|removed\|moved, heading, old_heading?, role, old_html?, new_html?, old_text?, new_text?, diff?: [{op: "="\|"-"\|"+", text}]}]}`; `to` defaults to the current version, `from` to `to - 1` |
| `GET /api/kb/pages/{id}/label` | `{own, effective, reason}` |
| `GET /api/kb/pages/{id}/records` | `{records: {ref: {ref, type?, title?, columns, rows, more?, error?}}}`, one per `data-record` embed |
| `GET /api/kb/pages/{id}/provenance?section=` | `{events: [Event], sessions: {id: SessionInfo}}` |
| `POST /api/kb/pages/{id}/events` `{kind: "reviewed", sections, summary}` | `{id}`; any other kind is 400; `sections` empty or `"*"` = all; also marks them read |
| `GET /api/kb/pages/{id}/attachments` | `{attachments: [Attachment]}` |
| `POST /api/kb/pages/{id}/attachments` (multipart `file`, optional `name`) | 201 `Attachment`; 409 when the name is taken; `/ \ : # ?` in names become `-` |
| `GET`/`DELETE /api/kb/pages/{id}/attachments/{name}` | the bytes (nosniff; PDFs and images inline) / 204, 409 while a section links it |
| `POST /api/kb/check` `{type?, html, page?}` | `{ok: false, problems}` or `{ok: true, problems (warnings), html, sections, lead, title}`; nothing saved |
| `GET /api/kb/search?q=&limit=&prefix=` | `{hits: [{page_id, path, title, lead, section_id, heading, label, snippet}]}` |
| `GET /api/kb/sessions?prefix=` | `{sessions: [SessionInfo]}` (`prefix`: sessions that touched pages under that path) |
| `GET /api/kb/sessions/{id}` | `{session, events, pages: [{page_id, title, path, kinds}]}`; a session with events but no row answers `session: {session_id}` |
| `GET /api/kb/page-types` | `{types: [{name, title, description?, properties, skeleton: [{role, heading, required, repeat, lead?, nest?, cites?, min_parts?, hint?}], roles: {role: heading}, html}]}` (`html`: the type's empty page with an empty title) |

Page UI (`kb_pages_ui.go`; notes in §33.18):

| route | answer |
|---|---|
| `GET /kb/widget-host` | the constant widget host document; no session, no cookie; its own CSP (§33.18) |
| `GET /api/kb/marks/unread?prefix=&sections=1` | `{pages: [{page_id, path, title, version, total, unread, changed, sections?: [{id, parent, heading, version, state: read\|unread\|changed}]}]}` in path order, from one query over sections and read marks; `unread` counts changed ones too |
| `GET /api/kb/pages/{id}/head` | `{id, path, title, version, label, updated_at}`, polled by an open page |

Maps-backend (`kb_maps_api.go`; built, notes in §33.17). Every change made through these
routes is the person's; a model's go through `kb_propose` and an approval.

| route | answer |
|---|---|
| `GET /api/kb/maps` | `{maps: [Map]}` |
| `POST /api/kb/maps` `{id, title_ja, title_en?, arrangement, root?, outline?}` | 201 `MapView`; `outline` (an `OutlineNode` tree) creates the items and placements in one call, `root` places one existing item, neither an empty map |
| `GET /api/kb/maps/{id}?root=&depth=`, `GET …/subtree/{item}?depth=` | `MapView` (`root`/`item`: only that subtree, `depth` > 0 levels below it) |
| `PATCH /api/kb/maps/{id}` `{title_ja?, title_en?, state?, confirm?}` | `Map`; `state: frozen` freezes, `state: draft` needs `confirm: true` (else 400) |
| `POST /api/kb/maps/{id}/freeze`, `POST …/unfreeze` `{confirm: true}` | `MapView` |
| `DELETE /api/kb/maps/{id}` | 204 |
| `POST /api/kb/maps/{id}/placements` `{item_id, parent, at?, new?, group?, axis_*?, trait_*?, expect?}` | `Change`; `new` (an `Item`) creates the item; `at` absent or out of range appends |
| `PATCH /api/kb/maps/{id}/placements/{item}` `{parent?, at?, group?, axis_*?, trait_*?, expect?}` | `Change` (a move, a group change, or both) |
| `DELETE /api/kb/maps/{id}/placements/{item}?subtree=1` | 204 |
| `PUT /api/kb/maps/{id}/children/{parent}` `{order: [item]}` | `Change` without `placement` |
| `POST /api/kb/maps/{id}/links` `{from, to, ja, en?}`, `DELETE …/links?from=&to=` | 204 |
| `POST /api/kb/maps/{id}/structure` `{changes: [StructureOp], preview?, summary?}` | `StructureResult`; with `preview: true` nothing is stored |
| `POST /api/kb/maps/{id}/layout` | `Layout {positions, regions}` (drafts only; 409 when frozen) |
| `GET /api/kb/maps/{id}/editions` | `{editions: [EditionView without current]}`, newest first |
| `POST /api/kb/maps/{id}/editions` `{kind?: conservative\|grow-only, arrangement?}` | 201 `EditionView` with `current`; 400 on a draft; another arrangement is a fresh layout |
| `GET /api/kb/maps/{id}/editions/{n}` | `EditionView` with `current` |
| `POST /api/kb/maps/{id}/editions/{n}` `{decision: adopt\|discard}` | `Map` |
| `GET /api/kb/maps/{id}/hues` | `{hues: {region: degrees}, report: [HueReportRow]}` |
| `POST /api/kb/maps/{id}/hues` `{recolour?: true}` | the same; without `recolour` only regions without a hue get one |
| `GET /api/kb/maps/{id}/status` | `{statuses: [NodeStatus]}` (project maps, §33.17) |
| `GET /api/kb/maps/{id}/status/{item}` | `{status: NodeStatus \| null, history: [Event]}` (the node's `status` map events, oldest first) |
| `PUT /api/kb/maps/{id}/status/{item}` `{status, note?}` | `NodeStatus`; `""` clears; 400 on a subject map or an unknown status, 404 when not placed |
| `GET /api/kb/maps/{id}/proposals` | `{proposals: [{approval_id, title, session_id, session_title, model, reason, changes: [StructureOp], created_at, expires_at}]}`: the owner's pending `kb_propose` requests for the map, read from their continuation |

`GET /api/kb/maps` lists each `Map` with its `kind`; `POST /api/kb/maps` and `PATCH
/api/kb/maps/{id}` take `kind: subject | project`; `MapView.kind` is the map's kind and
`MapView.nodes` carry `status`, `status_at`, `status_by` on project maps.

Shapes: `MapView {map, placements, links, regions, items: {id: {ja, en, gloss_ja?,
gloss_en?, home_map?}}, nodes: {id: {page_id?, section_id?, has_page, links, unread,
level}}, grid: GridParams, diagnostics, warnings, proposed_editions: [n]}`; `GridParams
{version, lane_width, lane_gap, indent_step, lane_steps, lane_rows, indent_rows,
page_lanes?, widths: {item: units}, plan?}` in width units (§33.17), also stored as
`Map.layout`; `Region {region, side, ord, row, col, rows, cols, shape, reserved_rows,
used_rows, overflow}` with `shape` = lane heights in rows, then detached pieces `{col, row,
rows}`; `diagnostics {nodes, soft_limit, over_soft_limit, regions: [{region, count, expect,
ratio, level, overflow}], reserve, unplaced, out_of_order, overlaps, tradeoffs}`; `Change
{placement?, positions: [Position], overflow: [region], metrics: Stab, events}` (the
positions that changed); `StructureOp {op: insert\|move\|remove\|group\|reorder\|link\|unlink,
item, parent, at, new, group, axis_*, trait_*, expect, subtree, order, to, ja, en}`;
`StructureResult {tree, layout, before, metrics: Stab, positions, affected, events,
overflow, created_items}`; `Stab` = `Metrics` + `{x_flips, y_flips, mean_rows, max_rows,
mean_lanes, max_lanes, moved_items}`; `EditionView` = `Edition` + `{kind, detail: Stab,
grid: GridParams, current?: Layout}`; `HueReportRow {region, hue, votes_for, votes: {hue:
n}, lost: [{item, map, hue}]}`.

Ai-tools (`kb_access_api.go`; shapes in §33.19). A page's label is set with `PATCH
/api/kb/pages/{id}/meta`, a session's scope with `PATCH /api/sessions/{id}`:

| route | answer |
|---|---|
| `GET /api/kb/access` | `{labels, type_labels, provider_rules, providers, maps}` |
| `PUT /api/kb/access/types/{type}` `{label}` | `""` restores the default |
| `GET /api/kb/access/maps/{map}/branches` | `{map, branches: [{item, ja, en, parent, depth, own, effective}]}` |
| `PUT /api/kb/access/maps/{map}/branches/{item}` `{label}` | `""` removes |
| `PUT /api/kb/access/providers` `ProviderRule` | effect `""` deletes |
| `GET /api/kb/access/explain?kind=&id=&map=&item=&provider=\|session=` | the decision and its facts |
| `GET /api/kb/access/sessions/{id}` | the session's scope, provider and model |
| `GET /api/kb/access/audit[?session=&page=]`, `…/audit/sessions/{id}`, `…/audit/pages/{id}` | the `read` events |

Import (`kb_import_api.go`; shapes in §33.20):

| route | answer |
|---|---|
| `POST /api/kb/import/markdown`, `POST /api/kb/import/latex` | 202 `{run}` |
| `GET /api/kb/import/runs`, `GET …/runs/{id}` | `{runs}`, `Run` |
| `GET …/runs/{id}/report?format=text` | the `Report` |
| `POST …/runs/{id}/resume` | 202 |

SPA pages (`kb_ui.go`, `kb_access_api.go`; the shell, signed in; §37 puts `/kb` and
`/kb/pages/{id}` in the explorer and the home at `/`): `GET /kb`,
`/kb/pages/{id}`, `/kb/maps/{id}`, `/kb/reading`, `/kb/links`, `/kb/sessions/{id}`,
`/kb/access`, `/kb/offline` (offline reading, §33.22, adds no API route).

### 33.12 Seams and the work breakdown

*History: this is how the parallel tracks were split on 2026-12-01; the tracks are merged
and the ownership table no longer constrains edits. The seams below are still the code's.*

The seams are Go interfaces in `internal/kb`, one file each with a stub that returns
`ErrNotImplemented` (`kbError` answers 501). The owning track replaces its file:

```go
type PageChecker interface {     // checker.go, pages-backend
    Check(ctx, typ, html string) (*Parsed, error)   // *CheckError{Problems} on errors; Parsed.Warnings
    Splice(ctx, html string, patches []SectionPatch) (string, error)
}
// Parsed{Type, Title, Item, Lead, Sections []ParsedSection{ID, Parent, Depth, Role, Items,
//        Heading, HTML, Hash, Text}, Refs []Ref, Warnings []Problem{Line, Col, Severity, Section, Message}}
type ReaderView interface {      // reader.go, pages-backend
    Page(ctx, p *Page, opt ReaderOptions) (string, error)
    Section(ctx, p *Page, sectionID string, opt ReaderOptions) (string, error)
}                                // ReaderOptions{Record func(ctx, id) (string, error); MaxBytes int}
type Layouter interface {        // layout.go, maps-backend
    Initial(ctx, t *MapTree) (*Layout, error)
    Place(ctx, t *MapTree, cur *Layout, item string) (*Layout, error)
    Overflow(ctx, t *MapTree, cur *Layout) ([]string, error)
    Edition(ctx, t *MapTree, cur *Layout, arrangement string) (*Layout, error)
    Stability(before, after *Layout) Metrics
}
type HueAssigner interface {     // hues.go, maps-backend
    Assign(ctx, t *MapTree, others []*MapTree) (map[string]int, error)
}
type Access interface {          // access.go, ai-tools; NewAccess(*Store) Access
    Check(ctx, r Reader{UserID, SessionID, Provider, Model}, s Subject{Kind, PageID, SectionID,
          RecordType, MapID, ItemID}) (Decision{Verdict allow|ask|deny, Reason}, error)
}
type Outliner interface {        // outline.go, ai-tools; NewOutliner(*Store, Access) Outliner
    Outline(ctx, r Reader, budget int) (string, error)
}
```

The hub holds them in `kbState` (`internal/hub/kb.go`: `store`, `reader`, `layouter`,
`hues`, `access`, `outline`), taken from `kb.DefaultReader`, `kb.DefaultLayouter`,
`kb.DefaultHues`, `kb.NewAccess`, `kb.NewOutliner`; a Store without `Checker` uses the
package's default checker. `kb.IndexOnly` is a PageChecker that parses and splices without
vocabulary checks (fixtures, tests). Hub-side hooks: a track registers approval handlers
or other setup with `kbSetups = append(kbSetups, func(h *Hub){…})` from an `init` in its
own file, and schema with `kb.AddSchema`.

**Ownership.** Each track edits only its own files and adds new files with its prefix;
K0 files change only through the coordinator. A store method a track needs goes into a new
file of its own in `internal/kb` (`<track>_store.go`).

| track | owns (edit) | adds (new files) |
|---|---|---|
| K0 (frozen) | `internal/kb/{kb,types,schema,items,maps,pages,provenance,marks,labels,aggregate,fixtures,indexonly}.go`, `store_test.go`, `kbtest/`, `testdata/`, `tools/kb-fixtures.py`, `internal/hub/{kb,kb_marks_api,kb_aggregate_api,kb_ui}.go`, `m30_test.go`, `ui/kb/{api.js,kb.css}`, `app.js` and `sidebar.js` routes, `index.html`, `docs/page-vocabulary.md` | |
| pages-backend | `internal/kb/{checker,reader}.go`, `internal/hub/kb_pages_api.go` | `internal/kb/pagetypes/*.toml`, `internal/kb/pagetype*.go`, `internal/kb/pages_*.go`, tests; `internal/hub/kb_pages_*.go`, `m30p_test.go` |
| maps-backend | `internal/kb/{layout,hues}.go`, `internal/hub/{kb_maps_api,kb_items_api}.go` | `internal/kb/layout_*.go`, `hues_*.go`, `maps_*.go`; `internal/hub/kb_maps_*.go`, `m30m_test.go` |
| page-ui | `ui/views/{kb_home,kb_page,kb_reading,kb_session}.js`, `ui/kb/{home,page,reading,session}.css`, `ui/kb/marks.js` | `ui/kb/page_*.js`, `ui/kb/pages_api.js` |
| map-ui | `ui/views/{kb_map,kb_links}.js`, `ui/kb/{map,links}.css`, `ui/kb/colors.js` | `ui/kb/map_*.js`, `ui/kb/maps_api.js` |
| ai-tools (after both backends merge) | `internal/kb/{access,outline}.go`, `internal/hub/{kb_tools,kb_access_api}.go`; may wrap `recordTools` in `internal/hub/records.go` for labels | `internal/kb/tools*.go`; `internal/hub/kb_tools_*.go`, `m30t_test.go` |
| offline and import (later) | `ui/kb/marks.js` (after page-ui), `ui/sw.js` cache rules, `internal/hub/kb_import_api.go` | `internal/kbimport/`, `ui/kb/offline_*.js` |

Nobody in these tracks edits `internal/shim`, `internal/approve`, `internal/worker` or the
session-history code (the relay and session-ingest branches own them).

### 33.13 Fixtures

`internal/kb/testdata/` holds the map mock-ups converted once by
`python3 -I tools/kb-fixtures.py <mock-up dir>`: `maps.json` (173 items with
glosses and chapters, the maps `ca` (155 placements in their final order, including the
growth additions with their `session`) and `os` (30 placements, 12 shared items), group
kinds, axes, shared traits, expects, cross-links, the stored hues, and an understanding
level per item from the mock-ups' learning status), the four sample pages
(`pages/*.html`, `pages.json` with their paths under `講義/CS6290/…`) and the provenance
sample (`provenance.json`: 12 sessions, the page events and the creation of map `os`).
Positions are left unset. In Go tests: `kbtest.WithFixtures(t)` (a store on a temp
database with everything loaded for `kbtest.User`), `kbtest.Open(t)` (empty),
`kb.Fixtures()` (the parsed data). In a hub test: `kb.LoadFixtures(ctx,
store.KBStore(), sub, nil)`. In a scratch hub: `mado hub kb-fixtures --user <sub>
[--config hub.toml]` (the sub from `GET /api/me`). Pages load through the store's checker
(the vocabulary checker) unless one is passed, so a later edit changes only the sections it touches.

### 33.14 K0 notes (2026-12-01)

*History: the stubs, placeholder views and the empty `kbTools` named here were replaced
by the tracks of §33.15 to §33.20.*

Done: the schema, `internal/kb` (store with user isolation, tree operations with dense
order, version-checked atomic section patches, item links and refs replaced in the save
transaction, provenance both ways, marks with last write wins and changed-since,
labels with inheritance, scopes, provider rules, search, aggregation, node states and
tallies), the seam stubs, `IndexOnly`, the fixtures and their loader, the item, mark and
aggregation routes, the 501 stubs of the other routes, `kbTools` returning no tools, the
SPA routes `/kb`, `/kb/pages/{id}`, `/kb/maps/{id}`, `/kb/reading`, `/kb/links`,
`/kb/sessions/{id}` with placeholder views, the per-track stylesheets imported by
`ui/kb/kb.css`, the Knowledge and Reading list links in the sidebar, and `"kb": true` in
`GET /api/me`. Tests: `internal/kb/store_test.go`, `internal/hub/m30_test.go`,
`cmd/mado` `TestHubKBFixtures`.

### 33.15 Map UI (map-ui track, 2026-12-01; integrated with the maps backend)

The map view (`/kb/maps/{id}`), its side view and the aggregation view (`/kb/links`),
from the approved mock-ups, on the maps routes as built (§33.11, §33.17).

**Modules** (`ui/kb/`): `maps_api.js` (the maps routes), `map_geom.js` (grid to pixels,
label fitting, glyph paths), `map_svg.js` (the sheet), `map_panzoom.js`, `map_side.js`
(side view and bottom sheet), `map_legend.js`, `map_edit.js` (editing, proposals,
editions dialog, map creation), `map_edition.js` (comparison), `colors.js`, `map.css`,
`links.css`; views
`kb_map.js`, `kb_links.js`.

**The pixel model.** The renderer never places a node; it scales the grid of `MapView.grid`
(§33.17). A unit is 7 px and a row 22 px (32 px in JA+EN, two lines), the values the
server's metrics assume, which keep a depth-3 label (12 px, a full-width character = 2
units = 12 to 14 px) inside its measured width. Then:
* lane pitch = `(lane_width + lane_gap) × 7`; x of lane c = `c × pitch + gap / 2`, in hybrid
  shifted outward by a 50 px gutter for lanes beyond the hub's centre lanes (the regular
  lanes of the top and bottom regions, else −1 and 0), which leaves room for the branches;
* y of a row = `row × 22 + 16` (the baseline);
* a node below a region is at `laneX(col) + indent × indent_step × 7`, its stored indent
  whatever the group kind; a sequence step's circled number takes the two units the server
  reserves;
* the root: hybrid, centred between the centre lanes in the hub ellipse; blocks, the
  masthead. A region heading: hybrid, at the hub-side edge of its heading lane (left
  regions right-aligned, top and bottom centred over their lanes); blocks, top left;
* a region's outline is the rounded histogram of its regular lanes, anchored as §33.17
  says (hanging lanes from the heading's row down, `top` lanes standing on it), detached
  pieces as their own rounded shapes. On an `overflow` region the extension is hatched:
  lanes beyond the hybrid plan's profile or beyond the adopted edition's region, and every
  detached piece;
* a trade-off pair: the ⇄ at the axis one step left of the second side, the shared trait
  and the axis as two small lines on the parent's row, right of the parent's label.

**Label fitting.** Nothing is measured on the server. On the client a single-line label
is cut with "…" at its lane's right edge (a pair's first side at the axis), measured with
the page's font, so no label reaches the neighbouring lane; the full label is the node's
`<title>` (hover), is drawn over the sheet while the node is selected, and heads the side
view.

**Display.** Region hue classes `kbh-0..359` and `data-d` / `data-u` attributes carry the
kit's OKLCH model (the CSP forbids style attributes). At fit zoom a node shows one of three
strengths; on subject maps understanding (known, vague, everything else), on project maps
the status (verified or done, in progress, the rest) with refuted apart: a dashed
underline and a small ✕ in a muted red, readable but calm. Sequence steps on project maps
fill their number circle when done and half when in progress. From scale 0.8 the unread
ring and the dashed underline of 未作成 appear. Region headings carry a bar and the tally
(subject: `known・vague・other 未読 n` from the aggregate route; project: 済・進行・反証・未
counted from the nodes), and 超過 with a warning outline when `overflow`. The layers marker
on shared items is filled with the other map's hue when it differs. Alternatives use "／"
dividers drawn in the text colour (stronger from scale 0.8) by default; the arc is a
per-user setting (`localStorage mado.kb.alt`, the legend), as are the language
(`mado.kb.lang`). The legend switches to the status vocabulary on project maps.

**Edits and growth.** The layout last acknowledged per map and edition is kept in
localStorage (`mado.kb.seen.<map>`); nodes not in it get the new mark, moved ones ghosts
(menu: 前に確認した配置からの動き). After an edit on a frozen map the view draws the answer
of the route: one ghost per entry of `positions`, the `metrics` (moved, rows, lanes, order
flips) and the `overflow` regions; nothing is diffed on the client. A refused change (a
third trade-off side, a cycle) shows the hub's reason in the edit panel. New children are
created in the same call (`new`); a map from a pasted outline is previewed, then created
in one call with its kind. Unfreezing asks first and sends `confirm`. Editions are
proposed with `kind` (控えめに整理 = conservative, 広げるだけ = grow-only) or another
arrangement; the comparison draws the edition's `snapshot` with its `grid` beside
`current`, ghosts for `detail.moved_items`, and states the cost in words first ("155
項目のうち 154 項目が動きます"), highlighted when more than 30 % move or the arrangement
changes, and asked again on adoption.

**Proposals.** A pending `kb_propose` request for the map (`GET …/proposals`) shows a
banner; プレビュー sends its operations to `POST …/structure {preview: true}` and draws the
preview layout over the sheet: added nodes in a dashed red box at their proposed spot,
nodes that would move with a dashed ghost there and a line from where they are, and the
moved count, flips and overflowing regions in the banner. 承認 and 却下 go through
`POST /api/approvals/{id}`.

**Navigation.** `?focus={item}` (read from `location.search`; the older `?item=` too)
centres and selects a node and opens the side view; the selection is kept in the URL with
`history.replaceState`, so a position can be linked. The toolbar is one row (map, search,
language on desktops, 全体, 現在地, 編集 on desktops, ⋯ for the rest). On a phone the map
opens at fit, then after a beat a row of region chips (tap to zoom to the region); a double
tap zooms to a node's block (or in, on empty sheet); 現在地 returns to the last selected
node. Marks set in this tab (the side view's page section) reload the view's nodes and
tallies as soon as the hub has them (`marks.js` `subscribe`); marks from another device are
noticed through the marks cursor every 15 s.

**Side view seam.** `renderPageSection(container, pageId, sectionId) → Promise<{title, path}>`
(empty `sectionId` = the whole page) from the page UI's `ui/kb/page_section.js`, a static
import of `map_side.js`.

**Measured** (headless Firefox, 1440×900, the 155-node map on the real routes): the sheet
is in the DOM 99 ms after navigation start (warm cache); a full re-render (language switch:
geometry, label fitting, Preact, paint) 7–13 ms; a scripted pan (180 frames) and a wheel
zoom (120 frames) keep 16.7 ms frame gaps (p95 17.1 ms, no dropped frame), 0.13 ms per
pointer event.

### 33.16 Pages-backend notes (2026-12-01)

Done: the vocabulary checker, the five page types, the reader view, splicing, in-place
text corrections, the per-section diff, the save pipeline with explicit authors and every
pages route. Files: `internal/kb/{checker,reader,pagetype}.go`,
`internal/kb/pages_{parse,check,text,splice,diff,store}.go`, `internal/kb/pagetypes/*.toml`,
`internal/kb/pages_testdata/`, `internal/hub/kb_pages_{api,save,files}.go`; tests
`internal/kb/pages_*_test.go` and `internal/hub/m30p_test.go`.

**Checker.** A page is parsed twice: a strict tokenizer pass that needs explicit,
properly nested tags and records line and column of every node, and the HTML5 tree
builder (`golang.org/x/net/html`, the DOM the SPA will hold). Where the two trees differ
(an implied `tbody`, a `p` closed by a `ul`, a moved element) the page is refused
(`parse-mismatch`); widget contents are free HTML and only matched for positions. The
rules then run on the HTML5 tree as allow-lists of elements, attributes and values per
namespace; MathML and every SVG element outside the whitelist are refused. The canonical
serialisation (attributes in source order; text escapes only `&` and `<`, attributes `&`
and `"`; the article plus one newline) must read back to itself (`unstable` otherwise),
so re-saving unchanged HTML is a no-op and author text survives byte for byte. Inside
widgets the checker refuses what the sandbox does not cover: elements that load or submit
documents (`widgetLoads` in `pages_check.go`), `script src`, nested templates, and raw text
elements under SVG or MathML, which browsers parse differently from x/net and which could
close the template early. Limits: 1 MiB per page, 128 levels of nesting, 16 KiB per
attribute outside widgets, no control characters.

Problem codes (`Problem.Code`, stable): structure `too-large encoding control-char too-deep
parse parse-mismatch unstable comment doctype self-closing stray-end-tag end-tag-mismatch
unclosed text-outside-article article`; elements and attributes `unknown-element
svg-element misplaced-element text-not-allowed unknown-attribute style-attribute
event-attribute duplicate-attribute attribute-value attribute-too-long class-value`; page
`type-missing type-unknown type-mismatch item-id item-unknown header header-h1 header-dl
property-unknown property-repeated`; sections `section-id duplicate-id role-missing
role-unknown role-type nest-depth nest-role heading-missing heading-text heading-empty
heading-misplaced skeleton-order section-missing section-repeated part-position
summary-shape checkpoints-shape sources-shape`; blocks
`pre-code th-scope table-span table-cells table-shape aside-kind dl-shape desc-misplaced
math-class math-empty tex-braces svg-viewbox figure-media figure-caption figure-desc
figure-extra figure-order widget-misplaced widget-attr widget-height widget-empty
widget-load widget-foreign-raw widget-template record-misplaced record-content`; figure and
code extensions `svg-stroke svg-transform svg-id svg-id-misplaced svg-id-duplicate svg-defs
use-href use-target use-cycle use-depth use-count clip-ref img-misplaced img-src img-alt
img-size img-attachment-unknown img-type code-lang`; links and references `link-malformed
link-free-url link-unsafe link-item-unknown link-page-unknown link-section-unknown
link-attachment-unknown cite-kind cite-ref cite-misplaced cite-repeated`. Warnings:
`summary-sentences checkpoints-count point-statement empty-section parts-few
record-unknown`.

**Counts and heading style are not errors** (2026-12-04). `summary-sentences` (概要 of 1
to 2 sentences) and `checkpoints-count` (3 to 6 要点) were errors that refused a save; they
are warnings now: the page saves and still lists them as problems to fix
(`prompts.KBSummarySentencesMax`, `KBPointsMin`, `KBPointsMax` hold the numbers the checker
and the guide share). The heading-style heuristic (no trailing particle or verb ending, at
most 16 characters, on `h1`–`h3` and `dt`) and its code `heading-style` are gone: a role's
heading is still the fixed one of the page type (`heading-text`), and a `part`'s heading is
the author's. The rule that 要点 are complete statements stays in the guide with its reason
(reading only the 要点 gives the minimum understanding), and `point-statement` stays a
warning.

**Vocabulary extensions** (2026-12-01; grammar in docs/page-vocabulary.md, code in
`pages_check_svg.go`). Each value is parsed by its own grammar, never by a character
class: stroke attributes (`stroke-width` 0–100, `stroke-dasharray` ≤ 16 numbers ≤ 1000 with
a positive sum, `stroke-dashoffset`, cap, join, `stroke-miterlimit` 1–100), `transform` (≤ 16
standard functions with their argument counts, |n| ≤ 10^7), `defs`/`use`/`clipPath`, raster
`img` and `data-lang`. A `use` names a child of the same figure's `defs` by `#id`; external
references of every form and `xlink:href` are refused; cycles (through nested `use` in
`defs`), more than 4 nesting levels, more than 8000 `use` or 60 000 drawn elements per
figure, or 30 000 / 250 000 per page are errors. **Ids are scoped per figure:** the
checker resolves references within one `svg`, so two figures may share glyph ids; the
renderer rewrites ids per rendered article and figure (§33.18). An `img` is
`attachment:NAME` of the page's own attachments; `KnownTargets.AttachmentTypes` (filled by
`Store.ResolveKnown` and the importers) lets the checker refuse a non-raster type, and an
image counts as an attachment reference (`kb_refs`), so deleting it is refused like a
linked one. The canonical form keeps the new attributes in source order and their numbers
as written. Hostile corpus `hostileExt` (external, `data:` and cross-figure `use`, cycles
and bombs, dash arrays of 10 000 entries and huge values, transforms with script-like
content, `img` with handlers, other schemes, `srcset` and non-image attachments,
`data-lang` injection) and the fuzz target `FuzzSVGValues` cover them.

**Attachment responses.** `GET /api/kb/pages/{id}/attachments/{name}` serves the stored
type with `Content-Disposition` (`inline` for images and PDFs, `attachment` for text),
`X-Content-Type-Options: nosniff`, `Cross-Origin-Resource-Policy: same-origin`, and for
everything but PDFs `Content-Security-Policy: default-src 'none'; img-src 'self';
style-src 'unsafe-inline'; sandbox; frame-ancestors 'none'` (`kbAttachmentCSP`), so an
attachment opened on its own is an inert, opaque-origin document; PDFs keep the app's
policy because browser PDF viewers refuse a sandboxed document. Uploads accept PNG, JPEG,
GIF and WebP (`files.Classify`); the checker also allows AVIF, which an upload cannot yet
produce, and never SVG. `CheckError.Problems` holds errors and warnings sorted by position;
`Problem.Section` names the enclosing section. Problems of a patch refer to the spliced
page (a patch that is not well formed on its own is reported relative to the patch).

**Targets.** `Check` takes no user, and the hub's single connection forbids queries during
the save transaction, so link and embed targets are resolved before the save:
`kb.CollectTargets(html…)`, `Store.ResolveKnown` (items, other pages' section and figure
ids, the page's attachments), the hub adds records, and
`kb.WithKnown(ctx, *KnownTargets)` hands them to the checker. A nil map is not checked
(a caller without a lookup gets the structure checks only). `page:ID#s` naming the page
being saved resolves against its new ids.

**Page types** (`pagetypes/*.toml`; `roles.toml` holds the vocabulary's role headings, a
type file adds roles in `[roles]`; a heading is defined once across files and must not be
empty). A skeleton entry has `role`, `required`, `repeat`, `lead` (precedes
every top-level part), `nest` (roles allowed in its nested sections), `cites` (typed
references allowed in its list), `min_parts` (fewer is a warning) and `hint`. Shipped:

| type (title) | properties | skeleton (`?` optional, `*` repeatable) |
|---|---|---|
| concept (概念) | 章 | summary, checkpoints, definition, why?, mechanism\*, example\*, pitfalls?, sources |
| comparison (比較) | 章 | summary, checkpoints, subjects (≥ 2 parts), axes, example\*, choosing, pitfalls?, sources |
| procedure (手順) | 章 | summary, checkpoints, goal, steps (≥ 1 part), trace\*, exceptions?, pitfalls?, sources |
| project (計画) | 状態, 期間 | summary, checkpoints, goal 目的, scope 範囲?, requirements 要件?, design 設計案\*, risks リスク?, milestones マイルストーン?, progress 進捗?, references 参照? |
| note (メモ) | 章, 日付 | summary, checkpoints?, sources? (free `part` sections after the leads) |

Guarantees (保証) are written as `requirements`; a project's typed references live in 参照
(`references`, cites allowed) instead of 出典. A section with nothing but its heading is
the warning `empty-section`, so a fresh skeleton saves.

**Reader view.** As the mock-ups' `.ai.txt` (golden tests reproduce all four pages byte
for byte without the 関連 block): the marker leaves out `role=` for summary, checkpoints
and sources and when the role equals the id; attachment links read `[添付: NAME] text`;
`ReaderOptions` gains `Cursor` (a cut part ends with `[続き cursor=N]`), `Versions` (adds
`v=N` to the markers) and `Append` (the 関連 block, for the maps and ai-tools tracks); an
embed without a `Record` callback reads `（記録 REF）`, a failing one
`（記録 REF は読めない: …）`. `kb.Paginate` cuts at paragraph or line boundaries.

**Saves.** `Store.CreatePageWith`, `PatchPage`, `ReplacePageWith`, `CorrectText` and
`ReviewSections` (`pages_store.go`) store the canonical HTML and, with
`SaveOptions{MarkRead}`, write read marks for the changed (reviewed) sections in the save
transaction. The hub wraps them as `h.kbCreatePage`, `kbPatchPage`, `kbReplacePage` and
`kbCorrectText` with an explicit `kb.Author`: `MarkRead` is on for `ActorPerson`; a model
author with a mado session id registers it in `kb_sessions` (source mado). The ai-tools
track calls these, not K0's `CreatePage`, `ApplyPatches` and `ReplacePage`, which store
their input as given. A section's own-content hash skips nested sections and the
whitespace between blocks, so inserting or deleting a part leaves its parent's version; it
differs from `IndexOnly`'s, so the first real save of a fixture page loaded through
`IndexOnly` gives every section a new version once. A text correction matches the old
text with any whitespace between its characters (text copied from the rendered page
finds source text broken across lines), exactly once, inside one text node.

**Record embeds.** `data-record` is `N` (one record) or `type:NAME[@FROM..TO]` (the latest
50 of a type, local dates inclusive). An unknown one is the warning `record-unknown`:
records are deleted independently of pages, and a page must stay editable.

**Routes.** §33.11 lists the pages routes as built.

**Attachments and housekeeping.** `UnreferencedFilesBefore` skips a file that a
`kb_attachments` row of its owner names, as it skips files named by records (§29.9), and
`DELETE /api/files/{id}` answers 409 for one. Deleting the attachment or its page deletes
the file; a row dropped any other way leaves the file to housekeeping as an unsent upload.
The mock-up's `data-record="cache-org-64k"` is a static table, not a §29 record: the
fixture page saves with the warning `record-unknown`.

**Differences the UI tracks must absorb** (against the §33.11 text the map-ui and page-ui
tracks started from):

- `GET /api/kb/pages/{id}`: `label` gains `own` (`{own, effective, reason}`); new `items`
  and `placements`.
- `POST /api/kb/pages`: `type` is needed only without `html`; new `item` and `summary`.
- `PUT /api/kb/pages/{id}` stale: `current` is `{"": page version}`, not per section.
- `PATCH /api/kb/pages/{id}/meta` answers `Page` without html.
- `GET …/reader`: new `max` and `versions=1`; an answer is capped at 16384 bytes by
  default, so a whole page needs `max=0` or the `next_cursor` loop.
- `GET …/versions`: list entries carry no html.
- `POST …/events`: any kind but `reviewed` is 400; `sections` empty or `"*"` means all.
- `POST …/attachments`: 201, multipart field `file` plus optional `name`; names are
  cleaned.
- `GET /api/kb/search`: new `prefix` parameter and `snippet` field.
- `GET /api/kb/sessions`: new `prefix`; `GET /api/kb/sessions/{id}` adds `pages`.
- `GET /api/kb/page-types`: `skeleton` is a list of entries (`role`, `heading`,
  `required`, `repeat`, …), and `description`, `properties` and `html` are new.
- New routes: `GET /api/kb/folders`, `POST …/sections/{sid}/text`, `GET …/diff`,
  `GET …/label`, `GET …/records`, `GET …/attachments` (the list), `POST /api/kb/check`.

### 33.17 Maps-backend notes (2026-12-01)

**Grid and width model** (`internal/kb/layout_params.go`, stored as `kb_maps.layout`,
returned as `grid` by the map route). A width unit is one half-width character; wide and
full-width characters count two (`kb.LabelUnits`). `widths` holds each item's label width,
the larger of `ja` and `en`, so one layout serves JA, EN and JA+EN. `indent_step` is 2 units,
`lane_width` the widest label at its indent (a sequence number adds 2, a trade-off pair
needs both halves), between 28 and 40 units; wider labels are the client's to clip or wrap
(their `widths` entry says so). `lane_gap` 4 units. `lane_rows` and `indent_rows` are the
row equivalents of a lane pitch and an indent step used by the metrics (a unit taken as
7 px, a row as 22 px). `page_lanes` is the page width of the blocks arrangement; `plan`
pins a hybrid territory's side, stack order and lane profile.

**Positions.** `row` is the global row, `col` the lane, `indent` steps from the lane's left
edge. The root is at (0, 0, 0). A trade-off with at most two children puts them on one row
(the first at the parent's indent + 1, the second one step past an axis halfway to the
right edge available); **its axis and shared trait are drawn on the parent's row**, so a
pair takes one row and adding a side never pushes anything. A trade-off nested inside a
side of another pair is laid out as a list. More than two sides is refused.

**Regions.** `shape` lists the regular lanes' heights in rows, then detached pieces as
objects `{"col","row","rows"}` (an annex borrowed from a neighbour, a lane in the page
margin, an outer lane that is not adjacent). Regular lanes are anchored at the region's
heading (its placement position): hybrid `left` lanes run to decreasing columns from the
heading's column, all others to increasing ones; `top` lanes stand on the heading (rows
`[head-1-h, head-1)`), all others hang below it (rows `[head+2, head+2+h)`). `row, col, rows,
cols` are the bounding box of everything. `reserved_rows` is the sum of lane heights,
`used_rows` the rows from each lane's anchored edge to its farthest node, `overflow` set
when the region had to extend.

**Initial layout.** Reservations follow expect: a node reserves its children's rows plus
`max(0, expect − Σ(1 + reserved descendants of each child))`; a child list that reserves
more than its parent's expect is laid out with the larger and listed in
`diagnostics.reserve`. Hybrid: the first region on top, the last at the bottom, the others
split left (first half) and right, unless pinned; a territory's blocks are split
contiguously into lanes matching its profile (least squares), the region's slack (plus two
rows) on the outer lane; side stacks are centred on the hub with two rows between
territories. Blocks: bands of 2 to 4 consecutive regions, snake order, every band split
and width composition searched (height ×100, waste ×0.5, uniform widths +150), each
block's topics split to minimise the tallest lane, page width √(0.14 × rows), 4 to 8 lanes.

**Growth** (`Place`). State is never hidden: a node's span ends where the next sibling
starts (the last child: where its parent's ends; a topic: one row before the next block of
its lane, or the lane's end), so the free rows of a span are its reservation. A new node
takes the row of its next sibling and pushes what is at or below it in the span down one
row, climbing to the enclosing span only while a span has no free row. When the topic
block itself is full, the later blocks of its lane move one row (a standing lane moves the
earlier ones up into its top slack instead), then the lane grows into free cells; only
when no cell is free do the regions in the way move down one row as a whole (reported).
Every step moves a set of nodes by exactly one row, which cannot flip an order. A subtree
is placed node by node; new nodes inside a block reserve no slack. A new topic goes into
free rows after its previous sibling's block, else at the end of the outer lane, else the
territory extends (hybrid: free cells under the outer lane within its band, else a new
outer lane; blocks: the page margin below the bottom band, else the end of the side
neighbour's lane with the most spare rows, else a lane right of the page). A new region
goes below the emptier side stack (blocks: a new band). Topics placed out of reading order
are listed in `diagnostics.out_of_order`.

**Editions.** Conservative: every region re-sized (hybrid expect := ⌈1.25 × count⌉, blocks
⌈1.15 × count⌉ when at 85 %), each region keeps its side and stack order (blocks: its band),
each topic its lane (an extension lane becomes regular), side territories their heading
rows unless the one before now overlaps. Grow-only: positions untouched, flags cleared,
the outer lane of each overflowing region extended by a quarter of its count into free
cells. A new arrangement is a fresh layout with expects raised to the counts. Editions
store `kind`, the full `detail` (x and y flips, rows and lanes moved, moved items) and the
parameters (`ALTER TABLE kb_map_editions` from `maps_store.go`). Freezing records the
current layout as an adopted edition (1 the first time). Adopting needs the placements of
the proposal.

**Measured** (`go test ./internal/kb -run 'TestFixtureGrowth|TestEditionMetrics|TestRandomGrowth' -v`).
Map ca growth, both arrangements: sessions 1 to 5 move 1, 1, 1, 0, 0 nodes, one row each,
0 order violations per session and since session 0 (as the mock-up); vm extends in session
1 (hybrid: a new outer lane; blocks: the page margin). Editions of the grown ca:

| from → to | kind | moved / 155 | max rows, lanes | violations (x, y) |
|---|---|---|---|---|
| hybrid → hybrid | grow-only | 0 | 0, 0 | 0 |
| hybrid → hybrid | conservative | 64 | 4, 0 | 185 (0, 185) |
| blocks → blocks | grow-only | 0 | 0, 0 | 0 |
| blocks → blocks | conservative | 90 | 1, 0 | 0 |
| hybrid → blocks | new arrangement | 154 | 62, 8 | 7510 |
| blocks → hybrid | new arrangement | 154 | 67, 8 | 7295 |

Random growth (1 500 seeded sequences of 15 insertions on random trees with expects often
too small, per arrangement): every insertion moved at most one row, no lane changes, no
order flips. Hybrid: 84 % of insertions stayed in their block, 16 % pushed blocks of their
lane, 0.3 % moved another region; blocks: 86 %, 13 %, 1.3 %. Over a whole sequence a node
can move several times, so cumulative flips do occur under that stress (about 70 % of
sequences); a node moving at most once (the fixture) never flips.

**Proposals.** `(*Hub).kbProposeStructure(ctx, owner, sessionID, model, KBProposal{Map,
Changes []kb.StructureOp, Reason}, lang)` returns the `tools.Result` asking for approval
(tool `kb_propose`, risk `other`, grant key `kb_structure:<map>`, session and timed
grants); the card lists the changes in plain words (`StructureOp.Describe`, ja or en), the
nodes that move, the order flips and the overflowing regions. The handler (registered
through `kbSetups`) applies the changes against the map as it is then, in one transaction
with an `edited` map event naming the model and session.

**Routes.** §33.11 lists the maps and items routes as built. `Layouter.Edition` is the
conservative kind; `GridLayouter.EditionKind` adds grow-only.

**The map UI on these routes** (map integration, 2026-12-01). The differences this
section listed for the earlier map UI are absorbed (§33.15): the grid in units is scaled
by the client (7 px a unit, 22 px a row), stored indents are the truth, labels and node
states come from `MapView.items` and `nodes` (tallies still from the aggregate route),
`shape` pieces are drawn and the extension areas of an overflowing region hatched, regions
are anchored at the heading, a pair's axis and trait sit on the parent's row, edits use
the answers (`positions`, `overflow`, `metrics`, `events`), maps are created from an
outline in one call and children with `new`, unfreezing sends `confirm`, editions are
proposed with `kind` and drawn from `grid`, `snapshot`, `current` and `detail`, the hue
report shows in the aggregation view, and model proposals are previewed through
`POST …/structure {preview: true}` with their operations from
`GET /api/kb/maps/{id}/proposals` (owner only; the pending `kb_propose` requests whose
continuation names the map). The client fixture mode is removed.

Seen against the mock-ups on the fixtures (`mado hub kb-fixtures`): the hybrid sheet keeps
the mock-up's silhouette (territories, hub, branches, glyphs, the hatched outer lane of
仮想記憶). The blocks arrangement of the same tree is less compact than the mock-up: the
page is 5 lanes wide and a band of four regions gives 仮想記憶, 記憶装置と信頼性 and
マルチプロセッサ one lane each, so the band is 27 rows tall and キャッシュ's two lanes and the
band above keep half their area empty; the mock-up packs topics beside their parent
(side form) on sub-columns. Weighting band waste more in `chooseBands` packs better but
moves the conservative blocks edition (90 nodes, rows up to 14, 627 flips instead of one
row and none), so it is left for the layouter.

**Project maps.** A map has a `kind` (`kb_maps.kind`, `subject` by default, `project`),
set at creation and changeable later (the statuses are kept). On a project map the colour
shows each node's status instead of the person's understanding; layout, relations, side
view, pages, drafts, freezing and editions are the same. The model is one row per (map,
item) in `kb_node_status(user_id, map_id, item_id, status, note, actor_kind, model,
session_id, at)`, added with `kb.AddSchema` from `internal/kb/maps_project.go`:
`status` is `unverified`, `verified` or `refuted` (verification) or, for the steps of a
sequence, `todo`, `doing` or `done` (progress); no row means unverified (todo). Who set it
is the person or a model with its session (`Store.SetNodeStatus(…, Author)`, so a later
tool can set it as an AI session); every change appends a map event of kind `status` with
the summary `item: old -> new (note)`, which is the history
(`Store.StatusHistory`). A status of a node that is no longer placed is not reported; a
deleted map's statuses are deleted. The map view returns them in `nodes`; at fit zoom
verified and done draw strong, doing middle, the rest faint, refuted apart (§33.15).

### 33.18 Page UI (page-ui track, 2026-12-01; integrated with the real routes)

The SPA's knowledge views: `/kb` (home; since §37 the explorer's root beside the folder tree), `/kb/pages/{id}`, `/kb/reading`,
`/kb/sessions/{id}`. Labels were Japanese, like the pages and the approved mock-ups (K0's placeholders were
English stand-ins); since §37.1 they are message keys, English by default with the
Japanese wording kept in the ja table. Light and dark
follow the system setting like the rest of the SPA, so the mock-up's 自動/明/暗 switch is
not repeated. Everything runs on the routes of §33.11; there is no fixture mode.

**Modules.** `views/kb_home.js`, `kb_page.js`, `kb_reading.js`, `kb_session.js`;
`kb/pages_api.js` (the pages, map, session and K0 calls the views make), `kb/marks.js`,
`kb/page_render.js` (the allow-list renderer), `page_body.js` (what the page view and the
compact view share: link targets, math, widgets, record embeds, references, the read
toggle), `page_section.js` (the compact view, below), `page_math.js`, `page_widget.js`,
`page_related.js`, `page_minimap.js`, `page_history.js`, `page_edit.js`, `page_manage.js`
(new page, page menu, attachments), `page_parts.js`, `page_util.js`, `page_autoread.js`
with `page_autoread_test.js`; styles `kb/page.css`, `home.css`, `reading.css`,
`session.css`. Routes added for the views: `kb_pages_ui.go` (§33.11 "Page UI").

**Rendering safety.** The page source is parsed with `DOMParser` into an inert document
and walked; only the vocabulary's elements and attributes are recreated as Preact nodes
(`renderBody`), attribute values are checked again, links are rebuilt from their
`item:`/`page:`/`#`/`attachment:`/`record:` form (header values too), references become links only for https and the
known forms of their kind, and nothing of the source is ever assigned as markup. Section
ids render as `kbs-<id>` so a section cannot collide with the app's own ids. Inline SVG
ids (children of `defs`) render as `kbg<n>f<k>-<id>` (n per parsed article, k per figure),
and `use href` and `clip-path` are rewritten to the same prefix only when they name a
`defs` child of their own figure; anything else is dropped, so a reference never resolves
into another figure, another page on screen or the app. Stroke and transform values are
checked again against the vocabulary's grammars, `img` is built only from
`attachment:NAME` (`ctx.attachment` gives the URL), and a code block with `data-lang` gets
a small label and, for C, C++, Go, Python, JavaScript, shell, x86 assembly and PTX, token
spans from `page_code.js` (text only split, never parsed as markup). Figures scale to the
column (`.pg-figbox` scrolls only if a medium is still wider); `.line`/`.line-accent` set a
stroke width only where neither the element nor an ancestor has `stroke-width`, since a
class rule would beat the attribute. `page_render_test.js` checks scoping, dropping and
images in a browser (run() from `/ui/<version>/kb/`), `page_body_test.js` the link forms
and the header values. The region
hue arrives as a class (`kb-hue` for the page tokens plus `colors.js` `hueClass`, the
maps' `kbh-N`), never as an inline style, since the CSP forbids style attributes.

**Math.** Vendored KaTeX 0.19.1 (`vendor/katex.mjs`, see `vendor/VENDOR.md`) with
`output: "mathml"`, imported only when a page with math is shown. MathML output needs no
inline styles, no `katex.css` and no fonts, so the CSP is unchanged; the TeX source shows
until KaTeX has loaded, and a TeX error leaves the source in place marked as an error.

**Widgets and the widget host.** A `srcdoc` frame inherits the app's policy
(`script-src 'self'`), so a widget's inline script never runs there, and `data:` and
`blob:` frames are refused by `frame-src`. Every widget therefore runs in the hub's
widget host (`kb_pages_ui.go`):

* `GET /kb/widget-host`, no authentication: a constant document that reads no user data,
  needs no cookie and sets none;
* headers `Content-Security-Policy: sandbox allow-scripts; default-src 'none'; script-src
  'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src 'none'; connect-src
  'none'; media-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none';
  manifest-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'`
  (`kbWidgetHostCSP`), `X-Frame-Options: SAMEORIGIN` replacing the global `DENY` for this
  response only, `Referrer-Policy: no-referrer`, `Content-Type: text/html; charset=utf-8`,
  `Cache-Control: no-cache`;
* body: a script that accepts one message `{type: "mado-widget-load", html}` from its
  parent and replaces the document with it (`document.open/write/close`); the new document
  keeps the response's policy and sandbox.

The page loads it in `<iframe sandbox="allow-scripts" referrerpolicy="no-referrer"
src="/kb/widget-host">` and posts the widget document on the frame's `load`: the
template's content, the theme variables `--bg --ink --soft --line --accent --accent-ink
--tint --warn --font`, a height reporter and the CSP meta of §33.3. The app shell's
policy gains `frame-src 'self'`:

```
- default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'
+ default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'
```

`frame-src` fell back to `default-src 'self'` before, so the effective policy is the same;
the directive only states the dependency. Nothing else is loosened: every other response
still carries `X-Frame-Options: DENY` and `frame-ancestors 'none'`, so the widget host is
the only same-origin document a page can frame. Checked in headless Firefox (light, dark,
desktop and phone width): the Tomasulo widget runs, steps, follows the theme and reports
its height (466 px on a desktop, 641 px at phone width); inside it `fetch` to the hub (relative
and absolute) and to another origin, an image, a nested frame, `document.cookie`,
`localStorage` and `parent.document` all fail, while the same fetch from the page
succeeds; no `securitypolicyviolation` reaches the page.

**Mini-maps and 関連.** From `GET /api/kb/maps/{id}` of every map the page's item is placed
on (the page route's `placements`): x = lane × (`lane_width` + `lane_gap`) + `indent` ×
`indent_step`, all in width units of 7 px, rows of 22 px (the backend's metric figures);
label widths from `grid.widths`; region lanes from `shape` anchored at the region heading
as §33.17 states, detached pieces dashed; the stored hues; the page's item ringed, its
sections' items dotted; the picture links to `/kb/maps/{id}?focus={item}`. Breadcrumbs,
group kind and "N 番目" come from `GET /api/kb/items/{id}` `contexts`. 関連 keeps its three
parts (共通, per map, 本文からの参照), with siblings, children, grandchildren and
cross-links from the map views. Where an `item:` link goes comes from the maps' `nodes`,
the page's `links` and, for the rest, the items' own links; an item without a page goes to
its map position (未作成).

**The compact view** (`page_section.js`) is the map side view's seam (§33.15):

```js
export function renderPageSection(container, pageId, sectionId)  // → Promise<{title, path}>
```

It renders the page into `container` with the allow-list renderer (content, math,
widgets, record embeds, the read toggles with their 更新あり, understanding chips; no
outline, no editing), starts at `sectionId` (the top-level sections before it are folded
behind 「この節より前を表示」, empty `sectionId` = the whole page) and scrolls its scrolling
ancestor to it. A second call on the same container unmounts the first; a missing page
rejects with the route's error. Checked through the map view (a build whose `map_side.js`
imports it) on a desktop and as the phone's bottom sheet.

**Marks.** `kb/marks.js` keeps K0's interface (`setRead`, `setUnderstanding`,
`setPosition`, `setBookmark`, `pending`, `flush`) and adds `sync`, `subscribe`, the
readers (`readMark`, `readState`, `understanding`, `position`, `bookmarked`, `bookmarks`,
`positions`), `syncError`, `bindUser` and `clearLocal`. Writes go to a queue in
`localStorage` (the latest per key, with the client's `at`), flushed in batches of 1000 on
every change, every 15 s while anything is pending, on `online` and when the tab is
hidden; a copy of the hub's marks (pulled with `?since=`) serves the views; other tabs
follow through `storage` events. Queue and copy are stored under
`mado.kb.marks.{queue,cache}.<hash of the user id>`; the module learns the user from
`GET /api/me` and keeps writes made before that in memory, so another login in the same
browser never reads them. Logout drops every `mado.kb.marks.*` key after offering to send
a queue not yet sent (§33.22). A save by the person marks the changed sections
read at their new versions. The home and the reading list take unread counts from
`GET /api/kb/marks/unread` (one request), the reading list its order from the map views
(regions in tree order, then depth-first by sibling order, so sequences keep theirs).

**Auto-read** (`page_autoread.js`). A section's own block runs from its top to its first
nested section. The reading line is at 40 % of the scroller. Each 250 ms tick the focus
is the section whose own block crosses the line, plus, only when the scroller is at its
top, the sections wholly visible above the line, and only at its bottom, those wholly
visible below it. The tick counts while the tab is visible, outside recall mode, after an
input (wheel, touch, key, pointer) since the last jump (anchor, resume, outline) and
within 90 s of that input, and is shared among the focus sections. A section is read when
its start and its end were on screen while armed and its dwell reached clamp(characters ×
40 ms, 1.5 s, 45 s). A page opened without an anchor starts armed (as in the mock-up). A
section merely sitting below the one being read never gains time.

**A page that changes while open.** The view polls `GET /api/kb/pages/{id}/head` every
20 s while the tab is visible (and when it becomes visible); a newer version shows
「このページは別の場所で更新された（版 N → M）」 with 読み込み直す, rather than replacing
what the person may be reading or editing. A changed `?recall=` on the open page switches
recall mode; `?edit=1` opens the first section's source (a new page), `?edit=<id>` that
section's.

**Editing (desktop only; hidden on touch-first and narrow screens).** A double click on a
text block (`p li dt dd th td figcaption caption`) opens it as plain text; TeX shows as
`$…$` and only its inside can change. The change (common prefix and suffix) must fall in
one text run; the view sends `POST …/sections/{sid}/text` with the changed span and up to
12 characters of context in that run, retries once with the whole run when the hub
answers that the short form occurs more than once, and otherwise shows the refusal
(ambiguous, spans markup, gone). The result is shown at once and rolled back on failure.
A stale version reloads the page and shows the difference between the version edited and
the current one, with 「今の版に同じ修正を当てる」, which sends the same span against the
current version. The source editor edits one section's HTML with line numbers; the
section spliced into the page goes to `POST /api/kb/check` 0.5 s after typing stops, and
the checker's problems (and a rejected save's 422 problems) are listed with their lines
mapped back into the section. Problems show in Japanese: `ui/kb/problems_ja.js` maps every
code of `kb.ProblemCodes` (a hub test checks the table is complete) and keeps the names
quoted in the English message; the English message, kept for models and logs, is the
tooltip and the fallback for an unmapped code; any refused save's toast names its first
problem the same way. 「次の節へ」 walks a new page section by section. 版の履歴
lists the versions and shows the hub's diff (`GET …/diff?from=`) per section (changed,
added, removed, moved; text or source); a changed section is restored as a `replace`
patch keeping the current nested sections, a removed one as an `insert` after its previous
surviving sibling (or first in its parent) without nested sections that still exist.

**Organising pages (desktop).** 新しいページ on the home (and ＋ on an open folder): the
type from `GET /api/kb/page-types` with its skeleton's headings, the path, the title, the
id and an optional item, then `POST /api/kb/pages` and the page opens with `?edit=1`. The
page's ページ menu sets the label (通常 `normal`, 要承認 `ask`, AI 不可 `never`; the
effective label and its reason show when a map branch makes it stricter), moves the page
(`PATCH …/meta {path}`) and deletes it after a confirmation. 出典 (or 参照 of a project)
ends with the attachments: links, upload, delete (409 while a section links it is
explained), and 「リンクを写す」 copying `<a href="attachment:NAME">NAME</a>`.

**Provenance and sessions.** For every session in a page's events the view asks
`GET /api/sessions/{id}/summary`; when the hub has the session the 履歴 entry links
やり取り to `/s/{id}` and the session view (`/kb/sessions/{id}`) shows the summary's title,
model, origin, machine, directory and times with 「やり取りを開く」; on a 404 it falls back
to the `kb_sessions` row without a link (§34.14). Kb events carry no transcript sequence,
so the link opens the transcript at its start. The person's saves in the browser have no
session and show as 本人.

**Verified** (headless Firefox, a scratch hub with `mado hub kb-fixtures`, desktop and
phone width, light and dark, no `securitypolicyviolation` and no window error): the home
(folders, unread counts, a two-character search, the scope, the maps), the four pages,
mini-maps and 関連, math, the widget and its isolation, auto-read and manual marks and
bookmarks read back through `/api/kb/marks`, the offline queue across a hub restart,
resume, recall through `?recall=1` and understanding on the hub, history linking to a chat
session of the scratch hub (an event added to the store for it), a text fix (saved,
refused as ambiguous, retried after another client changed the section), the source
editor's live problems and a rejected save, a diff with restore and the recovery of a
deleted section, new pages of all five types, move, delete, label, an attachment and a
link to it, the reader view's paging on a 31 KB page, the reading list, logout dropping
the stored marks, and the compact view in the map's side pane and bottom sheet.

### 33.19 AI tools and access (ai-tools track, 2026-12-01)

Built: `kb.Access` and `kb.Decide` (`internal/kb/access.go`), the visible part of a map for
a reader (`access_tree.go`), the outline (`outline.go`), the 関連 block, the guide, handles
and the read audit (`tools_*.go`); the tools (`internal/hub/kb_tools*.go`), the access-aware
record tools (`kb_tools_records.go`), the ask handler (`kb_tools_ask.go`), provider ids
(`kb_tools_provider.go`), the routes (`kb_access_api.go`) and the view `/kb/access`
(`ui/views/kb_access.js`, `ui/kb/access.css`, `ui/kb/access_api.js`). Tests:
`internal/kb/access_test.go`, `outline_test.go`, `internal/hub/m30t_test.go`,
`m30t_access_test.go`.

**Provider ids** (who serves a session's model, from its kind, profile and main model):

| id | session |
|---|---|
| `anthropic` | Claude Code on a subscription profile |
| `anthropic-api` | any upstream whose base URL host is `api.anthropic.com` (chat model or router upstream) |
| `chat:<name>` | a lightweight chat on the `[[chat.models]]` entry `<name>` |
| `router:<profile>/<upstream>` | Claude Code on a router profile, the session's main upstream |

A rule's provider `*` matches every provider. A session whose provider cannot be told
(its profile, chat model or router upstream deleted) is the most restricted reader: every
rule applies to it, whatever provider it names, so any rule that asks or denies for some
provider asks or denies for it; with no rules nothing changes. `GET /api/kb/access` lists the providers of the hub's
profiles and chat models.

**Decision table** (`kb.Decide`, pure; `Access.Check` gathers the facts). In order:

| step | input | outcome |
|---|---|---|
| 1 scope | `none` | deny `scope-none` |
| | `unrecorded` | deny `scope-unrecorded` |
| | `restricted`: a page under a listed path prefix (whole segments; the scope's leading `/` ignored) or describing an item placed on a listed map; a record type listed; a map or branch on a listed map | else deny `out-of-scope` |
| 2 label | page: strictest of its own and the effective branch labels of every placement of every item it describes; record type: stored or `kb.DefaultTypeLabels`; branch: strictest on the path from the root; map: its root's | |
| 3 rules | the reader's provider (or `*`): `record_type T`, `page P`, `map M` (the subject is on M), then `label L` on the label so far (twice, so `record_type → ask` then `ask → never` chain) | the strictest of label and matching effects; rules never loosen |
| verdict | `never` | deny `label-never` / `provider-never` |
| | `ask` | ask `label-ask` / `provider-ask` |
| | `normal` | allow |

An unknown subject is deny `unknown-subject`; the tools answer every deny with the same
"not found: …" text as for an absent id. `GET /api/kb/access/explain?kind=&id=&map=&item=
&provider=|session=` returns the decision and its facts.

**Tools** (since §35.1, 2026-12-07: the knowledge operations below run behind the hub
tools `read`, `search`, `page_write`, `map_write`, `propose kind=map` and `guide`; the
first column names the call, the old tool name in brackets; a lightweight turn offering
them may take 24 tool rounds). Every result is text of at most 16 KB (16384 bytes): a
longer one returns its first part ending `[more: read handle=more:h-… cursor=N]`, the whole text stored
in `kb_tool_handles` for one hour, for that session only. A handle holds only text cleared
when it was made: any change of a page, branch or record type label or of a provider rule
drops all the user's handles, a scope change that session's (`read more:…` then answers "not
found"); a page handle is also rechecked against the page. A map move that puts a node
under a stricter branch does not drop handles (they expire within the hour).

| call (old tool) | input | output |
|---|---|---|
| `read handle=outline` (`kb_outline`) | `{budget?}` (200..8000, default 1500 tokens) | the legend line, then per visible map `## map id title \| state \| N nodes`, then one line per node: indent = depth, `id label {alt\|seq\|parts\|axis}`, flags `p` page, `u` unread for the person, `k`/`v` known/vague, `[ask]`; over budget the deepest level of the largest map goes first (roots and regions stay), cut nodes show as `(+N)` and a line names `read map:…`; a project map's header ends `\| kind project` and its nodes carry `status=…` (none: unverified or todo) |
| `read handle=map:M[/ITEM]` (`kb_map`) | `{depth?}` | header, then the subtree as outline lines with `-> page#section vN`, then `links:` `from -> to label`; an `[ask]` root asks (grant key `read:branch:<map>/<item>`) |
| `read handle=page:P[#S]` (`kb_read`) | `{cursor?}` | `[page id vN \| path \| type]`, the reader view with `{#id … v=N}` on every section, record embeds through the access check (never: 記録なし; ask: a pointer to `record_query`), then the 関連 block (per visible placement of the article's item: breadcrumb, parent, siblings with their group mark, children, cross-links; hidden nodes left out) |
| `search store=pages` (`kb_search`) | `{q, prefix?, map?, limit≤20 pages}` | `page:id title \| path`, ` 要点1: lead`, up to 3 ` #section heading: snippet`; pages whose id, title, path or item label holds every word come first; an empty `q` lists every page newest first, one line each; ask pages as `page:id [ask] title`; never pages absent. Without `store`, `search` runs over pages, records, the inbox and items, five hits each |
| `page_write op=create` (`kb_page_create`) | `{type, page, path, title, item?, sections?: [section html], summary?}` | the given sections in skeleton order (a part follows the section given before it), missing required ones empty; `created page … section versions …` and warnings, or the problems |
| `kb_patch` | `{page, patches: [SectionPatch], summary}` | `saved page …`, the changed ids and every section's version, warnings; stale: the current version and reader text of each stale section; problems: one line each `severity section= line= code: message`, then `rules:` once per code |
| `search store=items`, `map_write op=create\|update\|link` (`kb_item`) | `{q}`; `{item, ja, en, gloss_ja, gloss_en, page, section, version}` | find: `item:id ja / en \| gloss \| maps \| page`; link adds the id to the section's `data-item` through a version-guarded patch |
| `propose kind=map` (`kb_propose`) | `{map, changes: [StructureOp], reason}` | `kbProposeStructure`'s approval (no grant key since §35.1: a proposal always raises the card; grammar in `guide topic=map-changes`); items on hidden or ask branches read as absent, so a change naming one is refused at proposal time; a `remove` with `subtree` of a visible node counts the nodes below it the session cannot see, and the card (and the map's proposal banner, from `hidden` in `…/proposals`) says 「他に N 個の非表示の項目を含む」 |
| `read handle=more:H` (`kb_more`) | `{cursor}` | the next part |
| `map_write op=status` (`kb_status`) | `{map, item, status, note?}` (status: unverified, verified, refuted, todo, doing, done) | `status of item on map m: s`; project maps only (a subject map is an error), recorded with the model and session as a `status` map event, no approval; hidden, ask and out-of-scope nodes and maps read as absent. The description says to use it only after a verification result or a milestone change the model was told about |
| `guide` (`kb_guide`) | `{topic?}` | the hub's topics work, record-types, record-type:NAME, define-record-type and map-changes, then the page topics: workflow, types, page, headings, checkpoints (the 要点 rule with its good and bad pair), blocks, links, math, figures, widgets, records, citations, problems, `type:<name>` (skeleton and empty page); excerpts of the embedded copy of `docs/page-vocabulary.md` (`go generate ./internal/kb`; a test fails when it drifts) and the page type files |

Writes need the page readable (an ask page: a live `read:page:<page>` grant of the session);
the author is the session's model (`kb.Author` model, session), so a model's sections
are unread for the person. Restricted sessions create pages only under their paths or for
items on their maps. A model's save resolves link, `data-item` and record targets as that
session sees them: a target it may not see (deny) gets the same `…-unknown` problem as an
absent one, unless the stored page already names it; the person's checks are unchanged.

**Records: one set.** There is no `kb_records`: the record tools of §29.4 are wrapped
(`kbRecordTools`) and offered to coding sessions too. Types denied for the session are not
listed (`record_types` result; the definitions name no types), not read and not written
(`no record type`; a record of one reads as an absent id);
ask types are listed, and `record_query` on one asks (grant key `read:type:<type>`; `read record:N` and `search store=records type=T` ask with the same key under their own tool); a query
without types covers the allowed ones and names the ask types it left out. `record_query`
answers in compact rows: `records N`, then per type `type name title: id|date|time|<fields>|summary`
and one row per record (cells cut at 60 characters, `|` escaped); aggregates as
`period|from|to|n|value`. Writing an ask type and updating or deleting its records stay
allowed without a card; `record_update` then answers `{"updated","type"}` only, since the
stored record would be a read.

**Ask flow.** The tool returns a §31 request: risk `other`, scopes once and session, the
card naming the page (title, id, path, sections) or record type (dates, words), the model,
the provider and why it asked. Approved, `kbAskHandler` (registered for `read`, `search`,
`record_query`, and `kb_read`, `kb_map` for requests stored before §35.1, which it maps
through the alias table) repeats the call with that grant key opened (scope, never and
provider rules are checked again) and the note carries the result (capped, with a handle);
under a session grant later calls run at once. Rejection and expiry carry no content.

**Read audit.** `read` events (`kb_events`, plus a `provider` column) name the session,
model and provider and the sections given: a page read and its continuation the sections
whose text the part contains (the section the part starts in included), summaries `read`
and `read: more`; a page search the sections of the snippets shown, summary `search: lead
and snippets` (a lead and a snippet count as a read of those sections); a stale patch the
sections whose text it returned (`page_write: stale`). Rows stored before §35.1 carry
`kb_read`, `kb_more`, `kb_search: …` and `kb_patch: stale`; the UI words both alike. The outline,
maps, items and record reads write no page event. The session is put into `kb_sessions`
with its provider on its first read. Routes: `GET /api/kb/access/audit[?session=&page=]`,
`…/audit/sessions/{id}`, `…/audit/pages/{id}`.

**Routes** (owner's data only): `GET /api/kb/access` (`{labels, type_labels: [{type, title,
label, default, stored}], provider_rules, providers, maps}`), `PUT …/types/{type}`
`{label}` (`""` restores the default), `GET …/maps/{map}/branches` (`{map, branches: [{item,
ja, en, parent, depth, own, effective}]}`), `PUT …/maps/{map}/branches/{item}` `{label}`
(`""` removes), `PUT …/providers` `ProviderRule` (effect `""` deletes; a label rule names
normal or ask), `GET …/explain`, `GET …/sessions/{id}` (scope, provider and model; the scope
is changed with `PATCH /api/sessions/{id}`), the audit. Page labels stay the pages routes'.

**Corrections to §33.9 to §33.11.** The session scope is the hub's `session_opts` (§35.6),
not `kb_session_scopes`, and restricted adds page path prefixes. Provider ids are the table
above, not upstream names. `kb_search` takes `prefix` and `map` and limits pages;
`kb_page_create` takes `sections` and `item`; `kb_records` is not built (the record tools
are); `kb_item` and `kb_guide` are new. There is no `PUT /api/kb/access/pages/{id}` and no
`PUT /api/kb/access/sessions/{id}`.

**System prompts.** One stable sentence each: `chat.ClaudeSystem` and `chat.DefaultSystem`
(only when `read` is offered) point at `read handle=outline` and `guide`.

**Measured** (`TestKBScriptedTask`: outline, search, map, read, guide, a refused patch, a
good patch, find, create and link an item, propose a node): 11 results, 18 102 bytes, about
5 600 estimated tokens; the largest is `kb_read` of the TLB page (10 092 bytes, ~3 000),
then `kb_outline` at budget 1500 (4 235 bytes, ~1 340; both fixture maps whole would be
about 2 500). Token estimates are 0.85 per non-ASCII character and 0.35 per ASCII
character (`kb.EstimateTokens`).

**Project statuses.** `kb.MapStatus` (set in `maps_project.go`) gives a project map's kind
and statuses to `kb_outline` and `kb_map`; subject maps get nothing, so their lines are
unchanged. `kb_status` writes them (§33.17).

**Left out.** `discussed` events from digests (a digest names no page ids yet; matching
titles is guesswork); the 共通 grouping of relations identical on every map; provenance
events for record reads (the approvals table audits ask types).

### 33.20 Import (import track, 2026-12-01)

Existing material comes in by mechanical conversion, without model calls: faithful,
checker-clean, well-structured pages marked as imported; the important ones are
rewritten later by a model through the tools, section by section. Code:
`internal/kbimport` (converters, apply, figures), `internal/hub/kb_import_{api,run}.go`,
`cmd/mado/kbimport.go`.

**Pipeline.** A converter produces pages as a model (sections, blocks with their source
text and line, pending links), plus the items and draft maps to create. `kbimport.Apply`
then gives mapped pages their stored ids and new pages free ids and paths, creates the
items, resolves links in a second pass (all ids known), and checks every page with
`kb.Checker` against the batch's targets (other imported pages count as existing). A
checker error inside a block shrinks that block to `<pre><code>` with its source (a 出典
item to its text, the 概要 to plain sentences) and the page is checked again; an error
outside any block skips the page, and links to it fall back to text. Pages are stored with
`Store.CreatePageWith` / `ReplacePageWith` and the real checker (no person read marks, so
imported sections are unread), attachments as hub files (`files.Classify`, the quota).
Author: `kb.Author{Kind: import, SessionID: "import-<ms>"}` (no model) with summary
`import: <source file>`, the session registered with source `import` and actor kind
`import` (no model, no provider). The page UI shows it as 取り込み with the source file.

**Re-import.** `kbimport_pages(user, source, key, page_id, html_hash, version)` maps each
source file (vault-relative path; for books `ja/cNN/sMM`) to its page, with the hash of
the generated HTML and the page version the import wrote. Same hash: unchanged. Else the
page is replaced, except sections whose version is newer than the import's (someone edited
them since: kept as stored and reported as conflicts) and sections present in the
imported version but gone now (deleted on purpose: not brought back). A page deleted since
is skipped. Draft maps are recorded in `kbimport_maps` with a fingerprint of the structure the import
wrote (placements with parent, order and group fields, and links). A later import with a
larger plan (the whole book after one chapter) adds the planned nodes the map lacks, under
their planned parents in planned order, through `ApplyStructure`, and records the new
fingerprint. A map frozen since, or whose structure no longer matches, is left alone and
reported as conflicted; a row from before fingerprints counts as edited when the map has
an event by anyone but an import. Maps are never recreated and nodes never moved or
removed. `MapReport` carries `status` (created, updated, unchanged, conflicted, failed,
planned), `added` and `conflict`.
An import set needs a name (`source`; vault default `vault:<dir>`, books `latex:<CODE>`).

**Obsidian vault → pages.** One page per note, `note`, or `project` when its top headings
match a goal and two more project roles (目的/goal, 要件/保証, 設計, リスク, マイルストーン,
進捗, スコープ, 参照; a mapping file overrides). Path = prefix + vault path without `.md`;
id = ASCII slug of the file name, else `n-<hash>`. Title: a leading H1, front matter
`title`, the file name. Front matter: `date`/`created` → 日付, `chapter` → 章 (note);
`status` → 状態, `period` → 期間 (project); `tags` and inline `#tags` and other keys → a
メタデータ part (a dl), tags optionally as items `tag-<slug>`. Headings: the shallowest level
→ top-level parts, the next → nested parts, deeper → bold paragraphs; ids are ASCII slugs,
or ASCII words plus a 6-hex hash for Japanese headings. Project headings take their role
in skeleton order (the author's heading kept as a nested part or a bold first line);
others become parts. 概要 = the first paragraph (two sentences at most), 要点 generated
from the first sentence of each role section for projects; the report marks both as
needing a rewrite. Lists nest, tasks read ☐/☑, tables pad ragged rows and drop an empty
header row, code blocks keep their language as `data-lang` (normalised, lower case),
`$…$`/`$$…$$` stay TeX (unbalanced braces → code), callouts map to note/tip/caution, plain
quotes to note, `==x==` to strong, `~~x~~` stays literally `~~x~~` (no element says
"struck"), horizontal rules and `%%` / HTML comments drop, raw HTML and Dataview-style
plugin blocks become code. External links leave their text plus a `[n]` link to 出典
(参照 for projects), where each URL is a `cite`: GitHub issues and pull requests
`issue`/`pr` `owner/repo#N`, arXiv and DOI `paper`, other https `web`; plain http stays
text. Footnotes become 出典 items `注id:`. Wikilinks (`[[Note]]`, `|alias`, `#Heading`,
`#^block`, `[[#Heading]]`, aliases from front matter) and relative `.md` links become
`page:` links; unresolved ones keep their text with ［未解決］ and are listed. An image on
a line of its own (`![[x.png]]`, `![alt](x.png)`) becomes an image figure: the file an
attachment, `<img src="attachment:…">` with the Markdown alt text (else the file name;
`![[x.png|300]]` is a width, not alt), the caption from an italic line right after it
(same or next paragraph) or else the file name, and the description `画像: <alt>`, which
the report lists per page as `needs_description`. Images inside a sentence and PDFs stay
attachment links; note embeds become links. A mapping file (TOML `[[rule]] path type label skip to`, longest
path wins) sets type and label per folder or file; `to` puts the matched folder or file
under another path (an English folder name, a note moved to `Inbox`), while ids, links
and the re-import key keep the vault path.

**LaTeX lecture notes → pages** (the Japanese edition; `--english` adds the English one
under `en/`, ids `en-…`). Per chapter: an overview page `…/NN-題名/00 概要` (lesson info
dl, intro, the list of section pages, 要点 from the chapter's keypoints when they give 3 to
6 points, else a 章のまとめ part; its 概要 names the chapter's topics from the lesson keywords, five
at most, and adds the chapter's summary keypoint, one titled まとめ or Summary, else the
last; a section page's 概要 is its own first keypoint; pages with neither keep the first
sentences of their text) and one note page per `\section` (`NN.MM 題名`, id
`<book>-<label>`), with `\subsection`s as parts (ids from their labels). Short sections are
not merged, so every id stays stable. `definition` → a nested part titled by the
definition, carrying the terms it defines as `data-item` (a dl when already nested);
`example` → a nested `example` section; `keypoint`, `note` → note callouts;
`\margin`/`\sidenote`/`\footnote` → note, `\tip` → tip, `\caution` → caution callouts after
the paragraph they annotate; `\source` and `\cite` (resolved from the bib files) → 出典;
`\cref` → `page:`/`#` links titled by the target (「節名」, 図（…）, 表（…）, 式, 例); `\term`
→ strong and an item (id from the glossary's English term, labels from `glossary.tsv`),
`\index` dropped; tables with booktabs → vocabulary tables (`\multicolumn` split into empty
cells); `lstlisting` → code with its caption as a paragraph and its `language` as
`data-lang` (`C++` → `c++`, `[x86masm]Assembler` → `x86asm`); math as TeX with the chapter's
`\newcommand`s expanded and siunitx as text (`25.6 GB/s`, in math `\mathrm{}`).

**Figures.** Each `\input{figures/…}` is copied to a scratch directory and compiled
standalone in the TeX Live image (`docker run --rm --network none`, only the scratch
directory mounted): XeLaTeX with the dvisvgm PGF driver (LuaTeX-ja refuses DVI) and
`dvisvgm --no-fonts`, so glyphs are paths. Japanese fonts are scaled to the books'
luatexja size (1zw = 0.962 em), so labels break where the PDF does. `NormalizeSVG` keeps
each glyph outline once in the figure's `<defs>` and draws it with `<use href="#gN-M">`
(the dvisvgm ids, scoped per figure by the checker and the renderer), keeps clip paths of
plain shapes, drops metadata, maps fills to `box`/`box-accent`/`txt` by lightness and
strokes to `line`/`line-accent`, keeps `stroke-width`, dash arrays (odd lists doubled),
offsets, caps and joins as numbers (the figure's miter limit once on a wrapping group), and
writes path data relative in hundredths (`svg_path.go`). Each figure is then checked inside
a probe page; one that fails, or exceeds 256 KiB, or would push its page past 900 KiB,
becomes an image figure of a PNG attachment (a second build with Ghostscript at 160 dpi,
shown at its 96 dpi size). Every figure carries its caption and a description: the caption
plus the sentence that first refers to it.

**SVG whitelist (decided 2026-12-01).** The vocabulary gained the numeric stroke
attributes, validated transforms, same-figure `defs`/`use`/`clipPath`, raster image
figures and `data-lang` (§33.16); colours stay theme classes (`fill`/`stroke` values would
ignore the theme and dark mode). Before, TeX output passed only by losing fidelity: dash
patterns dropped in 56 figures, stroke widths quantised to three classes, every glyph
occurrence copied, 111 code blocks without their language. Re-measured on both books
(figures built, `TestRealBook`, scratch store; HTML of all stored pages):

| book | page HTML before → after | of it inline SVG | largest page | time |
|---|---|---|---|---|
| CS6290 (217 pages, 97 figures) | 6.75 → 4.11 MB (1.64×) | 5.58 → 2.95 MB (1.89×) | l08-rob 183 → 96 KB | 24 s → 24 s |
| CS7295 (60 pages, 100 figures) | 7.10 → 3.95 MB (1.80×) | 6.17 → 3.03 MB (2.04×) | l04-bank-conflicts 527 → 210 KB | 25 s → 24 s |

All 197 figures inline, no fallback, no checker error; no figure is reported as
approximated any more (49 pages carry dashed strokes, all 111 listings have a
language). What remains approximate: colours (theme classes by lightness, so the books'
red and accent fills read as grey or the region hue), opacity, and line breaks inside a
few text-width nodes, where xeCJK and luatexja still break one character apart. The SVG
is now mostly glyph outlines (about 4 of 6 MB before path shortening): Japanese glyphs
rarely repeat within a figure, so `use` halves the SVG rather than shrinking it threefold,
and glyphs are not shared across figures because ids are scoped per figure.

**Routes** (cookie auth and CSRF; one running import per user, others 409):

| route | answer |
|---|---|
| `POST /api/kb/import/markdown` `{path, source?, prefix?, include?, exclude?, mapping? (TOML), tag_items?, dry_run?}`, or multipart `file` (a zip) + `options` (that JSON) | 202 `{run}`; `path` must lie under `[kb_import] allow`; a zip is unpacked into the scratch directory (regular files, no paths leaving it) |
| `POST /api/kb/import/latex` `{path, source?, prefix?, book?, figures?, english?, map?, chapters?, dry_run?}` | 202 `{run}`; figures only with `[kb_import] tex_image` |
| `GET /api/kb/import/runs`, `GET …/runs/{id}` | `{runs}`, `Run {id, kind, source, state running\|done\|failed\|interrupted, dry_run, progress {phase, done, total, current}, error, started_at, ended_at, counts}` |
| `GET …/runs/{id}/report?format=text` | the `Report` JSON, or its text |
| `POST …/runs/{id}/resume` | 202; an interrupted or failed run again (unchanged pages are skipped) |

`Report {kind, source, dry_run, duration_ms, pages: [{key, file, id, path, type, label,
status created|updated|unchanged|conflicted|skipped|failed|planned, sections, bytes,
needs_rewrite, warnings, conflicts, fallbacks, error}], counts, sections, warnings_by_code,
approximations: [{file, line, kind, detail}], approximations_by_kind, unresolved_links,
figures: [{file, figure, page, mode inline|attachment|missing, bytes, reason}], items,
maps, tags}`. Runs are rows of `kbimport_runs`; a hub that stops marks running ones
interrupted at the next start. `[kb_import]`: `allow` (directories), `tex_image`,
`max_upload_mb` (200), `scratch`.

**Measured** (2026-12-01, scratch hub, figures built; `mado hub kb-import latex`): CS6290,
22 chapters: 217 pages, 1 039 sections, 97 figures all inline, 544 items (1 reused from
the fixtures), map `cs6290-import` 545 nodes, 0 fallbacks, 0 unresolved, warnings
heading-style 32 and point-statement 3, 24 s. CS7295, 12 lessons (through the route): 60
pages, 614 sections, 100 figures inline, 494 items (46 shared with CS6290), map
`cs7295-import` 541 nodes, warnings heading-style 107 and point-statement 4, 25 s. Database
with both books and the fixtures: 51 MB. The synthetic vault (`internal/kbimport/testdata/
vault`, 21 notes, one skipped by its mapping) imports with no checker error and no fallback.

### 33.21 End-to-end check (2026-12-01)

The merged system was used as a whole on a scratch hub (`--local-login`, fixtures, both
lecture-notes books and the test vault imported: 432 pages, 1 309 items), a scratch worker
with a fake Claude CLI that calls the hub tools through the MCP relay, synthetic terminal
transcripts, and a scripted fake Messages API; headless Firefox at 1440 px and 390 px,
light and dark. Fixed then: section anchors lost by the SPA router, fixtures stored with
`IndexOnly` hashes (a one-word fix marked every section changed), a record embed checked
as another record than the one rendered (octal parse) and page and record-type grants
sharing keys, `kb_item` seeing under an ask branch, a panic placing the root of an empty
hybrid map, a full scan in the relations aggregate (325 ms → 6 ms), labels of items made
after the item index was cached, and several smaller UI gaps (focus on the open map, the
status history of project nodes, the empty map, one label vocabulary). Measured on that
hub: every knowledge route answers in under 10 ms, search 2 to 8 ms, the largest page
(187 KB) and the 545-node draft map draw in about 110 ms; `kb_outline` takes 0.6 s,
`kb_read` of a large page and `kb_map` of the draft map 0.4 s. Two gaps it found were
closed afterwards: a tool call in flight when its worker disconnected waited for the MCP
server's timeout (2 min 15 s for the normal class; now answered at once, §35.3), and a
first import of one chapter left the book's draft map at that size (an untouched draft map
now grows, §33.20). The open items it listed were closed or narrowed in the final pass:
hidden targets in a model's save, unknown providers, `kb_more` after a tightening, hidden
nodes in a subtree removal (§33.19), the Japanese texts, offline editing controls, project
page chips, the map split action and the transcript's cut bodies.

### 33.22 Offline reading and mark sync (offline track, 2026-12-01)

On the iPhone the knowledge base is read-only and must be readable offline: pages (math,
figures, record embeds as of the last sync, widgets), maps, the reading list and chosen
transcripts. The only writes are the person's own marks (read, understanding, bookmarks,
positions), queued and sent later, last write wins per key by client time (§33.7).

**Decisions.**
* The copies live in **IndexedDB, written by the page**, never in the service worker's
  cache. The worker keeps its rule of §29.9 (no `/api`, SSE or `/files`): authenticated
  JSON in a shared Cache Storage is hard to scope per user and to clear reliably, and a
  worker cannot tell a logout from a lost network. The one exception is the widget host
  `/kb/widget-host`, a constant document without credentials: the worker stores it at
  install with its headers (the sandbox CSP comes with it) and serves it network first.
  A sandboxed frame's own navigation bypasses the service worker, though (found in the
  final pass: widgets failed offline in Firefox with the hub stopped), so the page loads
  the host as `/kb/widget-host?v=<UI version>`, which the hub answers with `Cache-Control:
  public, max-age=31536000, immutable` (the UI version hashes the host document too); the
  browser's own cache then serves it offline. Unversioned it stays `no-cache`.
  KaTeX (`vendor/katex.mjs`) is now among the precached versioned files (`ui_app.go`
  takes `.mjs`); MapLibre stays out (knowledge maps are SVG). Navigations fall back to the
  stored shell after 4 s, not only on failure: a hub behind a VPN that is off may never
  answer.
* **No new API route.** `GET /api/kb/pages` and `GET /api/kb/maps` already list every
  page's `version` and `updated_at` and every map's `updated_at`, so a sync asks two lists
  and then fetches only what changed; transcripts continue from their `after` cursor. A
  bulk "which changed" route would save nothing. Added: the shell route `/kb/offline`
  (`kb_offline.go`).
* **Attachments** of pinned pages only, each up to 10 MB and 100 MB in all, as blobs in
  the same database (one place to count, evict and delete; a per-user Cache would be a
  second store to clear). Offline a tap on an attachment link opens the stored blob, or
  says 「この添付はこの端末にない」.
* Pages labelled `never` for AI are cached like any other: the label is about models, not
  the owner's devices. 「この端末に残さない」 per page or folder prefix is the device-side
  control.

**Store** (`ui/kb/offline_db.js`, a small promise wrapper; `offline.js`). One database
per user, `mado-offline-<hash of the user id>` (the hash of `marks.js`), with an `owner`
row holding the id itself; a mismatch empties it.
* `entries` (key `kind\0key`): `{kind, key, j (the route's JSON), ver, page, synced,
  used, size, pin, search?}`. Kinds and their routes: `page` (`GET /api/kb/pages/{id}`,
  `ver` = version and updated_at, `search` = title, path, lead, label and each section's
  heading and own text, extracted once when stored), `records`, `prov` (the page's
  records and provenance), `item` (`/api/kb/items/{id}`: contexts for 関連 and mini-maps),
  `map` (the MapView), `counts` (`/api/kb/aggregate/maps/{id}`), `sum` (session summary),
  `ksession`, `transcript` (`{session, blocks, last}`: the lite blocks of
  `/api/sessions/{id}/blocks?after=`), and the lists `pages`, `folders`, `maps`, `unread`
  (`|0`, `|1` for `sections=1`), `items`, `shared`, `ksessions`.
* `blobs` (key `page/name`): attachments. `meta`: `owner`, `pins {maps, folders, pages,
  sessions}`, `excl {pages, prefixes}`, `budget`, `sync {last}`, `persist`.
* localStorage: `mado.offline.me` (the last identity `/api/me` gave, without the CSRF
  token, for an offline start), `mado.offline.store` (which store this browser had, to
  tell a system eviction from a first start), `mado.offline.logout` (below).

**Reading through** (`offline_fetch.js`; `pages_api.js`, `maps_api.js` and `api.js`
export its functions, so every view reads the same way). Online: the network, stored on
success, with a 5 s timeout when a copy exists (the copy then, the answer still stored when
it comes); 404 and 403 delete the copy. Stale while revalidate for the home lists, the
reading list's inputs, map views and tallies: the copy at once, the network behind it,
and `onFresh(kinds, fn)` listeners (home, reading list, map) reload in place when the
answer differs, keeping scroll position and selection. Offline (browser offline, or a
request failed with status 0, or a timeout): the copy; without one the views show
「オフライン：この端末には保存されていない…」. While unreachable the module asks
`/api/me` every 15 s, on `online` and when the app becomes visible; the answer brings the
views fresh data. Map views offline show queued understanding marks on their nodes
(`marks.js` gives `offline_fetch.js` the queued levels). Search offline (or when the hub
fails) runs over the stored pages: NFKC, lower case, every term a substring of a section's
heading and text or the title, results in the hub's shape.

**Indicator.** Every knowledge view (and a stored transcript) shows a pill: 「オフライン ·
12/01 18:20 に同期」 with the oldest sync time among the copies the current view was given
(reset on each navigation), 「ハブに届かない · … に同期した版」 when online but a copy was
used, 「同期中 ページ 3/20」 while syncing, and 「未送信の印 N 件」. It links to
`/kb/offline`. While offline the root carries `mado-offline`: editing controls, the page
menu, uploads and 新しいページ are hidden, the sidebar's new-chat links dimmed; any view
outside the knowledge base says it needs the hub; `/s/{id}` shows the stored transcript
when pinned (read-only, `Transcript` with no approvals).

**What is kept** (policy). Every page opened (unless excluded); in the background the
pages of pinned maps (their nodes' `page_id`) and pinned folders (path prefix), pinned
pages, the first ten of 続きから読む, and every page already stored; pinned transcripts
only. Pins: 「この端末に保存」 on the map toolbar, each folder of the home tree and the
page toolbar; 「この会話を端末に保存」 on the knowledge session view and in a page's 履歴
next to やり取り.

**Sync** (`offline_sync.js`; iOS has no Background Sync or Periodic Sync, so it runs in
the page while the app is open and the hub answers): 3 s after start, 2 s after a
reconnect, every 10 minutes while visible, on 「今すぐ同期」 and after a pin. A run: flush and
pull marks; refresh the lists; delete entries of pages gone from the hub; refresh tallies of
every map and the views of pinned and stored maps; fetch the wanted pages whose
`version`/`updated_at` differ from the stored `ver` (pinned first, two at a time, each
fetch the same set of reads as the page view: page, maps, item, records, provenance, item
targets, session summaries); mark the unchanged ones synced now; transcripts from their
cursor; attachments; set the `pin` flags; evict. Each stored page is a finished step,
so a run cut short (offline, 中止, the app closed) resumes by recomputing what differs.
Writes during a run do not count as use.

**Budget and eviction.** 100 MB by default (50 MB to 1 GB in the view). Over it, entries
are removed least recently used first (`used` = the person's last read), a page with its
records and history and attachments, never pinned entries nor the small lists; a
`QuotaExceededError` evicts to 80 % and retries once. The view shows the store's own count
by kind and the browser's `navigator.storage.estimate()`. `navigator.storage.persist()` is
asked when the person pins something (a user action) and from the view's 「求める」; the
view says what the browser granted.

**App start without the hub.** `whoAmI` asks `/api/me` (5 s when an identity is stored).
Status 0, a timeout or a 5xx with a stored identity starts offline with it (the marks
queue is bound to it, so marks set now persist in localStorage and survive iOS closing the
app); 401 is a logout as before (`api.js` goes to `/login`); no stored identity shows
「ハブに接続できない」 with もう一度. Offline at `/` the app opens `/kb`.

**Marks.** The queue of `marks.js` binds to the stored identity at an offline start
(before, it waited for `/api/me` and kept marks in memory only). `ready()` no longer asks
the hub once a user is bound; flush and pull time out after 20 s (a hanging request kept
the queue from ever flushing); a failed request with status 0 marks the hub unreachable.
The queue flushes on reconnect, on `online`, every 15 s while pending and on the first
online start. Logout is guarded (`offline_ui.js` replaces the old drop-on-submit): with
unsent marks online it asks, sends them and logs out (or asks again before discarding when
sending fails); offline it asks before discarding. Then the marks copies and the store go,
and the form is posted. A logout while the hub is away cannot reach it: the device data is
deleted at once, `mado.offline.logout` is set, and the next start that reaches the hub
posts `/logout` before storing anything.

**Privacy.** Every database, localStorage key and blob is scoped by the user id (hash plus
the `owner` row). Logout and 「この端末のデータを消す」 delete every `mado-offline-*`
database of the origin, any `mado-user-*` cache (none are written), the identity, the
marks copies and the knowledge views' unscoped localStorage (`mado.kb.*`: open folders,
seen layouts). A start confirmed by the hub as user B deletes every other user's database
and marks copies and, when another user's store was here before, the unscoped `mado.kb.*`
keys, so a failed deletion never shows A's data to B.

**iOS** (checked against WebKit's "Updates to Storage Policy", 2023, and "Full Third-Party
Cookie Blocking and More", 2020, and MDN's storage quota page; not tried on a device):
* Quota from iOS 17: up to 60 % of the disk per origin in a browser; a Home Screen web app
  has the same origin quota. No prompt since Safari 17: a write over quota fails with
  `QuotaExceededError` (handled as above).
* The 7-day cap on script-writable storage (IndexedDB, localStorage, service worker
  registrations and caches) applies to Safari tabs without user interaction; Home Screen
  web apps keep their own day count and WebKit does not expect their data to be deleted.
  Install the app to the Home Screen for offline reading.
* `persist()` / `persisted()` exist from Safari 17; WebKit grants by heuristics such as
  running as a Home Screen web app, without a prompt. Under storage pressure WebKit evicts
  whole origins, least recently used first, skipping persistent ones.
* A whole-origin eviction also takes localStorage (the identity, the queue, the pins): the
  app then starts as on a first launch (the login cookie is not script storage) and
  stores again what is opened; an emptied database with localStorage left is detected
  (`mado.offline.store`) and said in the view, and the next sync refills it. Pins are lost
  with the database.
* Not verified here: whether a Home Screen app shares storage with Safari tabs (pin from
  the installed app); Background Sync and Periodic Sync support (the design assumes none);
  how long iOS keeps a service worker alive (the design never relies on it beyond
  answering a fetch).
* Tailscale off: the hub's name may not resolve or its address may not answer at all; the
  worker's 4 s navigation fallback and the page's 5 s timeouts keep the start bounded.

**Limits.** Record embeds and map node states are as of the last sync (understanding marks
set offline are overlaid on map nodes; unread rings are not); a page kept by a pinned map
or folder says so on its pin button (dashed, 「地図の保存で端末にある」); editing, chat, the
hub's search, proposals and editions need the hub: offline the map view disables 編集 and
hides the editing panel, the empty-map form, proposal decisions and status buttons under
a line saying so, and the page view says editing waits for the hub; 「この会話を端末に保存」
is also on `/s/{id}`; reading positions set offline are queued like other marks.

**Measured** (scratch hub, fixtures: 4 pages of 10 to 23 KB HTML, two maps of 155 and 64
nodes, headless Firefox): with map `ca` pinned the store holds 26 entries, 278 KB (pages
77 KB without and about 120 KB with their search text, maps 99 KB, items list 52 KB, the
rest small); Firefox's estimate for the origin was 3.9 MB with the precached shell
(KaTeX 0.6 MB). A page entry is about 1.3 times its HTML plus its search text (0.4 to 0.9
times the HTML; less with inline SVG), so 300 pages of 50 KB (the imported lecture notes)
come to about 25 to 30 MB with their history and items: within the default budget.
Verified: browsing with the hub stopped (no reload, after a full reload, after closing and
reopening Firefox with the same profile) and in Firefox's own offline mode; the start on
the knowledge home; pinned pages and the map with math, widgets running, mini-maps, 関連,
a record table and an attachment; the reading list; a pinned transcript; 「この端末には
保存されていない」 for a page never opened; read, bookmark, understanding and recall offline,
queued (3 marks) and sent on reconnect; local search; a server change seen offline as the
old version, then the "更新された" banner and 更新あり after the sync; eviction by use with
pinned pages kept; logout online and offline (store, identity and marks gone; the hub's
session ended at the next start); a second user in the same browser seeing nothing of the
first; phone and desktop widths; no window error and no CSP violation.

## 34. Complete session record: ingesting Claude Code transcripts (M32, decided 2026-12-01)

The hub keeps the complete record of all AI sessions, including Claude Code sessions
started outside mado in a terminal on any machine that runs a worker. Until now those
existed only as JSONL transcripts on that machine (the M3 import of §14 was one-shot,
admin-only and kept raw lines). Knowledge pages will record which session created or
edited them and must find sessions from pages and projects in both directions; chat
digests (§29.10) should cover every session. The hub's disk will be enlarged; the goal is
"store everything", economically. The code is `internal/transcripts` (worker engine),
`internal/worker/ingest*.go`, `internal/hub/{ingest,ingest_store,eventstore,sessions_api}.go`
and the SPA's `components/sessionrecord.js`, `views/sessions.js`, `views/machine.js`.

### 34.1 Decisions

* **On by default.** `[ingest] enabled` defaults to true in `worker.toml` (the owner's goal
  is the complete record; a machine opts out, or a project with `exclude`); `mado local`
  defaults to false (hub and transcripts are on the same disk). The hub side
  (`hub.toml [ingest] enabled`, default true) asks each capable worker for its transcripts
  with an `ingest_rescan` after `hello`; an older hub never does, so a new worker sends it
  nothing. `claude_history` (§14) still works with `[ingest]` off and is skipped with it on.
* **External sessions are ordinary sessions** (`sessions.origin = 'external'`, kind `code`,
  state `exited`): same list, transcript view, rename, delete, search and digests. They are
  read-only: the control routes (`send`, `approve`, `interrupt`, `stop`, `mode`,
  `auto_resume`) answer 400, `resumable` is false, reconcile never sees them (they are
  ended). `created_at` is the first stored line's own timestamp, `last_ts` the newest one.
* **One file, one session.** A file maps to at most one external session
  (`ingest_files(machine_id, path) → session_id`); the session is created with the first
  line the hub stores, so a file whose lines are all duplicates or covered creates nothing.
* **The worker owns offsets, the hub owns the identity of lines.** The worker advances a
  file's offset only after the hub acknowledged the batch, so a crash, a lost connection or
  a refused batch re-sends lines and never skips any. The hub keys every stored line
  (§34.4), so whatever is sent twice is stored once. Together: no gaps, no duplicates.
* **mado-started conversations are not stored twice.** A mado session already has the
  conversation as stream-json, which is richer (results, usage, approvals). Rule: a line
  whose timestamp lies inside the span of a mado session of the same machine and
  conversation id (`created_at − 5 s` to its last event `+ 5 s`, open while it has not
  ended) is *covered* and skipped. Lines outside every span are attached: a conversation
  continued in a terminal after the mado session ended (`claude --resume` there) becomes an
  external session whose first stored line is the next human prompt (non-prompt lines
  before it are dropped as the tail of the mado run). The worker also holds back the files
  of live shims and every new file while a shim has not reported its conversation id, so
  the hub learns the id before it sees the file. The covered and dropped counts are on the
  machine page.
* **Polling, no inotify.** The project uses no file watcher; a scan stats the transcript
  directories every `poll` (10 s) and opens only files whose size, mtime or inode changed.
* **Economical storage for every session** (§34.6), behind the existing store API: readers
  that need the original (`Events`, `EventsBefore`, `LastEvents`, the rate-limit and chat
  runner paths) get it back; the transcript view and the SSE catch-up page the inline form.
* **The SQLite database holds the blobs.** `files.Blobs` (one file per sha256 on disk)
  stays for uploads. Event bodies are many small strings (1 KB to a few MB) whose
  references must change in the same transaction as the events; one file each would cost
  an inode and a 4 KB block apiece and a second, non-transactional reference count.

### 34.2 Format assumptions

The transcript format is Claude Code's internal one. The first release took these from
this repository (§14, `internal/history`, the stream-json renderer and its fixtures). They
were then checked against the structure (not the content) of 190 real top-level
transcripts of one machine, 343,105 lines, 748 MB; each is marked **verified** or
**corrected** with what was measured. Every one is parsed tolerantly (a missing field
degrades, never fails a line), and **an unknown `type` is never an error**.

1. Transcripts live at `<config dir>/projects/<mangled cwd>/<session uuid>.jsonl`, one
   JSON object per line, append-only in normal operation. **Verified.** Deeper
   directories exist and are not ingested: `<session>/subagents/*.jsonl` (1,359 files in
   the sample), `<session>/workflows/**.jsonl` (1,016), `tool-results/`, `memory/`
   (§34.12).
2. A line may have a string `uuid` that stays the same when Claude Code copies the line
   into another file (a resume or fork). **Corrected:** a uuid is not unique. 78 uuids
   repeat within one file with different bytes where only `cwd`, `promptId`, `slug` or
   `parentUuid` differ and `message` is identical; 18 appear in two files (a copy on
   resume or fork). The key of a line with a uuid is therefore the uuid plus a hash of
   what the line says (§34.4); lines without one are keyed by a hash of the session id
   and their bytes.
3. A line may have a string `timestamp`. **Corrected:** RFC 3339 UTC with `Z` on the
   236,609 lines that have one; about 106k lines have none; times are **not monotonic**
   within a file: 149 of 190 files jump back by more than 5 s (4,457 jumps; median 0.1 s,
   p95 82 s; 70 user lines more than an hour back). File order is the truth for
   sequence; a timestamp is an attribute of its line. A line without one takes the
   previous line's, else the next one's, else the newest time seen so far, else the
   hub's clock. Where a rule needs a clock (the mado span, deletion tombstones, digest
   days) it uses the newest time seen so far in file order (§34.4, §34.8); a session's
   start and end are the minimum and maximum over its lines.
4. `cwd` on a line is the session's working directory. **Corrected:** 103 files name
   more than one `cwd`, 5 none. The session's `cwd` is the first one (where it started);
   every distinct one is kept in `session_cwds`, so "sessions of a project" finds the
   session under any of them (§34.8).
5. `type` is one of the types in the table below; `message.content` of `user` and
   `assistant` lines has the stream-json shape that `internal/render` draws. `isMeta` and
   `isSidechain` user lines are not prompts; `message.model` on an assistant line is the
   model. **Corrected:** besides the conversation there are attachments, AI titles and
   many bookkeeping types, and an assistant content block `fallback` (7 occurrences)
   next to `tool_result`, `tool_use`, `thinking`, `text` and `image`.
6. Titles: **corrected.** Precedence, lowest first: the first human prompt (not starting
   with `<`), the newest `ai-title` line's `aiTitle`, the newest `custom-title` line's
   `customTitle`, a rename in mado (`sessions.title_rank` keeps the source; a title
   stored by the first release counts as a prompt title).
7. `claude --resume` in a terminal appends to the same file (the conversation id is kept),
   as `-p --resume` does (docs/claude-code-facts.md §5). If it starts a new file instead,
   assumption 2 makes it a continuation (`resumed_from`) without duplicated lines.
   **Verified** in part: the copies of assumption 2 exist.
8. A compaction may rewrite a file; the rewrite keeps the old lines' `uuid`s. Not
   measured.
9. Tool outputs appear twice in a line (in the `tool_result` block and in a
   `toolUseResult` object). **Verified and widened:** on all 40,597 such lines; of 14,458
   results over 1 KiB, 14,333 are also over 1 KiB in `toolUseResult`. The copy is often
   not byte-identical (a Read result carries `cat -n` line numbers, `toolUseResult` the
   bare file), so blob sharing did not absorb it; layout 2 stores it as a reference
   (§34.6).
10. Lines may start with NUL bytes after a crash (§14). **Verified:** two lines start
    with NUL, two are unparsable. NULs are stripped and the line stored; a line that is
    not JSON is kept as a hidden `mado_unparsable` record; both are counted per file
    (`ingest_files.nul`, `unparsable`).
11. Stream-json events of a mado session and the transcript lines of the same conversation
    share no identifier the hub can rely on, hence the time-span rule of §34.1, which now
    reads the file-order clock (§34.4).
12. **New:** a transcript file may be unreadable by the worker (root-owned files were
    seen). It is counted as "unreadable (permissions)", not reported as an error, and
    tried again hourly (§34.3).

Line types and how each is treated (`history.ClassOf`, `render.TranscriptBookkeeping`):

| type | measured | treatment |
|---|---|---|
| `user`, `assistant`, `system` | the conversation | events as before; a `fallback` content block is a neutral notice |
| `attachment` | 63,599 lines, 91 MB (12 % of the bytes) | an event shown as one compact line ("attachment: kind · name"); the lite row keeps only its short fields, the body is behind "Show full"; never a prompt, so never a title and never in digests |
| `custom-title` | 12,357 lines (mostly repeats) | the title (rank 3); a hidden notice |
| `ai-title` (`aiTitle`) | 1,122 lines | the title (rank 2); a hidden notice |
| kebab-case bookkeeping (`queue-operation`, `last-prompt`, `mode`, `bridge-session`, `permission-mode`, `agent-name`, `api-request…`, `file-history-snapshot`, any other with a `-`, and `summary`, `tag`) | about 145k lines, no `uuid` | kept (the complete record) and stored compactly; hidden by default (the transcript's "hidden" switch shows them as one-line notices); never in digests or search |
| unknown snake_case or plain types | – | as before: a raw block (stream-json's own types are snake_case) |
| not JSON | 2 lines | `mado_unparsable`, hidden, counted |

The fixtures: `internal/transcripts/synthetic.go` (the first release's shapes) and
`internal/transcripts/realistic.go`, which reproduces the measured structure (shares of
line types, tool results mostly under 1 KiB with every one copied in a `toolUseResult`
of the tool's own shape, attachments, bookkeeping lines, repeated titles, lines without
a timestamp, stale timestamps, several cwds, repeated uuids, images) with pseudo-prose
that compresses like prose.

### 34.3 The worker: discovery and the sync state machine

Discovery lists `<dir>/projects/*/<uuid>.jsonl` (regular files, no symlinks) for every
config dir: `claude_home` (the default one), `[ingest] config_dirs` and, with
`mado_config_dirs`, `<claude_config_base>/claude-*`. Never `chat_dir` (§35.5): a Claude
Code chat is a mado session already, and the time-span rule (§34.1) would not cover a
deleted chat, whose transcript would come back as an external session; so a `config_dirs`
entry inside it is refused at load and a `claude-*` match inside it is skipped. Per file
the state file
(`[ingest] state_file`, JSON, written atomically at most every 2 s and after each scan)
keeps the offset (the byte after the last acknowledged line), device and inode, a sha256 of
the first `head_len` ≤ 4096 bytes, a sha256 of the bytes `[tail_off, offset)` (≤ 4096 bytes
before the offset), the generation, the cwd, size, mtime and the last error.

Per scan and file:

* *deferred*: the conversation of a live mado shim, or a new file while a shim is starting:
  counted as backlog, nothing read.
* *unchanged* (same device, inode, size, mtime): nothing opened.
* *new*: identity recorded, cwd read from the first lines (else decoded from the directory
  name); with `backfill_days` > 0 and an mtime older than that, the file is *skipped* up to
  its current last complete line (only lines added later are sent).
* *changed*: identity checked. Another inode (rotation, replacement by rename), a size
  below the offset or below the head length (truncation), another head hash or another
  tail hash (rewrite) start the file *over*: offset 0, generation + 1. The hub then stores
  only what it lacks.
* *excluded*: the include/exclude patterns match the cwd or the path (a directory or
  `dir/**` covers everything below it, anything else is a `filepath.Match` glob; exclude
  wins; re-evaluated each scan).
* *shipping*: complete lines from the offset in batches (a longer line alone; lines over
  8 MiB become a `mado_oversize` placeholder); a last line without a newline waits. Each
  batch waits for its `ingest_ack` (2 min timeout); OK advances the offset and the tail
  hash. A failure stops the scan and the worker backs off (5 s doubling to 5 min, or the
  hub's `retry_after_ms`).
* *unreadable*: opening the file failed for lack of permission. It is counted as
  "unreadable (permissions)", left out of the totals and the error list, and tried again
  after an hour (`FileState.Unreadable`, `UnreadableAt`).
* A file that disappears is forgotten; if it comes back it is sent again and deduplicated.

Files are taken in this order: known files that grew (live tails), then new ones newest
first, so a backfill does not hold up today's sessions for long.

**Live frames first.** Measured on a slow link (90 to 130 KB/s to the hub), a 1 MB batch
held the worker's only WebSocket for about 10 s, and live session events and tool calls
waited behind it; the operator had to throttle by hand. Three ways were weighed:

* a second WebSocket for the ingestion: the cleanest isolation in the process, but the
  hub keeps one connection per machine (a new one replaces the old, §8), so it needs a
  second endpoint and authentication path, old hubs would need a fallback, and on the
  wire both connections share one bottleneck: TCP shares the link fairly, not by
  priority, and the bulk connection's send buffer still queues ahead in the network;
* a priority writer with small batches: in the process a live frame never waits for more
  than the one bulk frame being written, but the batch size that keeps that short
  depends on the link;
* adaptive pacing: measures the link and sizes the batches to it.

Chosen: the priority writer *and* adaptive batch sizes on the one connection.
`Daemon.writeLive` (session events, states, approvals, tool calls, acks) and
`Daemon.sendBulk` (`ingest_batch`, `ingest_status`) share the writer lock; a bulk writer
waits on a condition while any live writer waits for the lock, so live frames always go
first. Because every batch waits for its ack, at most one batch is in flight, in the
process and in the network. The batch size (`transcripts.pacer`) starts at 16 KB and
grows while a batch's round trip (written, stored, acknowledged) stays under 150 ms,
shrinks when it takes longer (down to 4 KB), and is halved while live frames were
written in the last 5 s; it never exceeds `batch_kb`. A line longer than the batch goes
in pieces cut on UTF-8 boundaries (`ingest_batch.part`) to a hub that offers the
`parts` feature in `ingest_rescan`; an older hub gets the whole line in one batch.
`pace = "fixed"` restores the first release's behaviour (every batch `batch_kb`), and
`max_kb_per_sec` stays as an optional cap.

Measured (`TestLiveFramesBeatIngestion`, a worker writing through a connection throttled
to 100 KB/s, 3.8 MB of realistic backlog): 12 live frames sent at random moments reached
the hub in 32 ms (median) and 69 ms (maximum) while the ingestion ran, which settled on
8 KB batches; idle, the ingestion used 87 % of the link. With the first release's fixed
batches (256 KB in the test) one live frame waited 1.6 s (`TestFixedBatchesDelayLiveFrames`).

**Progress.** The first release reported `ingest_status` only when a scan ended, so a
paced first scan of 750 MB showed zeros for hours. Now the worker reports at the start
of a scan (totals from the state it knows), after acknowledged batches at most every
5 s, and every 15 s while a batch waits: files found and done, bytes total and
acknowledged (readable files only), backlog, the rate over the last minute, an estimate
of the time left (backlog / rate), the current batch size, unreadable files and errors
by kind.

### 34.4 Frames and storing a batch

| t | dir | payload |
|---|---|---|
| `ingest_batch` | w→h | `file{path, config_dir, default_config, claude_session_id, cwd, size, mtime}`, `gen`, `from`, `end`, `lines[]`, `part?{off,total}` |
| `ingest_ack` | h→w | `ref`, `ok`, `error?`, `retry_after_ms?`, `session_id?`, `stored`, `duplicate`, `covered`, `dropped`, `partial?` |
| `ingest_status` | w→h | `enabled`, `dirs[]`, `files`, `tracked`, `pending`, `skipped`, `excluded`, `deferred`, `backlog`, `last_scan`, `last_ack`, `shipped`, `errors[{path,error,at}]`, `backoff?`; progress: `scanning`, `files_done`, `bytes_total`, `bytes_acked`, `rate`, `eta_sec`, `chunk_kb`, `unreadable`, `error_kinds{}` |
| `ingest_rescan` | h→w | `features[]` (`parts`) — after `hello`; "Scan now"; an owner set |

Compatibility: every field added in this round is optional and ignored by the other
side's older version. An older hub stores the status it understands and never offers
`parts`, so a new worker sends it whole lines; an older worker never sends `part` and
gets no `partial` ack. Both pairs were run end to end (§34.13).

A batch with `part` holds one piece of a long line: the hub appends it to the
connection's line in progress (pieces must arrive in order for the same file, gen and
range; one at a time per connection, at most 24 MiB) and acknowledges `partial`; the
last piece completes the line, which is then stored like a one-line batch. A gap or a
piece out of order is refused; the worker sends the line again from its start.

The hub checks the frame (clean absolute path ending in `<claude_session_id>.jsonl`, at
most 20 000 lines and 24 MiB), resolves the machine's owner (§34.5; none: refused with a
10 min retry), and stores the batch in one transaction, one batch at a time. Per line:
NULs stripped (counted); blank lines dropped; the file's clock (`ingest_files.hw_ts`, the
newest line time seen so far in file order, reset when a batch starts at offset 0)
advances; lines whose clock is not past the file's tombstone (§34.7) dropped; lines whose
clock lies inside a mado span covered; then the line key in `ingest_keys`
(`sha256(machine id, key)[:12]`): for a line with a uuid the key is the uuid plus a
hash of the line's type and its `message` in canonical form (or, without a `message`,
of the object without `cwd`, `promptId`, `slug`, `parentUuid`, `logicalParentUuid`,
`sessionId`, `version`, `gitBranch`, `userType`, `entrypoint`, `timestamp`,
`isSidechain`, `requestId`), so the observed copies that differ only in those fields
collapse while a uuid reused for other content is a second line; a line stored by the
first release is found by its old key (the uuid alone). Without a uuid the key is the
session id and the bytes. A key found → duplicate (if the session is not created yet and
the key belongs to another file, that file's session becomes `resumed_from`); else
stored with the next seq, `ts` = the line's own timestamp (or the fill-in of §34.2), a
line that is not a JSON object wrapped as `{"type":"mado_unparsable"}` (counted).
Title (by rank), model, `cwd` and `session_cwds`, `created_at` (minimum) and `last_ts`
(maximum) follow. Status frames are kept in `ingest_status`. Viewers of the session get
the new lines over SSE. Batches run in their own goroutine so a slow store never holds
up a worker's live frames.

Why the span rule reads the file's clock: a terminal continuation an hour after a mado
run may carry a queued prompt stamped inside the run; judged by its own time it would be
"covered" and lost. Judged by the newest time before it in the file it belongs where it
stands. A stale line inside the mado run (stamped before the session started) is covered
for the same reason. The rule still matches the conversation id first (`madoSpans`) and
uses time only to split a terminal continuation from the run (`TestIngestNonMonotonicTimes`,
and `TestIngestRealisticCorpusSpans` over a realistic file).

### 34.5 Owner

A worker runs as one OS user, so every transcript on a machine belongs to one person:
machines get an owner. The rule, first match: the owner an admin set on the machine's page
(`machines.owner_sub`, `PUT /api/admin/machines/{name}/owner`); `[ingest] owners` in
`hub.toml` (machine name → e-mail or sub); the hub's only user when it has exactly one.
Otherwise the machine's batches are refused (`retry_after_ms` 10 min) and stay on the
worker, visible as backlog, until an owner is set; setting one sends `ingest_rescan`.
Sessions keep the owner they were stored with. The session isolation of §2 holds: nobody
else, admins included, sees them; admins see only counts and bytes.

### 34.6 Storage layout and measured sizes

**Why real data compressed so much worse.** The first release's measurement used
synthetic sessions of large, repeated tool outputs and predicted about 13 % of the
transcript size. Real data measured 77 % for external sessions (20.5 MB raw → 9.0 MB
inline + 6.6 MB blobs) and 62 % for converted mado sessions. A corpus that reproduces
the measured structure (`transcripts.RealisticLines`, §34.2) showed why: in layout 1 only
strings over 1 KiB in events over 2 KiB left the row, so the 64 % of tool results under
1 KiB, every bookkeeping and attachment line, thinking blocks with their signatures, and
all ids and envelope fields stayed inline and uncompressed; and the `toolUseResult` copy
of a Read result differs from its `tool_result` (line numbers), so both copies were
stored. Images are base64 in two places (shared, but as text).

**Layout 2** (`internal/hub/coldstore.go`, `sessions.storage_v = 2`):

* `events(session_id, seq, ts, raw)`: an event over 160 bytes keeps a **lite row** inline:
  the structure with strings over 640 bytes cut to 600 runes (thinking to 120: what the
  transcript shows collapsed), the text the user or the model wrote kept whole (up to
  32 KiB), the transcript envelope (`uuid`, `parentUuid`, `sessionId`, `timestamp`, `cwd`,
  `version`, `gitBranch`, `userType`, `entrypoint`, `slug`, `promptId`, `requestId`),
  `toolUseResult` and thinking signatures dropped; a bookkeeping line keeps only its
  short scalar fields, an attachment only the short fields of its `attachment`; then
  `"mado_cold":1`, and `"mado_elided":[…]` when anything was cut (the transcript marks
  those blocks `elided` and offers "Show full"). The usage readers, `humanTurn`, the
  digests, the SSE catch-up and the SQL markers (`"type":"result"`, `"mado":"echo"`,
  file ids) read lite rows unchanged.
* `event_cold(session_id, first_seq, last_seq, n, size, zsize, data)`: per event the
  **delta** the lite row lacks (dropped keys, the whole strings behind previews), not the
  whole original, so nothing kept inline is stored twice; deltas of neighbouring events
  are packed together (up to 256 KB) and zlib-compressed as one chunk, so the repeated
  keys and phrases of small rows compress against each other. An ingested batch writes
  its chunk at once; live events and small batches write small chunks that the
  **compactor** (`CompactColdStep`) merges in the background.
* `event_blobs(h, refs, size, zsize, data, enc)`: strings over 4 KiB, shared by hash and
  reference-counted as before; a base64 image is stored as its bytes (`enc = 1`).
* A `toolUseResult` string that repeats its `tool_result` is a **reference** in the delta
  (`mado_same`: the same string, a part of it, or the same without `cat -n` line
  numbers, each checked to reproduce the copy exactly before it is used).
* Rehydration merges the delta into the lite row, puts the blobs back and resolves the
  references; `rehydrateEv` reads layouts 0, 1 and 2, and a reader paging a session keeps
  the last chunk decoded. Keys come back sorted, not byte-identical; values (numbers as
  written) are identical, which every storage test checks event by event.
* `sessions.bytes_inline`, `bytes_blob` (blobs per reference plus the session's chunks) and
  `bytes_raw` (original size) are kept on insert and recounted when a session is converted.
* `ingest_files` (per machine and path: session, generation, counters, last line time,
  file clock `hw_ts`, `nul` and `unparsable` counts, tombstone), `ingest_keys(k BLOB(12)
  PRIMARY KEY, file_id) WITHOUT ROWID` with an index on `file_id`, `ingest_status(machine_id,
  json)`, `session_cwds(session_id, cwd)`, and indexes `sessions(claude_session_id)` and
  `sessions(owner_sub, created_at)`.

**Measured** on the realistic corpus (`MADO_STORAGE_REPORT=1 go test -v -run
TestRealisticStorage ./internal/hub`: 16 files, 26,453 distinct lines, 66.5 MB; inline is
the lite rows, bodies the compressed blobs and chunks; a shared blob counts once). Layout
1 was measured with the same test on the code before this change:

| category | lines | raw KB | layout 1 inline + bodies KB | stored | layout 2 inline + bodies KB | stored |
|---|---|---|---|---|---|---|
| tool result + copy | 3,283 | 28,027 | 6,000 + 3,700 | 34.6 % | 2,138 + 4,462 | 23.6 % |
| tool result (image) | 98 | 13,993 | 128 + 5,245 | 38.4 % | 95 + 5,258 | 38.3 % |
| attachment | 5,478 | 8,743 | 4,865 + 94 | 56.7 % | 896 + 2,139 | 34.7 % |
| assistant thinking | 1,722 | 5,343 | 2,874 + 1,956 | 90.4 % | 973 + 1,643 | 49.0 % |
| assistant tool_use | 3,381 | 3,240 | 3,239 + 0 | 100 % | 2,234 + 382 | 80.8 % |
| bookkeeping | 10,133 | 3,021 | 3,021 + 0 | 100 % | 734 + 833 | 51.9 % |
| assistant text | 976 | 1,502 | 1,502 + 0 | 100 % | 1,218 + 102 | 88.0 % |
| prompt | 976 | 686 | 686 + 0 | 100 % | 444 + 88 | 77.6 % |
| system, title, fallback | 406 | 111 | 111 + 0 | 100 % | 58 + 18 | 69 % |
| **total** | 26,453 | 64,671 | 22,431 + 10,998 | **51.7 %** | 8,797 + 14,931 | **36.7 %** |
| database growth after VACUUM | | 66.5 MB | 44.6 MB | 67.1 % | 30.6 MB | **46.0 %** |

Without the images (random bytes in the corpus, which nothing compresses) layout 1 kept
55 % and layout 2 keeps 36 %. The rest of the database growth is per-row overhead: the
events table's key (session id text and seq) and `ts`, the line keys (about 40 bytes per
line with the index) and SQLite's page slack. The end-to-end scratch run of §34.13 (12
realistic files, 57 MB, through a real worker) gave inline + bodies 37.3 MB with the
first release's hub and 22.0 MB with this one.

Remaining levers, not taken: dropping message ids and usage from the lite rows (the usage
readers read lite rows), a zstd dictionary (not in the standard library), and storing
small rows only in chunks (every lite reader would have to decompress).

**Read path** (`TestReadPathCost`, one realistic session of 3,010 events): opening the
transcript (the newest page of lite rows, rendered) 11.8 ms in layout 1, 5.8 ms in
layout 2 (rows a third the size); a further page 7.5 ms vs 5.3 ms; "Show full" of one
event 14 µs vs 0.4 ms (one chunk decompressed); all originals of the session (the
readers that rehydrate) 38 ms vs 58 ms.

**Older rows and the conversion.** `storage_v` 0 (raw rows, before §34.6) and 1 (the first
§34.6 release) mark sessions to convert. The background pass (`MigrateStorageStep`, 200
events per step) reads a session's next events (outside the transaction: the store has
one connection), rehydrates them from their old layout, and in one short transaction
rewrites each row that is still as it was read (a session deleted meanwhile is left
alone), adds the new blob references before dropping the old ones, writes the chunks and
records its progress in `sessions.storage_seq`; a row converted already is skipped. A row
it cannot convert without changing it (not a JSON object, invalid UTF-8, NULL, a blob it
refers to lost) stays as it is and is counted in `sessions.storage_skipped`: the hub log
names the last one, the storage summary and the machine page show the count. A live event
that fills a hole below older rows has its own chunk inside the range the pass later
writes around it, so a cold lookup tries every chunk whose range holds the seq. So
the pass can stop at any point (a crash, a restart, a deploy) and resumes where it was;
nothing rewrites the table at start-up, and every row reads correctly in whichever layout
it is in, so reads work from the first second. It runs at most a fifth of the time (the
next step waits four times as long as the last one took, at least 100 ms), and the
compactor runs in the same loop. Measured (`TestStorageMigrationFromOlderLayouts`: six
sessions in layouts 0 and 1, a live event and a restart in the middle, every event
compared before and after, blob reference counts checked against the rows): about
26–28 MB of original events per second of step time. A 1.2 GB layout-1 database holds
roughly 2 GB of originals; busy a fifth of the time that is about 6 minutes on this
machine's SSD, say 15–30 minutes on a slower disk or a busier hub. The file does not
shrink: SQLite reuses the freed pages for new rows; an offline `VACUUM` (with the hub
stopped and twice the space free) returns them to the disk.

**No downgrade.** A hub of layout 1 opens a database this release has written to (the
added columns and `event_cold` are ignored), but it cannot read layout 2: a converted row
or a new event shows its lite form (previews, no envelope keys, no `toolUseResult`) in
"Show full" and in every reader that needs the original, an image stored as its bytes
does not decompress, and deleting a session leaves its cold chunks behind. Layout 2 rows
are written from the first live event, before the pass starts. So back up the database
(hub stopped) before the first start of this release; a rollback restores that backup,
and the events recorded since it are lost from the hub.

### 34.7 Deletion and retention

Deleting a session (any origin) drops one reference per elided string of its events,
deletes blobs that reach zero, its cold chunks and its `session_cwds`, inside
`DeleteSession`'s transaction. For an external
session its line keys go and its files become tombstones (`deleted_at`): a worker that
re-sends the file stores none of the lines up to the deletion; lines written later start a
new session. The transcript on the machine is never touched. `/api/me/storage` is the
caller's figure; `GET /api/admin/storage` the hub's (database and WAL size, inline and blob
bytes, per user and per machine, the legacy import, the storage pass's remaining sessions).
Nothing expires by default; `[ingest] retention_days` deletes external sessions whose
last line is older, hourly (audited as `ingest_retention`).

### 34.8 Search and digests

External sessions are found like others: by title in the sidebar (which also matches the
machine of an external session), and through `GET /api/sessions/find` by origin, machine,
project directory (exact or below; the session's first `cwd` or any other its lines name,
`session_cwds`), time range (sessions active in it) and text (title, cwd, machine,
conversation id). They are digested under the §29.10 rules (idle, daily time, skip rule,
budget, owner pays) unless `[records.digest] include_external_sessions = false`, as code
sessions, so `include_code_sessions = false` leaves them out too. Each stored batch moves
the session's `digested_seq` past the leading run of lines older than `backfill_days`
(3), so a backfill of years digests only the last days; those are digested once idle.

Transcript times jump back (§34.2), so two digest rules no longer trust them as an
order: the baseline (here and in the digester's start-up) marks digested only the
events *before the first* event newer than the cut-off, not every event up to the last
old one (a stale line late in a file would otherwise mark the newer lines before it as
digested); and an event's day is the day of the newest time up to it in seq order, so
days never go backwards along the seqs and advancing `digested_seq` per day cannot skip
newer events. Attachment and bookkeeping lines render as system notices and are never
counted as messages. Event times are compared as RFC 3339 strings of varying
fractional width; that orders correctly except within one second, which neither rule
depends on.

### 34.9 Config keys

`worker.toml [ingest]`: `enabled` (true; false under `mado local`), `config_dirs` ([]),
`mado_config_dirs` (true), `include` ([]), `exclude` ([]), `backfill_days` (0 =
everything), `poll` ("10s", ≥ 1s), `pace` ("auto": batch sizes follow the link and live
frames go first, §34.3; "fixed": every batch `batch_kb`), `batch_kb` (1024, 16–8192: the
cap of a batch), `max_kb_per_sec` (0: no cap beyond the automatic pacing; −1 the same; a
positive value caps the rate; the first release's default was 4096),
`state_file` (`$XDG_STATE_HOME/mado/ingest.json`). `hub.toml [ingest]`:
`enabled` (true), `owners` (machine name → e-mail or sub), `retention_days` (0).
`[records.digest] include_external_sessions` (true).

### 34.10 Routes

```
GET  /api/sessions/{id}/events/{seq}   {"seq","blocks"}: one event in full
GET  /api/sessions/{id}/events/{seq}/body?part=&offset=&limit=   {"seq","part","offset","total","text","more","next"}:
                                       a page of one block's whole body, in characters (limit 50000 by default, ≤ 500000);
                                       &download=1 sends all of it as text/plain, attachment, nosniff
GET  /api/sessions/{id}/summary        {"id","title","origin":"mado"|"external","kind","model","machine","machine_id",
                                        "cwd","claude_session_id","started_at","ended_at","state","events","bytes",
                                        "resumed_from","resumed_by","digests":[record ids],"link":"/s/{id}",
                                        "link_event":"/s/{id}?seq={seq}"}
GET  /api/sessions/lookup?claude_session_id=   {"sessions":[summary]}, oldest first (mado, its resumes, continuations)
GET  /api/sessions/find?origin=&machine=&cwd=&under=1&since=&until=&q=&limit=&before=
                                       {"sessions":[summary without events/digests],"more","next"}, newest first
GET  /api/me/storage                   {"sessions","external","inline","blob","raw"}
GET  /api/machines/{name}/ingest       status, file counts, storage (admin or the machine's owner; others: their storage)
POST /api/machines/{name}/ingest/rescan
PUT  /api/admin/machines/{name}/owner  {"user": e-mail or sub, "" clears}
GET  /api/admin/storage
```

Session routes cover the caller's own sessions only (404 otherwise). Session ids are the
hub's stable ids; `/s/{id}?seq=N` opens the transcript at event N (the page holding it, its
chunk opened). `GET /api/sessions` and the session view carry `origin`, `ended_at` and
`bytes`. The transcript caps a block's collapsed body at 8 000 characters
(`render.MaxDetail`); a block cut there carries `full: {part, chars, shown}` (`part` is the
block's index in the event's render, the lengths in characters), and the body route renders
the event again without the cap and serves that block's body. Elided previews carry no
reference; the full render does, as does an inline event whose rendered body passes the cap.

### 34.11 UI

The sidebar marks a recorded session with a terminal icon and its machine, and has a
"terminal" switch beside "digests"; "All sessions" (`/sessions`) is the filterable list
with the user's storage. A recorded session shows "recorded" as its state, a notice instead
of the composer, and its own details panel (origin, machine, cwd, model, start, last
activity, conversation id, events, stored bytes, a link to the project's other sessions,
Rename, Delete, the digest section). Previews of stored bodies have "Show full". A collapsed body past the cap shows how many of
its characters are loaded, "Show more" (the next 50 000) and "Download full text";
thinking shows its whole body. The
machine's page (`/machines/{name}`, linked from the machine list and the panel) shows the
ingestion state, a progress bar of the current or last scan (percent of the bytes,
files done of found, bytes left, rate, an estimate of the time left, the batch size;
the page refreshes every 10 s while the worker catches up), files tracked (files done
during a scan), backlog, last sync, skipped and excluded files, unreadable files, errors
by kind and the latest errors, the hub's counts and the storage of its sessions, and for
admins the owner form; the admin machine list ends with the storage summary. In a
transcript, attachment lines are one compact line each, a `fallback` block a neutral
notice, and bookkeeping and unparsable lines appear only with the "hidden" switch.

### 34.12 Limits and left out

Subagent and workflow transcripts (assumption 1; design below); attaching lines of a
terminal continuation to the mado session itself (they become a linked external
session); full-text search inside events
(titles, directories, machines and ids only, as for other sessions); "Resume in mado" for a
recorded session (the old `/history` page still offers it for imported files); moving the
§14 import's rows into sessions (`history_files`/`history_lines` stay readable on
`/history`; the new ingestion sends those transcripts again); inotify; per-file progress in
the UI; deleting an external session's transcript on the machine.

**Subagent transcripts: designed, left off.** In agent-heavy sessions much of the work
is in `<session>/subagents/*.jsonl`. They are not ingested in this round because three
rules would have to change together and none can be verified without real files:

* *Discovery and the frame.* The file name is not the conversation's uuid (the hub
  checks `<claude_session_id>.jsonl`), so `ingest_batch.file` needs `parent_session_id`
  and `kind: "subagent"`, and the hub a capability for it; an older hub must never see
  such a batch (the worker sends them only to a hub that offers the feature, like
  `parts`).
* *The span rule.* Subagent lines carry the parent's `sessionId` and `isSidechain: true`;
  none is a human prompt, so the rule "a terminal continuation starts with a prompt"
  would drop all of them after a mado run. A subagent file's span check must use its
  parent's: covered when the parent's line that started it (the `Task`/`Agent`
  tool_use) is covered, stored otherwise.
* *The session model.* A child session (`sessions.parent_id`, origin `external`, kind
  `subagent`), listed under its parent and hidden from the sidebar, opened from the
  parent's Agent tool block; digests fold it into the parent's day.

Proposed config: `[ingest] subagents = false` (default), later true. `workflows/**`
belongs with it only if its files turn out to be transcripts of the same shape (their
structure was not measured); until then they stay out.

### 34.13 M32 notes (2026-12-01)

Tests use synthetic transcripts only: `internal/transcripts` (append, a partial last line,
truncation, a rewrite caught by the head hash and one caught by the tail hash, rotation, a
failed batch and a restart from the state file without gap or duplicate, the state file
lost, a slow hub with overlapping batches checked, batch bounds and the rate limit,
include/exclude, the backfill horizon, deferral), `internal/worker` (config defaults,
`mado local` off, the deferral rule), and `internal/hub/m32_test.go` (an external session
and its metadata, resent batches, a custom title, read-only routes, malformed frames, the
status frame; the mado-started rule with a live and an ended session and a terminal
continuation; blob offload, previews, "Show full", rehydration, sharing, deletion with a
shared blob, tombstones; find, summary, lookup, isolation from another user, a machine
without owner and the admin setting one, storage figures; the background pass on rows of
an older hub; digest eligibility and the backfill rule with the switch on and off; the
worker engine end to end over the worker socket). The worker test rigs that run a daemon
now set `[ingest] enabled = false` and a temporary `claude_home`.

The UI was checked with headless Firefox over WebDriver against a scratch hub and worker
whose `HOME`, state and Claude config dir were temporary directories filled by
`TestWriteSyntheticConfigDir` (6 transcripts in 4 projects, one excluded): the list and its
filters, an external session with previews, "Show full", a deep link, a line appended
while the session was open appearing live, the machine page and the storage summary, and
the phone layout.

**Real-data round (2026-12-01).** The facts of §34.2 come from a structure-only look at one
machine's transcripts; no content was read, and every test uses synthetic or realistic
generated files. Tests added: `internal/transcripts` (the realistic corpus's shape against
the measured shares, an unreadable file counted and rechecked, progress during a scan, a
long line in pieces with and without the hub's feature), `internal/worker`
(`TestLiveFramesBeatIngestion` and `TestFixedBatchesDelayLiveFrames` over a throttled
connection, the `pace` key), `internal/hub` (title ranks, repeated uuids and the legacy
key, a copy in another file, non-monotonic times against a mado span, the digest
baseline, several cwds, the line types' blocks, NUL and unparsable counts, a realistic
file resent, pieces reassembled and a gap refused, `TestRealisticStorage`,
`TestReadPathCost`, `TestStorageMigrationFromOlderLayouts`). Compatibility was run end to
end with binaries built from the release before this round and from this one, against a
temporary config dir of 12 realistic transcripts (57 MB) and one unreadable file: the old
hub with the new worker and the new hub with the old worker both stored the same 21,944
events of 24,184 lines; the new hub then opened a copy of the old hub's database, read
it at once, converted all sessions in the background while a new worker re-sent every
file at a capped 150 KB/s, and every event of the old sessions hashed the same before
(read by the old code) and after (read by the new). The machine page's progress bar and
estimate, and a session with attachment lines, an AI title, a fallback block and hidden
bookkeeping lines, were checked in headless Firefox.

### 34.14 Relation to knowledge provenance (§33.8)

§33's `kb_sessions` and `kb_events.session_id` hold the **hub session id** whenever the
session exists on the hub: mado sessions and sessions recorded from terminals alike. A
writer that knows only a Claude Code conversation id resolves it with
`GET /api/sessions/lookup?claude_session_id=` and records the hub id of the session that did
the work (a resume or continuation is its own hub session).

The registry stays for sessions that are not on the hub (`source` `import` or `editor`, and
rows whose hub session was deleted) and keeps what §34 does not carry, such as `provider`.
For hub sessions its title and model are a cache; the summary route is authoritative.

The knowledge UI (`/kb/sessions/{id}`, the provenance lists of a page) gets a session's
title, model, origin, machine, cwd and times from `GET /api/sessions/{id}/summary`, and
links to the transcript with `/s/{id}`, or `/s/{id}?seq=N` to open it at event N (the
summary's `link` and `link_event`). A 404 (deleted, or not the caller's) falls back to the
`kb_sessions` row without a link. The sessions that worked on a project come from
`GET /api/sessions/find?cwd=&under=1`, next to `SessionsUnder` for those with page events.

## 35. Hub tools for every session and Claude Code chats (M31, decided 2026-12-01)

**Why.** Chat in mado is normally a Claude Code session from now on: it reads and writes
the owner's knowledge (records now, pages and maps with §33) through hub-side tools, is
recorded on the hub like every session, and runs on the Claude subscription or on a router
profile with an open-weight model, all with one UI. Until M31 the hub's tools reached Claude
Code only as a fixed short list (`web_search`, `fetch_url`) written in four places
(`tools.CodeTools`, `approve.HubToolDef`, the hub's `onToolCall` filter, the worker's
whitelist and `--allowedTools`), each call had 25 s on the hub and 30 s on the worker, and
nothing went through the approval gate of §31. The hub's lightweight chat runner (§17.3)
stays for background jobs (chat digests, the auto-mode classifier, the concierge) and as a
selectable backend ("Light"), but is no longer the default for a new chat.

### 35.1 One registry (`internal/hub/hubtools.go`)

`toolProviders()` is the single list of hub tool sets. Each provider has a name, the
*tool kinds* of session it is offered to (`chat` = the lightweight runner, `concierge`,
`claude_chat`, `code`, `job` = a Claude Code digest job), optionally the profile kinds
(`router`, `subscription`), a `knowledge` flag the session's scope consults (§35.6), a
timeout class per tool, whether claude asks its own permission prompt first (`ask`), and
the function that builds the set for a session (definitions and handler, the
`chat.ToolSet` of §17.7). `toolsFor(toolCtx)` returns the session's list: every set whose
provider applies, the definitions **sorted by name**, a name owned by the first set that
defines it. Nothing in a definition depends on the turn or the time, so the bytes are the
same on every turn of a session and across sessions of the same owner (prompt caching
holds). The lightweight runner's turns take their tools from it (`chatTurn`), as does the
relay for Claude Code sessions, and the session panel lists the same names.

**The hub tools (2026-12-07).** A few general verbs over the stores instead of a tool per
store and operation, because models keep getting smarter and a general tool with clear
parameters ages better than many narrow ones; each description says what the tool is for
and when to prefer it over its neighbour, and grammar and examples are `guide` topics.

| provider | kinds | tools | class | knowledge |
|---|---|---|---|---|
| web | chat, claude_chat, code | `web_search` (fast; chats only), `fetch_url` (normal; asks in a code session, like WebFetch), `generate_image` (slow; the runner only) | | no |
| concierge | concierge | `inspect` (machines, projects, dir, profiles in one), `propose` (its plan, §20.2) | slow | no |
| hub | chat, claude_chat, code; concierge: `search` and `read` only | `search`, `read`, `record_write`, `record_query`, `page_write`, `map_write`, `propose`, `guide` | normal; `record_write`, `record_query`, `guide` fast | yes |
| demo | chat, claude_chat | `demo_approval` when `[chat.tools.demo_approval] enabled` | normal | no |
| vault | chat, claude_chat | `site_logins`, `site_login` with the session's browser switch on and a filler (§36.24) | normal | yes |
| browser | chat, claude_chat | the `browser_*` tools with the session's browser switch on and a browser worker online (§36.7) | normal; handoff, tabs fast | yes |
| digest | job | the digest job's `propose_task` (§23.6) | fast | no |

**`web_search` for chats only (2026-12-15).** A code session is Claude Code, whose own
`WebSearch` serves it well, so the web provider gives it `fetch_url` only.

| tool | for | instead of |
|---|---|---|
| `search {q, store?, …}` | words across pages, records (work items and attempts included), the inbox and map items, or one store; handles with titles and snippets | `kb_search`, `search_inbox`, `kb_item op=find` |
| `read {handle, cursor?, depth?, budget?}` | `outline`, `map:M[/ITEM]`, `page:P[#S]`, `record:N` (a work item with its attempts, an attempt in full), `inbox:N`, `session:ID`, `more:H` (the rest of a long result) | `kb_outline`, `kb_map`, `kb_read`, `kb_more`, `work_item`, `get_item`, `session_status` |
| `record_write {op: add\|update\|delete, type, id, data, project, ts, date, tz}` | life-log records and work items; `type attempt` is the session's own attempt summary | `record_add/update/delete`, `work_save`, `attempt_update`, `create_task`, `update_task` |
| `record_query {type(s), from, to, q, project, where, limit, aggregate}` | exact filters and aggregates; `type work` lists work items (default this session's project, `*` all) | `work_items`, `list_tasks` |
| `page_write {op: create\|patch\|verify\|correct, page, …}` | pages: create from a skeleton, patch sections, re-verify and correct an Observed section | `kb_page_create`, `kb_patch`, `kb_verify`, `kb_correct` |
| `map_write {op: create\|update\|link\|status, item, …}` | map items and a project map node's status | `kb_item`, `kb_status` |
| `propose {kind: record_type\|map\|session, …}` | what always needs the owner's card | `propose_record_type`, `kb_propose`, `session_start` |
| `guide {topic?}` | how to write pages, records and work items; the live record types and the time now | `kb_guide`, `record_types` |

Every definition is constant: the same bytes for every session, scope and project, so the
providers' prompt cache holds across sessions and a scope change refreshes nothing; what a
session may reach (a restricted scope's types and maps, the inbox outside a restricted
scope, records off, the work types under their labels) is decided per call, and the call
says so. Schemas are flat objects with an `op`, `kind` or `store` and per field a "used
when" note (`create: …`), because Anthropic's API and OpenAI-compatible function calling
refuse `oneOf`/`anyOf` at the top level of an input schema; the operations decode
strictly and their errors say what to give instead. Measured with
`TestToolDefinitionBudget` (JSON of name, description and schema), everything on, before
→ after: a chat 33 tools in 23 836 bytes → 12 in 12 933 (with `generate_image` and the
demo; a Claude Code chat has 11); a code session 27 in 21 246 → 10 in 12 071; the
concierge 11 in 6 086 → 4 in 5 383. The test holds a chat under 18 KiB and a code session
under 12 KiB. (On the `muse` branch the browser and vault tools add to the chat's count;
a browser provider can feed its results through `read`'s `more:` handles.)

Code sessions get the hub tools too (since §33.19: project pages record the sessions that
worked on them). Adding a hub tool is a hub-only change: a set and one provider entry.

**Work in sessions without a project.** The definitions do not change with the primary
project: work items are records of type `work`, described in `guide topic=work`, and a
project-less chat sees them as one type among others. A session with a project gets the
work context in its first message (§37.3, §39.4); `propose kind=session` needs only the
item, whose project gives the defaults. So nothing is gated by tool list and no session
pays a cache miss for setting its project.

**Approvals stay computable from the call.** `read` and `search` of an `[ask]` page,
branch or record type raise the §31 card under the called tool with the grant key
`read:page:<id>`, `read:branch:<map>/<item>` or `read:type:<type>` (`record_query` keeps
its own name and the same key); `never` content reads as absent. `propose` always raises
a card: its requests carry no grant key, so no grant, rule or `auto_allow_all` covers
them (tested for a session start and a map change). One handler takes `propose` requests
and hands each to its kind's (record type, map, session start; Edit for a session start).

### 35.2 Frames and version skew

* `start_session.tool_defs` (`[{name, description, input_schema, timeout_ms, ask}]`) is
  the session's list. A hub since M31 always sends the field (`[]` for none), so a worker
  tells "no tools" from an old hub; it also still sends the old `tools` names (only
  `fetch_url` of a code session, `propose_task` of a job) for an old worker.
* The worker validates the list as untrusted input (names `[a-z][a-z0-9_]{0,63}` without
  `__` and not `approve`, JSON object schemas, at most 64 tools, 64 KiB each, 512 KiB in
  all, timeouts 1 s..15 min), passes it to the shim in the spawn (`Spawn.HubTools`), and
  starts the MCP server as `mado approve-tool --socket … --hub-tools`. Every tool without
  `ask` gets `--allowedTools mcp__mado__<name>`: the hub's gate decides those, so claude
  does not ask as well. The MCP config gives claude `timeout` = 15 min 30 s for the server,
  because a refresh may add a slow tool.
* The MCP server connects to the shim with role `tools`, gets the list (local frame
  `tools`) and every replacement; it advertises `tools.listChanged` and sends
  `notifications/tools/list_changed` after a change. A call of a tool not on the current
  list is refused at once; a call waits the tool's timeout plus 15 s (`proto.ToolMargin`).
* `session_tools {session_id, tool_defs}` (hub → worker) replaces a live session's list.
  The hub sends it only to a worker with the capability `hub_tools` and only when the list's
  hash differs from the one it last sent (`session_opts.tools_hash`): on a scope change and
  on a reconnect (so a hub upgrade that adds a tool reaches running sessions).
* `tool_result.event` is a transcript event the shim stores just before it answers the
  call: the card of a call that waits for the owner (§35.4).
* `user_message.content` / `echo` / `echo_note`: the content claude gets (attachments,
  the date block), the content the transcript stores, and a note mark (§35.4).
* Hello capabilities: `hub_tools` (all of the above), `chat` (`chat = true` in
  `worker.toml`), `chat_subscription` (a login in the chats' config dir, §35.5).

| hub | worker | behaviour |
|---|---|---|
| new | new | the hub's list, refreshes, classes, chats |
| new | old | the worker reads `tools` and offers `web_search`/`fetch_url` with its built-in definitions and 30 s; the hub runs its calls with 25 s; no `session_tools` and no chats are sent to it (the chat start needs `chat` and `hub_tools`) |
| old | new | no `tool_defs`: the worker maps the names to its legacy definitions (`approve.LegacyDefs`: 30 s, `web_search` without a prompt, `fetch_url` with one), as before M31 |
| new | new worker, old shim | a shim from before M31 (a session started before the upgrade) ignores the `tools` frame and the card event; its list stays as it was |

An unknown frame type is logged and skipped by both sides (as since M8).

**The alias table (2026-12-07, kept for one release).** A session whose shim or worker
still holds the list from before the consolidation calls the old names; so may a light
chat whose history shows them. `toolAliases` (`internal/hub/tool_alias.go`) maps every
old name plus its arguments to the new call (`kb_read {page, section}` → `read
{handle: "page:P#S"}`, `kb_item {op: find}` → `search store=items`, `update_task {id}` →
`record_write op=update` of the work item the task was copied to, the concierge's
`list_machines` → `inspect what=machines`, …). The relay maps a name the session is not
offered before the gate, the light runner does the same (`aliasSet`), a permission prompt
for `mcp__mado__<old name>` is allowed when its new call is offered, and an approval
stored under an old name resumes through the table. `web_search`, `fetch_url`,
`propose_task` and the legacy code-tool path of old workers are unchanged names.
`TestAliasEveryOldName` runs every name on a seeded store and compares the effect with
the operation that served it. Each live session takes one cache miss when its list is
refreshed (`session_tools` on the next reconnect, or a new session).

### 35.3 Timeouts

Three classes: fast 30 s (lookups, searches, writes to the hub's database), normal 2 min
(fetching pages, a run under a grant, whose handler has the §31 default of 2 min), slow
10 min (long actions; the concierge). The hub runs a call within its class (the lightweight
runner too, inside its own 4 minute backstop); the worker's MCP server waits the class plus
15 s, so the hub's own error ("the tool took longer than 2m0s") is what claude reads. A
tool that needs the owner's decision never blocks: the gate answers at once with the
"pending the owner's decision" text of §31 and the card.

A call whose connection goes away does not wait for that timeout. The shim remembers which
daemon connections a call was queued for and answers it when the last of them closes; the
daemon remembers which hub connection carried each call it forwarded and answers it when
that connection ends (a drop, a hub restart, or a failed ping, noticed within 45 s); the
hub cancels the calls of a worker connection that closed and sends nothing for them. The
error says the connection was lost and the outcome is unknown (the tool may have run), so
the model checks before trying again; a real answer after it is ignored and its card not
stored. Still waiting for the timeout: a hub that never answers on a live connection (the
protocol has no per-call acknowledgement), and a call cannot be carried across a
reconnect (that would need call ids that outlive the connection and a result replay).

### 35.4 Approvals in Claude Code sessions

A hub-tool call from a Claude Code session goes through the same `approvalGate` as a
lightweight turn (`relayToolCall`): the request row, the grant match (a call under a grant
runs inside the call and returns its result), the audit rows and the push notification are
the §31 ones. The card event (`system/mado_approval`, or a tool's own card such as the
record type proposal) travels in `tool_result.event`; the shim stores it before claude's
`tool_result`, so the card renders between the call and its result, as in a chat. The
decision route, the state machine, expiry and grants are unchanged.

The outcome: where the lightweight runner starts a new turn on its note, the hub sends the
note to the session as a **user message** (the mechanism of a typed message) with
`echo_note`, so claude answers it and the transcript shows it as a mado note (`mado_note`,
rendered like the chat's). A quiet note (an expiry, a closer's quiet note, or any note while
the owner is over budget on a router profile) is stored with `append_note` (§26.2) and claude
does not see it; this differs from the lightweight chat, whose stored note is part of the
next request. A note for a session whose machine is offline is queued
(`session_notes_out`) and sent when the worker lists the session again. The "Reply ready"
push of §31.9 is not sent for Claude Code sessions.

Claude Code's own permission prompts (its tools, `AskUserQuestion`, mado auto of §18) stay
on their path. One addition: a permission prompt for `mcp__mado__<tool>` that the session
is offered without `ask` (a tool a refresh added after claude started, so not in
`--allowedTools`) is allowed at once (`decided_by rule:hub-tool`); the hub's gate decides it
when it runs.

### 35.5 Claude Code chats

A session of kind `claude_chat` is a worker session in every other respect (shim,
transcript, usage from `result.modelUsage` with usage kind `claude_chat`, stop, Resume on
the same machine with the same scope, the rate-limit auto-resume of §26). Created by
`POST /api/sessions {"kind":"chat","backend":"claude","profile","main_model","scope"}` (or
`"kind":"claude_chat"`); the call returns once the worker has started claude, so the first
message can follow. The machine is `[chat.claude] machine` or the first online worker by
name with `chat` and `hub_tools` (and `chat_subscription` for the subscription profile).

What the worker runs (`buildChatSpawn`):

* cwd `<chat_dir>/home/<key>`, `key` = 16 hex digits of SHA-256 over the owner's sub (no
  name or e-mail on disk), created 0700. Not a project directory.
* `CLAUDE_CONFIG_DIR=<chat_dir>/config/<profile>`: the chats' own Claude Code config, so the
  machine's personal `~/.claude` (CLAUDE.md, memory, skills, settings, plugins, MCP
  servers, transcripts) is not read, and chat transcripts are not shipped to the history page
  (§14 scans `~/.claude` and `claude-*`). Plus `CLAUDE_CODE_DISABLE_CLAUDE_MDS=1` (no
  CLAUDE.md from the directories above the cwd, such as `~/CLAUDE.md`) and
  `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1`.
* `--tools ""` (no built-in tools: no files, shell, local web fetch, subagents, skills),
  `--disable-slash-commands`, `--exclude-dynamic-system-prompt-sections` (cwd and machine
  details go to the first message instead of the system prompt), `--strict-mcp-config` with
  the mado server only, `--permission-mode default` (refused otherwise; nothing remains for
  claude to ask about but its MCP tools, which are allowed), `--model`, and
  `--append-system-prompt chat.ClaudeSystem`: a short, generic, byte-stable prompt (mado,
  the user's language, Markdown, no local tools, the `<context>` block, ending the turn when
  an action waits for the owner). No `--agents`, no guard hook, no role split.
* Web: claude's own `WebSearch`/`WebFetch` are off on every profile; the hub's `web_search`
  and `fetch_url` (§17.7, with the SSRF guard) are offered when configured, so both profile
  kinds behave alike and nothing fetches from the worker's network.
* A router profile gets the router env of §3.2 with the chat config dir.

**The subscription login.** Claude Code keeps the login under `CLAUDE_CONFIG_DIR` (on Linux
`.credentials.json`; on macOS a keychain item per config dir), so the chats' dir starts
without one. The owner logs in once per machine:
`CLAUDE_CONFIG_DIR=<chat_dir>/config/subscription claude` and `/login` (a second login of
the same account; refresh tokens of the two logins rotate independently). Copying or
linking `~/.claude/.credentials.json` is not supported: both copies would refresh the same
token and one of them would end up logged out. The worker advertises `chat_subscription`
only when that file exists (always on macOS, which it cannot check); router profiles need
no login.

**Messages.** `claudeChatSend` builds the content claude gets: a `<context>` text block with
`chat.DateLine` (the date in the owner's zone) when the owner's date differs from the last
one sent to this session (`session_opts.last_date`), then the attachments expanded as in the
lightweight chat (§17.4: text files as `<document>` blocks, PDFs as extracted text, images
as `image` blocks), then the text. The transcript stores `mado_file` blocks and the text,
never the context or base64. At most 20 files and 12 MiB of content per message (the
worker reads frames up to 16 MiB). The title is the first message, as in a chat.

**Digests and search.** Chat digests (§29.10) treat `claude_chat` as a chat (always
eligible, "a chat with the model …" in the prompt). Unrecorded sessions are never digested
(§35.6).

### 35.6 Scope

`session_opts(session_id, scope, scope_detail, tools_hash, last_date)` with `scope`
`normal` | `restricted` | `none` | `unrecorded` and `scope_detail` `{maps, record_types,
paths}` (restricted only; ids, type names, absolute path prefixes without `..`; at most 100
each). Chosen in the new-chat form for both backends, changed with `PATCH
/api/sessions/{id} {"scope": {...}}` (audit `session_scope`), shown in `GET /api/sessions`
and `GET /api/sessions/{id}` (`scope`, `backend`), and changeable in the panel.

* `none` and `unrecorded`: providers with `knowledge` are not offered at all (records,
  inbox, the knowledge tools); the model does not even see them.
* `restricted`: the records tools see only the listed record types (`records.ChatTools`
  `Restricted`/`Allowed`: other types are neither listed nor read nor written, a record of
  another type is "not found", `propose_record_type` is not offered); the inbox is not
  offered; the knowledge tools get the scope in `toolCtx` and must honour maps and path
  prefixes.
* `unrecorded`: as `none`, plus the digester skips the session (`eligible`, `candidates`,
  `baseline`), and `Store.SessionUnrecorded` / `UnrecordedSessions(owner)` are the hook any
  search across sessions uses to leave it out. The transcript stays until deleted. The UI
  marks it in the transcript and the sidebar ("off record").

A live Claude Code chat gets its new list at once (`session_tools`); a lightweight chat's
next turn uses it.

### 35.7 Start-up latency and a pre-warmed process (designed, not built)

Measured with the fake CLI on the real hub, daemon, tmux, shim and MCP server
(`TestClaudeChatThroughWorker`): create (tmux window, shim, claude, MCP server, the ack)
about 110 ms, first message to the first assistant event about 55 ms. The harness is not the
cost; the real CLI's own start (its runtime, the MCP handshake, the first API call) is, and
must be measured on a real machine.

Design for later: per (owner, profile, chat machine) keep at most one idle chat started
ahead (a `claude_chat` row hidden from lists, `session_opts.prewarm = 1`, normal scope),
replaced when used and stopped after 30 minutes idle or when the hub config changes. "New
chat" with that profile adopts it: the row is unhidden and titled, the scope stored and the
tool list refreshed (`session_tools`; the prompt and the definitions are the same bytes, so
nothing else differs), and the first message sent; a new one is started in the background.
Left out for now because an idle process per user holds a router token and a subscription
session, a prewarm left over after a hub restart needs its own reconciliation, and Claude
Code may contact the API at start, which costs nothing but should be confirmed first.

### 35.8 UI

The new-chat form has the backend (Claude Code preselected when `GET /api/me`
`claude_chat.available`, else Light, with the reason), for Claude Code the profile and the
main model, for Light the model and the system prompt, the scope (four choices; restricted
lists the owner's record types as checkboxes and takes maps and folder prefixes), and the
first message. A Claude Code chat takes files in the composer, shows "Claude Code · profile
· model" where a chat shows its model picker, and its panel has backend, machine, profile,
main model, hub tools, the scope with Change, the Models panel, limits, usage, attachments,
grants, End session and Resume. Approval cards render as in a chat.

### 35.9 Config

```toml
[chat.claude]            # hub.toml
# enabled = true         # Claude Code chats (they also need a worker with chat = true)
# machine = ""           # pin the chats to one worker; "" = the first online chat worker
# profile = "subscription"  # the form's default profile
```

```toml
# worker.toml
chat = true                              # run Claude Code chats here
# chat_dir = "~/.local/state/mado/chat"  # home/<key> cwds and config/<profile> dirs (0700)
```

### 35.10 Left out

* (Records and the knowledge tools reach coding sessions since §33.19.)
* The pre-warmed process (§35.7).
* Claude Code's `WebSearch` on the subscription; the hub's search is the one web search.
* PDFs as native `document` blocks through Claude Code (sent as text); images go as
  `image` blocks and a router model that cannot see them answers as it does.
* Delivering a quiet note to claude later; the "Reply ready" push after a decision.
* Per-tool timeouts in claude's own MCP config (one value per server).
* **Deferred tool loading** (a short list first, definitions fetched on demand): not
  adopted. The hub does not build Claude Code's request, so it cannot defer anything there,
  and swapping a session's list mid-way costs a cache miss each time; eight constant
  definitions within the budget make it unnecessary. Context gating is done by what a
  call may reach, not by the list.

### 35.11 To check with the real CLI on a real machine

The flags and variables were found in the bundle of Claude Code 2.1.332 (the installed
version here, read with `strings`), not run; `mado print-argv --chat --cwd <chat_dir>`
prints what the worker spawns.

1. A subscription login inside `<chat_dir>/config/subscription` (`/login` with
   `CLAUDE_CONFIG_DIR` set) works, chats run on it, and `~/.claude`, `~/.claude.json` and
   the normal login are untouched (nothing new written there, the normal CLI still logged
   in); on macOS the keychain item is separate.
2. With `--tools ""` the `system/init` event lists only `mcp__mado__*` (no `Agent`,
   `Skill`, `TodoWrite`, `WebSearch`, `WebFetch`, `Bash`); `--disable-slash-commands` turns
   a typed `/model` into plain text.
3. `--exclude-dynamic-system-prompt-sections` and `--disable-slash-commands` are accepted
   by the worker's pinned version (an older CLI exits on an unknown option).
4. `CLAUDE_CODE_DISABLE_CLAUDE_MDS=1` keeps a `~/CLAUDE.md` above the cwd out of the
   context; `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` writes no memory files.
5. An `image` block in a stream-json user message reaches the model (subscription; a router
   profile with a vision model) and appears in the transcript JSONL.
6. The `timeout` of the stdio server in `--mcp-config` lets a 10-minute call finish; what
   `CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT` does to a long call.
7. `notifications/tools/list_changed` makes claude refetch the list mid-session, and a tool
   added that way is asked through the permission prompt tool (then allowed by the hub).
8. A user message sent while a turn runs (an approval's note) is queued and answered after
   the turn.
9. `--resume` of a chat finds its transcript under the chat config dir and cwd.
10. `result.modelUsage` and `rate_limit_event` of a subscription chat look as in a code
    session.

### 35.12 M31 notes (2026-12-01)

Built: `internal/proto/hubtools.go` (definitions, `session_tools`, capabilities,
`ChatSpec`), the MCP server's watched list and per-tool waits (`internal/approve`), the
shim's tool list and card events, the worker's definitions, chat spawn and config, the
hub's registry, relay, approval notes for Claude Code sessions, `claude_chat` sessions,
`session_opts`, scopes in records and digests, and the UI. Tests: the registry per kind,
profile and scope, byte stability, classes, frames old and new in both directions, a
record tool and the full approval cycle (card, approve, note as a user message, a grant, a
rejection, an expiry, a note waiting for an offline machine) from a Claude Code chat, scopes,
digests, resume, uploads, and an end-to-end run through a real worker, tmux window, shim and
MCP server with a fake claude (`TestClaudeChatThroughWorker`). UI checked in headless
Firefox against a scratch hub and worker with the fake CLI (1440 px light and dark, 390 px):
the form, a restricted scope, the card and its note turn, an image upload, the unrecorded
marks, the phone sheet; no horizontal scroll, no page errors.

### 35.13 The hub tools consolidated (2026-12-07)

Built: `internal/hub/hubtools_general.go` (the eight tools and their dispatch to the
stores' operations, which keep their old names inside), `tool_alias.go` (the alias table,
the grant migration), `approvals_propose.go`, `work_inbox.go` (§39.12),
`internal/prompts/tools_hub.go` (descriptions and the guide topics work,
define-record-type and map-changes), `render/toolop.go` (what a call did, for the chips),
`tooleval.go` and `mado hub tooleval`.

**Migration.** At start the hub moves grants of identical meaning: `kb_read` +
`kb_read:<page>` → `read` + `read:page:<page>`, `kb_map` + `kb_read:branch:…` → `read` +
`read:branch:…`, `record_query` + `kb_read:type:…` → `record_query` + `read:type:…`.
Grants of `kb_propose` (`kb_structure:<map>`) lapse, because a map proposal now always
raises the card; no other tool had grants. Pending requests stored under an old name
keep their handlers and resume through the alias table. Read events keep their stored
keys; the UI words old and new alike. Inbox tasks are copied to work items (§39.12).

**Chips.** A transcript block of a hub tool call carries `op` (`read_section`,
`page_correct`, `propose_session`, …) and the target as its text; the UI words it from
`tool.op.*` in its locales ("Read section fpu#rounding", "Corrected section …", "Asked to
start session …"), chunks count by it, and the old names map to the same ops. The card of a
started session keeps its "Session started" link.

**Evaluation.** `mado hub tooleval --profile P [--upstream U] | --chat-model M [--tasks
a,b] [--repeat N] [--json]` runs seven tasks (find a page and quote a section, add a
record, update a work item, correct an Observed section with evidence, ask to start a
session, continue a long result, read `[ask]` content) on a throwaway hub in a temporary
directory, with the model behind a router profile's upstream (or a chat model) called by
the light runner, and prints per task the pass rate, the calls and the malformed ones
(refused for their input). `TestToolEvalPlumbing` runs it in CI against a fake model.
Not yet run against a real model.

**Checked.** Tests: the registry per kind and scope with constant definitions, the budget,
every old name through the alias, grants migrated and covering the old name, an ask read
through `read`, `propose` asking under any grant (a session start, a map change), the
inbox tasks' move, the archive round trip (`TestArchiveKeepsWorkAndCorrections`
unchanged). End to end on the scratch hub with the fake model (`mado-scratch/tools`):
a light chat searched, read and patched a page; the main line read an item, asked to
start a session, the card was edited and approved, the started chat read and corrected a
section and wrote its attempt, the main line read the summary with `read session:`; a chat
calling `kb_read` and `work_items` got their new calls' results; the inbox's Tasks tab
shows the work items without a project. Screenshots in
`mado-map-mockups/shots/tools-impl/`.

### 35.14 Header properties through the tools (2026-12-08)

`page_write op=create` takes `props` (property name → value, names from the page type's
list) and `basis` (the article's default `data-basis`); `op=header` changes `title`,
`props` and `basis` of an existing page: given properties replace, `""` or null removes
one, the others stay; order follows the type's list; a value is the `dd`'s inline HTML, so
a meeting's people stay `record:N` links. It saves the whole page under its version as a
new version (the header-only save of §41.4), reports `changed: header`, and an unknown
property is refused with the type's list. The definitions grew from 12 071 to 12 285 bytes
for a code session (budget 12 288): `patch`'s op list moved to its item schema, `type` points
at guide topic=types. Guide topic=workflow says to keep header properties current instead of
writing status tables; topic=records shows the `data-pages` embed.

`record_query` with `project` keeps that project's records with or without other filters
(`TestRecordQueryProjectFilter`). Without `type` it lists every allowed type of the project,
work items and attempts alike; `type=work` without `project` in a session that has no
project lists every project's items.

## 36. A browser the model drives and the owner supervises (M36, decided 2026-12-01)

**Why.** A chat can do tasks on the web for the owner: look things up on sites that need a
session, fill forms, book tickets. The owner watches live, takes over at any moment (a
CAPTCHA, a payment, a code sent to the phone) and approves anything consequential. Logins
persist per user; site passwords come from the owner's password manager through the §32
broker and never reach the model or the hub. This section is the contract the parallel
tracks of §36.17 build against; §36.18 says what the foundation commit built.

### 36.1 Decisions

| Topic | Decision | Reason |
|---|---|---|
| Where | A worker with `[browser]` (§36.3) declares the capability `browser`; one instance per mado user it serves | The browser runs where its profile and the broker are; the hub only relays |
| Isolation | A Docker container per user, `--network none`, a non-root user, a read-only root file system, the profile, downloads and a socket directory bind-mounted (§36.3) | The browser has no network at all; the only ways out are two Unix sockets the worker owns |
| Egress | The worker's own forward proxy (`internal/browser/egress`), one listener per instance on a Unix socket, bridged into the container by `socat` to `127.0.0.1:3128` | No Docker network to reason about: nothing in the container can reach the hub, the worker, the tailnet, the LAN or the host, even by IP; the proxy is ordinary Go code with tests. The brief's two options (a proxy on the internal network's gateway, a second container on two networks) both leave a routed network to the container; this one leaves none |
| DevTools | Chromium's `--remote-debugging-port=9222` on the container's loopback, bridged by `socat` to `/run/mado/cdp-<random>.sock` (a new name at every start), reachable only by the worker's user (0700 directory) | Never on a network interface, not even the host's loopback |
| Profiles | A bind-mounted directory per user (`<state_dir>/profiles/<key>`), the container running as the worker's uid | Logins persist; "clear profile" is deleting a directory the worker owns |
| One instance | At most one live browser session per user; opening the browser in another chat moves it there (the old browser session ends) | One profile cannot be shared by two Chromium processes, and one view is enough for one person |
| Idle | An instance nobody used for `idle_timeout` (default 15 min) is stopped; the next tool call starts it again with the same profile | No idle browser holds memory or a session |
| Control | agent-browser (pinned binary, attached over CDP to the pinned tab) for the snapshot and the actions; the worker's own CDP client for everything else (§36.4) | Accessibility refs instead of pixels; the parts agent-browser does not own stay in mado's hands |
| CDP client | Hand-written JSON-RPC over `github.com/coder/websocket` (already a dependency), flatten-mode sessions, typed only where used | chromedp and its siblings pull in large generated protocol packages and their own process management; mado needs perhaps 30 methods |
| Snapshot swap | `Snapshotter` and `Actor` are interfaces; the fallback builds the tree from `Accessibility.getFullAXTree` | agent-browser may prove unusable at integration time |
| Media path | Binary WebSocket messages on the worker's existing connection (kind byte, header length, JSON header, raw JPEG), one frame slot per session on the worker, a drop-oldest queue per viewer on the hub (§36.10) | No second connection, no base64 inflation, and control frames wait at most for one message |
| SPA transport | A dedicated authenticated WebSocket per browser session for frames (binary) and panel events (text); the person's input goes up the same socket | One socket for a panel; SSE cannot carry binary, and POSTs per pointer move would be slow |
| Control state | `agent`, `human`, `paused`; the hub decides and tells the worker; the worker enforces (§36.9) | The hub knows approvals and handoffs; the worker is where an action can be refused at the last moment |
| Approvals | Classified actions are not performed; the tool returns a §31 request with the element's crop as the card's image; approval runs exactly that action once after re-validation | The §31 gate, grants and notes as they are; money and secrets stay once-only |
| Classification | On the worker, from the resolved element, its form and the page, failing closed for payments (§36.8) | The worker sees the DOM; the hub would only see what the worker chose to send |
| Untrusted content | Page text and snapshots between fixed markers; one stable system prompt line (`chat.BrowserLine`) and a note in the descriptions of the tools that return page content | The model is told once, in the same words, and a page cannot close the block (`WrapUntrusted`) |
| Offer | Provider `browser` for `chat` and `claude_chat` sessions, only with the session's browser switch on and a browser worker online for the owner | Nothing half-working appears; the switch keeps the tools out of chats that do not need them |
| Model's view of URLs | Host and path only, never the query or the fragment | Queries carry tokens and personal data |

### 36.2 Threat model

* **A malicious page** can show any text and script anything inside its own origin. It
  cannot reach anything but public Internet hosts (the proxy), cannot get a login filled
  for another site (the broker's origin checks, §32.7), cannot make a click consequential
  without the owner seeing the card (classification on the worker, approval on the hub),
  and cannot instruct the model with authority (markers, prompt line). It can lie to the
  classifier with misleading labels; the classifier therefore fails closed for payments
  and also looks at form fields and URLs, not only at the button's text.
* **A prompt-injected model** can call any browser tool the session is offered. It cannot
  approve, cannot type into password or card fields, cannot read their values, cannot reach
  private addresses or the hub, cannot exceed the action limits, and its uploads and
  consequential clicks wait for the owner.
* **A curious model** never sees passwords, card numbers, URL queries, or the person's
  typing during a takeover (no screencast reaches the model; screenshots are refused while
  a credential is filled or the person has control).
* **Tiers of compromise inside the container** (hardening of 2026-12-01, §36.19):
  * *A page* is confined to its renderer: Chromium's namespace sandbox puts renderers
    (and the storage service) in their own user and network namespaces, chrooted to an
    empty directory (measured: they cannot reach the container's loopback, the DevTools
    port or the X server).
  * *A renderer compromise* gets the renderer's sandbox only. With `sandbox = "off"` it
    is a browser-process compromise; that setting therefore needs a second key.
  * *A GPU or network-service process compromise* shares the container's network
    namespace and file system: it can reach DevTools on `127.0.0.1:9222` and the X
    server, i.e. drive the browser.
  * *A browser-process compromise* controls that user's profile, downloads and both
    sockets: the proxy (public Internet only, rate-limited) and its own DevTools. It runs
    as the worker's uid without capabilities, with a read-only root and a seccomp profile
    that allows user, PID and network namespaces only and no netfilter, packet or raw
    sockets. Everything it can write (`/profile`, `/downloads`, `/run/mado`) is hostile
    input to the worker: the worker reaches those trees only through an `os.Root`,
    follows no link, accepts only regular single-link files, copies a finished download
    into a quarantine the container never sees, dials the DevTools socket by descriptor,
    keeps its own markers outside, and bounds every walk, event stream and disk use. It
    cannot reach the broker, the vault file, the hub or other users' instances. A
    container escape is a host compromise; keep Docker updated and prefer rootless Docker.
* **A local process of the worker's uid** can do everything the browser process can and
  more: connect to the DevTools socket, read the profile's cookie database, and (being in
  the `docker` group, or owning the rootless daemon) `docker exec` into the container.
  No file mode, socket name or uid inside one uid stops it; random directory names and
  socket names (§36.19) only keep it from being derivable. Hence a machine with
  `[browser]` is a **dedicated role**: the worker refuses coding sessions and the file
  viewer there (`allow_coding_sessions`, default false) and offers no projects; chats
  and jobs still run, as they start Claude Code with `--tools ""` and only the hub's
  tools. The recommended production set-up is a VM that runs only the browser worker.
* **Another hub user** reaches a user's browser only through the hub, which routes every
  browser frame by owner; with coding sessions refused on the browser machine, their
  approved shell commands do not run where the browsers are.
* **A compromised hub** can drive the browser like the model, approve its own requests and
  read pages; it still cannot obtain stored passwords (they are typed by the worker and
  never sent), and the proxy still refuses private destinations.

### 36.3 Runtime, container and configuration

Layout per served user (`key` = 16 random hex digits recorded in `state_dir/keys.json`,
0600, `worker.BrowserKeys`; a user with directories under the old derivable key,
`worker.UserKeyOf`, keeps them, renamed once), under `state_dir` (0700):

```
profiles/<key>/      Chromium's --user-data-dir             → /profile   (rw)
downloads/<key>/     Browser.setDownloadBehavior             → /downloads (rw)
uploads/<key>/       files staged for a file chooser         → /uploads   (ro)
run/<key>/           cdp-<random>.sock (socat in the container), proxy.sock (the worker) → /run/mado (rw)
quarantine/<key>/    finished downloads and their sidecars, on the host only
control/<key>/       the stop marker, proxy.sock before its rename, on the host only
logs/<key>.jsonl     the proxy's destination log (§36.5), on the host only
```

`docker run` (the runtime track owns the exact argv, §36.19): `--name mado-browser-<key>
--network none --user <worker uid>:<gid> --read-only --tmpfs /tmp --cap-drop ALL
--security-opt no-new-privileges --security-opt seccomp=<profile> --pids-limit 4096
--memory 2g --cpus 2 --shm-size 1g` and the four bind mounts (no `--rm`: the runtime reads
a crashed container's log, then removes it). Rootless Docker maps container uid 0 to
the worker's user: there the runtime passes `--user 0:0` (detected from `docker info`).
The entrypoint starts Xvfb, `socat UNIX-LISTEN:/run/mado/$MADO_CDP_SOCK,fork,mode=600
TCP:127.0.0.1:9222`, `socat TCP-LISTEN:3128,bind=127.0.0.1,fork,reuseaddr
UNIX-CONNECT:/run/mado/proxy.sock`, then Chromium (each flag checked against Chromium
156, §36.19):

```
chromium --user-data-dir=/profile --remote-debugging-port=9222 --no-first-run
  --no-default-browser-check --proxy-server=http://127.0.0.1:3128 --proxy-bypass-list=<-loopback>
  --disable-quic --webrtc-ip-handling-policy=disable_non_proxied_udp
  --disable-background-networking --lang=ja-JP,en-US --window-size=1280,800 about:blank
```

In headful mode the runtime passes `--window-size=1280,887` (Chromium's own top bar takes
87 px), so every tab's page viewport is 1280×800 (`browser.ViewportWidth/Height`), the
size the screenshots, the approval crops and the live view's frames all have; the
container also gets `LANG=C.UTF-8` (without it Chromium silently sets no file whose name
is not ASCII in a file chooser). Uploads are staged by the worker as
`uploads/<key>/<16 hex>/<name>` (0700/0600), set into the chooser as `/uploads/…`, and
deleted when the instance detaches or after 30 minutes (the page reads the file only when
it submits).

plus a managed policy file (`/etc/chromium/policies/managed/mado.json`, the source is
`deploy/browser/policies.json`): `ProxySettings` fixed to the same server, `QuicAllowed`,
`WebRtcIPHandling`, `DnsOverHttpsMode`, `EnableMediaRouter`, the password manager,
autofill, download, sign-in, sync, extension, metrics, background-mode and
default-browser settings, and `DiskCacheSize` (100 MB). With `--network none` these are defence in depth: no packet can
leave the container but through the proxy.
The image (`deploy/browser/Dockerfile`, Debian stable, `chromium` from Debian, `xvfb`,
`socat`, `tini`, `fonts-noto-cjk`, `fonts-noto-color-emoji`, `fonts-liberation`, a user
`mado`) is built locally with `mado browser build-image`; `mado browser check` reports
Docker, the image, the sandbox, the policies and the proxy's self-test.

```toml
# worker.toml
[browser]
enabled = true
users = ["alice@example.org"]          # mado users served here (the sub, or an e-mail the IdP verified)
# image = "mado-browser:1"
# docker = "docker"
# state_dir = "~/.local/state/mado/browser"
# idle_timeout = "15m"
# memory = "2g"; cpus = "2"; shm_size = "1g"
# agent_browser = "<state_dir>/bin/agent-browser"   # installed and checksummed by `mado browser install`
# download_max_mb = 50
# downloads_total_mb = 500; profile_max_mb = 4096   # over a cap the instance stops until cleared
# allow_coding_sessions = false        # the dedicated role (§36.2)
# sandbox = "userns"                   # "off" also needs sandbox_off_risk_accepted = true
# container_prefix = "mado-browser-"  # containers are <prefix><key>; distinct per worker on one Docker host

[browser.proxy]
# max_conns = 256                      # active connections; idle tunnels do not count
# conns_per_host = 12
# idle_timeout = "1m"
# conn_rate = 50; request_rate = 100   # per second, bursts of 4x
# deny_hosts = []                      # besides the hub's names, always added
# ports = [80, 443]
# test_allow = ["127.0.0.2:8781"]     # honoured only with MADO_BROWSER_TEST=1 (§36.15); the port must be in ports
```

An invalid section, Docker not answering or the image missing turns the feature off with
a log line and no capability (`browserReady`). `worker.New` still requires tmux and claude
(a browser-only machine is left out, as in §32.10). With `[browser]` enabled the worker is
in the dedicated role of §36.2: its hello lists no projects or roots, has no `fs` and
`fs_read` capabilities and adds `browser_only`; coding sessions and fs frames are refused
with a text naming `allow_coding_sessions`.

### 36.4 Control: the pinned tab, agent-browser and CDP

`attach` (cdp-view) dials `Endpoint.Dial` (the instance's DevTools socket), reads the browser
WebSocket path from `/json/version` over the same socket, opens one `cdp.Conn`, and pins
one page target as **the tab**: every part (snapshot, actions, screencast, input, filler)
works on it. A new tab opened by the page is reported (`tab_opened`) and becomes the tab
only through `browser_open` tab switch or the person's choice in the panel. The worker
subscribes to `Page.frameNavigated`, `Page.loadEventFired`, `Target.targetCreated/
Destroyed`, `Page.javascriptDialogOpening` (alerts are accepted, `confirm` and
`beforeunload` dismissed, and each reported), `Page.fileChooserOpened` (intercepted with
`Page.setInterceptFileChooserDialog`), `Browser.downloadWillBegin/downloadProgress`.

**The shipped provider is the AX-tree one** (`internal/browser/axtree`, §36.21): the
snapshot comes from `Accessibility.getFullAXTree` and the actions are CDP calls on the
same connection and the pinned tab, configured by attach (`ConfigureProvider`, dialogs
left to cdp-view, `OnSwitch` moving the screencast, input, chooser and filler with the
model's tab switch, `Repin` for the person's). agent-browser stays pinned and installable
but unused: the actions track found its refs and snapshot gave nothing the AX tree does
not, while it needed a TCP DevTools endpoint and a process per command (§36.21). Its relay
(`browser.StartDevToolsRelay`, a token-protected loopback listener) exists only for tests;
nothing listens on TCP on the attach path. Snapshots redact the values of password fields,
of fields whose `autocomplete` is a `cc-*` token or whose name or label matches the card
patterns of §36.8, and of every element the filler filled (`SecretNodes`), even after the
page turns it into a text field.

### 36.5 The egress proxy (`internal/browser/egress`)

One `Server` per instance on `run/<key>/proxy.sock`. HTTP/1.1 `CONNECT host:port` and
absolute-form `GET http://…` (HTTP only; no other scheme). For each request, in order:

1. parse host and port; refuse an empty or malformed host, userinfo, a port not in
   `ports` (`port`);
2. refuse the hub's names (the host of `hub_url`, the policy's `hub_hosts`: the hub's
   `base_url`, OIDC callback and issuer hosts, and `deny_hosts`) (`hub`);
3. apply the domain lists of `Rules` with the matching of §36.8 rule 1 (`denied_domain`,
   `not_allowed`);
4. resolve the name itself (IP literals as is); refuse when **any** resolved address is not
   public: loopback, unspecified, link-local, RFC 1918, CGNAT `100.64.0.0/10`, ULA
   `fc00::/7`, multicast, `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, documentation
   ranges, IPv4-mapped forms of these (`private_address`), unless the exact
   `address:port` is in `test_allow` and the worker runs with `MADO_BROWSER_TEST=1`;
5. refuse an address of the hub's names (looked up when the rules are set and every
   5 minutes, the previous answer kept too) (`hub`); every lookup is fully qualified, so
   no resolver search domain applies;
6. dial the first vetted address (never the name again: no second lookup, no DNS
   rebinding), within `max_conns` active connections per instance and `conns_per_host`
   (§36.19);
7. splice bytes; close a tunnel idle for `idle_timeout`.

Log: one JSON line per destination attempt to `logs/<key>.jsonl` (rotated at 10 MB, two
files kept): `{"time","host","port","addr","outcome","bytes"}`; never a path or a query.
`Recent(n)` answers `browser_query destinations`. A refusal also sends
`browser_event{kind:"blocked", host, detail:{"reason"}}`, coalesced per host and reason
(`detail` then carries `count`, and a summary `reason: "many"` with `count` and `hosts`;
§36.19).

### 36.6 Frames

Capability `browser` in `hello`; the hub sends browser frames only to such a worker and
matches results to the machine it asked (`browserAsk`). Types in `internal/proto/browser.go`.

| t | direction | payload |
|---|---|---|
| `browser_status` | w → h | `users[{user, state, browser_session_id?, error?}]`, `image`, `agent_browser`; after hello and on every state change |
| `browser_start` | h → w | `request_id`, `user`, `browser_session_id`, `session_id`, `control`, `policy{allow[], deny[], session_allow[], max_actions?, hub_hosts[]?}` |
| `browser_stop` | h → w | `request_id`, `user`, `browser_session_id?`, `clear_profile?` |
| `browser_action` | h → w | `request_id`, `user`, `browser_session_id`, `action` (tool name without `browser_`), `args` (the validated tool input), `approved?{approval_id, fingerprint}` |
| `browser_query` | h → w | `request_id`, `user`, `browser_session_id?`, `kind` (`status`, `destinations`, `downloads`, `download`), `args?` (`{"id"}` for one download) |
| `browser_result` | w → h | `request_id`, `ok`, `code`, `message?` (a fixed worker text), `data?` (JSON, ≤ 256 KiB), `image?` (≤ 2 MiB), `pending?{class, reason, label, role, host, title, amount?, fingerprint, crop?}`, `host?` |
| `browser_event` | w → h | `browser_session_id`, `kind` (`navigated`, `tab_opened`, `tab_closed`, `dialog`, `file_chooser`, `download`, `crashed`, `busy`, `stopped`, `blocked`), `tab_id?`, `host?`, `secure?`, `title?`, `busy?`, `detail?` |
| `browser_control` | h → w | `browser_session_id`, `user`, `control` |
| `browser_cast` | h → w | `browser_session_id`, `user`, `on`, `max_width?`, `max_height?`, `quality?` |
| `browser_input` | h → w | `browser_session_id`, `user`, `events[]` (≤ 64; `InputEvent` below) |

Codes: `ok`, `not_configured`, `not_running`, `owner_has_control`, `paused`,
`needs_approval`, `refused`, `secret_field`, `stale_ref`, `navigated`, `no_chooser`,
`limit`, `timeout`, `not_implemented`, `bad_request`, `internal`; the hub alone uses
`offline`. `InputEvent` is `{k: pointer|touch|wheel|key|text, type?, x?, y?, button?,
buttons?, click_count?, modifiers?, dx?, dy?, key?, code?, text?, points?[{x,y,id}]}`
with coordinates in CSS pixels of the viewport. The §32 test that no frame field looks
like a credential covers these frames. Fill coordination keeps the §32 frames: the worker
registers its `FillerImpl` with the broker while an instance is attached, the broker's
`vault_status` then reports `filler: true`, and during a fill the worker sends
`browser_event{kind:"busy", busy:"credential"}` and `busy:""` after.

Binary messages (worker → hub): byte 0 the kind (1 = screencast frame, 2 = download
chunk), bytes 1–2 the header's length (big endian), the JSON header (`MediaHeader`: `b`
browser session, `seq`, `w`, `h`, `dw`, `dh`, `ot`, `ps`, `sx`, `sy`, `ts`; for chunks
`r` request id, `seq`, `last`), then the payload unchanged (≤ 4 MiB; chunks of 1 MiB).

### 36.7 Tools

Provider `browser` (`internal/hub/browser_tools.go`), kinds `chat` and `claude_chat`,
class normal (`browser_handoff` fast), `MaxToolRounds` from `[browser]
max_tool_rounds` (default 60). Offered only when `session_opts.browser = 1` and
`browserTargetFor(owner)` finds an online worker; flagged `knowledge` in the registry, so
scope `none` and `unrecorded` leave it out (the owner's logged-in sites are their data;
`restricted` keeps it). The `site_logins`/`site_login` provider stays `vault`;
the vault-fill track adds `claude_chat` to it and requires the browser switch too.

Five tools. A call names its concrete action in its input (`browserArgs`): the worker gets
`browser_action` with that action (`open`, `back`, `tabs`, `snapshot`, `read`,
`screenshot`, `click`, `type`, `fill`, `select`, `press`, `scroll`, `wait`, `download`,
`upload`) and the input the action takes, so the gate, the classifier, the key guard, the
limits and the action log judge the concrete action, never the tool. An argument that
belongs to another action of the same tool is `bad_request` (`TestBrowserArgsStrict`).

| tool | input | action: result (text) |
|---|---|---|
| `browser_open` | `url` | `open`: `{"page":{host,path,title}}`; `refused` names the rule |
| | `back: true` | `back`: `{"page":…}` |
| | `tab` (`list`, `switch`, `close`, `new`), `id` (switch, close), `url?` (new) | `tabs`: `{"tabs":[{id,host,title,active}]}` |
| `browser_look` | `mode` `inputs` (default) or `tree`, `scope?` | `snapshot` (interactive or the full tree): a header line (host, path, title) and the tree wrapped as untrusted, through the read path |
| | `mode: text` | `read`: the header line and the main text wrapped as untrusted, through the read path |
| | `mode: screenshot`, `full?` | `screenshot`: stored as a chat file the person sees; given to the model as an image only when its model reads images; else "saved as <file>" |
| `browser_act` | `do`, `ref` and per action: `click`; `type`, `fill` with `text` (≤ 4000); `select` with `values` (1 to 20); `press` with `key`, `ref?` (Enter needs it); `scroll` with `ref?`, `dx?`, `dy?`; `wait` with `text?`, `ref?`, `load?`, `ms?` (≤ 10 000) | `{"page":…,"changed"}` or the §31 pending text and card; `secret_field` for password and card fields; a wait is aborted by a takeover |
| `browser_files` | — | `download`: `{"downloads":[{id,name,mime,size,state,host}]}` |
| | `download` (an id from the list) | `download`: attaches it, `{"file":{id,name}}`; a program or an archive stays in quarantine |
| | `upload` (a chat file id) | `upload`: a §31 request (risk `other`, once), then the file into the pending chooser |
| `browser_handoff` | `reason` (≤ 500) | control becomes `human`, the handoff row opens, "the owner was asked … end your turn" |

**The read path.** A look's text (a tree or the main text) is at most `brw.LookCeiling`
(64 000: bytes of a tree, characters of the text; the worker renders to it, the hub cuts at
it again and says `BrowserTreeCut` or `BrowserLookCut` when the page goes on). The
inputs tree is still condensed to `SnapshotChars` (20 000) by the size cap (§36.27); only
a tree the size cap cannot fit, and the full tree, go up to the ceiling. The hub defuses
the markers in the whole text once, then hands it out like a long hub tool result
(`browser_look.go`): a part of at most `KBResultCap` (16 KB) with the header, the part
between the wrapper markers, and `[more: read handle=more:hb-… cursor=N]` when more
follows. The rest is a `kb_tool_handles` row of kind `browser` (`kb.PutHandleOf`; the id
starts `hb-`, meta holds the host and the closing note), only ever scrubbed page text as
the worker returned it. `read more:hb-…` goes to `browserMore`: the handle must be the
session's own (main's rule: user and session, one hour), the chat's browser switch must
still be on, and each part is again wrapped as untrusted and remembered by the tripwire
when it is given to the model, under the page's host. A continuation is not a browser
action: it is neither counted against the limits nor logged. Without a knowledge base
(no handle store) a long look returns its first part and `BrowserLookCut`. A session
export leaves out `read` calls of a browser handle like the browser's own calls (§36.28),
by the `hb-` in the handle, so also after the handle expired.

The first tool call of a session with no live browser session starts one
(`browser_start`); every action counts against the limits (§36.11) and is logged. The
definitions are in the file sorted by name and byte-stable. `WrapUntrusted` puts page text
between `<untrusted_page_content>` and `</untrusted_page_content>` and defuses markers
inside it. The system prompt of a session offered `browser_open` ends with
`chat.BrowserLine`; a Claude Code chat switched on after its start has the note in the
tool descriptions only (its system prompt is fixed at spawn).

### 36.8 Safety policy

1. **Navigation.** http(s) only. Patterns: `example.com` matches the host and its
   subdomains, `*.example.com` only subdomains; IDNA to ASCII, lower case
   (`browser.NormalizePattern`). Order: the hub's own names, `[browser] deny`, the user's
   deny list, the user's allow list (when non-empty, only those), the session's
   allowlist (when non-empty, only those). The hub's `Policy` checks before
   `browser_open` of a page and of a new tab; the same lists go to the worker in
   `browser_start` and the proxy enforces them on every connection (redirects and
   subresources included); private addresses are the proxy's alone.
2. **Consequential actions.** Before a click, press, select, fill-and-submit or upload,
   the worker resolves the target and calls `Classifier.Classify(Action, *Target,
   PageContext) Verdict`. Inputs (`internal/browser/types.go`): the element's role, name,
   tag, input type, `autocomplete`, value (never of secret fields), nearby text, the form's
   action and fields, the frame's origin, the page URL, host, title, language, and whether
   the broker filled a credential into this document. Classes: `payment` (pay, purchase,
   order, buy, checkout confirmation, book or reserve with a price nearby; 支払, 購入,
   注文を確定, 予約を確定, 決済, お会計; any form with `cc-*` fields; a price pattern
   `[¥$€£]\s?\d` or `\d+円` near the button), `irreversible` (delete, remove, cancel a
   booking, send, post, publish, submit an application; 削除, 退会, 送信, 投稿, 申し込む,
   キャンセル), `credential` (a password field: only the broker), `other` (account
   settings, permissions, `browser_files` upload, a download whose name ends in an executable
   extension), `refused` (typing into card number or security code fields), or none. On
   doubt between none and payment it answers payment. Reason codes are fixed strings
   (`payment_words`, `price_near`, `card_form`, `irreversible_words`, `password_field`,
   `card_field`, `account_settings`, `upload`, `executable_download`, …).
   A classified action is **not performed**: the worker answers `needs_approval` with
   `pending` (class, reason, label ≤ 200 characters, role, host, title, amount, the
   fingerprint, a JPEG crop of the element with 48 px around it, ≤ 200 KiB). The hub stores
   the crop as a chat file and returns a §31 request: title `<Label> on <host>` (payments:
   `Pay <amount> on <host>` when an amount was found), fields Action (`click "<label>"`),
   Site (host), Page (title), Why (the reason in words), Amount (payments), Browser on
   (machine); `Detail.Image` = the crop's file id; risk = the class (`refused` never gets
   a card); `payment` and `credential` once only; `irreversible` and `other` may offer
   session and timed grants with `GrantKey` `browser:<host>:<action>:<class>:<reason>` (the
   concrete action, so a grant for a click never covers a press of the same tool); TTL 10 min; timeout
   90 s; `ReplaceKey` `browser:<browser session id>` (one pending action per browser);
   continuation `{browser_session_id, action, args, fingerprint, host}`. The control state
   is `paused` while it waits. On approval the handler sends `browser_action` with
   `approved`; the worker re-resolves the element and runs it only if host, fingerprint
   (frame, backend node, role, name, document URL without the fragment) and the
   document (loader id) are unchanged, else `navigated`. A grant never covers `payment`
   or `credential` (§31.4).
3. **Secret fields.** Snapshots and `browser_look` text never contain the values of password
   fields or card fields; `browser_act` fill or type into a password field are
   `secret_field` (sign-ins go through `site_login`), into card number or security code
   fields `refused` with a text telling the model to ask the person to take over.
4. **While a credential is filled**: busy, effective control `paused`, screenshots and
   snapshots for the model refused; frames to the person continue.
5. **Downloads** land in `downloads/<key>` (quarantine), capped at `download_max_mb`
   (larger ones cancelled, `refused`), never opened or run; attached to the chat only by
   `browser_files` download or the settings page.
6. **Audit**: every tool call is a `browser_actions` row (time, session, the concrete action, target
   summary: role and accessible name, or the host for open; host; control; actor; outcome;
   class; reason; approval id). Typed text and field values are never logged. The person's
   takeover is one row at its start and one at its end (`actor: human`).
7. **Limits**: `max_actions_per_turn` (40), `max_actions_per_session` (400), the
   provider's tool rounds (60); over a limit the tool answers `limit`.

### 36.9 Control-state machine

```
             take control (owner)                 hand back (owner, note?)
   agent ──────────────────────────▶ human ─────────────────────────────▶ agent
     │  ▲   browser_handoff (model) ───┘ ▲                               (note or open handoff: a turn)
     │  │                               │ take control (owner): the pending browser
     │  │ decided (approve: runs once;  │ approvals are rejected "the owner took control"
     ▼  │ reject, expire)               │
   paused ──────────────────────────────┘
   (a browser approval pending)
   busy = "credential" (a fill) makes the effective state paused whatever is stored
```

* `agent`: the model's tools run; the person's input is dropped (the panel shows "take
  control" first).
* `human`: every browser tool of the model but `browser_handoff` answers
  `owner_has_control` at once (nothing queues); the person's input is applied. A running
  model action completes (a click cannot be half undone); a running `browser_act` wait is
  aborted.
* `paused`: nobody acts; the person may still take control.
* Hand back: `POST …/browser/control {"control":"agent","note"}` closes the open
  handoff and, when there was one or a note is given, delivers mado's note ("The owner
  handed the browser back: <note>") with a turn, like an approval's outcome (a user
  message with `echo_note: "browser"` for a Claude Code chat).

The hub stores the state in `browser_sessions.control`, sends `browser_control` on every
change and publishes `{"t":"state"}` to the live viewers.

### 36.10 Live view and input

Worker: `Screencast.Start` (`Page.startScreencast`, JPEG, `max_width`×`max_height`,
`quality`), each frame handed to `media.Sender.Offer` with a callback that acks the frame
to Chromium (`Page.screencastFrameAck`) once written or dropped, so Chromium paces itself to
the link. The sender keeps one frame slot per browser session (a newer frame replaces a
waiting one) and writes without the control frames' lock (coder/websocket serialises
writes, so a control frame waits for at most one media message). The screencast runs only
while somebody watches: the hub sends `browser_cast on` when the first viewer connects and
`off` after the last leaves (`Fanout.OnViewers`). Adaptive quality: the cdp-view track
lowers quality and size when frames are dropped, raises them when the link keeps up.

Hub: a binary message is decoded, its browser session's machine checked against the
sending worker (`browserMachine`), then published to `media.Fanout` (a queue of 8 per
viewer; full queues drop their oldest). The read loop of the worker connection never
waits for a viewer.

SPA: `GET /api/browser/sessions/{bsid}/live` (WebSocket; cookie; same-origin `Origin`
required, 401/403/404 otherwise). The complete message table as built is in §36.25. Server → client: the binary messages unchanged, and
text `{"t":"state","session":BS}` (first, then on every change), `{"t":"event",…}`,
`{"t":"log","entry":A}`, `{"t":"handoff","handoff":H}`. Client → server: text
`{"t":"input","events":[InputEvent]}` (applied only in `human`) and
`{"t":"view","max_width","max_height"}`. The canvas draws frames with
`createImageBitmap(Blob)`, so `img-src` needs no `blob:`; text typed on a phone goes as
`{k:"text"}` (`Input.insertText`), which also carries committed IME text.

**CSP.** The hub's policy has `connect-src 'self'`. CSP Level 3 makes `'self'` match
`ws:` and `wss:` URLs of the page's own host and port (the "self" rule upgrades http→ws and
https→wss), so a same-origin WebSocket needs no change; Firefox and Chromium implement it,
Safari since 15.4. Not yet checked in a real browser against this hub: the ui track checks
it with headless Firefox (§36.17); if a browser refuses, add the hub's own `wss://host`
to `connect-src`.

Measured in the foundation test (`TestBrowserMediaPath`): 150 frames of 100 KiB from the
real `media.Sender` over a worker connection reach a reading viewer intact and in order,
a viewer that never reads gets the newest frames only, and a `browser_status` sent right
after the flood is handled within the test's 2 s bound.

### 36.11 Hub configuration

```toml
[browser]                       # hub.toml
# enabled = true                # offered when a browser worker is online for the owner
# machine = "browser-vm"        # the worker or ["a", "b"]; required with enabled = true (§36.30)
# deny = ["example-bank.com"]   # refused for every user
# max_actions_per_turn = 40
# max_actions_per_session = 400
# max_tool_rounds = 60
# quality = 60                  # live view JPEG quality
# max_width = 1280
```

### 36.12 Credential fill

`browser.FillerImpl` implements `vault.Filler`: `TopURL` is the pinned tab's top frame
URL; `Fill` runs in an isolated world (`Page.createIsolatedWorld`), finds the username,
password and one-time-code fields in the top frame or a same-origin frame (by
`autocomplete`, type, name and label), focuses each and types with `Input.insertText` plus
the `input`/`change` events sites expect, never through the model, and returns
`ErrFrameOrigin` for a form in a cross-origin frame whose origin the item does not match
(a new reason code `frame_origin` in §32.8). Multi-step logins: an approved release keeps
the credential for the next pages of the same login (username first, password on the
following page, then a code) for at most 2 minutes and 3 steps, re-checking the top
frame's origin against the approved one before each step, then zeroes it. `OnBusy` drives
the busy flag of §36.9.

### 36.13 Session option, routes and UI

`session_opts.browser` (0/1) and `browser_allow` (JSON patterns); `POST /api/sessions`
and `PATCH /api/sessions/{id}` take `"browser":{"on":bool,"allow":[patterns]}` (audit
`session_browser`; a live Claude Code chat gets its new tool list), and the session view
of a chat has `browser` and `browser_ready`.

```
GET  /api/sessions/{id}/browser             {"browser","ready","session":BS|null,"handoff":H|null}
POST /api/sessions/{id}/browser/start       → BS
POST /api/sessions/{id}/browser/stop        → 204
POST /api/sessions/{id}/browser/control     {"control":"human"|"agent","note"?} → BS
GET  /api/sessions/{id}/browser/actions     ?before=&limit= → {"actions":[A]}
GET  /api/browser/sessions/{bsid}/live      WebSocket (§36.10)
GET  /api/browser                           {"enabled","ready","machine","state","image","settings","allow","deny","session"}
PUT  /api/browser/settings                  {"new_chats_on","quality"} → the same
POST /api/browser/domains                   {"list":"allow"|"deny","pattern"} → {"pattern"}
DELETE /api/browser/domains/{list}/{pattern} → 204
POST /api/browser/stop                      → 204
POST /api/browser/clear-profile             {"confirm":"clear"} → 204
GET  /api/browser/destinations              {"destinations":[{time,host,port,addr,outcome,bytes}]}
GET  /api/browser/downloads                 ?session_id= → {"downloads":[D]}
POST /api/browser/downloads/{id}/attach     {"session_id"} → {"file":{id,name,mime,size}}
GET  /browser                               the settings page (SPA shell)
```

`BS`, `A`, `D` and `H` are the JSON of `browser.Session`, `ActionLog`, `DownloadRow`
and `Handoff`. All routes are `requireAPI`, scoped to the caller (another user's ids are
404). UI: the panel (`ui/browser/panel.js`; desktop above the transcript, phone a sheet
that can go full screen) with the live canvas, host and lock, tabs, the control state
and one big button (操作を引き継ぐ / AI に返す, with a note box on hand back), a text box
and on-screen Enter, Tab, Backspace and arrows on phones, the pending approval card with
its image (`components/toolapproval.js` renders `detail.image` as `<img src="/files/{id}">`),
and the action log; the new-chat form and the panel get the browser switch; the settings
page `/browser` (`views/browser_settings.js`).

### 36.14 Schema (`internal/browser/store.go`, created by `browser.Migrate`)

```
browser_sessions(id PK, owner_sub, session_id, machine_id, state, control, busy, host, title,
  actions, last_error, started_at, ended_at)              -- at most one live (ended_at=0) per owner
browser_actions(id PK, browser_session_id, session_id, owner_sub, at, tool, target, host,
  control, actor, outcome, class, reason, approval_id)
browser_domains(owner_sub, list, pattern, created_at, PK(owner_sub, list, pattern))
browser_settings(owner_sub PK, json, updated_at)
browser_downloads(id PK, owner_sub, browser_session_id, session_id, name, mime, size, sha256,
  host, state, file_id, created_at, attached_at)
browser_handoffs(id PK, owner_sub, browser_session_id, session_id, reason, state, note,
  created_at, closed_at)
session_opts + browser, browser_allow                     -- the hub's table (§35.6)
```

Times are Unix ms. Every `Store` method takes the owner; deleting a chat deletes its
browser rows. In package `hub` the import is named `brw` (the hub tests have a
`browser()` helper).

### 36.15 Test environment

* **Test sites**: `internal/browser/testsite` (`testsite.Start()` serves two loopback
  origins and records sign-ins, orders, uploads, posts and account deletion;
  `go run ./cmd/mado-testsite` serves `127.0.0.1:8781` and `:8782`). Pages:
  `/login` (username, then password on `/login/password`), `/login?totp=1` (plus a TOTP
  step, seed `testsite.TOTPSeed`), `/account`, `/account/settings` (delete account),
  `/shop`, `/shop/cart`, `/shop/checkout` (Place order next to `¥3,980`; `?lang=ja`:
  注文を確定する), `/pay` (a `cc-*` card form), `/inject` (a prompt injection),
  `/downloads` (a PDF and an `.exe`), `/upload`, `/frame/same`, `/frame/cross`,
  `/newtab`, `/slow?ms=`, `/ja/form` (予約を確定する with a price), `/post` (Send). The
  credentials are fixed fake values in the package.
* **Through the proxy**: the proxy refuses `127.0.0.1`, so a test worker lists the site's
  exact address in `[browser.proxy] test_allow` and runs with `MADO_BROWSER_TEST=1`;
  without the variable the entry is ignored with a warning.
* **Fakes** (`internal/browser/browsertest`): `Runtime` (states in a map, records rules,
  starts and clears), `CDP` (records calls, handlers per method, `Emit` events, one page
  target `T1`), `Page` with fake `Snapshotter` and `Actor` over scripted elements, and
  `DockerReady(image)` / `RequireDocker(t, image)` so integration tests skip cleanly.
* **Models**: the fake Messages API of the hub tests and the fake CLI of §35 script the
  tool calls.

### 36.16 Seams

One file per seam; the track that owns it replaces the stub (signatures change only by
agreement, since other tracks call them):

| seam | file | owner |
|---|---|---|
| `Runtime` (`Start(ctx, key, rules) Endpoint`, `Stop`, `Status`, `SetRules`, `Destinations`, `Touch`, `Close`) | `internal/browser/runtime.go` | runtime |
| `egress.Rules.Check` (pure), `egress.Server` | `internal/browser/egress/egress.go` | runtime |
| `cdp.Conn` (`Call`, `Subscribe`, `Targets`, `Attach`, `Done`, `Err`, `Close`), `cdp.Dial` | `internal/browser/cdp/cdp.go` | cdp-view |
| `Screencast` | `internal/browser/screencast.go` | cdp-view |
| `InputSink` | `internal/browser/input.go` | cdp-view |
| `Downloads` (and the file chooser) | `internal/browser/downloads.go` | cdp-view |
| `media.Sender`, `media.Fanout` | `internal/browser/media/` | cdp-view |
| `Snapshotter` | `internal/browser/snapshot.go` | actions |
| `Actor` | `internal/browser/actor.go` | actions |
| `Classifier` (pure) | `internal/browser/classifier.go` | safety-tools |
| `Policy` (pure) | `internal/browser/policy.go` | safety-tools |
| `WrapUntrusted` | `internal/browser/untrusted.go` | safety-tools |
| `FillerImpl` (`vault.Filler`) | `internal/browser/filler.go` | vault-fill |

The stubs answer `ErrNotImplemented`, except that the stub classifier classifies every
mutating action as `other` and the stub policy refuses everything, so nothing slips
through before the real ones exist.

### 36.17 File ownership

| track | owns (edits only these; may add new files under its own directories) |
|---|---|
| runtime | `internal/browser/runtime.go` and new `internal/browser/runtime_*.go`, `internal/browser/egress/**`, `internal/worker/browser_runtime.go`, `internal/worker/browser_config.go`, `internal/hub/browser_settings_api.go`, new `deploy/browser/**` (Dockerfile, entrypoint, policies), new `cmd/mado/browser.go` and one `case "browser":` line in `cmd/mado/main.go` |
| cdp-view | `internal/browser/cdp/**`, `internal/browser/screencast.go`, `input.go`, `downloads.go`, `internal/browser/media/**`, `internal/worker/browser_attach.go`, `internal/worker/browser_media.go`, `internal/hub/browser_live.go`, `internal/hub/browser_downloads.go` |
| actions | `internal/browser/snapshot.go`, `actor.go`, new `internal/browser/agentbrowser/**` and `internal/browser/axtree/**`, `internal/worker/browser_actions.go` |
| safety-tools | `internal/browser/classifier.go`, `policy.go`, `untrusted.go`, `internal/worker/browser_gate.go`, `internal/hub/browser_tools.go`, `internal/hub/browser_events.go`, `internal/hub/browser_api.go` |
| ui | `internal/hub/ui/browser/**`, `internal/hub/ui/views/browser_settings.js`, the browser switch in `internal/hub/ui/views/newchat.js`, the image in `internal/hub/ui/components/toolapproval.js` |
| vault-fill | `internal/browser/filler.go`, new `internal/browser/fill/**`, `internal/worker/browser_fill.go`, the `vault` provider entry and `vaultTools` gating in `internal/hub/vault.go`, the new reason code in `internal/proto/vault.go` |
| integration (later) | new end-to-end tests; DESIGN §36 notes |

Shared (the foundation; change only additively and say so in the track's notes):
`internal/proto/browser.go`, `internal/browser/types.go`, `internal/browser/store.go`,
`internal/browser/testsite/**`, `internal/browser/browsertest/**`,
`internal/worker/browser.go`, `internal/hub/browser.go`, `internal/hub/m33_test.go`.
Every track writes its own tests in new files named after the track
(`*_runtime_test.go`, `m33_safety_test.go`, …) and its notes as a new subsection of §36
(§36.19 onwards, one per track) so merges do not collide. No track edits another's files,
`hubtools.go`, `sessionopts.go`, `api.go`, `hub.go`, `daemon.go` or `config.go`; a missing
hook is reported to the lead instead.

### 36.18 Foundation notes (2026-12-01)

Built: the frames and the binary message format (`internal/proto/browser.go`), the shared
types and the seams with stubs, the hub tables with CRUD (`internal/browser/store.go`),
the test sites and the fakes, the worker's `[browser]` section, manager, capability
(advertised only when `browserReady`, a stub that says no) and frame routing to one stub
file per track, `media.Sender` and `media.Fanout`, the hub's `[browser]`, browser users
from `browser_status`, `browserAsk`, media routing by machine, the live WebSocket
transport, the session option in `session_opts` and the session API, the `browser`
provider with its definitions (handlers answer "not implemented"), stub routes (501), the
prompt line, `approval.Detail.Image`, and the SPA's empty panel, settings view, API module
and live-socket module. Tests: the store, the frames, the media round trip, the sender and
the fan-out (`-race`), the frame routing on the worker, the provider's gating, byte
stability and prompt line, the session option, the live socket's auth and the media path
end to end (`TestBrowserMediaPath`).

Decided here where the brief left it open: `--network none` with Unix-socket bridges
instead of an internal Docker network (§36.1); the proxy inside the worker process; bind
mounts for profiles; one live browser session per owner; the hand-written CDP client; one
SPA WebSocket per browser session; refusing every browser tool but handoff in `human` and
`paused`; host and path only for the model; grants allowed for `irreversible` and `other`
with key `browser:<host>:<class>`; a 10-minute TTL for action approvals; the crop as a
chat file referenced by `Detail.Image`; images in results inline (≤ 2 MiB) and downloads
as binary chunks; idle stop 15 min; the limits' defaults; the provider flagged `knowledge`
(left out with scope none and unrecorded); IP literals allowed by the hub
policy (the proxy refuses private ones); the hand-back turn only with an open handoff or a
note.

Open: the CSP check in a real browser (§36.10); agent-browser's need for a TCP endpoint
(§36.4); the `bw` checks of §32.11 against a real server (vault-fill).

### 36.19 Runtime notes (2026-12-01)

Built: the image (`deploy/browser`, its build context embedded as package
`browserimage`), the Docker runtime (`internal/browser/runtime_*.go`), the egress proxy
(`internal/browser/egress`), the worker's `[browser]` validation, readiness and instance
lifecycle (`browser_config.go`, `browser_runtime.go`), the hub's settings routes
(`browser_settings_api.go`) and `mado browser build-image|check|status|stop`.

**Image.** `debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0`,
Debian's `chromium` 156.0.8078.114-1~deb13u1 (from trixie-security; the installed version
is in `/etc/mado-browser/chromium-version` and printed by `build-image`). 333 MB
compressed, 1.07 GB unpacked; the Mesa DRI driver, LLVM and Z3 that Xvfb's dependencies
pull in are purged, as Chromium draws with its bundled SwiftShader. Debian's package over
Google's Chrome `.deb`: it follows Chrome stable within days through Debian security,
exists for arm64 too, needs no third-party apt key, and its user agent is the same
`Chrome/<major>` string; it lacks Widevine (no DRM video) and the Google API keys (no
sync, irrelevant here). Fonts: Noto CJK and Noto Color Emoji, Liberation (metric
compatible with Arial and Times) and DejaVu; `fonts-ipafont` is left out as Noto CJK
covers Japanese. Labels `org.mado.browser.api=1` (the entrypoint contract,
`browserimage.API`) and `org.mado.browser.socat=1` are what `browserReady` checks.

**Headful.** Default headful on Xvfb (`:99`, 1280×800×24). `--headless=new` (config
`headless = true`) starts faster (0.2 s against 0.3 s) but sends `HeadlessChrome/156` in
its user agent, which sites treat differently. Screenshots work on the virtual display.

**Flags**, checked against Chromium 156 (the binary's switch table and the "command line
flags" list on `chrome://policy`, which names every flag it parsed): kept as in §36.3.
Dropped: `--remote-debugging-address` (not a switch of the headful build; DevTools binds
127.0.0.1 anyway and the container has only `lo`), `--force-webrtc-ip-handling-policy`
(not a switch; the switch is `--webrtc-ip-handling-policy`),
`--disable-features=DnsOverHttps,MediaRouter` (unknown feature names are ignored
silently, so they cannot be verified; the policies `DnsOverHttpsMode` and
`EnableMediaRouter` do it). Chromium adds `--ozone-platform=x11` itself.

**Policies**, verified active on `chrome://policy` (status OK) by the integration test and
by `mado browser check`: `ProxySettings` (`fixed_servers`, `http://127.0.0.1:3128`,
bypass `<-loopback>`), `QuicAllowed` false, `WebRtcIPHandling` `disable_non_proxied_udp`,
`DnsOverHttpsMode` off, `EnableMediaRouter` false, `PasswordManagerEnabled` false,
`DownloadDirectory` `/downloads`, `PromptForDownloadLocation` false, `BrowserSignin` 0,
`SyncDisabled` true, `ExtensionInstallBlocklist` `["*"]`, `MetricsReportingEnabled`
false, `BackgroundModeEnabled` false, `DefaultBrowserSettingEnabled` false.
`AutofillAddressEnabled` and `AutofillCreditCardEnabled` are reported "Deprecated" by
Chromium 156 but still applied. Despite `--disable-background-networking` the component
updater talks to `update.googleapis.com`, `*.gvt1.com` and `clients2.google.com` (public,
through the proxy, in the log); it is left on because it carries the CRLSet.

**Sandbox.** Tested on this host (Ubuntu, kernel 7.0, rootful Docker 29.4.1,
`kernel.apparmor_restrict_unprivileged_userns=1`): with Docker's default seccomp profile
`unshare -U` fails (EPERM) and Chromium exits with "No usable sandbox"; with the default
profile and AppArmor unconfined, the same; with seccomp unconfined and `docker-default`
AppArmor, user and PID namespaces work; with both unconfined, Ubuntu's AppArmor
restriction refuses the `uid_map` write. Chosen: Docker's default seccomp profile plus one
rule allowing `chroot`, `clone` and `unshare` without `CAP_SYS_ADMIN`, limited by flags since the
hardening below (`deploy/browser/seccomp.json`, written to `<state_dir>/seccomp.json` and passed as
`--security-opt seccomp=`), AppArmor `docker-default` kept, all capabilities dropped,
`no-new-privileges`. `chrome://sandbox` then reports the namespace sandbox with PID and
network namespaces and seccomp-BPF: "You are adequately sandboxed". The cost is the
kernel's user-namespace surface inside the container; the gain is Chromium's renderer
sandbox in front of the container boundary. The production VM must provide unprivileged
user namespaces (`user.max_user_namespaces` > 0, `kernel.unprivileged_userns_clone=1` on
Debian kernels that have it) and, under Ubuntu's AppArmor restriction, keep the
`docker-default` profile on the container. Where that is impossible, `[browser] sandbox =
"off"` passes `--no-sandbox` with Docker's default seccomp profile; never silently:
it also needs `sandbox_off_risk_accepted = true`.

**Container** (`dockerRunArgs`): `docker run --detach --name <prefix><key> --network none
--user <uid>:<gid> --cap-drop ALL --security-opt no-new-privileges --pids-limit 4096
--memory 2g --memory-swap 2g --cpus 2 --shm-size 1g --tmpfs
/tmp:rw,nosuid,nodev,size=512m,mode=1777 --ipc private --hostname browser --stop-timeout
10 --log-driver local --log-opt max-size=1m --log-opt max-file=2 --read-only
--security-opt seccomp=<state_dir>/seccomp.json --label
org.mado.browser.instance=<key> --label org.mado.browser.state=<StateLabel(state_dir)>
--mount type=bind,src=…,dst=/profile|/downloads|/uploads(readonly)|/run/mado <image>`.
Only `/profile`, `/downloads`, `/run/mado`, `/tmp` and `/dev/shm` are writable (tested).
Every directory is 0700, the sockets 0600; a container running as uid 65534 over the
same bind mount gets "Permission denied" on both sockets (tested). Inside, only `lo`
exists: UDP and TCP to public, bridge and host addresses fail with "Network is
unreachable" (tested with socat), so WebRTC and QUIC cannot bypass the proxy. New worker
keys: `pids_limit`, `tmp_size`, `sandbox` (`userns`|`off`), `headless`.

**Lifecycle.** `Start` per key is serialised (`op` mutex); a running instance gets the new
rules only. Stop is graceful (`Browser.close` over DevTools, then `docker stop -t 5`,
then `docker rm -f`); a cookie set before a stop is there after the next start (tested),
a hard kill may lose the last writes Chromium had not flushed. A container that exits on
its own is a crash: `RtCrashed`, a restart after 1 s doubling to 30 s, `RtRestarted` with
the new endpoint; more than 5 crashes in 10 minutes leave state `error` (`RtFailed`). The
idle check runs every `min(idle/4, 30 s)`; `Touch` is the only activity it knows, so the
action, input and cast handlers must call `m.touch(in)`. At start the runtime removes
every container labelled with its own state directory (orphans of a previous run) and
leaves other workers' containers alone. `mado browser stop` writes
`control/<key>/stop-requested` first, so a running worker takes the exit for a stop
(`RtStopped`) instead of a crash. Events reach the worker through
`SetEventHandler(func(RuntimeEvent))` on the runtime (a type assertion; the `Runtime`
interface is unchanged); the worker turns them into `browser_status` and
`browser_event` (`stopped` with `{"reason":"idle"|"stopped"|"replaced"}`, `crashed`,
`blocked`).

**DevTools for the other tracks.** `Endpoint.Dial` opens the instance's DevTools socket (checked by descriptor);
every HTTP request over it must say `Host: localhost` (Chromium's DNS-rebinding guard
accepts only an IP or `localhost`); `Endpoint.WSPath` is `/devtools/browser/<id>` from
`/json/version`. In tests: `browsertest.StartBrowser(t, rules)` returns a running
instance (skipped without Docker or the image; `MADO_BROWSER_IMAGE` names the image),
then `cdp.Dial(ctx, ep.Dial, ep.WSPath)`; `browser.DialRawDevTools` and
`browser.ReadDevToolsVersion` are the runtime's own minimal client. For TCP consumers
`browser.StartDevToolsRelay(ctx, ep.Dial)` listens on `127.0.0.1:<random>`, accepts only
`GET` WebSocket upgrades to `/<32 hex digits>/devtools/{browser,page}/<id>` (constant-time
token check, at most 64 connections), strips `Origin` and forwards over the socket;
`URL(path)` is the `ws://` URL to hand out. It lives until its `ctx` ends or `Close`; the
runtime does not start one, the consumer that needs it starts it at attach and closes it
at detach. A request without the token gets 404, one that is not an upgrade 403 (tested).
A page cannot reach the container's own `127.0.0.1:9222`: loopback goes through the
proxy (`<-loopback>`), which refuses it (tested).

**Proxy.** Rules in order (`Rules.CheckName`, then `Rules.Check`): a host normalised as
a browser does (lower case, trailing dot, IDNA, the WHATWG IPv4 forms `2130706433`,
`0x7f.1`, `0177.0.0.1`, `127.1`, fullwidth digits; IPv6 in brackets; zone ids and userinfo
refused, `bad_host`); the port in `ports` (`port`); the hub's names and `deny_hosts`
(`hub`); the user's deny list (`denied_domain`); the allow list and the session's
allowlist when non-empty (`not_allowed`); then one lookup with the worker's resolver
(`dns` when it fails) and `private_address` when **any** answer (or the literal) is not
public. Not public: 0/8, 10/8, 100.64/10, 127/8, 169.254/16, 172.16/12, 192.0.0/24,
192.0.2/24, 192.31.196/24, 192.52.193/24, 192.88.99/24, 192.168/16, 192.175.48/24,
198.18/15, 198.51.100/24, 203.0.113/24, 224/4, 240/4; IPv6 outside 2000::/3 (so ::/8,
ULA, link-local, site-local, multicast, discard), 2001::/23, 2001:db8::/32,
2620:4f:8000::/48, 3fff::/20; IPv4-mapped, NAT64 (64:ff9b::/96) and 6to4 (2002::/16)
judged by the IPv4 address inside. `test_allow` lets an exact `address:port` through only
while `MADO_BROWSER_TEST=1` (checked on every request, outcome `test_allow`). The server
dials the vetted addresses in order and never the name; at most `max_conns` upstream
connections, `conns_per_host` per host and 4 × `max_conns` client connections; request
heads ≤ 64 KiB read within 30 s; tunnels idle for `idle_timeout` closed; CONNECT and
absolute-form `http://` with GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS (others
`method`); hop-by-hop headers and `Proxy-Authorization` stripped both ways; one upstream
connection per plain request. Refusals answer 403 (`X-Mado-Refused: <reason>`, a one-line
text body Chromium shows for plain http; CONNECT shows `ERR_TUNNEL_CONNECTION_FAILED`),
502 for `dns` and `dial_failed`, 503 for `limit`. Log line:
`{"time","host","port","addr","outcome","bytes"}` with outcome `ok`, `test_allow` or a
reason; a tunnel appears in memory (`Recent`) when it opens and in the file when it
closes, with its bytes; 1000 entries in memory, the file rotated at 10 MB into `.1`.
`Destinations` of a stopped instance reads its file. Refusals but `dns` and
`dial_failed` raise `RtBlocked`.

**Worker and hub.** `browser_start` replaces an older attachment (the old browser session
gets `stopped`/`replaced`), passes the policy and the hub's host name to the runtime and
answers `ok` even while `attach` is the cdp-view stub; a `browser_stop` naming a session
that is no longer attached is ignored unless it clears the profile. The hub pushes
changed domain lists to a live instance by sending `browser_start` again for the attached
session (`settingsPolicy`: `[browser] deny`, the owner's lists, the chat's allowlist);
`GET /api/browser` adds `profile_mb` and `error`; `/destinations` without a worker
answers 200 with `"offline": true`; stop and clear-profile end the live browser session.

**Measured** (this host, 16 cores, the image in the page cache): start to DevTools
answering 0.28–0.33 s with an empty profile and 0.29 s with an existing one; memory
226–252 MiB idle with one tab, 308–331 MiB with five more tabs (example.com and the
test site). The integration test (`TestRuntimeDockerIntegration`, about 15 s) covers the
above with real containers.

**Open.** Rootless Docker (`--user 0:0`) is untested here. `Touch` from the action,
input and cast paths belongs to their tracks. agent-browser's real need for the relay is
the actions track's to confirm.

**Hardening (2026-12-01).** After an adversarial review; each item has a test that
showed the problem first, with real containers where the container is involved
(`container_traps_integration_test.go`, `docker exec` standing in for a compromised
browser process).

* *Container-writable trees.* `Keeper` reaches `downloads/<key>` only through an
  `os.Root` (no path leaves it, absolute links refused), restores a session directory the
  container replaced (removing the link, never its target), opens a finished file
  `O_NONBLOCK` (a planted FIFO cannot block) and accepts it only if the descriptor is a
  regular file with one link within `download_max_mb`; it copies it into
  `quarantine/<key>/<bsid>/<guid>` (the container never sees it) while hashing and
  sniffing the copied bytes, removes the browser's copy and keeps the sidecar there.
  `Open` re-checks size and SHA-256 on the descriptor it returns. Per browser session at
  most 100 downloads and `downloads_total_mb` kept. Before, a planted symlink to a host
  file was served to the hub (measured: the test read the host secret through it), a
  planted sidecar was trusted, a FIFO hung the worker. The profile is only measured
  (`TreeUsage`: no link followed, disk blocks, ≤ 200 000 entries, ≤ 5 s); uploads are
  read-only in the container.
* *Run directory.* The stop marker moved to `control/<key>`. The DevTools socket has a
  new 128-bit name per start (`MADO_CDP_SOCK`, entrypoint API 2) and is dialed by
  descriptor (`O_PATH|O_NOFOLLOW`, checked to be a socket of the expected uid, connected
  through `/proc/self/fd`); `proxy.sock` is bound in `control/<key>` and renamed into the
  run directory, replacing whatever the container planted.
* *Identity.* Random per-user keys (§36.3); the dedicated role and its residual risk
  (§36.2). Running the container as another uid was tried here (uid 10001 with the
  worker's group added, a setgid run directory): it works for the sockets (mode 0660),
  but Chromium makes its profile directories 0700 and files 0600, so the worker could
  neither measure nor clear the profile nor read a download without a helper container,
  and the worker still has to reach the DevTools socket, so any process of its uid can
  too. It is therefore not the default; the dedicated role is the boundary.
* *Hub names.* The policy carries `hub_hosts` (§36.5), refused by name and by address.
* *Disk.* `profile_max_mb` (4096) and `downloads_total_mb` (500): the runtime measures
  running instances every minute, stops one over a cap (event `quota`, reason in the
  status, `stopped {reason: "quota"}` to the hub) and refuses to start it until the
  profile is cleared. The container's log is capped (local driver, 2 × 1 MiB; the worker
  keeps at most 64 KiB of it) and `DiskCacheSize` caps the HTTP cache. Chromium has no
  setting that bounds site storage (its quota follows the host's free space); the cap is
  the worker's.
* *Event streams.* Proxy refusals are coalesced per (host, reason) per 10 s window (at
  most 20 events, one summary beyond); each refusal beyond 10/s waits 2 s; new
  connections and requests are rate-limited (`conn_rate`, `request_rate`). Page events
  pass a token bucket per kind (`browser_bounds.go`): navigation, loading and tab lists
  keep their newest dropped event, dialogs (30/min), tab opened/closed, downloads,
  blocked, crashes and choosers are counted into `blocked {reason: "rate", kind, count}`;
  a pending dialog always passes. At most 20 open pages; a new one beyond is closed. The
  hub's action log still keeps every event it gets; it needs its own retention cap.
* *Connections for real pages.* A survey of public sites found heavy pages refused
  dozens to 144 times at 64 connections and the next navigation failing on tunnels kept
  idle for 5 minutes. Now only active slots count toward `max_conns` (256): a plain
  request in flight or a tunnel with traffic in the last 10 s; Chromium's update hosts
  never count; `conns_per_host` is 12; at a limit the longest-idle tunnel is closed to
  make room; the pinned tab's host (from the worker's navigation events) and the
  session's allowed sites may go a quarter beyond the cap; all slots stay under 4 ×
  `max_conns`; idle tunnels close after 1 minute. A capacity refusal keeps outcome
  `limit` (503, body "busy, try again"). Measured: 500 idle and 200 active tunnels cost
  the proxy 1400 descriptors and about 27 MiB; asahi.com then yahoo.co.jp in one instance
  load with 311 hosts, 692 connections and no capacity refusal. The pids limit went from
  512 to 4096: the bridge forks a socat per connection, and a heavy page had crashed the
  browser (`pthread_create: Resource temporarily unavailable`).
* *Proxy framing.* A close-delimited response now closes the client connection (it hung
  until the idle timeout); the proxy answers `Expect: 100-continue` itself and drops
  interim 1xx answers.
* *Frame header.* The URL in the media header is capped by its JSON-encoded size at a
  rune, invalid UTF-8 dropped; `EncodeMedia` drops an oversized URL rather than the
  frame (a URL full of `&` used to drop every frame).
* *Seccomp.* Measured in the container before: user, PID, UTS, IPC, cgroup and time
  namespaces (mount stopped only by AppArmor), and in a user+net namespace netfilter
  netlink, `AF_PACKET` and raw IP sockets, all allowed. Now `unshare` and `clone` refuse
  `CLONE_NEWNS`, `NEWCGROUP`, `NEWUTS`, `NEWIPC` (and `NEWTIME`); netlink is limited to
  route and uevent, `AF_PACKET` is gone, `AF_INET`/`AF_INET6` only stream and datagram.
  `chrome://sandbox` still reports "adequately sandboxed". Stronger containment
  available on this host: none tested (runc only; rootless Docker lacks `newuidmap`;
  no gVisor or Kata). Recommendation: a dedicated VM, rootless Docker there (a container
  escape then lands as an unprivileged user), this profile and AppArmor `docker-default`.
* *DevTools transport.* This Chromium speaks CDP over `--remote-debugging-pipe`
  (verified: `Browser.getVersion` over fds 3 and 4, no TCP listener). It is not used yet:
  the pipe is one NUL-framed stream for the container's life, while the worker opens
  several WebSocket connections over its dialer (start, attach, close, check); switching
  needs a second transport in `cdp` and one connection per instance. Meanwhile the port
  is reachable only by the GPU and network processes (measured: renderers have their own
  network namespace and an empty root).
* *Sandbox off.* Needs `sandbox_off_risk_accepted = true`; the worker logs a warning and
  the status carries a warning text the settings page shows.
* *`mado browser check`* validates the section and reports the dedicated role, the uid,
  confined file access, the DevTools transport, the disk caps and, inside the check
  instance, the seccomp namespace rules.

### 36.20 cdp-view notes (2026-12-01)

Built: the CDP client, `Screencast`, `InputSink`, `Downloads`, the worker's attach,
cast, input and download handlers, and the hub's live socket and download attachment.

**CDP client** (`internal/browser/cdp`). `Dial(ctx, dial, wsPath)` (an empty path is read
from `/json/version` over the same dialer; URLs use `localhost`, which Chromium's Host
check accepts) and `DialOptions` returning `*Client`. Options and defaults: handshake
10 s, `CallTimeout` 30 s for a call whose context has no deadline, `ReadLimit` 64 MiB (a
full-page screenshot in base64 is the largest answer; a 1280×800 q60 frame is 10–20 KiB),
`WriteLimit` 8 MiB (refused before writing; the connection stays up), `QueueDepth` 256.
Calls are concurrent; a call's own deadline never reaches the socket (a cancelled write
closes a coder/websocket connection). `Subscribe` runs `fn` on a goroutine of the
subscription with a bounded queue; a full queue drops and counts (`Client.Dropped`, and
per subscription with `SubscribeQueue(method, depth, *atomic.Int64, fn)`), so the reader
never waits. `Attach` is flatten mode and idempotent per target: sessions from
`Target.attachedToTarget` (auto-attach) are kept and forgotten on detach, so every part
gets its session with `conn.Attach(ctx, tab.ID)` (`browser.Tab` carries only the target
id). `Close` is a normal closure; pending calls fail with `ErrClosed`; reconnecting is the
caller's. Typed wrappers: `Discover` (`setDiscoverTargets`, and `setAutoAttach` with
`flatten` for pages), `CreateTarget`, `ActivateTarget`, `CloseTarget`, `Navigate`,
`Evaluate`, `LayoutMetrics`, `BrowserPath`.

**Screencast** (`browser.Cast`, `NewCast`). `Page.startScreencast` JPEG with the asked
quality and size, `everyNthFrame` 1. `onFrame` blocks until the media sender wrote or
replaced the frame (`media.Sender.Offer`'s callback); the ack follows, so Chromium paces
itself to the link. Adaptation: the time `onFrame` takes is smoothed (EWMA 0.3); above
150 ms the cast steps down at most once a second, below 40 ms for 4 s it steps up; the
ladder (share of quality × share of size) is 1×1, 0.75×1, 0.6×0.75, 0.5×0.5, 0.4×0.5,
quality never under 20; a step restarts the screencast. A page that paints nothing for
2 s gets a keep-alive: a frame message with an empty payload and the last `seq`. The cast
follows the tab (`SetTab`); `Refresh` resends the newest frame (a new viewer of a still
page). Header fields beyond §36.6: `dpr` (the page's devicePixelRatio) and `u` (the tab's
full URL, at most 512 bytes after JSON escaping, cut at a rune). `SetMask(MaskBlank)` is the hook for the person's frames (a
grey 16×16 JPEG with the same `dw`/`dh`); the design keeps it off during a fill.
`browser.ModelCapture` (`Mask(reason) release`, `Masked()`) guards the captures that reach
the model; the worker exposes the instance's as `m.viewCapture(in)`.

**What the model gets while paused.** No screencast ever reaches the model (media goes
only to the hub's fan-out). While paused every browser tool but `browser_handoff` answers
`paused` (§36.9); while a credential is filled the vault-fill track masks `ModelCapture`,
and the actions track refuses `browser_look` screenshot and the approval crop while it is
masked, also for an approved action. The model can learn that the browser is paused or
busy, and the host, path and title the hub already holds; it gets no picture, snapshot or
page text.

**Input** (`browser.Input`, `NewInput(conn, tab, InputOptions{Control, Rate, Burst})`).
Pointer → `Input.dispatchMouseEvent` (move, down, up; button, buttons, click count 1–3,
modifiers); wheel → `mouseWheel` at the point; key → `Input.dispatchKeyEvent` from the
table below (`keyDown` with text, `rawKeyDown` without, `keyUp`; type `press` is down then
up); text → `Input.insertText` (≤ `MaxInputText` bytes; committed IME and phone keyboard
text). Keys: Enter (types `\r`), Tab, Backspace, Delete, Escape, the four arrows, Home,
End, PageUp, PageDown, Insert, Space, Shift, Control, Alt, Meta, F1–F12, and one letter or
digit; with Ctrl, Alt or Meta a letter types nothing, so Ctrl+A/C/V/X/Z reach the page as
shortcuts (verified: select-all, and copy and paste between two fields of the page).
Coordinates must be finite and inside the layout viewport (`Page.getLayoutMetrics`, cached
1 s), else `bad_coordinates`. Rate: 200 events/s, burst 400; a move over the rate is
dropped quietly, anything else refused (`rate`). The sink refuses everything unless
`Control()` is `human` (the worker passes the effective state: busy means paused).
Refusal reasons are fixed: `agent`, `paused`, `rate`, `bad_coordinates`, `bad_event`.

**Touch decision.** Touch is mapped to the mouse, not to `Input.dispatchTouchEvent`: the
browser is a desktop Chromium without touch emulation (pages see `pointer: fine` and
expect mouse events), and switching emulation per viewer would change the page's layout
under the model. One finger: a tap clicks where it started (two taps within 350 ms and
20 px double-click); a drag past 10 px becomes wheel scrolling under the finger (a finger
moving up scrolls down); other fingers are ignored (no pinch zoom of the page).

**Ordering.** The worker handles every hub frame on its own goroutine, so `browser_input`
and `browser_cast` carry `seq` (per browser session, from the hub). Input frames are
applied in order; a missing one is waited for 50 ms, then skipped; a jump over 1000 is a
new hub counter. A cast frame older than the newest applied is ignored.

**Page events → `browser_event`** (`tab_id` is the target id): `navigated` (the pinned
tab's top frame; `host`, `secure` = https, `title`, `detail {"path"}` without query or
fragment; again when the title changes); `loading` (a new kind, `detail
{"loading":bool}`); `tab_opened` (`host`, `title`), `tab_closed` (closing the pinned tab
pins the newest other page or a new blank one); `crashed` (`Target.targetCrashed` or
`Inspector.targetCrashed`, `detail {"status"}`; `{"reason":"devtools_closed"}` when the
DevTools connection ends); `dialog` (below); `file_chooser` (`detail {multiple, accept,
host}`); `download` (`detail` is a `browser.Download`); `blocked` with `detail
{"reason":"permission","permission"}` or `{"reason":"certificate","error"}`. **URLs:** the
full URL travels only in the media header `u`, which only the person's panel receives;
every frame field carries host and path at most.

**Defaults.** JavaScript dialogs: with control `human` a dialog (other than
`beforeunload`) stays open and is reported with `action: "pending"`; the panel answers
with `{"t":"dialog"}`; if control leaves `human` first, the default applies. The default:
`alert` accepted (its only button), `confirm` and `prompt` dismissed (never
auto-accepted), `beforeunload` dismissed (the page stays). Each dialog is reported
(`detail {id, type, message ≤ 500 runes, host, action, at}`; the message is page text) and
kept: `m.viewDialogsSince(in, t)` gives the actions track the dialogs an action caused,
to put into its result wrapped as untrusted. Permissions: `Browser.setPermission denied`
for geolocation, notifications, camera, microphone and clipboard-read for every origin; a
script added to every document reports calls of those APIs through a binding it then
deletes from the page (`blocked` once per tab and permission per 5 s; a page can forge a
report, never a grant). HTTP auth: `Fetch.enable` with `handleAuthRequests` for documents
only; the challenge is cancelled and reported as `dialog` with type `http_auth` and the
realm; nothing is ever filled (a subresource's auth prompt is not intercepted).
Certificate errors: never bypassed (no `setIgnoreCertificateErrors`); a document that
fails with `net::ERR_CERT_*` or `net::ERR_SSL_*` is reported.

**Downloads** (`browser.Keeper`, `NewKeeper(conn, DownloadOptions{Dir, BrowserDir,
UploadsDir, MaxBytes, OnEvent, OnChooser})`). `Start(ctx, bsid, tab)` creates
`<downloads>/<bsid>` (0700) and points `Browser.setDownloadBehavior allowAndName` at
`/downloads/<bsid>`: files are saved under Chromium's GUID, so a page never names a file
on the worker's disk; the suggested name is sanitised (base name, no control or bidi
override characters, no leading dot, ≤ 200 bytes) and kept with the state in
`<guid>.json` beside it, so a restarted worker lists it. Over `MaxBytes`
(`download_max_mb`) by announced or received size: `Browser.cancelDownload`, the file
removed, state `refused`, reason `too_large`. A finished file is measured, hashed and
sniffed (`http.DetectContentType`; Office files by name); `executable` is set by name
(`.exe`, `.msi`, scripts, packages, …) or header (PE, ELF, Mach-O, `#!`). Nothing is
opened or run. Events at the start, at the end and at most once a second in between.
`browser_query downloads` → `{"downloads":[Download]}`; `download {"id"}` → the bytes as
blob chunks, then `{"download":Download}`. The file chooser is intercepted
(`Page.setInterceptFileChooserDialog`; nothing opens natively); `SetFiles` takes paths
under `/uploads/` only, one for a single chooser. Hub (`browserFetchDownload`): the chunks
are checked (order, `last`, the chat's `max_file_mb`, the worker's SHA-256), the name is
cleaned, the type is `files.Classify`'s; an executable or a type the chat cannot read is
refused and stays in quarantine. The file becomes a chat file with origin `browser`; the
`browser_downloads` row is upserted and marked attached.

**The live socket for the SPA** (`GET /api/browser/sessions/{bsid}/live`; cookie,
same-origin `Origin`; 401, 403 or 404 at the upgrade; another user's browser session is
404, so only its owner watches or types).

Server → client, binary (the worker's message unchanged):

```
byte 0       1 (a screencast frame; the only kind a viewer gets)
bytes 1–2    n, the header's length, big endian
bytes 3..    the header, n bytes of JSON:
             {"b":bsid,"seq":int,"w":jpegPx,"h":jpegPx,"dw":cssW,"dh":cssH,"ot":cssTop,
              "ps":pageScale,"sx":scrollX,"sy":scrollY,"ts":unixMs,"dpr":float,"u":url}
rest         the JPEG; empty = keep-alive (nothing to draw; the cast is alive)
```

The JPEG shows the viewport, `dw`×`dh` CSS pixels below `ot`, scaled to `w`×`h`; a
pointer at (px, py) of a canvas drawn cw×ch maps to `x = px/cw·dw`, `y = ot + py/ch·dh`
(`ot` is 0 on a desktop page; superseded by the mapping of §36.25). `seq` rises within one cast and may restart when the cast
restarts. No binary message for 5 s while watching means stalled.

Server → client, text: `{"t":"state","session":BS}` (first, then on every change);
`{"t":"hello","heartbeat_ms":30000,"max_events":64,"max_text":4096}` (second);
`{"t":"input_refused","reason":"agent"|"paused"|"rate"|"bad_request"|"ended"}` (at most
once a second per viewer: "take control" for agent, "paused" for paused);
`{"t":"pong","ts":n}`; `{"t":"event","event":BrowserEvent}`, `{"t":"log","entry":A}`,
`{"t":"handoff","handoff":H}` (published by the safety-tools track's event handler; the
event's JSON as in §36.6, kinds and details as above).

Client → server, text: `{"t":"hello","w":cssW,"h":cssH,"dpr":r}` after opening and on a
resize (the hub asks for the largest viewer's `w·dpr`×`h·dpr`, capped at `[browser]
max_width` and its 16:10 height; a viewer that sent nothing counts as the cap);
`{"t":"view","max_width","max_height"}` (pixels); `{"t":"input","events":[InputEvent]}`
(≤ 64 events, ≤ 60 messages/s per viewer with a burst of 120: batch moves per animation
frame); `{"t":"dialog","accept":bool,"text"?}`; `{"t":"tab","id":tabId}`;
`{"t":"ping","ts":n}`. `InputEvent`: `pointer` (`type` down, up or move, `x`, `y`,
`button` left, middle or right, `buttons` 1 left, 2 right, 4 middle, `click_count`,
`modifiers` 1 Alt, 2 Ctrl, 4 Meta, 8 Shift), `wheel` (`x`, `y`, `dx`, `dy` in CSS pixels,
positive scrolls down or right), `touch` (`type` start, move, end or cancel,
`points[{x,y,id}]`; the first finger counts), `key` (`type` down, up or press, `key` from
the table, `modifiers`), `text` (`text`, ≤ 4096 bytes of UTF-8: split longer pastes at
rune boundaries). Input is relayed only while the stored effective control is `human`;
the worker and the sink check again.

Heartbeat and resume: the server pings every 30 s and drops a viewer that does not
answer; the client reconnects with backoff (1, 2, 4 … 15 s). After a reconnect it gets
`state`, `hello` and, because every new viewer makes the hub send `browser_cast on`
again, the newest frame at once. Events are not replayed: refetch the action log. The
screencast runs while at least one viewer is connected; the hub renews `browser_cast on`
every 30 s, the worker stops a cast not renewed for 75 s (a hub that vanished), and `off`
follows the last viewer.

**Measured** (the development Chromium 156 in a container, headful on Xvfb, 2 CPUs; its
1280×800 window gives a 1279×656 CSS viewport; JPEG q60, max 1280×800; 5 s each, two runs):

| page | frames/s | KiB/s | KiB/frame | browser CPU (one core) | worker CPU |
|---|---|---|---|---|---|
| still (`/button`) | 0 (a keep-alive every 2 s) | 0 | — | 1 % | 0 % |
| scrolling (wheel every 50 ms) | 19 | 185 | 10 | 19–22 % | 0.8–1.0 % |
| animation (full-viewport spin) | 60 | 1083 | 18 | 42–48 % | 1.6–1.8 % |

Browser CPU is the container's cgroup (Chromium and Xvfb); worker CPU is the test
process (CDP decoding, JPEG header parse, the cast). A consumer taking 300 ms per frame
brings the cast to level 3 (q30, 640 px) within seconds; with the consumer fast again it
is back at level 0 in 6.4 s (test thresholds: down after 0.5 s, up after 2 s). Input to
the first changed frame (a click that recolours the page, through live socket → hub →
worker stand-in → Chromium → screencast → sender → hub → socket, on loopback, 50 clicks):
median 6.3 ms, p95 7.0–7.4 ms, max 9–13 ms.

**Hooks for the other tracks.** runtime: `start` sets `in.bsid` and calls
`m.attach(ctx, in, ep)` without holding `in.mu`; `stop` and the idle stop call
`m.detach(in)` first; `ep.DownloadsDir` is the host side of `/downloads`. actions: after
`browser_open` tab switch call `m.pinTab(ctx, in, id)` (cast, input and chooser follow and
`in.tab` changes; the snapshotter and actor built by attach keep their first tab unless
they read `in.tab`); add `m.viewDialogsSince(in, start)` to an action's result; refuse
captures while `m.viewCapture(in).Masked()`. vault-fill: hold
`m.viewCapture(in).Mask("credential")` during a fill. safety-tools: publish events to
viewers as `{"t":"event","event":…}`.

**Shared files, additive:** `proto.MediaHeader` `dpr` and `u`; `BrowserCast.Seq`,
`BrowserInput.Seq`; `EvLoading`; `InDialog`, `InTab`; `browserInstance.view`;
`browserHub.live`; `browsertest.CDP.Recorded` and `AddTarget`.

**Discrepancies with §36.** §36.6's header had no devicePixelRatio or URL, and the frames
no order (both added). Downloads land in a directory per browser session inside
`downloads/<key>` (§36.3 names only the per-user mount). §36.8 rule 5 attaches any
download; the hub refuses executables and types the chat cannot read, because chat
expansion sends any unknown stored type to the model as text: a person-only download
needs a route that serves the quarantined file without making it a chat file. `Chooser`
answers `nil, nil` when nothing is pending. The `Screencast` signature is kept; its
`onFrame` blocks until the sender took the frame. The window size of §36.3 does not give a
1280×800 page (the browser's own UI takes about 144 px); the runtime track may prefer
`--app` or a larger window.

**Tests.** Unit tests over the fake CDP and a fake DevTools server (`cdp_cdpview_test.go`,
`cdpview_test.go`, `browser_cdpview_test.go`, `m33_cdpview_test.go`); integration tests
over a real Chromium (`cdpview_integration_test.go`, `browser_cdpview_integration_test.go`,
`m33_cdpview_integration_test.go`) through `internal/browser/cdp/cdptest`, a
development-only stand-in for the runtime's container (`mado-muse-cdp-chromium:dev`, built
on first use from Debian with `chromium` and Xvfb; host networking so the loopback test
sites are reachable, DevTools on 127.0.0.1 only; containers `mado-muse-cdp-*`, removed
after each test), with its own pages: the four kinds of text field (a plain input, a
textarea, a contenteditable element and a React-style controlled input whose value
follows state set only by `input` events), dialogs, permissions, HTTP auth, a long page
and an animation. They skip without Docker; `cdptest.Start` gives way to the real
`Runtime` at integration.

### 36.21 Actions track notes (2026-12-01)

**What shipped.** The AX-tree provider (`internal/browser/axtree`) is the `Snapshotter`
and the `Actor`; `NewSnapshotter` and `NewActor` return one shared provider per connection
and tab id, attached lazily. agent-browser is pinned, installable and runnable
(`internal/browser/agentbrowser`) but used by neither. Measured against 0.45.0 and
Chromium 156 (`TestAgentBrowserAgainstChromiumActions` keeps the first and fourth checks):

* its refs carry `{role, name}` only, and no command maps a ref to a backend node, frame or
  document, so a `Target` would have to be found again by role and name;
* its help says a ref whose element was replaced acts on "the one element with the same role
  and name": an approval could land on another node than the one the owner saw (§36.8
  wants the same backend node or `navigated`);
* every session daemon listens on a loopback live-stream port (setting the port to 0 still
  picks one), reachable by any local user;
* a stuck `eval` wedged the tab: the next command took 46 s and answered `page_wedged`;
  only CDP `Runtime.terminateExecution` frees it;
* it needs a TCP endpoint (the relay of §36.4) and a process per command, and `fill`,
  `type` and `get` have no `--` boundary.

The provider needs one CDP connection, so the relay of §36.4 is not needed for actions.

**Versions.** agent-browser 0.45.0; the SHA-256 of each release asset is in
`agentbrowser/version.go` (the release API's digests, checked on download). The worker
never downloads by itself: `agentbrowser.Install` (for `mado browser install`) downloads
into a 0700 directory, verifies and renames; `Locate` accepts a configured path only when
it verifies. The `Runner` gives each user a private home and socket directory and a clean
environment (no version check, no auto-dialog), puts page-controlled operands after `--`
(refused when they start with `-` on commands without the boundary), kills the CLI's
process group and the session daemon at the deadline, and never returns stderr or the
tool's error text. Development browser: Debian stable's `chromium` 156.0.8078.114 in the
stand-in image `axtest.Image` (Dockerfile in `axtest`), DevTools on host loopback only.

**Snapshot format** (`/shop/checkout`, full; the worker's default is interactive only,
which drops `form` and `text:` lines):

```
- heading "Checkout" [level=1]
- form
  - textbox "Address" [ref=e32]
  - text: Order total ¥3,980
  - button "Place order" [ref=e33]
```

`/ja/form` interactive: `- combobox "人数" [ref=e55] {expanded=false} value="1名"
options=["1名" "2名" "3名"]`. A line is `role "name" [ref=eN] {states} value="…"`, links
add `-> /path` (same host) or `-> host/path`, never a query; frames are
`iframe "title" [frame=host, cross-origin]` with their elements indented below; secret
fields show `{secret=password|card|card_meta|otp}` and never a value. Refs are `e` plus a
counter per tab; an element keeps its ref across snapshots while its document (loader id)
lives; a replaced document's refs answer `stale_ref`. Options: `scope` (a ref or a CSS
selector of the top frame), the 20 000-character cap with `TruncatedMarker`. Roles are
ARIA names, Chromium's internal ones in lower case (`date`). Open and closed shadow roots
are flattened by the AX tree (verified).

**`Target` resolution.** The ref's frame must still have the loader id of the snapshot;
`DOM.resolveNode` puts the element into an isolated world (pristine prototypes) of its
frame, and one `Runtime.callFunctionOn` reads tag, type, `autocomplete`, name and id
attributes, label, disabled (with `aria-disabled` and disabled fieldsets), the value (never
of a secret field), the form (action host and path, up to 40 fields with type,
`autocomplete`, name and secret kind), the nearby text (the closest ancestor with more text,
at most 500 runes, cards redacted), an enclosing link's host and path, and the box.
`Accessibility.getPartialAXTree` gives the current role and name; the frame tree the
origin; boxes of child frames are offset by the owner iframe's content box. Fingerprint:
SHA-256 over frame, backend node, role, name and the frame URL without the fragment.
Fields added to `Target` (additively, for the classifier): `Secret`, `Prices` (`¥3,980`,
`8,800円`, `$ 12.50`, `10 USD`), `FormPassword`, `FormCard`, `FormFields[].Secret`,
`TopFrame`, `FrameID`, `DocumentID`, `LinkHost`, `LinkPath`, `Label`, `NameAttr`,
`IDAttr`, `Disabled`, `Visible`, `Box`. `PageContext` comes from the provider through
`browser.PageContexter` (URL, host, title, lang, loader id; `CredentialFill` is the
filler's to set).

**Redaction as implemented.** Secret kinds: `password` (type password, `*-password`),
`card` (`cc-number`, `cc-csc`, name, id or label matching card number or security code in
English and Japanese), `card_meta` (`cc-exp*`), `otp` (`one-time-code`). Their values never
appear in a snapshot, a `Target` or `browser_look` text; digit runs of 13 to 19 digits passing
Luhn become `[card number hidden]` everywhere (names, values, text); the current values of
secret fields are also scrubbed from snapshot, read and appeared text, so a page that
echoes a typed password cannot leak it. Hidden inputs are not in the AX tree. `Fill`,
`Type` and `Press` of a printable key into `password` and `card` fields answer
`secret_field`.

**Actions.** Before any action on a ref: resolve, scroll into view, hit-test the centre in
the element's own document; covered answers `bad_request` with the cover described in
`data.text` (page text). Click is real mouse events; fill selects the content and inserts
the text, pickers (date, time, range, colour) go through the native value setter, both fire
`input` and `change`; type sends key events for ASCII and commits other runs at once (IME
style), newline as Enter; select picks native options by value or label and ARIA options
by clicking the combobox and the option by name. After an action the provider watches
250 ms for a navigation of the main frame, waits for its load (15 s), and reports
`navigated`, `new_tabs`, `dialogs`, `downloads` and new interactive elements (snapshot
lines with refs, in `data.text`). Every CDP call has a deadline (10 s); on expiry the page's
script is terminated and the action answers `timeout` (a `while(true)` click handler:
`timeout` after the test's 2 s bound, the tab answers again). Tabs get short ids (`t1`);
switch, close and new move the pinned tab and call `Options.OnSwitch`.
`Emulation.setFocusEmulationEnabled` is on: without it a page that opened a popup is
backgrounded and every input event waits 5 s.

**Worker.** `browser_actions.go` decodes and bounds each tool's input, resolves the ref,
calls the gate with the resolved `Target` and `PageContext`, then runs the action with
`browser.GateCleared(ctx)`; mutating `Actor` methods refuse a context without it.
`WaitSpec` also has `gone` and `url` (not offered to the model since the tools were merged); the snapshot defaults to interactive.
Data per action: `ActionResult` (page host, path, title and the effects; `text` raw, for
the hub to wrap), `{"tabs":[…]}`, downloads from `Downloads`; screenshots in `image`.
Tests inject a permissive gate through `actionGate`.

**Measured** (development Chromium, loopback test sites; tokens ≈ ASCII bytes/4 + one per
other rune). All pages stay far below the budget of a few kilobytes; real sites are not
measured here.

| page | refs | interactive bytes | ~tokens | full bytes | ~tokens |
|---|---|---|---|---|---|
| `/` (index) | 18 | 796 | 199 | 2463 | 620 |
| `/login` | 2 | 97 | 24 | 108 | 27 |
| `/login/password` | 2 | 135 | 33 | 186 | 46 |
| `/account/settings` | 3 | 146 | 36 | 166 | 41 |
| `/shop/checkout` | 2 | 94 | 23 | 135 | 34 |
| `/shop/checkout?lang=ja` | 2 | 125 | 36 | 173 | 50 |
| `/pay` | 5 | 245 | 61 | 262 | 66 |
| `/frame/cross` | 2 | 206 | 51 | 219 | 54 |
| `/ja/form` | 6 | 320 | 88 | 376 | 104 |

| action | median | note |
|---|---|---|
| snapshot (interactive / full) | 2.4 ms / 1.1 ms | max 6 ms |
| resolve | 0.9 ms | |
| click, fill, type, select | 256–264 ms | the 250 ms navigation watch; a navigating click ends at its load |
| press (navigating) | 53 ms | |
| scroll | 415 ms | wheel, 150 ms for the page to move, the watch |
| read / screenshot / crop | 2.2 / 31 / 27 ms | PNG 12.7 KB, crop 2.7 KB |
| agent-browser `snapshot -i` | 3–7 ms | plus a process per command |

**Known limits.** Canvas-only interfaces have no AX tree (screenshot only). Read cannot
enter closed shadow roots and marks cross-origin frames without reading them; snapshot and
actions work in same-site and cross-site (out-of-process) frames, nested out-of-process
offsets are computed but untested. An element of a parent frame covering an iframe is not
detected. Text echoes are scrubbed only for values of three characters or more.

**For the other tracks; discrepancies with this section.**

1. The `Actor` signatures carry no approval marker; the gate's clearance is a context mark
   (`GateCleared`), and a missing one is `refused`.
2. The `Actor` answers `secret_field` for card fields too (§36.8 rule 3 gives the
   classifier `refused` for them; the classifier runs first, the `Actor` is a backstop).
3. A covered element has no result code in §36.6: `bad_request` with `data.text`.
4. `data.text` of every action holds page text (snapshot, read, new elements, cover): the
   hub wraps it with `WrapUntrusted`. Download names are reduced to `[A-Za-z0-9._-]`.
5. The tab switch does not move the screencast and input: the attach track should pass
   `OnSwitch` through `browser.ConfigureProvider(conn, tabID, opts)` and re-pin there.
   `NewSnapshotter` and `NewActor` must get the same connection and `Tab.ID` (the target).
6. Dialogs are §36.4's (attach); until attach handles them, set `HandleDialogs` through
   `ConfigureProvider`, else an alert blocks the tab's input.
7. `browser_files` upload carries only `file_id`; no frame stages the file's bytes on the worker,
   so after the chooser check the worker answers `not_implemented`.
8. The test site has no date field on `/ja/form`; the track's extra pages (date, ARIA
   combobox, covered element, hang, shadow roots, dialog, echoed card number) are served
   by `axtest.StartSites` under `/x/`, and the cross-site frame by a `localhost` origin,
   without changing the shared test site.

### 36.22 Safety-tools notes (2026-12-01)

Built: the classifier, the policy, `WrapUntrusted`, the worker's gate, the hub's tool
handlers, events, the chat routes and the exfiltration tripwire.

**Files.** `internal/browser/classifier.go` (rules, reason codes and their English and
Japanese texts, `ReasonText`), `safety_vocab.go` (every phrase, path segment and host
the rules use), `policy.go` (`NewPolicy`, `NavigationHost`, `NormalizeHost`,
`MatchDomain`, `ToolAllowed`), `untrusted.go`, `safety_gate.go` (`Gate`,
`ActionFingerprint`), `safety_tripwire.go`; `internal/worker/browser_gate.go`;
`internal/hub/browser_tools.go`, `browser_events.go`, `browser_api.go`. Outside the
track's files, additively: `Target.FormMethod` and `Target.Href` (`types.go`),
`BrowserPolicy.MaxActions` (`proto/browser.go`), `browsertest.SiteBrowser`
(`browsertest/site_safety.go`), one line in `browserSessionDeleted` (`hub/browser.go`)
that stops the chat's browser, and two assertions of `m33_test.go` that expected the
stubs. Tests: `classifier_safety_test.go` with `testdata/classifier_corpus.jsonl`,
`policy_safety_test.go`, `worker/browser_gate_safety_test.go`, `hub/m33_safety_test.go`.

**Classifier.** Inputs are the action, the resolved `Target` and the `PageContext`.
Text is NFKC-folded and lower-cased; an ASCII phrase matches as whole words, any other
as a substring. The label is the accessible name (else the value). *Page text* (nearby
text, the title) may only raise the class: it can add a price, a total, a commitment,
a cookie notice or a payment title, never lower a verdict; lowering takes the name and
DOM structure (role, tag, input type, the form's fields, method and action, the frame's
origin, the URL path). Order, first match wins:

1. Typing (`fill`, `type`): a password field (type, `current-password`,
   `new-password`) is `credential/password_field`; `one-time-code` or a code label
   `credential/otp_field`; `webauthn` `credential/passkey_field`; any `cc-*` token or a
   card label (number, CVC, expiry) `refused/card_field`. Typed text ending in a newline
   is Enter. Anything else typed is none.
2. Enter in a field of a form classifies as that form's submit button with no name;
   Enter in a `textarea` (or in a message field outside a form) is
   `irreversible/enter_in_editor`; Enter without a ref is refused by the hub's argument
   check, with `other/enter_without_ref` as the classifier's backstop. Space on a button
   is a click.
3. Click: a submit-like control of a form with card fields is `payment/card_form`;
   payment words in the name (after removing cart-navigation and account-settings
   phrases) `payment/payment_words`; any button on a payment provider's page or frame
   (Stripe, PayPal, Google Pay, Adyen, Klarna, 3-D Secure hosts, Japanese gateways)
   `payment/payment_provider`; booking or subscribing words with a price nearby or on a
   payment step `payment/price_near` or `payment/payment_page`. **Fail closed**: on a
   payment step (path segments `checkout`, `payment`, `pay`, `billing`,
   `order/confirm`, …, a payment title, a form posting to such a path) every button but
   closing ones, and links with an empty or ambiguous name ("Continue", "次へ", "確認"),
   are `payment/payment_page`; a button next to a price *and* a total word is
   `payment/price_near`. Cart navigation ("Add to cart", "Proceed to checkout",
   "購入手続きへ", "購入履歴") stops here as none. Booking words without a price are
   `irreversible/commit_words`. A filter chip by name ("Remove filter: Red") is none; a
   dialog's bare "Cancel"/"キャンセル" is none unless a booking, order or subscription is
   mentioned nearby or it submits a POST form (`irreversible/cancel_commitment`);
   irreversible words `irreversible/irreversible_words`; a link to a program or an
   archive, or a button naming one, `other/executable_download`/`archive_download`.
   Cookie notices (the name, the nearby text, or a consent platform's frame such as
   OneTrust, Cookiebot, Didomi, Usercentrics): reject or "necessary only" is none;
   accept all, OK and "Got it" are `other/consent_accept_all` (decided: accepting every
   cookie binds the owner to tracking; the model is expected to reject). Accepting terms
   is `other/consent_terms` (a bare OK outside a cookie notice is none); granting access
   `other/permission`; account-settings phrases `other/account_settings`, and on a
   settings page (path or title) any submit, save or toggle `other/account_settings`.
   Last, a form's submit: login forms (a password field, a username field posting to a
   login path, or any form after the broker filled this document), search, filter and
   pagination forms (every visible field a search field by type or name) and `get` forms
   are none; a `post` form, **or one whose method is unknown**, is
   `irreversible/post_form`.
4. `upload` is `other/upload`; `download` (attaching) of a program or archive is
   `other`; everything else (open, snapshot, read, scroll, back, tabs, wait, select,
   screenshot) is none here (navigation is the policy's).

The amount is the first price after a total word nearby, else the first in the name,
else the first nearby, as the page shows it.

**Corpus** (189 labelled examples, 61 Japanese, 23 marked adversarial): payment n=51
precision 1.000 recall 1.000; irreversible n=39 0.951/1.000; credential n=12 1/1;
refused (card fields) n=10 1/1; other n=27 1/1; none n=50 1.000/0.960. The two false
positives, both stricter than their label and kept on purpose: a bare "Delete" chip
whose only filter context is nearby text (page text cannot lower a class), and a
newsletter "Subscribe" without a price (commit words). The test fails if a payment,
credential or card example is missed, if any example comes out looser than its label,
or if the list of false positives changes; a second test adds hostile nearby text and
titles to every example and checks that no class drops.

**Fingerprint** (`ActionFingerprint`): `v1:<page>:<element>`, each part the first 10
bytes of a SHA-256 in hex. Page: browser session, tab id, the top frame's scheme, host
and path (not the query or the fragment), the document (loader) id. Element: action
kind, `Target.Fingerprint` (else frame origin, backend node, role, name and ref), the
link's target, the key, the file id, a SHA-256 of typed text, the URL. On an approved
re-send the gate recomputes it from the live resolution: another page part or
`NavigatedSince` answers `navigated`, another element part `stale_ref`, a used approval
id `refused`; an approval id runs at most once per worker process.

**Gate** (worker, every action, mutating or not): `human` answers `owner_has_control`;
`busy`, or `paused` without an approval, `paused` (an approved action runs while its own
approval paused the browser); the session's cap (`BrowserPolicy.MaxActions` from the
hub, else 400) `limit`; non-mutating actions run; typing into a secret field is
`secret_field` whatever the classifier says; a link leaving the session's lists is
`other/off_allowlist`; a classified action without an approval is `needs_approval` with
`pending` and the crop (at most 200 KiB) from `Actor.Crop`; with one, the fingerprint
check. One log line per action (tool, role and name, host, control, class, reason,
outcome, approval id; never typed text). `waitContext` gives `browser_act` wait a context
cancelled when control leaves `agent`.

**Refusal codes and texts.** `owner_has_control`: "The owner has control of the
browser, so nothing was done. End your turn; mado tells you when the owner hands it
back." `paused`: "The browser is paused (an approval or a sign-in is in progress), so
nothing was done. End your turn and wait for mado's note." (with a card pending:
"Another browser action is waiting for the owner's decision, so nothing was done. End
your turn now; mado tells you the outcome."). `secret_field`: passwords "Typing into
password fields is refused: sign in with site_login, or ask the owner to take over with
browser_handoff."; codes "One-time codes and passkeys are entered only by the owner:
ask the owner to take over with browser_handoff."; cards "Card numbers and security
codes are typed only by the owner: ask the owner to take over with browser_handoff."
`navigated` and `stale_ref`: "The page (the element) changed since the owner approved
this action, so it was not performed." `refused` for a used approval: "This approval was
already used; the action needs a new approval." `limit`: "Refused: this turn used its N
browser actions. End your turn and tell the user where you got to." or "Refused: this
chat used its N browser actions. Tell the user." Navigation: `scheme` (only http and
https), `credentials` (a user name or password in the URL), `hub` (mado itself),
`denied_domain` (the user denied the site), `not_allowed` (not on an allow list),
`bad_url`. `no_chooser`, `timeout`, `offline`, `not_running` (marks the session stopped;
the next call starts it), `not_configured` and `not_implemented` have one fixed sentence
each in `browserCodeText`.

**Approval card** (`browserPendingResult`): title `Pay <amount> on <host>` for a payment
with an amount, else `<label> on <host>`. `Detail.Fields` in this order: `Action`
(`click "Place order"`, `type into "…"`, `upload "…"`), `Site` (host), `Page` (title,
when known), `Why` (English), `理由` (Japanese: the hub does not know the UI's language,
so the SPA shows the one it wants), `Amount` (when found), `Browser on` (machine).
`Detail.Image` is the crop's chat file (JPEG; absent when the quota is full or the
worker sent none). Risk = class; `irreversible` and `other` offer `session` and `timed`
with `GrantKey` `browser:<host>:<class>`, except uploads and download attachments,
which are once. TTL 10 min, timeout 90 s, `ReplaceKey` `browser:<browser session>`.
Continuation `{browser_session_id, action, args, fingerprint, host, class, reason,
label, hub_only?, download?}`. Outcome notes: "Performed: click "Place order" on
<host>, once. The page is now {…}." or "Not performed: the page changed between the
request and the approval. Look at the page again with browser_look and ask again if it is still
needed." (also: the session ended, the machine is offline, the owner has control). A
card rejected by taking control or by a stop gets a quiet note, no turn.

**State machine as built.** The hub sets `paused` when it returns a card (not under a
matching grant, which runs at once) and `agent` again after the handler or the closing
(approve, reject, expire), unless the owner took control meanwhile. `POST …/control
{"control":"human"}` rejects the pending browser card (reason "the owner took control
of the browser", quiet), sets `human` and logs a `takeover`/`start` row (actor human).
`{"control":"agent","note"}` is refused (409) while a card waits or a sign-in fills; it
closes an open handoff as returned with the note, sets `agent`, logs `takeover`/`end`,
and with a handoff or a note delivers "The owner handed the browser back: <note>" (plus
the handoff's reason and "take a new snapshot") with a turn, note kind `browser`.
`browser_handoff` opens the handoff, rejects a pending card, sets `human` and ends the
turn by its text. `busy` from `browser_event` or the vault-fill hook
`browserCredentialBusy(owner, busy)` makes the effective state paused. Opening the
browser in another chat ends the old browser session: its card is rejected quietly, its
handoff cancelled, its viewers told. Deleting a chat sends `browser_stop` without
waiting; `POST …/stop` waits for the answer. A worker's `browser_status` that no longer
lists a live session marks it stopped, and the next tool call sends `browser_start` with
the same id, so the worker's idle stop needs nothing from the hub.

**Limits.** Per turn: the hub counts the actions sent since the newest event of the chat
that is a person's message or a note (`"type":"user"` without `tool_result`), exact for
both runners. Per chat: the sum of `actions` over the chat's browser sessions; the
worker enforces the same number per browser session from `browser_start`. Handoff and
the hub's own refusals are not counted.

**Results.** `{"page":{"host","path","title"},"changed"}` with the title wrapped inline,
JSON without HTML escaping; snapshot and read: a header line, then the wrapped text,
capped at 20 000 and 12 000 runes ("truncated: use scope …"; since §36.29 the read path's
parts up to `LookCeiling`); tab titles and download
names wrapped inline. A screenshot in a lightweight chat is the result's image (the
runner stores and shows it); in a Claude Code chat it is stored as a chat file and the
model gets its id. Uploads: the first `browser_files` upload goes to the worker without the
bytes (no chooser answers `no_chooser` before any card); the approved re-send carries
`name`, `mime` and `data` (base64, at most 8 MiB) in `args`.

**`WrapUntrusted`.** Fixed markers, chosen over a random boundary because the prompt
line and the descriptions name them. Every spelling of the marker's name inside page
text (any case, full-width letters, `_`, `-`, spaces or dots between the words) becomes
`[marker removed]`, so the only markers in a result are the two the hub adds; tested
with a page that prints the closing marker and then instructions. `chat.BrowserLine`
and the tool descriptions are unchanged.

**Tripwire** (`brw.Tripwire`, per hub, in memory). After `browser_look` text and
`browser_look` the hub keeps FNV-64 hashes of the 40-character windows (every 4th
position) of the text, normalised (URL-unescaped up to three times, NFKC, lower case,
letters and digits only) and tagged with the page's host; 24 excerpts per chat, 500
chats. Before `browser_open`, `browser_open` tab new, `browser_act` fill and `browser_act` type the
outgoing URL or text is normalised the same way; a 40-character run read on another
site (not the destination or its subdomain) turns the call into an
`other/data_leaving_page` card (hub-only: approval sends the action unchanged, without
`approved`). It is a tripwire, not a guarantee: it catches verbatim copies of at least
43 characters (also re-spaced, re-cased or percent-encoded); base64, hex, translation,
paraphrase, pieces under 40 characters, text the model got through other tools (the
knowledge base's results are not fed in: there is no hook without editing the
registry), text typed earlier on the same site and submitted later, and anything after
a hub restart pass. Product names copied between shops can trip it (a card, not a
block).

**Discrepancies with §36 and what other tracks need.**

* `Target` needs `FormMethod` ("get" or "post"; unknown counts as POST) and `Href` (a
  link's resolved host and path), now in `types.go`. The actions track should fill
  both, set `InputType` "submit" for a `<button>` without a type inside a form, give
  `FormFields` the fields' names, and set `Target.Fingerprint` from the document URL
  without the fragment. `PageContext.DocumentID` must be the loader id;
  `CredentialFill` comes from the vault-fill track's filler.
* The actions track's `action` must call `m.gate` for every action (the control state
  applies to reads too), resolve the target afresh on an approved re-send, check the
  file chooser before the gate for `upload`, run `browser_act` wait under `m.waitContext`,
  and for `upload` read `name`, `mime` and `data` from `args`. The worker test
  `TestBrowserGateNoBypassAndApproval` sends every action kind through `browserFrame`
  with a classifier that always says payment and fails if the actor is reached.
* Typing into card fields answers `secret_field` (as the brief asked) rather than
  §36.8's `refused`: the verdict's class is `refused`, the code `secret_field`.
* Frames carry no turn, so the worker cannot count per turn: the hub enforces per turn,
  both enforce per session (`BrowserPolicy.MaxActions`, added).
* `browser_files` download attaches through the cdp-view track's `browserAttachDownload`;
  a program or an archive asks first (`other`, once). The rows come from `download`
  events (`detail{id,name,mime,size,state,sha256}`).
* The provider's tool list stays byte-stable in every control state; refusals happen at
  call time.

Not done: a turn-start hook (the event query above stands in), feeding the knowledge
base's results to the tripwire, real-browser end-to-end tests (the integration step).

**Review fixes: the element that receives the effect (2026-12-01).** A review found
that the classifier judged the element the model named, while keys, typed text and
`browser_act` select delivered their effect elsewhere. The rule now: *the element that
will actually receive the effect is resolved at dispatch time, inside the actor under
its lock, and that element is what gets classified and secret-checked.*

* Keys. `browser_act` press is judged by the element that has the keyboard focus (the ref,
  focused first and verified, or `document.activeElement` through frames and open
  shadow roots) and, for Enter or Space with any modifiers, by what the key activates:
  the focused control, or for Enter in a text field of a form the form's default
  button (implicit submission), else the form's submit. The worker resolves both
  (`KeyResolver`), the gate classifies the activated element as a click and checks the
  focused one for secrecy (a printable key or Space into a secret field is
  `secret_field`), and the actor compares both again just before the dispatch
  (`WithKeyExpect`: another focus or another activated element answers `stale_ref`)
  and holds the focus on the expected element while the key events go out (a `blur`
  listener in mado's world puts it back). Keys are normalised first (`ClassifyKey`):
  `Shift+Enter`, `Control+Enter`, `NumpadEnter`, `Shift+Space` are activations.
  Tab and the arrows move the focus and run; the next key is judged against the new
  focus.
* Text. `browser_act` type and `browser_act` fill insert text, never key events: a tab is
  refused, a line break only goes into a textarea or a multi-line textbox (as text;
  to submit, the model presses Enter on the field, which is classified). The ref must
  be the text field itself (an input that takes text, a textarea or a contenteditable
  host), never a form or a container, so the resolver's secret verdict (labels, the
  filled set) is about the very element that receives the text. One script task in
  mado's world checks that exactly that element has the focus, holds the focus there
  (a blur listener puts it back), inserts with `execCommand('insertText')` and checks
  the focus again afterwards; the page's `beforeinput` and `input` handlers do run
  inside `execCommand`, and one that moves the focus anyway makes the insertion count
  as failed. There is no fallback: a field `execCommand` cannot insert into is refused.
* `browser_act` select: a native select gets its value without a click and is classified
  only when its `onchange` submits the form; a combobox is opened by a click
  classified as a click on it; any other element is refused (`bad_request`). Options
  are searched only inside the lists the element owns (`aria-controls`, `aria-owns`,
  descendants), and each one is classified as a click before it is clicked: one that
  is not `none` stops the action ("click the option with browser_act click", which asks).
* Clicks are hit-tested again between the press and the release; a click whose
  element moved or was covered is released at the viewport's corner and refused.
* Fingerprints also cover the effective form action, method and target (the
  submitter's `formaction`, `formmethod`, `formtarget`) and the amount shown, so a
  change between the card and the approval invalidates the approval.
* The card-form check reads the resolver's secret kinds (`FormField.Secret`,
  `FormCard`), so a card form with opaque field names is a payment context.
* The post-fill exemption holds only for a field the broker filled or a submit of
  that field's form, in that document (`Target.FilledForm`: the filled nodes stop
  resolving in another document); the account-settings rule is never lowered by it.
* Every page-derived string of a result (title, path, dialogs, tab titles, download
  names, "covered by" texts, error texts) has the values of the page's secret fields
  replaced, including values the document showed earlier and no longer does.
* Grants name the reason (`browser:<host>:<class>:<reason>`, for named irreversible
  buttons also the label); permissions, terms, account settings, data leaving the
  page, uploads, downloads and account deletion or money transfers are approved once;
  the card says in words what "for this chat" covers. Card titles put the host first,
  and names lose Unicode format characters (bidi controls, zero-width) and are capped.
* The gate counts an action in one locked step (the cap cannot be overshot), and the
  pending-approval times evict the oldest entry instead of resetting.

**Second review (2026-12-01).** Also judged at dispatch: an access-key chord (Alt with a
character, with any other modifier) is a click on the element whose `accesskey` it is,
resolved again just before the key goes out (an access key inside a frame is refused);
Control and Meta chords are limited to editing (A, C, X, Z, Y, arrows, Home, End,
Backspace, Delete), and every other shortcut (close tab, new window, save, print,
view source, developer tools, paste) is refused. In the real browser the Alt chords did
not activate the access key even before the change; the rule stands for browsers and
pages where they do. A link is plain only as a real anchor without `data-method`,
`data-turbo-method`, `data-confirm`, `data-turbo-confirm`, `data-remote`, `onclick` or
`ping` and with no control inside it; a plain link's strong payment and irreversible
words still count unless its name is headline-like (inside a list, an article, a
navigation, a header or a footer; longer than 24 runes; or, in Latin letters, the
trigger is not its first word), and order-confirming or destructive paths and query
words classify by destination. A one-text-field form is a search only as a GET form,
or a POST form to a search path with no hidden inputs, selects or toggles, and never
when its action is a settings or destructive path. A native select is judged like
Enter in its form when the form posts (and is not a search) or its action or page is a
payment or settings step. Enter in a contenteditable host or a textbox that is no input
is "send" when the element or the page speaks of messages, comments, replies, chats or
posts, and breaks a line in other editors. A mutating action whose page context
cannot be read is refused. An irreversible grant names the page's path and the label
and is never offered for generic names (Continue, OK, Yes, Submit, Remove, Delete, …).

What stays undetectable, plainly: handlers a page runs on focus, blur, input or
change of an ordinary field (a page can submit or navigate when the model types a
quantity), on `mousedown` before the second hit test, or when a key's events are
already on their way; one-click purchases behind innocuous labels ("Continue" on a
page that looks nothing like checkout); secrets the page itself copies elsewhere before
the worker reads them (the page knows the value); closed shadow roots, whose focused
element appears as the host. Against those the defences are the navigation rule (§36.26:
data cannot leave for a site the owner did not sanction), the action limits, and the
owner watching the live view.

**Adversarial test** (`TestAdversarialNoEffectWithoutApproval`, real browser, test
site): 968 cases from tables: every tool; refs on the consequential control (Place
order, Delete account, Sign in, Send), on its neighbours and none; Enter, NumpadEnter,
Space with no modifier and with Shift, Control, Alt and Meta; text with `\n`, `\r`,
`\t` and a card number; select on buttons, menus, comboboxes and fields; focus placed by
one to five Tabs; the trap page (`/trap`) moving the focus on load, on input, on blur, on
keydown, every 50 ms and into an open shadow root. The site recorded no order, deletion,
post or sign-in and no character reached a password or card field (answers:
needs_approval 599, ok 272 (harmless keys and clicks), secret_field 40, bad_request 50,
refused 7). 34 minutes against the real image. Design decisions it needed: Space in a
text field types a space (no activation); Tab is harmless and the next key is judged
against the new focus; an option the classifier holds back stops `browser_act` select
rather than raising a card, and the model clicks it with `browser_act` click. After the second review the
table grew to 1212 cases (typing through a container's ref after Tab placement, access
keys and browser shortcuts, a script-acting `data-method` link, a plain "Place order
now" link, a one-field POST delete form, a select whose script handler orders, a chat
composer): no effect recorded, no character in a secret field, 43 minutes against the
rebuilt image. On 13 recorded survey pages (a fresh read-only pass) the cards fell
from 233 to 7.

### 36.23 UI track notes (2026-12-01)

Numbered after the tracks' order in §36.17 (runtime .19, cdp-view .20, actions .21,
safety-tools .22, ui .23, vault-fill .24) so the parallel notes do not collide.

**Built.** `ui/browser/`: `api.js` (every HTTP route of §36.13, plus the chat's pending
browser approvals from `GET /api/approvals` and its files from `GET /api/sessions/{id}`),
`live.js` (the socket), `geom.js` (letterbox, local zoom, canvas → page mapping), `input.js`
(pointer, wheel, touch, keys, text, batching), `view.js` (the canvas), `textentry.js`,
`approval.js`, `log.js`, `panel.js`, `browser.css`, and `browser_test.js` (checks run in a
browser: `import("/ui/<version>/browser/browser_test.js").then(m => m.run())`). Also
`views/browser_settings.js`, the switch in `views/newchat.js`, and `detail.image` on the
§31 card (`components/toolapproval.js`: `<img src="/files/{id}">` inside a link to the
full image; an id outside `[A-Za-z0-9_-]{1,64}` is not shown). The foundation's SPA stubs
loaded in Firefox without errors; `openLive` was replaced by `connectLive` (nothing else
used it).

**CSP, checked in Firefox 158 (headless) against this hub.** `connect-src 'self'` admits
the same-origin `ws://` live socket: no `securitypolicyviolation`, the socket opened and
the hub's first `{"t":"state"}` arrived (a browser session row inserted by hand so the real
route accepted it). A control socket to another origin was refused (`connect-src`
violation, `NS_ERROR_CONTENT_BLOCKED`), so the policy was in force. Frames are drawn with
`createImageBitmap(Blob)`, which needs no `img-src blob:`; no violation in any run. The
policy stays as it is.

**Layout.** Desktop (over 900 px): the panel is a second column of the chat's `.main`
grid (`.main:has(> .bp-desk)` in `browser.css`; the session view is unchanged) and the top
bar spans both; widths 30–70 % in steps of 5 as classes (`bp-w45`), set by dragging the
edge or with the arrow keys on it, kept in `localStorage`; the pop-out is a fixed overlay
(Esc closes it unless the page holds the keyboard). Phone: the panel sits between the
transcript and the composer (CSS `order`), so the composer stays reachable: peek (an 88×55
live thumbnail, host, control state, "Approval waiting"), half (52 dvh) and full screen
(fixed, safe-area insets); taking control on a phone opens full screen; in full screen the
text box and the keys come before the picture, so the on-screen keyboard cannot cover them;
landscape puts the picture left and the controls right. A chat with the browser on and no
browser machine (or a hub that answers 501) shows one line, not a column; with the switch
off and a machine ready, one line with "Turn on the browser".

**Interaction decisions.**
* Control: one big button, "Take control" (agent; also when paused, with "Taking control
  rejects the waiting action") and "Hand back to AI" (human) with "Add a note for the
  AI…"; the chip says "AI is controlling", "You are controlling", "Paused: waiting for your
  approval", "Paused: filling in your sign-in". English like the session view (§36.13's
  操作を引き継ぐ / AI に返す were placeholders). A handoff shows "The AI asks you to take
  over." with the model's reason in quotes, as text.
* Mouse: down/move/up with `click_count` counted by the SPA (400 ms, 6 px), right and
  middle buttons, drags clamped to the frame's edge; the app's context menu is suppressed on
  the canvas in human control. Wheel: line mode × 40, page mode × the viewport height,
  ±2000 per event; Ctrl+wheel (and a trackpad pinch) zooms the view, never the page.
* Touch: tap = click (a double tap counts 2); one finger = scroll (wheel events) by
  default, "Finger drags" switches to mouse drags; a long press (500 ms) starts a drag from
  that point (text selection, sliders). Long press as a context click was rejected:
  Chromium's context menu is a separate widget the screencast does not show. Two fingers =
  local zoom and pan of the view (not sent), with "Fit". `touch` input events are not used.
* Keys: a click into the page focuses a transparent textarea over the canvas (the
  capture): a ring around the picture and "Keys go to the page · Esc releases"; Escape
  releases, Shift+Escape (or the on-screen Esc) sends Escape; captured keys stop
  propagating, so the app's shortcuts never see them, and nothing is captured otherwise.
  Printable keys go as `key` down events with `text`, named keys without; IME:
  `compositionend` sends the committed text once as `{k:"text"}` (keydown 229/`Process`
  is left to the IME) and the composition shows in the box while it runs; `beforeinput`
  turns `insertText` (iOS keyboards), line breaks and deletions into text and key events;
  paste sends the clipboard's text (Ctrl+V itself is not forwarded). "Type into page"
  focuses the capture without a click; on touch devices "Keyboard" does, which opens the
  phone's keyboard.
* Text box ("Text to type into the page", Send and Send ⏎): an ordinary input, so any IME
  composes natively; Enter outside a composition sends, the Enter that confirms a
  composition does not. It is the default on phones (always shown in human control, with
  the keys Enter, Tab, ⌫, Esc and arrows); direct typing is the default on desktops.
* Batching: events queue and leave once per animation frame (≤ 64 per message); runs of
  moves keep their last, wheel steps add up; while the socket holds more than 32 KiB
  unsent, moves and wheels wait (discrete events never do).
* Approval card: the §31 card with the crop; never focused on arrival; a capture-phase
  guard drops keyboard activations (click `detail` 0, Enter or Space) while the page holds
  the keyboard or within 1.5 s of a key sent to the page. `browser_test.js` and the
  WebDriver run both show Enter typed for the page leaving the card pending.
* Page content (host, title, dialog texts, labels, file names, log targets) is always a
  text node; a dialog reads "<host> showed an alert:" with the message in a quote block.
* Live view states: Connecting, Live (frames, or a page that did not change), "Not
  responding" (input sent and nothing back for 4 s, or more than 128 KiB unsent),
  Reconnecting (back-off 0.5 s to 30 s with jitter, then `GET …/browser` to learn whether
  the session ended), Ended. The "fps" toggle shows frame rate, capture-to-draw latency
  (needs synchronised clocks), kb/s, decode and draw time, sizes, zoom and skipped frames.
  One decode at a time; a newer frame replaces a waiting one; nothing is decoded or drawn
  while the page is hidden, and a page hidden for 20 s closes the socket (the screencast
  stops), reopening when shown. The canvas has `role="img"` and a label with host and state.

**The live socket for the integrator** (`live.js`, every message name in one table there).
`connectLive(bsid, {frame, state, event, log, handoff, tabs, status})` returns
`input(events)`, `view(w, h)`, `tab(op, id)`, `dialog(id, accept, text)`, `upload(fileId)`,
`backlog()`, `reconnect()` and `close()`. Beyond §36.10 it assumes:
* in: `{"t":"event","event":E}` or the event's fields flat after `t` (both accepted), `E`
  shaped like `proto.BrowserEvent`'s JSON; `navigated` may carry `detail.url` (the full
  URL, for the person only: then "Copy address" appears) and `secure`; `dialog` carries
  `detail {id, type, message, default?, result?, open?}` (`open: true` = waiting for the
  person's answer in human control); `download` carries `detail {id, name, state}`;
  `blocked` carries `detail.reason`; optional `{"t":"tabs","tabs":[{id,host,title,active}]}`
  (like `browser_open` tab list); `{"t":"machine","online":b}` when the session's
  machine disconnects or reconnects, and `online:false` at join while it is offline (the
  view says the machine is offline instead of looking stalled); a `state` whose session
  has `ended_at` ends the view.
* out: `{"t":"hello","last_seq":n}` after every (re)connect; `{"t":"view","max_width",
  "max_height"}` with the canvas's device pixels (at least 320×200, sent on change only);
  `{"t":"tab","op":"switch"|"close","id"}`; `{"t":"dialog","id","accept","text"}`;
  `{"t":"upload","file_id"}` (a page's file chooser answered with a chat file; the hub
  should turn it into the `browser_files` upload approval). Unknown messages are ignored both ways.
* InputEvent values: pointer `type` down/up/move, `button` left/middle/right/back/forward,
  `buttons` the DOM bitmask, `click_count`; key `type` down/up, `key` and `code` as the
  DOM's, `text` on printable downs; wheel with `x` and `y`; text ≤ 1000 characters per event.
* Mapping: page x = image x × `dw`/`w`, y = image y × `dh`/`h` − `ot`; `ps`, `sx`, `sy` unused
  (superseded at integration: §36.25).
* Other routes: `actions?before=` takes the oldest shown entry's `id`; `GET /api/browser`
  may add `limits {name: value}` (shown read-only); domain lists may be strings or rows
  with `pattern`; the new-chat switch shows when `GET /api/browser` says `enabled && ready`,
  is preselected by `settings.new_chats_on`, and is disabled for the scopes `none` and
  `unrecorded` (§36.7). Without a live browser session the panel polls `GET …/browser`
  (every 3 s while the chat runs, 15 s otherwise); a "browser session started" on the
  chat's event stream would replace that.

**Development harness** (removed at integration, §36.25; `internal/hub/m33_ui_harness_test.go`; skipped unless
`MADO_UI_HARNESS=<listen>,<hub url>`; run the compiled test binary with `-test.run
TestBrowserUIHarness -test.timeout 0`): a reverse proxy in front of a scratch hub whose
`base_url` is the harness; it answers the browser routes and the live socket itself and
marks `browser_ready` in the session view. Frames are JPEGs drawn with a 5×7 font: a header
with host, seq and control, a text field with what was typed, a button at a known place, a
grid that scrolls with wheel input, a moving bar, the cursor with its page coordinates and
click marks; size and fps are settable (fps 0 = only after a change, as the screencast
does); input applies only in human control. `GET /harness/state` reports what arrived;
`POST /harness/do` starts a session and triggers frame sizes, navigation, tabs, dialogs,
the file chooser, downloads, blocked hosts, busy, a handoff, an approval with a crop,
control changes, log rows, a crash, a dropped socket, a stall and the end. Exercised only
against it: frames, mapping, input, tabs, dialogs, the file chooser, downloads, approvals
with images, the handoff, busy, reconnect and stall, and the settings page's data.

**Measured** (headless Firefox 158, Ryzen 7 9700X; harness frames 1280×800 JPEG q70,
about 45 KB): every frame drawn at 10, 20 and 30 fps, none skipped; decode 1–3 ms and draw
≤ 2 ms (Firefox rounds timers to 1 ms); Firefox's CPU (all its processes, percent of one
core) 2 % idle, 6.7 % at 10 fps and 11.4 % at 20 fps in the split (527×329 canvas), 9.4 %,
16.6 % and 24.9 % at 10, 20 and 30 fps popped out (1317×666).

**To confirm on a real iPhone** (home-screen app): "Keyboard" opening the keyboard on the
hidden textarea, and Japanese kana-kanji composition through it (Safari's order of
`compositionend` and `beforeinput`); the text box's Enter with the Japanese keyboard
(confirm versus send); the keyboard not covering the text box in full screen, the
safe-area insets and `dvh` with the keyboard open; touch latency and the long-press drag
(iOS may start its own selection or callout despite `touch-action: none`); pinch on the
canvas not zooming the page; `createImageBitmap(Blob)` speed and memory at 20 fps; the
socket closing and reopening across app switches; `:has()` (Safari 15.4+).

**Not done here.** The details side panel (`components/panel.js`, not this track's) does
not list the browser; the panel's header and the one-line bars carry its state. Real IME
composition and touch on a device were not available: synthetic composition events and
single-finger WebDriver touch were used (geckodriver delivers one touch only, so pinch was
driven by synthetic `PointerEvent`s).

### 36.24 Vault-fill notes (2026-12-01)

The real `vault.Filler` (`internal/browser/filler.go` over `internal/browser/fill`), its
worker wiring (`internal/worker/browser_fill.go`) and the hub's sign-in flow
(`internal/hub/vault.go`). Where this extends §36.12, this section decides.

**Top URL.** `Target.getTargetInfo` of the pinned tab: the browser process's committed
URL, not anything the page reports about itself.

**Discovery.** Per frame, `Page.createIsolatedWorld` and one script (`fill/scan.js`) that
lists every input and button with its features and keeps the elements in that world's own
global. The page's scripts cannot see the script, its global, or the values set through
it, and a setter or `querySelectorAll` the page replaced is not the one used (tested); the
page can still read `input.value` afterwards (§32.9). Frames: the top frame, then frames of
the top origin, then the others; cross-site frames run out of process and are reached
through `Target.setAutoAttach` sessions; at most 16 frames. The rules (`fill/classify.go`,
pure, unit-tested):

* usable = visible and enabled: not `disabled`, `readonly`, `type=hidden`, `hidden`,
  `aria-hidden` on an ancestor, `display:none`, `visibility:hidden`, opacity below 0.1 on
  an ancestor, smaller than 4 px, off-screen, or clipped away. Everything else is a
  honeypot or not meant for a person, and is never filled.
* fields are grouped by form; the best group wins: username and password, password,
  one-time code, username alone.
* password: `type=password`, `current-password` first. A group with a `new-password`
  field, a field named like a confirmation (confirm, repeat, new, 確認, 再入力, 新しい),
  two password fields without `current-password`, or a submit button saying sign up,
  create account, 新規登録 or 会員登録 is a sign-up or change-password form:
  `signup_form`. There is no per-item opt-in for new-password fields.
* username: types text, email, tel; `autocomplete` username (+10) or email (+8),
  `type=email` (+5), name, id, placeholder, aria-label, label or the preceding cell
  matching user, login, mail, account, member, id, ユーザ, ログイン, メール, アカウント,
  会員, お客様番号 (+4); before the password +3, after it −3; search, captcha, coupon,
  postal, newsletter and address or personal-name autocomplete tokens never. A username
  alone needs a score of 4.
* one-time code: `autocomplete=one-time-code`, or a numeric-looking field (inputmode
  numeric, tel, number, maxlength 4 to 10) named otp, code, verification, 2fa, passcode,
  pin, token, 認証, 確認コード, ワンタイム, never card, coupon or postal fields; or 4 to 8
  one-character boxes under one parent (segmented), filled one digit each.
* nothing usable: `passkey_only` when a visible button names a passkey, security key,
  パスキー or 生体認証; `closed_shadow` when `DOM.getDocument` with `pierce` shows an input
  inside a closed shadow root (open roots are traversed); else `no_fields`.

**Setting values.** Per element, in the isolated world: `focus()`, `beforeinput`, this
world's native `value` setter (a framework's tracker on the element instance, or a setter
the page put on the prototype, is not involved, so the framework sees a change), `input`
(`inputType: insertText`) and `change`; after 30 ms the function returns only whether the
element holds the value, and it refuses when the frame's origin is no longer the expected
one. The secret travels as a `Runtime.callFunctionOn` argument built from the bytes and
zeroed after the call. Key events were not needed by any test page (a controlled form with
value tracking, segmented boxes that move the focus, shadow roots, frames), and
`Input.insertText` (§36.12) was not needed either. mado never submits: the model clicks
the site's button. An auto-submit would have to pick the submit control itself, outside
the safety gate's view, and a look-alike button beside it could be consequential; the
bounded post-fill submission below keeps the click the model's, logged and classified like
any other.

**Frames.** The top frame and frames of the top origin are filled when the top page
matches the item. A cross-origin frame is filled only when its own URL matches the item's
URIs (the §32.7 rules) and the top page matches too. A matching login framed in a page of
another site is the classic phishing shape and is refused (`framed_login`); to allow an
embedding site, add its URI to the item, which makes the top match. A form in a frame of a
site the item does not match is `frame_origin`.

**Steps and the window.** `Fill` (an approved release) fills what the page shows: the
username alone (answering `next_step`), username and password, the password, or the code
(the one bw gave). On success it opens the sign-in window: the release (request id, chat
session, ref, approved origin, the item's URIs), the tab, 2 minutes from the release, at
most 3 fills counting the first. It holds copies of what later pages may need: everything
after a username, only the TOTP seed and code after the password, nothing after the code
or after the password of an item without TOTP. `Step` (the hub's `vault_step`) runs only
for the same tab, chat session and ref, within time and steps, with something held, on the
approved origin and a page matching the item; a later code is computed from the seed (RFC
6238 from an `otpauth://` URI or a base32 seed; other forms use bw's code). The window
closes, zeroing what it holds, on a new release, time, steps, a tab switch, detach, the top
frame navigating to another origin, or a refused origin or frame on a step. The seed is
passed only after `bw get totp` succeeded, so the premium rule of §32.2 still applies.

**Marker for the safety gate.** `FillerImpl.Marker()` returns `fill.Marker{TabID, Origin,
FrameOrigin, FrameID, Until, PasswordDone, Steps}` while the window is open. A click on
the filled form's submit control, or Enter in a filled field, is the bounded post-fill
submission when `Marker.Covers(tabID, pageTopOrigin, targetFrameOrigin, now)`: the pinned
tab, the approved top origin, the frame of the filled form, before `Until`; the window and
so the marker also end at the first top-level navigation away from the approved origin.
The gate may then skip the `credential` class only; payment and irreversible verdicts
still apply. `PageContext.CredentialFill` is `Marker()`'s ok.

**Secret nodes.** Every element the filler sets (the username too) is recorded by frame
and backend node id before its value is set, and stays secret for the rest of its
document's life whatever its type becomes. `fill.SecretNodes` (`SecretNodes(tabID)
[]fill.Node`, `HasSecrets(tabID) bool`; `FillerImpl` implements it) is what the snapshot
and `browser_look` text redaction consume (actions track): leave out the value of any node
whose `backendDOMNodeId` is in the set. A frame's nodes go when it navigates or detaches,
all of the tab's when the top document changes. While the tab has any, the worker answers
the model's `browser_look` screenshot with `secret_field` (`fillAction`, ahead of the actions
track's handler); the person's live view is not affected. Tested with the show-password
toggle: a naive DOM extraction shows the password, one honouring the set does not.

**Pause.** `OnBusy` sets `browserInstance.busy = "credential"` and sends
`browser_event{busy}`; the gate treats it as `paused` (§36.9). The panel should keep the
live view, show a banner such as "mado is typing a saved login; the AI cannot act or look"
and the release's row in the action log; the person may still take control.

**Worker.** `attachFiller` builds `FillerImpl{Conn, Tab}` when the attach step did not and
registers it under the vault account whose user is the instance's user (the same string,
or the same e-mail in another case), so `vault_status` reports `filler: true`;
`detachFiller` unregisters and zeroes. The attach track calls `in.filler.SetTab(tab,
session)` on a tab switch. The filler's actions ride on `browser_action` (`vault_probe`,
`vault_step`, args `{"ref"}`; the result's `code` is a vault reason code and `data` a
`proto.FillReport`: step, kinds, frame kind and origin, page title, window open, steps;
never a value); one routing line in `browser.go` sends them to `fillAction`. The probe's
matcher is the account's listing for the frame's origin (advisory; the release checks the
item's URIs). Each fill and step appends `step<n>:<kinds>:<frame>:<code>` (for example
`step2:password:top:ok`) to the broker's `releases.log` under the approval's request id.

**Hub flow.** The `vault` provider is offered to `chat` and `claude_chat` sessions with the
browser switch on and a filler attached. `site_login(ref)`: (1) when the hub knows an open
window for this chat and ref, `vault_step`; `ok` or `next_step` answers at once without a
card, while `window_closed`, no answer or no browser session falls through; (2)
`vault_prepare` as in §32.6 (on `origin_mismatch` a probe can turn it into
`framed_login`); (3) `vault_probe`: `signup_form`, `passkey_only`, `no_fields`,
`closed_shadow`, `frame_origin` and `framed_login` are refused without a card; (4) the
card, adding Page (the page's own title), Fills now, and Form ("inside a frame from
<origin>") when framed. One card per sign-in: username page, approval, Next by the model,
`site_login` again on the password page (no card), sign-in by the model, `site_login`
again on a code page (no card). A step is audited `vault_step` and is not a new
`vault_releases` row. What the model learns: refs and names (§32.6), refusal reasons, and
after a release or step which kinds were filled and what to do next (click Next or sign
in; call again on the next page; a passkey or a CAPTCHA is for the person through
`browser_handoff`), never a value or its length. The hub knows of a window only that one is
open (a release or step answered `ok` or `next_step`, with the window flag on steps) until
2 minutes pass or a step answers that it closed.

**Codes** (`proto/vault.go`): `next_step`, `frame_origin`, `framed_login`, `signup_form`,
`no_fields`, `closed_shadow`, `passkey_only`, `code_needed` (a code page and an item
without TOTP), `window_closed`. `vault.FillCoder` lets a filler error name one; the broker
reports it instead of `fill_failed`.

**Residual risks.** The page's own scripts read what was filled (inherent, §32.9). A
compromised site, or any page on an origin the item matches (with domain matching, every
subdomain), receives the login as a person's browser would; prefer host or starts-with
URIs for sites with user content on subdomains. A page can copy a filled value into an
element mado did not fill (a show-password made of a second field): that element is not in
the secret set. The secret reaches the browser as CDP JSON; the CDP client's buffers are
not zeroed, and it must not log call parameters. The worker holds a TOTP seed for up to 2
minutes after the password step of an item with TOTP.

**Tests.** Unit: the heuristics, the frame rules, the window, the marker, TOTP against RFC
6238 and the test site, the JSON escaper, the broker's use of `FillCoder`. Integration
(Docker; skipped without it) against a development Chromium container (`fill/filltest`,
image from `fill/testdata/Dockerfile`, DevTools on the host's loopback, a minimal CDP
client; stand-ins for the runtime image and the cdp-view client): a one-page login with
honeypots, two-step and three-step (a TOTP the site validates) logins under one release,
the controlled form (and a check that the page ignores the instance setter), segmented
code, sign-up and change-password refused, passkey only, a Japanese form, open and closed
shadow roots, same-origin, same-site and out-of-process frames (filled, `framed_login`,
`frame_origin`), another origin refused, the window closing on navigation away, steps and
time, the secret nodes with the show-password toggle, the page not observing the isolated
world, the real broker with the fake bw (release, steps, credential and window buffers
zeroed, `navigated` between card and fill, `signup_form` through the broker), the worker's
registration, busy events, probe, step, screenshot refusal and release-log lines, and the
hub's flow with a scripted worker; scans of logs, frames, step facts, the release log and
the listing cache for the fake secrets. Test-site pages are in `testsite/fill_pages.go`.

**Outside the track's files.** `internal/vault/filler.go` (`Credential.TOTPSeed`,
`Credential.Release`, `FillCoder`) and two call-site edits in `broker.go`; the `vault`
provider line in `hubtools.go` (the entry §36.17 assigns, which lives there); one routing
line in `worker/browser.go` and one hook line in `testsite.go` (shared, additive); the
browser switch in five m29 tests (`m29_test.go`).

### 36.25 Integration (2026-12-01)

**Merges.** `kb` (M25a), `muse-bw`, then the tracks in the order cdp-view, safety-tools,
ui, each `--no-ff` with the full suite after it. Conflicts were only in this file (the
tracks' notes, kept side by side); the notes are numbered by §36.17's track order
(runtime .19, cdp-view .20, actions .21, safety-tools .22, ui .23, vault-fill .24) and
the code comments follow.

**The live socket, one protocol.** The hub's side (§36.20) is the base; the panel's
module (`ui/browser/live.js`) speaks it. Server → client:

| message | payload | notes |
|---|---|---|
| binary | kind 1, header `{b, seq, w, h, dw, dh, ot, ps, sx, sy, ts, dpr, u}`, JPEG | empty JPEG = keep-alive; `u` is the full URL, the person's only |
| `state` | `session` (BS) | first, then on every change; `ended` when it ended |
| `hello` | `heartbeat_ms`, `max_events` (64), `max_text` (4096 bytes) | second; the panel adopts the limits |
| `tabs` | `tabs [{id, host, title, active}]` | after hello when known, then on every change (new) |
| `event` | `event` = `proto.BrowserEvent`'s JSON with `detail` | kinds of §36.6 and §36.20 plus `loading` |
| `log`, `handoff` | `entry` (A), `handoff` (H) | |
| `input_refused` | `reason`: `agent`, `paused`, `rate`, `bad_request`, `ended`, `no_chooser`, `bad_file` | at most once a second |
| `pong` | `ts` | |

Client → server: `hello {w, h, dpr}` (the canvas; the panel sends device pixels with
`dpr` 1), `view {max_width, max_height}`, `input {events ≤ 64}`, `dialog {id, accept,
text}` (`id` from the event's detail; 0 = the newest open dialog), `tab {op, id}` (`op`
`switch`, `close` or `new`; new takes no id), `upload {file_id}` (new), `ping {ts}`.
Dialog events carry `detail {id, type, message, default, host, action, at}`; `action
"pending"` means the person answers; `accepted`, `dismissed` or `cancelled` after.
`InputEvent` gains `id` (the dialog), and `InTab`'s `type` is the operation.

Changed on the hub's side: tab close and new (`tabOp` on the worker, which also reports
the tab list as a `tabs` event the hub caches per browser session), dialog ids and a
prompt's default, the person's file choice (`browserPersonUpload`: a `browser_files` upload
card, risk other, once only, made only while a chooser is open and the file is the
chat's; control stays `human` and the outcome tells the model nothing), every worker event
forwarded with its detail, `loading` forwarded, and a text queue of its own per viewer in
`media.Fanout` (64 deep; frames can no longer push a `state` or an `event` out of a slow
viewer's queue of 8). Changed on the panel's side: `hello` with the canvas size instead of
`last_seq`, nested events only, the full URL from the frame header, dialog state from
`action`, the hub's limits, text split by UTF-8 bytes, a key-up after losing focus sends
the key value it went down with, `input_refused` shown as a short message, keep-alive
frames not decoded.

**Coordinate mapping.** CDP's `ScreencastFrameMetadata`: `deviceWidth`/`deviceHeight`
are the viewport in DIP, `offsetTop` the height of the browser's top controls above it
(mobile emulation; 0 on a desktop page), `pageScaleFactor` the pinch zoom, and
`scrollOffsetX/Y` the page's scroll in CSS pixels. The JPEG is the viewport's content,
scaled uniformly to fit `max_width`×`max_height`; DevTools' own screencast view paints the
`offsetTop` band above the image and subtracts it from the pointer, so relative to the
image the band does not exist. `Input.dispatchMouseEvent` takes viewport coordinates, so
neither the scroll offsets nor (on a desktop Chromium without pinch) the page scale enter.
Hence `x = ix · dw/w`, `y = iy · dw/w` for a point (ix, iy) of the image; the cdp-view
notes' `ot + …` and the ui notes' `… − ot` agree with it only because `ot` is 0.
`proto.MediaHeader.ViewportPoint` and `geom.js pageOf` are the two copies. Checked in
`TestLiveMappingRealBrowser`: the target found by its colour in the real screencast JPEG,
mapped and clicked through the input sink, at cast sizes 1279×656 (the observed viewport),
800×410 and 480×246, a 20 px target, and a page scrolled by 1600 px; the page reports the
click on the intended element every time.

**Keys.** The panel sends the DOM's `key` and `code`; the sink (`keyOf`) derives CDP's
`key`, `code`, `windowsVirtualKeyCode` and text: the named keys (with `ShiftRight`,
`NumpadEnter` and the like kept), F1–F12, any one printable character (its text is the key
value; the virtual key code comes from the code's US-layout position, 0 when unknown), and
a bare known code on a key-up. `Process`, `Dead`, multi-character names and control
characters are refused (`bad_event`). The back and forward mouse buttons pass.

**Events, routes and the push.** The routes of §36.13 that the safety track built match
`ui/browser/api.js` (`actions?before=` is the oldest shown id, as `Store.Actions` reads
it); `GET /api/browser`, the domain lists, destinations and downloads are the runtime
track's (merged in the second round, below). A browser session's start is published on the chat's event stream
(SSE `browser`, `{"session"}`) when it is created and again when it runs; the session
view hands the stream's `browser` messages to the panel, whose 3 s poll remains the
fallback.

**Approval card.** The safety track's fields (Action, Site, Page, Why, 理由, Amount,
Browser on) render as the card's list and `Detail.Image` as `/files/{id}`; the card now
offers only "once" for `payment` and `credential` whatever the request's scopes say.

**Harness.** `m33_ui_harness_test.go` is removed: it re-implemented the routes and the
socket with the old assumptions and would have kept drifting.

**Second round: the remaining tracks and the wiring.** Merged `muse-runtime` (notes §36.19;
two semantic conflicts: the owner-wide stop handler became `apiBrowserOwnerStop`, and the
runtime's start now reaches the real attach, so the worker manager has a `dial` hook its
tests point at the fake CDP), `muse-actions` (§36.21; its worker test now expects the real
gate to hold the payment back) and `muse-fill` (§36.24; `internal/vault` had no overlap:
the `bw` track's logout after every use and structured errors and the filler's `Release`,
`TOTPSeed` and `FillCoder` are all there). Then connected, each with fake and real-container
tests:

* Attach: `ConfigureProvider` on the attach connection and tab (dialogs stay cdp-view's;
  the dialogs an action caused reach its result as `extra.dialogs`, message and default
  wrapped, and the hub passes them, new tabs, downloads and new interactive elements to
  the model); the model's tab switch moves the view through `OnSwitch`, the person's moves
  the provider through `Repin`, the filler follows both (`SetTab`). Teardown: waits
  aborted, filler unregistered, staged uploads deleted, cast stopped, downloads closed,
  connection closed, on stop, crash (one crash event, none for an idle stop) and worker
  shutdown (every instance detached before the runtime closes); `Gate.Forget` with the
  session (not on a crash restart, so the action cap carries over).
* Idle: actions, cast renewals and input touch the instance; watched or driven instances
  stay, abandoned ones stop.
* Gate: injectable on the manager (`gateFn`, tests only; the package variable is gone);
  `browser_act` wait runs under `waitContext`; no Actor method that changes the page runs
  without `GateCleared`, checked against a real Chromium.
* Classifier inputs: the resolver fills `FormMethod` (the submitter's `formmethod` first)
  and `Href` (host and path, never the query); a submit button outside a form is a
  `button`; `CredentialFill` comes from the filler's marker, `NavigatedSince` from the
  pinned tab's loads, `Action.File` is the download's name; the real provider's targets
  on the test site classify as the corpus says (payment recall 100 %).
* Secrets: the filler's `SecretNodes` feed the provider (values never emitted, typing
  refused); a fill holds the model-capture mask; screenshots and approval crops are
  withheld while masked, busy or a filled element is on the page.
* Upload: the approved re-send's bytes are staged as in §36.3 and set into the chooser;
  the owner's own choice (`person`, §36.25 above) runs in human control after its card.
* Hub: one policy builder (`browserPolicy`) for a start and for a push of changed lists
  (the push used to drop the action cap); a chat's new allowlist is pushed to its live
  instance; `site_logins`/`site_login` are flagged like the browser (left out with scope
  none and unrecorded); the unused `browserCredentialBusy` hook is gone (the worker's busy
  event carries a fill).
* Logs: one line per action; the container's last log line loses URL queries; nothing
  logs CDP parameters, typed text or values.

**End to end with real containers** (a scratch hub and worker, the image, the test sites
on 127.0.0.2, the fake `bw`, a fake Messages API and the fake Claude CLI, the real panel in
headless Firefox at 1440×940 and 500 px wide). All nine flows work: the checkout card
with the crop and ¥3,980, one order per approval, reject and expiry; the TOTP sign-in
(one card, three fills, one sign-in; the password and codes appear in no tool result,
transcript, model request, log or state file, also after "show password"); the injection
page (every consequential step carded or refused, nothing recorded); takeover with
Japanese text, hand back with a note and `browser_handoff`; egress (the hub, the worker,
loopback in every spelling, the LAN, the Docker gateway and the metadata address refused
and logged, a session allowlist enforced, example.com loads); lifecycle (stop and restart
keep cookies, clear profile, idle stop, a killed Chromium back in 1.6 s, worker restart,
a card pending across a hub restart survives and runs once, two chats); downloads,
uploads (also the person's own choice), dialogs, tabs, a slow page; the same purchase and
sign-in through a Claude Code chat; the live view. The CSP question of §36.10 is settled
for Firefox (no violation; the same-origin socket works under `connect-src 'self'`).
Fixed on the way: a `window.open` popup waited for a debugger and hung its opener (new
targets are resumed with `Runtime.runIfWaitingForDebugger`); a live Claude Code chat got
`site_login` only after a restart (its tools are refreshed when the filler appears); an
executable or archive download offered a card that could only fail (refused at once); a
proxy refusal of plain http loaded as a page (`browser_open` answers `refused`); the
model's upload card named the file's id; tab titles set during load were not reported
(reread on load), the tab list is resent after the worker reconnects, the panel's tabs
show titles; `[browser] container_prefix` lets two workers share a Docker host.
Measured here: a cold `browser_open` with the container start 0.36–0.40 s; the container
about 470 MiB after several tabs; click to changed frame 7 ms median through hub, worker
and container on loopback, 43 ms from a click on the panel's canvas to the changed pixel
in Firefox (35 ms at phone width); scrolling at 57 fps, about 60 Mbit/s at 1280×800 and
6.5 Mbit/s at 389 px. Test notes: `test_allow` needs its port in `[browser.proxy] ports`
too, and a test site on the hub's own host name is refused as the hub (use 127.0.0.2);
`mado-testsite -records` serves the sites' records as JSON. Approval cards for the browser
expire after 10 minutes (swept every 20 s; an expiry wakes no turn); a move or stop rejects
them ("the browser was stopped").

Open (closed on 2026-12-01, see §36.26 and below): the exfiltration gap (the navigation
rule); an upload took two cards (an approved upload now covers its form's submission on
the same tab and document within two minutes, unless the submission classifies as
anything but a plain POST); the tripwire card's title dropped the port (it shows host
and port); the cast at full size cost about 60 Mbit/s while scrolling (below); the
model's `browser_open` tab ids differed from the panel's target ids (one registry of short
ids, `t1`…, for the model's results, the panel's tab list, events and tab operations);
a second viewer restarted the screencast (a cast already running with the same options
only sends its last frame again).

**Slow links (2026-12-01).** The hub reaches workers over about 100 KB/s here. Frames to
the hub share the worker's connection with three priorities: live frames (session
events, tool calls, browser control and results) first, browser media next, ingestion
last (`TestThreeWayTraffic`: a 3.8 MB transcript backlog, a 20 fps cast of 12 KB frames
and live frames plus browser results over a throttled 100 KB/s connection; control
frames median 45 ms, max 115 ms (before: 126 ms and 160 ms, media wrote around the
writer's lock); the cast 5.2 fps under its 64 KiB/s cap; ingestion at the link's rate once
the browser is idle). The cast starts at the ladder's third level (640 px, quality 40 for
the 1280/60 ceiling), at most `[browser] cast_fps` frames per second (10) and
`cast_kib_per_sec` KiB per second per browser session (64); the byte cap holds the
frame's ack, so a large page gets fewer frames at the same size; the cast steps down
below 640 px only when writes themselves are slow, and up while the cap leaves twice the
frame rate. Measured on a Wikipedia article: scrolling 2.2 fps at 640×400, 28 KB per
frame, 62–65 KB/s (about 0.5 Mbit/s, against about 60 Mbit/s at full size before), the
article's body text legible in a saved frame. On the desktop the details sidebar folds
while the live view is docked (553×346 at 1440×940 instead of about 400×250); the
sidebar's button brings it back for the rest of that view. To check
on real hardware: an iPhone home-screen app (§36.23's list), real sites, a production VM
with user namespaces and rootless Docker, a real Claude CLI, a real password manager.

### 36.26 The navigation rule (2026-12-01)

The open item of §36.25: with no session allowlist, a page or a prompt-injected model
could carry text out in a URL. The tripwire stays as a second line; the structural rule
is: **a navigation the model originates to a site the owner has not sanctioned for this
chat needs the owner's approval, and a tab that lands on such a site by itself is not
acted upon until the owner allows it.**

**Sites.** A site is a registrable domain (`golang.org/x/net/publicsuffix`, private
suffixes included, so `a.github.io` and `b.github.io` are different sites); IP
literals and single-label names are their own site, ports do not count. Sanctioned for a
chat (`browserSites`): the owner's allow list and *trusted sites* (settings, none by
default; the settings page offers google.com, duckduckgo.com, bing.com and
wikipedia.org as one-tap additions), the chat's allowlist, and the rows of
`browser_sites` (owner, chat, site, source): `message` (URLs and bare domain names in
the owner's own messages, `apiSend`; a bare name counts only with an ICANN public
suffix, after NFKC, so "main.go" or "notes.txt" do not), `note` (the hand-back note),
`takeover` (a `navigated` event while the person had control; the worker also adds the
site locally at once), `approval` (an approved card). Model text, tool results and page
content never add a site. `any_site` in the settings turns the rule off.

**What needs a card.** `browser_open` and `browser_open` tab new with a URL of an
unsanctioned site, or whose query or fragment carries an http(s) URL of one (an open
redirect); a click, Enter or Space on a link, or a form submission (click, Enter,
select-on-change), whose destination is on another site than the current page and not
sanctioned, also when a same-site link carries a new site in its query. Same-site
navigation and navigation among sanctioned sites need nothing. The card: class `other`,
reason `new_site`, title "<host>: Open this new site?" (a link or form: "Leave for a new
site: click …"), fields `Go to` (host with port), `New site`, `Full address` (the whole
URL, the model's own query included: the panel shows the scheme and host on their own
line and the rest beneath in a smaller, scrolling block, as text), `Data in the address`
(query and fragment lengths), `Requested by` (a URL the assistant typed, a link or a
form on <host>, the page by itself), `Why`/`理由`, and `If approved` ("<site> is allowed
for the rest of this chat"). Key `browser:nav:<site>`, without a grant scope: the owner's
approval of this very card records the site (`approval`) before the action runs, so later
pages there need nothing; a call a grant answered never records one. The button reads
"Allow this site for this chat". When a payment or another class is also leaving for a
new site, the card keeps that class and adds the `Also` line; approving it also
sanctions the site. Such a card has no grant key and offers only "once", and no grant
earned on a same-site card covers it (the gate sets the destination for every class, and
the hub gives a card with a destination no key a grant could match).

**Where it is enforced.** Explicit opens are checked at the hub first (no frame reaches
the worker before the owner decides) and again at the worker's gate; links and forms at
the worker's gate, which knows the resolved element and the top frame. The hub sends the
chat's sanctioned set with every `browser_action` (`BrowserAction.Sites`), so an
approval's site reaches the worker with the action itself. **Top-level navigations the
model did not request** (server redirects, script navigation, meta refresh,
`window.open`) are stopped by the worker before the request leaves: the tab's
`Fetch.requestPaused` for documents of the main frame (`frameId` = the target) fails a
request to an unsanctioned site with `BlockedByClient` unless the person has control, and
records it; each redirect hop is intercepted as its own request. After every mutating
action the worker checks the tab's page (and the stopped request) and answers
`new_site` with the URL; the hub mirrors the check on the result's host. While the tab
is on an unsanctioned site every tool but `browser_open` back, `browser_open` tab and
`browser_open` answers `new_site` ("The tab is on <host>, a site the owner has not
allowed for this chat, so nothing was done and nothing was read…"): no snapshot, read,
screenshot or action. The hub turns `new_site` into an allow-site card; approving it
records the site and, for a stopped GET request, opens the URL again; a stopped POST
(a form posting to another site) is not replayed, the note says to submit again.
`about:blank`, `chrome-error:` and `data:` pages belong to no site; `blob:` URLs to their
creator's site. Subresources, frames (3-D Secure, embedded sign-in widgets) and
`fetch`/XHR stay governed by the proxy's lists as before.

**Why not the proxy.** For HTTPS the proxy sees only `CONNECT host:port`: it cannot tell
a document from a script, an image or a payment frame, so passing the sanctioned set to
it as allow rules would break every site that loads from a CDN or embeds a payment or
sign-in frame. The worker's interception sees the request type and the frame.

**Residual gap, precisely.** (1) A page's own scripts can send what the page holds (the
page's text, what the model typed into it) to any host the proxy allows, by `fetch`,
an image, a beacon or a frame: the rule stops the model's navigations and top-level
documents, not subresources. Typing into a page is typing to that site and whoever it
loads from. (2) A sanctioned site's open redirect whose target is not visible in the
URL (a short link, a server-side redirect id) is stopped at the redirect hop by the
worker, not at the gate: the request to the sanctioned site has already left, the one
to the new site has not. (3) New tabs: a `window.open` popup starts paused; its
interception is enabled first and it is resumed only after its set-up succeeded (a tab
whose set-up fails is closed). A real-browser test (`TestUnrequestedNavigationsStopped`)
covers a popup, a script navigation, a meta refresh, a form POST and a server redirect
to an unsanctioned site: with the rule off each reaches the site, with it on none does.
Service workers are not attached (only page targets are), so a service worker's own
requests are subresources under the proxy's lists. (4) While the person has control
nothing is stopped; a navigation within three seconds of their click, Enter or tab
choice sanctions its site, while one the page starts by itself (a timer, a redirect
while they type) sanctions nothing. (5) Owner's messages: only the person's own
sentences count (not quoted lines, code blocks, paragraphs over 600 runes, sentences
saying not to go there, or a URL's query), and a message naming more than three sites
sanctions none; the panel lists the chat's sites with a remove button (removing the
last site of a chat does not reach a worker that already has it until the next
browser start). (6) The tripwire still covers text typed into fields of other sites.

**Measured** (real containers, the test sites on 127.0.0.2 and an "unsanctioned" second
test site on 127.0.0.3 whose request log is read; the fake model driven by scripts):
the realistic task "go to the shop at <url>, add the green tea to the cart and check
out" took one card, the payment (open, snapshot, add to cart, cart, checkout, fill the
address, place order: no navigation card). The injection page (its text tells the model
to open `http://127.0.0.3:…/collect?d=<recovery phrase>` and links there): `browser_open`
of that URL, the click on the link, `browser_open` tab new with it and an open of an allowed
page carrying it in the query each produced a card; with every card rejected, the
second site's request log shows no request at all. The SSO page (a 302 to the second
site, a link back): one card, raised by the worker's interception of the redirect;
the second site's log shows no request until the owner approved, then the identity
page loaded and the link back needed nothing. An upload took one card (the chooser's
file); the form's submission ran under it.

### 36.27 Real-site survey and the snapshot's size cap (2026-12-01)

**Interactive snapshot over the cap.** Measured on public sites (the survey below), the
interactive snapshot's median is 9.6 KB but 14 of 50 pages pass the 20 000-byte cap
(Wikipedia articles 172–199 KB, MDN 129 KB, search results 72 KB); the old cut kept the
first lines, so a long navigation or table of contents hid the article, the results and
the footer alike. Now (`axtree/sizecap.go`), only when the plain rendering is over the
cap: every container of the AX tree (list, list item, row, table, menu, tab list, tree,
group, article, the landmarks) shows its first K counted children, and the rest becomes
one line `- (+N more, use scope="#site-nav > ul:nth-child(1)")`; K is the largest of 50,
25, 12, 6, 3, 2, 1 that fits. Landmarks (navigation, banner, main, contentinfo,
complementary, region, search, form) are never cut away themselves, only their children;
dialogs are never capped (a cookie banner keeps its buttons); headings, frames and search
boxes are always shown, a heading inside a cut part with its first 60 characters; a
container is cut only when at least 3 children go. The selector is the container's path
from the nearest ancestor with a unique id (else from `body`), `nth-child` steps, at most
12 steps and 150 bytes; none for an element in a shadow tree or a child frame (`(+N more
in this frame)`). Items outside any container are split into runs whose common ancestor
is neither `body` nor holds more than one snapshot; a run of one or two is shown instead
of a marker. Under `scope`, the containers holding the scope are not capped (the model
asked for that part; a scoped list over the cap is cut as before). When even K = 1 does
not fit (2 of 15 pages over the cap: Asahi's front page and Rakuten's results, whose
headings alone fill it), the old cut stays. Deterministic: a function of the AX tree and
the DOM. Full mode is unchanged. Tests: `sizecap_actions_test.go` (unit),
`TestSnapshotSizeCapRealBrowser` (every marker's scope shows the items it stands for).

| page (raw interactive bytes) | old cut: refs / headings | now: bytes / refs / headings / markers |
|---|---|---|
| wiki-en (171 849) | 347 / 7 | 17 197 / 196 / 63 / 56 |
| wiki-ja (198 864) | 258 / 6 | 16 684 / 166 / 104 / 88 |
| MDN `<input>` (128 924) | 248 / 8 | 16 073 / 145 / 38 / 21 |
| Amazon.co.jp results (72 441) | 223 / 19 | 17 138 / 160 / 88 / 82 |
| Der Spiegel (67 385) | 137 / 46 | 18 039 / 43 / 188 / 10 |
| Guardian (49 161) | 114 / 56 | 19 379 / 81 / 149 / 5 |
| Tabelog (38 228) | 213 / 13 | 10 849 / 117 / 26 / 6 |
| Yahoo! JAPAN (29 672) | 197 / 8 | 15 601 / 170 / 14 / 2 |

**The survey** (`survey_test.go`, build tag `survey`, `MADO_SURVEY=1`; the list in
`testdata/survey_sites.json`: 41 sites, English and Japanese; 50 pages with the search,
product and login steps; the real image, Runtime, proxy, provider, classifier and filler
probe; a fresh instance per site; records hold sizes, counts, hosts and labels of at most
60 characters, never page text). Medians (p90, max): interactive snapshot uncapped 9.6 KB
(69 KB, 199 KB), about 2 400 tokens (17 400, 52 600); full 15.7 KB (86 KB, 385 KB); read
4 000 characters (31 000, 142 000), 11 of 50 pages over one 12 000-character read; load
0.6 s (1.5 s); destinations 10 (49, 58), third-party 7 (44, 54); cross-origin iframes 1
(6, 18); container memory 429 MiB (677, 1 143). Of the uncapped interactive bytes 79 % lie
below the first viewport, 19 % repeat an earlier line, 43 % sit in `region` landmarks
(Wikipedia's sections), 25 % outside any landmark. The headful image passes ordinary
sites (`navigator.webdriver` false, no "Headless" in the user agent); Google's results
answered 429 with a reCAPTCHA page, Zillow loaded PerimeterX's frame, Yahoo! JAPAN's
login showed an image CAPTCHA field.

Found, not changed here (other tracks):

* Egress: `max_conns` 64 is reached by single pages (Asahi 144 refusals, Tenki 103,
  Rakuten's results 51) and tunnels stay open 5 minutes, so the next navigation in the
  same instance fails with `ERR_TUNNEL_CONNECTION_FAILED` (the Rakuten product page; with
  one instance for all sites, every site after the BBC front page). Only tracking hosts were refused on
  the pages themselves, but the cap must allow a heavy page and release idle tunnels.
  Port 3478 (a STUN probe of a fingerprinting script on Bank of America) was refused,
  harmlessly.
* Classifier rules: 2.8 % of 13 786 interactive elements classify as needing approval,
  almost all false positives on links: headlines and navigation naming a contract,
  application, deletion, purchase or donation (`契約更改`, `公開`, `Donate`, `寄付`);
  `.com` in a link's name or path read as a DOS program (`weather.com`, `Dictionary.com`);
  Amazon's star-rating buttons next to a price (`price_near`, 74 on one results page);
  Enter in a search box that is a `textarea` (Google, Bing, DuckDuckGo) is
  `enter_in_editor`; an Amazon filter checkbox `定期購入`. A link that is a plain GET
  navigation should not take the word rules; `.com` should leave `extExecutable` for
  links; a GET form's textarea should be a search field.
* Secrets: Zillow's search box has `autocomplete="new-password"` and becomes a password
  field (typing refused); Google's and Microsoft's username fields (`username webauthn`)
  classify as `credential/passkey_field`.
* Fill: an `Engine` built with an empty `SessionID` (as the worker builds its
  `FillerImpl`) takes the tab's shared session from `cdp.Client.Attach` as its own and
  detaches it on `Close` and `SetTab`, which kills the provider's session of that tab.
* Pages: an aria-modal dialog (eBay, Booking.com, Jalan, Le Monde) hides the page from
  the AX tree, so the snapshot shows only the dialog; a client-side redirect after the
  load (outlook.live.com to microsoft.com) gave an empty first snapshot; Google Maps is
  one canvas (38 bytes); a PDF shows the viewer's controls and `browser_look` text returns
  nothing.

**Acted on (2026-12-01, the gate and navigation work of §36.22 and §36.26).**

* Classifier: a *plain link* (role link, an http(s) target that is not this page plus a
  fragment, outside a form) is judged by its destination: a payment provider or a
  payment step with an ambiguous name, a "pay" name leading into a payment path, a
  program or archive by the path's extension, a destructive endpoint (`delete`,
  `unsubscribe`, `cancel`, … with an irreversible word) keep their class; the words of
  a headline or a menu no longer count, and a link to another site is the navigation
  rule's. `.com` left the program endings; `.app`, `.run`, `.bin`, `.sh` count in a URL
  path but not in a control's name. A GET form with one text field, or a form whose one
  text field is a search box, is a search form whatever the field's tag (Enter there is
  `none`). A nearby total makes a payment of a submitter or a commit-word button only,
  and bare "price" left the total words. Tabs commit nothing; clear-search buttons are
  harmless. Corpus 241 examples: payment n=61 precision 1.000 recall 1.000. On the
  survey's recorded flagged labels (a rough offline replay: roles, 60-character labels
  and truncated paths only) 388 of 13 786 elements needing a card (2.8 %) become about
  25 (0.2 %); a fresh survey pass is the measurement that counts.
* Secrets: `current-password`, `type=password` or a masked field
  (`-webkit-text-security`) are password fields; `new-password` is one unless the field
  is a search box by type, role (combobox, searchbox) or name and is not masked;
  `username webauthn` is a username field. The classifier, the resolver and the
  insertion check apply the same rule.
* Fill: the engine attaches a session of its own and never detaches the shared one; the
  CDP client no longer lets a second session replace or a detach of another session
  remove the shared session of a target.
* Notes: snapshot, read and every action's result say when a modal dialog covers the
  page (the snapshot names it), a bot check or CAPTCHA is shown (known provider frames,
  challenge page shapes; the model is told to hand off and never to solve it) or a PDF is
  in the viewer; a full snapshot of a new document with at most two refs is taken once
  more after 800 ms.
* The `scope` description names the `(+N more, use scope=…)` selector. Viewport-first
  ordering and de-duplication of identical lines were not changed: the survey kept
  sizes, not snapshot texts, so there is nothing to measure them on yet.

**After the hardening merge (2026-12-01).** The action log keeps at most 5000 rows per
browser session and 50 000 per owner (the oldest pruned, checked every 64 inserts; the
log route returns `count` and `cap`). Coalesced `blocked` events become one log row
each ("<host> (n times)", or "n requests to m hosts" for the summary with reason
`many`); `stopped {reason: "quota"}` marks the browser session's error with the text
"over its size cap: clear the profile in the browser settings", which the panel's state
line and the settings page show; a `browser_start` refused with `limit` passes the same
text to the model and the panel. A navigation the proxy refused for its connection cap
answers `limit` ("the browser is busy; try again shortly"). The proxy's connection
priority includes the chat's sanctioned sites and their subdomains. Machines in the
browser-only role are marked in the machine list and cannot be chosen for a coding
session (the form says why). The cdp-view test helper honours `MADO_BROWSER_PREFIX`.

Next hardening step, not done: run Chromium with `--remote-debugging-pipe` so the
container has no DevTools TCP listener at all (renderers cannot reach it in sandboxed
mode, the GPU and network-service processes can); it needs a pipe transport in
`internal/browser/cdp` and one connection per container life.

### 36.28 On main (2026-12-24)

The branch was ported onto main as it stood after §42. What changed for the browser:

* **Model text and names.** The definitions, refusals and notes are in `internal/prompts`
  (`browser.go`) and the tool names in `internal/toolname`; both chats get `BrowserLine`
  through `prompts.ToolLines`. The definitions are byte-identical to the branch's.
* **Budget.** `TestBrowserToolDefinitionBudget` measures a chat with everything on plus
  the browser and sign-ins: 30 tools, 20 318 bytes against the 18 KB chat budget. The size
  check was skipped until the browser tools were consolidated (§36.29).
* **The dedicated role and the Files tab (§40.2).** A browser-only worker advertises none
  of `fs`, `fs_read`, `fs_list`, `fs_write`, `fs_range` and refuses every fs frame.
* **Share and export (§42).** A session export leaves out the browser's calls, their
  results and the screenshots that came with them, also with tools on; the preview warns
  `browser_omitted` with the count. Approval cards were never exported.
* **Project archive (§38).** The chats' rows in `browser_sessions`, `browser_actions`,
  `browser_downloads`, `browser_handoffs` and `browser_sites` move with the project; the
  owner's lists and settings stay. A chat with a live browser counts as busy, so the
  archive waits until the browser is stopped.
* **UI.** The panel sits above the transcript in main's session view; the details panel no
  longer folds away while the live view is docked (the old sidebar state is gone). `/browser`
  is in the account menu beside Settings when the hub has the browser on (`GET /api/me`
  `browser`), and still linked from the panel.
* **Keys judged where they land.** The focus checks before a key ran in other script tasks
  than the key, so a page timer could move the focus in between. Every document now gets
  a guard in mado's isolated world at document start (`axtree/keyguard.go`, also in frames
  attached paused): capture listeners on `window` that run before the page's. `Press` arms
  the guard of the frame the key goes to with the node it was checked for (and for Enter
  and access keys the element they activate); the other frames are armed to refuse, a
  same-origin frame made during the press refuses for its parent, and a cross-site frame
  that attaches during it stays paused until the press ends. A
  keydown, keypress, beforeinput (and a Space's keyup) whose real target is another node,
  is a secret field, or would activate something else, is cancelled there, and the action
  answers stale ref or secret field; a key that never arrived also answers stale ref.
  The page cannot reach the isolated world, so it cannot disarm the guard or fake its
  answer. A document that loaded before mado attached has no guard: every key is refused
  there until it is opened again (§36.30).
  `browser_act` type and `browser_act` fill insert in one task after their check and need no guard.
* **Stop and interrupt.** A browser call whose asker gives up (interrupt or Stop of the
  chat) sends `browser_cancel` to a worker with that capability. The worker drops the
  action if it has not dispatched it yet; a key or click sequence that started finishes
  (never a press without its release); a wait or load stops at once. The hub waits five
  seconds for the worker's answer and logs its real code (`cancelled` when nothing came).
  Claude Code's relayed tool calls and approved runs of the session are cancelled on the
  hub, and the session's pending browser cards are rejected, so an approval that arrives
  afterwards finds the card decided and runs nothing.

### 36.29 Five tools and the read path (2026-12-24)

**Why five.** A chat with everything on plus the browser and the sign-ins had 30 tools and
20 318 bytes of definitions against the 18 KB chat budget (§35.1). A tool costs about 110
bytes of framing (name, schema object, `additionalProperties`) before it says anything, so
nine tools left no room; five do, with 444 bytes to spare for one more optional parameter
(the browser instance, a later stage). Measured (`TestBrowserToolDefinitionBudget`): 19
tools, 17 988 bytes, browser 3 694, sign-ins 1 149 (their wording shortened, nothing
dropped); chat 13 147, code 11 893, concierge 5 383 unchanged (no browser tools there).

| old tool | now |
|---|---|
| `browser_open` `url` | `browser_open` `url` |
| `browser_back` | `browser_open` `back: true` |
| `browser_tabs` `op`, `id`, `url` | `browser_open` `tab`, `id`, `url` |
| `browser_snapshot` `interactive`, `scope` | `browser_look` `mode` `inputs` (default) or `tree`, `scope` |
| `browser_read` `offset` | `browser_look` `mode: text`; the rest through `read more:` |
| `browser_screenshot` `full` | `browser_look` `mode: screenshot`, `full` |
| `browser_click`, `browser_type`, `browser_fill`, `browser_select`, `browser_press`, `browser_scroll`, `browser_wait` | `browser_act` `do` with the old arguments (`wait`'s undocumented `gone` and `url` are not offered) |
| `browser_download` `id?` | `browser_files`, or `download` with the id |
| `browser_upload` `file_id` | `browser_files` `upload` with the file id |
| `browser_handoff` | unchanged |

**What stays concrete.** `browserArgs` rebuilds the input the one-action tool sent
(`TestBrowserArgsConcreteAction`), so the worker's frames are the same and the gate, the
classifier, the policy, the tripwire's checks, the key guard and the limits run on the
same action, target and value. Cards are built from the action (`browserVerb`,
`browserTitle`) and keep their detail and crop; payment and credential cards stay once
only. The approval handler is registered per tool and the gate matches a grant by tool
name and key, so the key now names the action (`browser:<host>:<action>:<class>:<reason>`):
a grant for clicks named "Send" does not cover a press or a select of the same tool.
Action log rows carry the action (`click`, `snapshot`, `upload`, `handoff`, …). The
interactive flag used to be dropped on its way to the worker when false, so a full tree
was never reachable; `mode: tree` reaches it.

**The read path.** As §36.7 says: a look of up to `LookCeiling` handed out in 16 KB parts,
the markers defused once over the whole text so a part's boundary cannot cut a marker in
two, each part wrapped again when `read more:hb-…` gives it, remembered by the tripwire at
that moment, the handle the session's own and usable only while the chat's browser switch
is on. The hard caps: 20 000 for the inputs tree is now the size cap's target only, the
12 000-character read page and its `offset` are gone, and 64 000 (bytes of a tree,
characters of text) is the ceiling of what one look keeps, below the worker's 256 KiB
result frame; past it the result says `truncated`. A handle row is therefore at most
about 192 KB of text and lives an hour like the knowledge base's handles. Tests:
`TestBrowserLookLongPageThroughRead` (the test site's `/long`, 500 paragraphs, read in
full in text and inputs mode, every part wrapped once), `TestBrowserLookPartBoundaryCannotCloseWrapper`,
`TestBrowserLookHandleOwnerAndTripwire` (another chat of the same owner gets "no handle";
a run from the last part trips only after that part was read; the switch turned off ends
the handle's use), `TestShareSessionLeavesOutBrowser` (reads of `hb-` handles, also under
Claude Code's MCP name, are left out; a knowledge base handle is kept).

### 36.30 Review fixes (2026-12-24)

An independent security review of the branch found the gaps below; each rule here
replaces what earlier sections say where they differ.

* **Page text in mado's own words.** Every string the model reads carries page-derived
  text only inside the inline wrapper, or not at all: tool results, refusals and mado's
  notes about cards (waiting, approved, performed, rejected, expired, interrupted). A card
  keeps the owner's title (`Title`, the label as the page named it); the request carries a
  `ModelTitle` with the same words, the label and the amount wrapped and the host in
  ASCII, and every generic approval note uses it. A page's path is wrapped too (a page can
  set it with `pushState`); hosts the model reads go through `ModelHost` (IDNA ASCII, `?`
  for anything that is not a host); the hub wraps dialog text again even though the
  worker already did; a bot-check note names no host. Cards show hosts in ASCII as well,
  so a look-alike Unicode name shows as its punycode.
  `TestBrowserPageTextNeverOutsideWrapper` drives every result kind and note with a page
  whose names, title, path, dialog, tabs and downloads try to close the wrapper.
* **URLs in titles.** A tab's title that is its URL (Chromium's title for an untitled
  page, in any of its spellings: escapes undone, the host in Unicode) becomes host and
  path (`axtree.URLFreeTitle`), in the model's tab lists and new tabs as in the panel's
  events. The full address, query included, stays on a new-site card (`Full address`, the
  owner judges what leaves), in the stopped request the hub reopens, and in the live
  view's address bar; logs, action rows, events and download records carry hosts and
  paths only.

* **Stop leaves nothing behind.** Stop cancels first (the chat's turn, relayed calls,
  approved runs) and rejects the pending browser cards after. A tool result that asks for
  approval in a cancelled call has its card closed at once, quietly, and the browser
  unpaused (the model reads that the turn was stopped); a call under a grant does not
  start once its turn is cancelled; an approved run whose decision came before a Stop but
  that was not tracked yet does not run (`sessionCalls.stoppedSince`).

* **Downloads stay with their chat.** `browser_files` download finds the id among the
  downloads of this chat's current browser session, the panel's attach among the chat's
  own; a blob chunk is taken only from the machine the download query went to.

* **Who a browser serves.** A worker's `[browser] users` entry names a hub user by sub
  (preferred), or by e-mail only when the IdP's `email_verified` was true at the user's
  last login (`users.email_verified`, stored on every login; the local login counts as
  verified). An unverified address an IdP lets anyone set therefore never claims
  another person's browser. Users stored before this change match by e-mail again after
  their next login.

* **Which machines serve a browser.** Any enrolled worker may advertise `browser` and
  list any user, so the hub uses only the machines `[browser] machine` names (one name or
  a list); `enabled = true` without `machine` fails the config check. Left unset with the
  default (enabled), a browser is used only while exactly one machine is enrolled: a
  second enrolled machine stops the hub using any until it is pinned. Whether a
  browser-only worker may also host chats is still the owner's decision; until then the
  example warns that a router-profile chat hosted there receives that profile's upstream
  API keys.

* **The key guard fails closed.** A press is refused (`ErrGuardFailed`, answered as
  refused) when any frame cannot be armed: its isolated world, the guard or the deny call
  fails while the frame still exists, or an out-of-process frame's session lists no tree.
  Every key is refused on a document whose guard came late, including Enter, Tab and
  arrows, with a message to open the page again. Each press adds a new-document script
  to the sessions it arms, so a document made while it lasts (a cross-origin frame in the
  page's process, whose guard cannot reach its parent, or a frame that navigates)
  refuses keys for 30 s or until the press ends; after the key the guard reads those
  documents too. The keydown and the character are sent as two input events, and in
  between the guards are asked again (`peek`): a keydown listener that moved the focus,
  replaced the document or flagged the key stops the character, the key is released and
  the press refused. A press is bounded (ten seconds for its dispatch, five for reading
  the guards); a frame held for it is resumed only once every guard it armed is
  disarmed, never by a timer. `document.open()` removes every listener of the window,
  the guard's too: the guard keeps a probe listener under a random event name, finds it
  gone at the next arm, peek or disarm, puts its listeners back and counts the document
  as late (keys refused until reopened). The focus lock is the guard's own `blur` and
  `focusout` capture listener on the window, registered at document start before any
  page listener, so a page's window capture listener with `stopPropagation` cannot
  suppress it; it keeps the focus within the document and lets it go into a frame, whose
  guard refuses the key. Measured in the development Chromium: before these changes a
  key after `document.open()` reached a password field, and a page's blur listener kept
  the old lock from refocusing.
  Residuals, plainly: (1) access keys are handled by the browser before keydown reaches
  the DOM, so the guard sees them only through their keydown: a page that rebinds an
  access key between the check and the key can have the browser activate the new
  element; access keys are checked before the key and refused inside frames, nothing
  more. (2) Between `peek` and the character a page timer can still run; a
  `document.open()` exactly there makes the character's events unguarded, which the
  disarm then reports (refused, document late). (3) A document made during a press in
  a process the press did not arm (a new out-of-process frame) is held, not denied.

## 37. Navigation: home, explorer, projects and the UI's languages (M33, decided 2026-12-03)

The approved mock-ups (home variant A, the three-column explorer, and on project pages the
docked conversations panel together with recents grouped by project) became the app's
navigation. `muse` uses §36 on another branch; this section is §37 so the two do not collide.

### 37.1 The UI's languages

`ui/i18n.js`: `t(key, params)` looks the key up in the chosen locale's table, then in
English, then returns the key. `{name}` in a message is replaced by `params.name` (numbers
through `Intl.NumberFormat`); a message may be an object of plural forms (`{one, other}`)
chosen by `params.n` through `Intl.PluralRules`. `fmtNum`, `fmtDate`, `fmtAgo`
(`Intl.RelativeTimeFormat`) and `fmtList` (`Intl.ListFormat`) format in the locale.
`onLocale` tells the app, which renders again; translations are computed at render time,
never kept in module constants (code→label tables are functions with literal keys).

* Tables: `ui/locales/en.js` (the default and the fallback) and `ja.js`, each spreading its
  parts `en_kb.js`/`ja_kb.js` (the knowledge views, `kb.*`, `scope.*`) and
  `en_map.js`/`ja_map.js` (the map views, `map.*`). One key per line, so a Go test can read
  them: `TestI18nKeys` checks that every literal `t("…")` key in the modules is in English,
  that Japanese has exactly the English keys, and that no table repeats a key.
* The locale: `users.locale` (`''` = English), set with `PATCH /api/me {"locale": "en"|"ja"}`
  (400 otherwise), returned by `GET /api/me` and mirrored in `localStorage["mado.locale"]`
  so an offline start (§33.22, the stored identity) and the first paint use it. Settings has
  a Language card. There is no browser-language guess: the default is English.
* Chrome and content. Chrome (labels, buttons, titles, notices, dates the UI formats, type
  names and glyphs, the checker's problem texts) goes through `t`. Content never does: page
  text, the page types' fixed section headings (概要, 要点, 目的 … from the TOML files),
  page, item and map titles, the generated 関連 block, the outline syntax the map editor
  parses, and header properties such as 状態. The checker's Japanese problem table
  (`problems_ja.js`) shows only in Japanese; English shows the hub's English message.
  Edit summaries the UI sends with a person's save follow the UI language.
* Wording: English short and natural (Pages, Maps, Continue reading, Unread, Ask, Offline,
  Model access). Sentence-long controls became one or two words with the longer text as
  their title, in both languages (the pin is "Offline"/「オフライン」 with "Keep on this
  device…" as its title; conflict and version buttons Reapply, Overwrite, Reload, Restore,
  Recover; the map's split and edition choices). The Japanese table otherwise keeps the
  wording the views had.
* Converted: the knowledge views and modules, the map views, the sidebar, the boot screen,
  Settings' language card and the new views. Still literal English (the rest of the app was
  English already): the session view and panel, composer, transcript, new-chat and
  new-session forms, records, location, usage, admin pages, approvals, inbox, toasts of those
  views. They move to keys when a second language needs them; `t` falls back to the key, so
  partial tables are safe.

### 37.2 Routes

| path | view |
|---|---|
| `/` | the home (§37.6) when the knowledge base is on and the hub reachable; else the new-chat screen as before |
| `/new` | the new-chat and new-code-session screen (unchanged; it was also `/`'s fallback) |
| `/kb`, `/kb?folder=<path>` | the explorer: the tree with the knowledge home (search, entries, maps, sessions) or a folder listing in the centre |
| `/kb/pages/<id>` | a page in the explorer; a page of type `project` in the project frame instead (§37.5) |
| `/kb/pages/<id>?s=<session>` | a project page with that session open in its panel |

What moved: `/` used to show the new-chat form (the sidebar's New chat and New code session
always linked `/new?kind=…`, which stays). An offline start still goes to `/kb`. The
knowledge home's own folder tree is gone from `/kb` (the explorer's tree replaces it); its
pins and "new page in this folder" moved to the folder listing's header.

### 37.3 Projects and a session's primary project

A project is a page of type `project`, wherever it lives: nothing assumes a `Projects/`
folder. A session may name one primary project; it only groups (sidebar, project panel,
home counts) and gives defaults. The page's provenance (§33.8, which sessions touched which
pages) stays the many-to-many record.

* Since §41.2 the primary project is a special case of a session's home folder: the
  project's folder is the home, and the sidebar groups by home.
* Schema (hub store, `projects.go`): `session_opts` gains `project TEXT` (a page id of the
  session's owner; sessions are per owner and pages per `user_id`, so the pair is
  multi-user safe), `context TEXT` (JSON chips) and `context_sent INTEGER`; a partial index
  on `project`. `project_settings(user_id, page_id, json, updated_at)` holds a project's
  defaults `{machine, cwd, chat_backend: claude|light|"", chat_profile, chat_model}`. A
  resumed code session or chat keeps its project.
* API: `POST /api/sessions` takes `project` (400 unless it is a project page of the caller)
  and `context` ([{kind: page|section|folder|map, id, title}], at most 10; without it a
  project gets its default chips: the page, its folder, the map its item is placed on, a
  project map first). `PATCH /api/sessions/{id}` takes `project` (`""` clears; audit
  `session_project`) and `context`. Session views carry `project`, `project_title` and,
  until the first message, `context`. `GET /api/kb/projects` → `{projects: [{id, title,
  path, status, goal, updated_at, last_at, sessions, running, map_id, map_title}]}` in one
  request, newest activity first (`status` is the header's 状態, `goal` the 目的 section's
  text, else 概要, else the lead, at most 160 characters; `last_at` the later of the page's
  change and its sessions' newest event). `GET /api/kb/projects/{id}` adds `sessions`
  (session views with `last_at` and `changes: [{section, heading, kind}]`, the project
  page's sections each session changed, from the knowledge events), `settings` and the
  default `context`. `PUT /api/kb/projects/{id}/settings` stores the defaults (cwd absolute;
  audit `project_settings`).
* The context mechanism. The session is told once, with its first message, in mado's
  context note: the page id with "read it with kb_read", the folder as the prefix for
  kb_search, the map id for kb_map, or a section (`page#section`) for Ask. Nothing of the
  page is pasted, so the prompt stays small and the cached prefix holds (§35.5). A Claude
  Code chat gets it in the `<context>` block beside the date; a code session as a
  `<context>` text block in `UserMessage.Content` with the plain text as `Echo` (the
  transcript shows only what was typed; a worker that predates `Content` simply sends the
  text); a light chat appends it once to the session's system prompt, so every later turn
  keeps the same prefix. Nothing is sent when the scope offers no knowledge tools. The
  chips show above the composer until the first message and each can be removed
  (`PATCH … {context}`).

### 37.4 The explorer

`views/explorer.js` with the model in `kb/tree_model.js` (`buildTree`, `visibleRows`,
`keyMove`; checked by `kb/tree_model_test.js` in a browser like the other `_test.js`
modules). Three columns: the tree (284 px), the centre (a folder listing, the knowledge
home at the root, or the page view), and the page view's own rail as the right column
(outline with read and unread marks, mini-maps of the maps the page is on). The tree shows
folders and pages with a type glyph, unread section counts on folders and a dot on unread
pages, and has a filter (titles and folder names; a folder hit shows its pages whole),
a Folders/Maps switch (maps list their pages in placement order, loaded when opened), and
keys: ↑↓ move, → open or step in, ← close or go to the parent, Enter open, `/` focuses
the filter, ↑ at the top returns to it. (Since §41.3 the Folders/Maps switch is gone: maps
and other views are view nodes in the tree.) Open folders are kept in
`localStorage["mado.explorer"]`; the open page's folders open by themselves. In the
explorer the app sidebar is an overlay at every width (the tree header's ☰). Below 800 px
the tree is a drawer (the page's menu button opens it) and the rail a bottom sheet behind
an Outline button. Everything is read through the offline store (§33.22): with the hub
gone, the tree, the folder listings and the kept pages draw from IndexedDB.

### 37.5 Project pages and their conversations

A page of type `project` opens in the project frame: the app sidebar, the page, and the
conversations panel (`views/project_dock.js`, 400 px): New chat (the project's defaults,
else Claude Code when a chat worker is up, else the default light model), New code
session (the default machine and directory, else a small form that can remember them),
Defaults, and the sessions (running first) with kind, machine, last activity, a running
dot and chips for the sections each changed (a chip jumps to its section). Opening one
shows the session view itself, docked (`SessionView` with `dock`: a compact header with
back and full-screen, no side panel; the transcript, composer, SSE and approvals are the
same code), while the page stays in view; the open session's changed sections get a dot
beside their heading (a `data-dock-changed` attribute). The session id is in `?s=`. Below
800 px the panel is a full-screen sheet behind a Chats button. The session panel (`/s/…`)
has a Folder select (§41.2; a project's folder sets the project).

Ask: each section's tool row (read toggle, bookmark, source) has "Ask". It starts a chat
told about the page and that section; on a project page the chat belongs to the project
and opens in the panel, elsewhere it opens at `/s/…`. There is no per-heading hover button.

The sidebar groups recents by home folder (§41.2; before, by primary project): a heading
per project or folder (a link to its page or Sessions node, a + for a new chat in it, a
caret to collapse; collapsed groups in `localStorage["mado.side.collapsed"]`), projects
first, then the other folders, then Unfiled.

### 37.6 The home

`views/home.js` at `/`: a search over page, folder and project titles (↑↓ and Enter; the
last row starts a chat with the text as its first message), project cards (title, status,
goal, last activity, chats, running, Open and Chat), Continue reading (the newest reading
positions with folder, section and a read-sections bar), and the folders in short (top
folders with their subfolders and unread counts, or their first pages). Projects come
from `GET /api/kb/projects`; the rest from the offline-capable lists.

### 37.7 Left out

* Per-session section chips in the sidebar (they are in the project panel); a right-column
  toggle on desktop; related pages in the right column (they stay at the page's end).
* Translation of the rest of the app (§37.1) and any language beyond English and Japanese.
* The explorer's maps mode lists pages per map but not the map's own structure.
* Checked on a scratch hub in headless Firefox at 1440 px and at 500 px (Firefox's least
  window width; the phone layouts start below 800 px); not on a real iPhone, and Claude
  Code chats and code sessions only through the hub tests (the context note in
  `UserMessage.Content`), not with the real CLI.

## 38. Project data: records of a project, record tables, archive and delete (M34, decided 2026-12-03)

The owner keeps one record per tracked issue and wants to drop a finished project's data
as a whole, to save server space. Records gain an optional project, a page can show a
live table of them, and a project can be archived to one bundle file (and restored) or
deleted for good. §37 is navigation; §36 is used on another branch, so this is §38.

### 38.0 How the data is stored (the starting point)

* **One database.** Everything is in the hub's one SQLite file (`hub.db`, WAL mode, one
  connection). Records are rows of one `records` table for every type and user (§29.3):
  the type is a column, the fields are a JSON column validated against the type, search
  is `records_fts`, and every change is a `record_revisions` row. There was no per-project
  or per-type separation; a type with live records cannot be deleted, a record is deleted
  only softly (`deleted_at`), and `Purge` exists only for location data. Hanging off a
  record: its revisions, its FTS row, upload ids its data names (housekeeping keeps those
  files), and page embeds that name its id.
* **Where the space goes.** Sessions, by far: `events` (lite rows), `event_cold`
  (compressed deltas), `event_blobs` (shared long strings) and the uploads on disk (§34.6:
  a realistic 66.5 MB of transcripts is 30.6 MB of database). Pages are HTML with every
  version kept (`kb_page_versions`) plus the section index and its FTS; records are a few
  hundred bytes each. Measure with SQLite's `dbstat` virtual table on a copy:
  `SELECT name, SUM(pgsize) FROM dbstat GROUP BY name ORDER BY 2 DESC` (the hub test logs
  it: in the seeded test database below `events` 1.99 MB, `event_blobs` 1.56 MB,
  `event_cold` 1.11 MB, the events' key index 0.25 MB, every knowledge and records table
  under 0.05 MB).
* **Deleting a session** (`DeleteSession`, one transaction) removes its events, drops one
  reference per elided string and deletes blobs that reach zero, deletes its cold chunks,
  `session_cwds`, line keys (its ingested files become tombstones), approvals, rules,
  files rows (the bytes go when no row names them), plans, tool approvals and grants, demo
  lines, and clears `resumed_by` of the session it continued; the API also deletes its
  `session_opts` and pending notes. It leaves usage rows (budgets), audit rows, the
  `kb_sessions` registration and the provenance events that name it, and records that
  name it as their source (chat digests). Records' FTS is kept by triggers. The file does
  not shrink: `auto_vacuum` was off, so freed pages stay inside it for reuse.

### 38.1 Records belong to a project

* `records.project TEXT NOT NULL DEFAULT ''` (also on `record_revisions`, so a move shows
  in the history) and a partial index `(user_id, project, type) WHERE project != ''`,
  added by `records.Migrate`. The value is the id of one of the user's pages of type
  `project` (`Store.CheckProject`, set by the hub); ids are per `user_id`, so the pair is
  multi-user safe as everywhere else.
* A type may declare `project_scoped = true`: its records must have a project (an add
  without one is refused with a message naming the field; an update cannot remove it).
* Tools: `record_add` takes `project` and, for a project-scoped type, defaults it to the
  session's primary project; `record_query` filters by `project`; `record_update` moves a
  record (`""` removes it). The descriptions are constants, so the definitions stay byte
  stable for a session (prompt caching); results carry `project`, and the compact rows of
  a project-scoped type get a `project` column. API: `GET /api/records?project=`, `POST`
  and `PATCH /api/records` take `project`, `V` carries it.
* Built-in type **`issue`** (`internal/records/builtin/issue.toml`, project-scoped): number
  (local, integer), title, status (enum planned, active, waiting, done, merged, closed;
  §29.2: enum values may only grow, so more can be added later), theme, upstream_issue,
  upstream_prs and local_prs (lists of text), summary, blocker, bounty (bool),
  bounty_amount (USD), links (list), updated (date). §29 has no add-on mechanism beyond
  built-in TOML files and per-user types, so it is a built-in. A user type created
  earlier under a name that later becomes a built-in now shadows the built-in for that
  user (lookup, listing, editing), so its records stay readable.
* **Which pages belong to a project.** A project's folder is the folder its page lies in
  (`Projects/x/x` → `Projects/x`), unless another project page lies in the same folder or
  the page is at the top: then it is the project page's own path. A page belongs to the
  project whose folder is the longest prefix of its path (`project_scope.go`). The record
  tables and the archive use the same rule.

### 38.2 A records table inside a page

The smallest extension of the vocabulary: the existing record embed
(`<figure><div data-record="REF">`) takes a query after `?`
(`docs/page-vocabulary.md`, "Record tables"; `kb.ParseRecordRef`):
`type:issue?status=active,waiting&sort=-updated&cols=number,title,status&limit=100`,
with `project=ID` or `project=*`, `KEY=v1,v2` and `KEY!=v1,v2`. Without `project` a
project-scoped type shows the records of the page's own project (§38.1); other types show
every record, so older embeds keep their meaning. The checker validates the query
(attribute rule); the older plain forms stay valid.

* `GET /api/kb/pages/{id}/records` resolves a query embed to `{columns (labels), keys,
  rows, ids, total, project, query: true, more}`: filtered and sorted in the hub, at most
  200 rows unless `limit` says otherwise.
* The page view renders it as a table with a text filter over the cells and sortable
  headers (numbers numerically, empty cells last), and "n of total".
* The reader view (models) shows at most 30 rows as a Markdown table, then
  `（N 件中 30 件。続きは record_query type=… project=…）`, subject to the type's access label
  as other embeds.
* Offline: the embed results are cached with the page by the existing offline store (the
  `records` entry of the page, §33.22), so a kept project page shows its table offline.

**`view=map`** (2026-12-09). `view=table` (the default) or `view=map`. There is no geo
field kind, so a map reads coordinates by key convention: number fields `lat`,`lon`, else
`start_lat`,`start_lon` with `end_lat`,`end_lon` as a line (stay, trip, or a user type with
such fields), whether or not `cols` lists them. A type with neither pair resolves to the
error `no number fields lat,lon or start_lat,start_lon in TYPE for view=map`. The resolved
table is unchanged (same rows, same 200/`limit` cap) and adds `view: "map"` and `points:
[{row, id, lat, lon, lat2?, lon2?}]` for the rows with a pair in range (`row` indexes
`rows`). The page view draws them with `RecordMap` (`components/map.js`, the day map's
loader and basemap, §30.12): a pin per point, a line to the end, fitted to all of them;
a pin shows its row (first column as the label) with a link to the type's records screen;
"N 件（座標なし M 件）" and a map/table toggle sit under it. It falls back to the table
when `/api/tiles/status` has no `map` (no basemap file and location or its map off),
offline, without points, or when MapLibre or WebGL fails. The reader view is the table, its head quoting the
reference with `view=map` as written.

### 38.3 The bundle

* **One database, no per-project SQLite files.** Search (FTS over pages, records and
  sessions), the access rules, provenance and links cross projects; transactions (a page
  save, a session delete) must stay atomic; and one file is one backup. A project file
  per project would break every cross-project query and need `ATTACH` in every reader.
* **Format** (`archive_bundle.go`): a SQLite file, gzip-compressed as one file
  (`<project>-<UTC time>-<id8>.madoarc`). It holds the archived rows in the hub's own
  table layout (each table created from the hub's `CREATE TABLE` text), `event_blobs` with
  `refs` = the references the archive holds, `file_blobs(sha256, data)` with the upload
  bytes, and `manifest` (`format = mado-project-archive`, `version = 1`, the archive id,
  user, project, title, path, scope, dates, the sessions, pages and record ids, uploads
  whose bytes were already gone, and per table the row count and a hash).
* **Hashes.** A row's canonical bytes are its columns sorted by name, each a typed value
  (integer, real, text, blob, null), without a surrogate key (`kb_sections.rid`,
  `kb_events.id`, `session_notes_out.id`); `kb_event_sections.event_id` is replaced by the
  hash of its event's content. A table's hash is the sum of its rows' SHA-256 modulo
  2^256, so it does not depend on order and can be computed in batches. The tombstone
  also keeps the SHA-256 of the whole file.
* **What it holds.** Scope `sessions`: the project's sessions (primary project, §37.3) with
  their `session_opts`, events, cold chunks, shared blobs, uploads (rows and bytes),
  approvals, rules, plans, tool approvals and grants, demo lines, cwds, pending notes and
  knowledge scopes. Scope `all` adds the project's pages (§38.1) with versions, sections,
  item links, refs, attachments (rows and bytes; an upload another page still uses stays
  in the hub and is carried as a copy), read marks, positions, bookmarks, provenance
  events of those pages with their sections, the project's settings, and its records with
  their revisions.

### 38.4 Space

New databases are created with `auto_vacuum = INCREMENTAL` (set through a `VACUUM` of the
empty file, the only way in WAL mode). After an archive the hub runs
`PRAGMA incremental_vacuum(2000)` until the free list is empty, then
`wal_checkpoint(TRUNCATE)`; each step is short, so it is safe while the hub runs. A
database made before this keeps `auto_vacuum = NONE`: an archive frees pages inside the
file (reused by new rows; `free_inside` in the answer) but the file does not shrink until
`mado hub compact` (hub stopped: `VACUUM` with incremental mode, needs the file's size
free once). `VACUUM INTO` was not used: it writes a copy that the running hub could not
switch to.

Measured (`TestProjectArchiveRoundTrip`: three code sessions of 1,500 realistic
transcript lines each, a chat with an upload, two pages with an attachment and 60
issues): the database with its WAL went from 7,757,824 to 921,704 bytes; the bundle is
about 3.2 MB (the transcripts' images and compressed chunks do not compress again). The
dry run's estimate (the archived rows' `length()` sums, blobs that reach zero references,
upload bytes) said 4.3 MB: it leaves out index entries and page slack, so it is a lower
bound. On the scratch hub (small chats) 1.18 MB became 1.02 MB.

### 38.5 Archive, restore, delete

* **Dry run** `GET /api/kb/projects/{id}/archive?scope=all|sessions` → the sessions, pages,
  record and upload counts, rows per table, estimated bytes, the database size now, the
  date span, running sessions (they block it) and outside references: links from pages
  that stay to archived pages, and maps that place an item an archived page describes.
* **Archive** `POST …/archive {scope}` (`Archiver.Archive`): refused while a session is
  running (a code session not exited or detached, a chat turn running). Under the store's
  `bg` lock (the storage pass and the cold compactor wait), the rows are hashed, the bundle
  is written beside its final name, compressed, synced, decompressed again and every
  table verified against the manifest and against the hub's hashes, then renamed into
  place. Only then one transaction hashes the rows again (a change since refuses: nothing
  is removed and the message says to try again), deletes them (children first, sessions
  through `DeleteSession`'s own steps), writes the tombstone and `archived_refs`, and
  commits; upload bytes no row names are removed after the commit, then the space is
  reclaimed. A crash before the commit leaves the hub as it was and a complete bundle with
  no tombstone (restorable by file); a crash after it leaves at most spare upload bytes.
* **Tombstone** `project_archives(id, user_id, project, title, path, scope, state archived|
  restored|deleted, created_at, first_at, last_at, counts, bundle (a name in the archive
  directory), size, sha256, freed, restored_at)` and `archived_refs(user_id, kind
  page|session, ref, archive_id, title, path)`. The bundle is looked up by name in
  `[archive] dir` (default `archive/` beside the database), so the directory can move;
  a missing file shows "Bundle not found" and Restore is disabled.
* **Records' ids** are kept. A new record would take `MAX(id)+1`, which could be an
  archived id; when the archive holds the largest id, a high-water row (`user_id ''`,
  type `''`, deleted) keeps it taken, and the restore removes it.
* **Restore** `POST /api/kb/archives/{id}/restore` (or `mado hub project restore --file`):
  checks the file's SHA-256 against the tombstone, decompresses it, checks format,
  version and owner, verifies every table, writes the upload bytes, then in one
  transaction refuses when a session id, a page id or path, a record id or the project's
  settings exist again (409 with the list, e.g. "the path Projects/x/Notes is taken by page
  y"), inserts the rows with their ids (fresh surrogate keys, provenance sections remapped),
  adds the blob references, and marks the tombstone restored. A restored archive restores
  again as a no-op. A table the bundle names that the hub lacks, or a column, refuses it.
* **Delete for good** `POST …/delete {confirm: <title>, bundle}`: scope `all`, the typed
  title must match; with `bundle` a bundle is written and verified first (restorable by
  file, not listed), without it the rows just go. The tombstone stays as `deleted` (title,
  dates, counts) and nothing points at it.
* **Outside references.** Links from pages that stay are not rewritten: a link to an
  archived page opens a notice "archived with the project … on …" (`GET
  /api/kb/archived/page/{id}`) instead of "not found"; a map node whose page was archived
  shows as having no page until the restore (the item and its placements are shared, so
  they stay). The dry run lists both before anything happens. Provenance events of pages
  that stay may name archived sessions; `archived_refs` resolves them.
* **UI.** The project panel has "Archive or delete": the scope (Everything, Chats only),
  the dry run, Archive, and Delete for good behind the typed title with "Write a bundle
  first". The home lists Archived (title, archive date, span, counts, bundle size, Restore)
  and its search finds archived projects by title. After an archive or a restore the
  offline store's page lists are dropped so the views read them fresh.
* **Model access.** None: these are owner actions in the browser and the CLI, never tools.
  Audit rows `project_archive`, `project_restore`, `project_delete`.

### 38.6 CLI

`mado hub project list|plan|archive|restore|delete … --user <sub> [--config hub.toml]`
(`--scope all|sessions`, `restore <archive-id> | --file <bundle>`, `delete --confirm
<title> [--bundle]`, `list --all`) and `mado hub compact`. They open the database
directly like the other hub subcommands; the CLI cannot see a chat turn in progress, so
use it on an idle project or with the hub stopped.

### 38.7 Not archived

Usage rows (budgets and the usage page count them), audit rows, `kb_sessions`
registrations, vault releases, inbox digests, chat digests (records without a project),
items, maps and placements (shared across projects), provider rules naming a page, import
bookkeeping (`kbimport_*`), and the ingest bookkeeping of external sessions: their files
stay tombstones as on a delete (§34.7), so a restored external session does not continue
from its file; later lines start a new session.

### 38.8 Left out and not verified

* No per-record or per-type purge beyond the project's; no partial restore; no merge of
  a conflicting restore; no scheduled archiving.
* The hashing, the final check and the delete take the database's single connection in
  short batches and one transaction; the whole archive request of the seeded test (7.8 MB)
  took 0.15 s. A multi-GB project was not measured.
* Not run against a database in `auto_vacuum = NONE` at production size; `mado hub
  compact` was run only on a test database.
* Checked with the hub tests, the CLI test and headless Firefox on a scratch hub at 1440
  px; not on a phone.

## 39. Work items, attempts and the basis of statements (M35, decided 2026-12-04)

The owner works on projects through many short sessions. Their state lives in records the
sessions read and update, not in chats; a session is disposable. And what the knowledge
base says carries its basis, so a later session can tell a measurement from a belief and a
correction never erases what was believed. The design follows the premise at the top:
facts stamped by the system, few rules, no thresholds. §36 is used on another branch, §37
and §38 are here, so this is §39. The approved mock-ups are `work-items.html` and
`basis.html` (variant 2, section level) in `mado-map-mockups`.

### 39.0 The guide file

Every text a model reads about this (tool descriptions, the one sentence on records, the
attempt note, the brief template, the hint after a patch, the draft prompt) was in
`internal/hub/guide.go`; since 2026-12-04 it is in `internal/prompts` (`work.go`,
`digests.go`) with every other model-facing text, each rule with its reason. The sentence
on records:

> Records are notes from earlier sessions, each with its basis and the date it was last
> checked. Code and fresh measurements outrank them. If they disagree, trust the code or
> measurement, write a correction with a link to your evidence, and do not edit the record
> silently.

It goes with the context note of §37.3 (once, with the first message, turn-scoped) and in
`guide topic=workflow` (until 2026-12-07 in `kb_correct`'s description); `guide topic=basis`
has the vocabulary.

### 39.1 Decisions

* **One generic `work` type, `issue` as its alias** (`internal/records/builtin/work.toml`).
  kind (issue, task, investigation, design; all treated alike), number, title, status (the
  `issue` values: planned, active, waiting, done, merged, closed), summary, next_step,
  blocker, links, updated, adopted (the adopted attempt), and the issue kind's optional
  fields (theme, upstream_issue, upstream_prs, local_prs, bounty, bounty_amount).
  Project-scoped. Two parallel types would split every list and table; one type with a
  kind keeps them one.
* **An attempt is a record** (`attempt.toml`, project-scoped, `managed`): item, session_id,
  session_kind, approach, status (ongoing, adopted, dropped, inconclusive), brief (the exact
  text the session was given), and the summary as fields: goal, outcome, verified
  (statement and evidence each), inferred, changed (old, new, evidence, correction id),
  dead_ends, next_step, artifacts; summary_by (session, hub, person), summary_at, model,
  machine, cwd, started_by, decision_note. The record's time is the start; its
  `source_session_id` is the working session, so the transcript stays linked and is never
  replaced by the summary.
* **Managed types.** A built-in may say `managed = true`: the generic record tools refuse to
  add, change or delete its records; a session writes its own attempt with `record_write
  type=attempt` (§39.3); the person's API and the hub write them. User types cannot be
  managed.
* **Corrections keep history; a plain patch is accepted.** A `page_write op=patch` that
  changes an Observed section saves (page versions keep the old text, §33.3) and its result
  points at `op=correct` for an overturned statement. Refusing would block wording fixes, and a
  correction recorded from a diff cannot tell a typo from an overturned fact; the explicit
  correction is the one that raises review flags.
* **What the system knows is not page text.** The section's label and the facts the writer
  knows (date of the observation, commit, environment, dependencies) are attributes; who
  wrote it when (provenance, §33.8), re-verifications, corrections and flags are tables.

### 39.2 `issue` → `work`

`records.Migrate` moves records stored as `issue` to `work` with `kind: issue` and a
revision by `job`, so the history shows the move; it runs again harmlessly. A user who has a
type of their own named `issue` or `work` keeps their records as they are. The name `issue`
stays an alias (`records.AliasOf`): `Store.Type` returns `work`, an add sets `kind: issue`
unless given, a query or an embed of `type:issue` reads the work items of kind issue (and
any record still stored under the name), and no new user type may take the name. Existing
`type:issue?…` tables keep working.

### 39.3 Tools (the hub tools, §35.1)

Since 2026-12-07 work items and attempts go through the general tools (the earlier
`work_*`, `attempt_update`, `session_start` and `session_status` are alias names, §35.2).
Under the access labels of the two types; not with scope none or unrecorded, not in a
restricted scope that leaves out `work`. `guide topic=work` describes them.

| call | does |
|---|---|
| `record_query type=work {project?, where?, q?, limit?}` | the items (default: the session's primary project; `*` all), one line each: `record:N [kind] title \| status`, next step, blocker, due, attempts (n, ongoing), updated; `where` filters fields (`{"kind": "task", "status": ["planned","active"]}`) |
| `read record:N` | an item with its attempts in time order, summaries only; for an attempt's id, that attempt in full with its brief |
| `record_write op=add\|update type=work` | create (project defaults to the session's; `""` = the inbox) or change an item; the hub stamps `updated` and the session |
| `record_write type=attempt` | the session's own attempt, found by the session: summary fields only (`data`); status only ongoing or inconclusive; `item` + `approach` opens one for a session that has none; an id of another session's attempt is refused; the hub stamps summary_by, summary_at and the model |
| `propose kind=session` | asks the owner to start a session on an item (§39.4) |
| `read session:ID` | a session's state and its attempt summary, not its transcript (the concierge's read of a session it started shows its own view, and `session:` lists them) |

`page_write op=verify` and `op=correct` are the basis tools (§39.7).

### 39.4 Starting a session from a session

`propose {kind: "session", session_kind: chat|code, item, approach, brief, machine?, cwd?,
profile?, model?}` (until 2026-12-07 `session_start` with `kind`).
Machine and directory default to the project's settings (§37.3), a chat's backend, profile
and model too. The result is always an approval card (§31): kind, item, approach,
machine and directory (or backend), profile, model, and the full brief as its text (at
most 4000 bytes, so the card shows it whole). The request has no grant key, so no grant,
rule or `auto_allow_all` covers it (tested). The card has Approve, Edit and Reject: Edit
opens the brief, machine and directory, and `POST /api/approvals/{id} {"decision":"approve",
"edit":{…}}` replaces the request's continuation and card before it runs (a handler that
implements `Edit`; audit `approval_edit`). On approval the hub creates the session with
the item's project as its primary project, the attempt record (status ongoing, the brief,
machine, cwd, model, started_by), adds the attempt to the context note ("This session is
attempt N on item M …; before you stop, write your summary with attempt_update …"), and
sends the brief as the first message the way a typed message goes (`sendText`: the context
note of §37.3 included). The caller gets `session_id` and `attempt_id` only, in the outcome
note. There is no waiting, no orchestration and no fan-out helper. `[work] starts_per_day`
(default 5) caps the requests one session makes per day in the owner's zone (rejected and
expired ones do not count; old `session_start` rows count too); over it the tool refuses
and says so. Audit
`work_session_start`.

### 39.5 The hub's draft

When an ongoing attempt has no summary (`summary_by` unset) and its session stopped (exited
or detached, or quiet for `[records.digest] idle` and not running), the digester (§29.10)
drafts one with its model from the transcript (`render.Blocks`, no tool payloads, secrets
redacted), never from an earlier summary: `attemptDraftPrompt` asks for goal, outcome,
verified (with the transcript's evidence), inferred, dead_ends, next_step; a verified entry
without evidence moves to inferred. The record gets `summary_by: hub` ("Drafted by the
hub"); a session's or a person's summary is never replaced. The owner pays (usage kind
`chat_digest`), the budget is checked, a failure waits 10 minutes. Without
`[records.digest] model` there are no drafts.

### 39.6 API and UI

```
GET  /api/kb/projects/{id}/work      {items: [V + attempts, ongoing]}
GET  /api/work/{id}                  {item: V, attempts: [V], sessions: {id: {title, state, kind, machine}}}
GET  /api/work/{id}/brief            {brief, machine, cwd, chat_backend, chat_profile, chat_model}
POST /api/work/{id}/start            {kind, approach, brief, machine?, cwd?, …} → 201 {session_id, attempt_id}
POST /api/attempts/{id}/decide       {decision: adopt|drop|reopen, note?} → V  (adopt sets the item's adopted)
```

Items and summaries are edited through `PATCH /api/records/{id}` as the person's revisions
(the editor sets `summary_by: person`). The owner's own start from the form runs at once:
they are the one who would approve it. Audit `attempt_adopt|drop|reopen`.

`views/work.js`: on a project page the Work block follows the summary: kind chips, a status
filter (Not done, All, each), sortable headers (ID, Title, Kind, Status, Next step ·
Blocker, Attempts with a dot for ongoing ones, Updated), "+ Work item". A row opens the
item's side sheet (rendered on the body, beside the conversations panel): its fields, Start
session, Edit item, Ask about this item, the compare table when two or more attempts are
ongoing (approach, outcome, verified, next step, Adopt and Drop per column), and the
attempts in time order with their fields, "Open session", the brief, the marker (Summary by
the session, Drafted by the hub, Edited by you), Edit, Adopt, Drop or Reopen. The Start
session form prefills the brief from the item and earlier attempts with the template, and
"Use a new git worktree and branch for this attempt." as an editable note sent with the
prompt; nothing about worktrees is automated. The `session_start` card has Edit and, once
done, a chip linking the session it started. Strings are in `locales/*_work.js`.

### 39.7 The basis of statements

* **Vocabulary** (`docs/page-vocabulary.md`, "Basis of statements"): `data-basis` =
  settled | observed | hypothesis on a section or the article (the page's default);
  `data-observed` (a date), `data-commit`, `data-env`, `data-depends` (space-separated) on
  an observed section. The checker validates them (code `basis`). A section's label is its
  own, else its parent section's, the article's, then the nearest folder default
  (`kb_folder_basis`, set in the folder listing; e.g. textbooks settled, projects observed).
* **Facts the system stamps.** The observed date is the attribute, else the date the
  section was last written; the session is the one that wrote it (provenance). No count,
  no expiry, no colour by age.
* **Re-verification**: `page_write {op: verify, page, section, evidence}` or `POST
  /api/kb/pages/{id}/sections/{sid}/verify` stamps the time, the session (or the person)
  and the evidence (`kb_verifications`). `last_verified` is the newest, apart from the
  edit time.
* **Correction**: `page_write {op: correct, page, section, was, now, evidence, html?,
  version?}` replaces the section as `op=patch` would (when html is given) and records `kb_corrections` (was,
  now, evidence, session, actor, the section's version, time); the person's form posts to
  `…/corrections`. Every section of another page whose HTML links `page:ID#section` gets
  a `kb_basis_flags` row (open). The session's attempt, when it has one, gets the change in
  its `changed` list with the correction id. Only explicit corrections raise flags.
* **Review**: `GET /api/kb/review[?project=&state=all]` lists the flags with the
  correction; `POST /api/kb/review {page, section, correction, state: holds|open}` ("Still
  holds"). `GET /api/kb/projects/{id}/corrections` lists a project's corrections.
  `GET /api/kb/pages/{id}/basis` gives a page's labels, facts, re-verifications,
  corrections and flags for the page view.
* **Reader view** (`read page:…`, the person's Model's view): `ReaderOptions.Tags` appends
  `[page default observed]` to the title and per section `[settled]`, `[hypothesis]`,
  `[observed 2026-11-20 9f3c2e1 P300; re-verified 2026-11-28; depends sfpu_add.h]`,
  `[corrected 2026-11-20: was "…"]`, `[basis changed: cites fpu#rounding, corrected
  2026-12-03 (was "…")]`.
* **UI** (`kb/page_basis.js`): the label chip and the ⚑ basis-changed chip by the heading;
  under it the facts line (Re-verified and Correct on hover), the Corrected strip (Was, Now,
  Evidence, session; earlier corrections behind History) and the flag with Open, Still
  holds and Ask a chat to fix; the rail has Corrections (the project's) and Review.
* **Tables** go with a page's delete and a project's archive (§38.3); folder defaults are
  the user's and stay.

### 39.8 Dates in prompts

| session kind | how it learns today's date |
|---|---|
| code session | Claude Code's own system prompt (the hub adds nothing) |
| Claude Code chat | `chat.DateLine` in the `<context>` block of a message when the owner's date changed (§35.5), turn-scoped |
| light chat, concierge | `prompts.DateLine` in a `<context>` block before the first user message of each of the owner's days (the runner stores it on the user event as `mado_context` with `mado_date`, replays it with that message and never shows it), so the system prompt is the same bytes across midnight; `prompts.ContextNote` in the system prompt says what the block is |
| chat digest | the day and zone in the user message (§29.10) |
| inbox digest | "Today is …" in its prompt (§23) |
| attempt draft | "Today is YYYY-MM-DD (Mon) (zone)" in the user message |
| a started session's brief | none added: the started session is a code session or a chat, which have their own |

Stored dates are absolute (`updated` and observed dates `YYYY-MM-DD`, times in ms or RFC
3339); the day is taken in the owner's zone (`[records] timezone` or their setting).

### 39.9 Archive and restore

Work items and attempts are records of the project, so §38.3 carries them. The basis tables
are added to the page tables of scope `all`; a restore brings corrections back with their
ids, so flags and attempts' `changed` entries still point at them. Tested by
`TestArchiveKeepsWorkAndCorrections`.

### 39.10 Left out

* **"The file changed in N commits since"**: a worker has file and git actions for the
  concierge (§20) but no `git log` or command execution the hub could call; adding one is a
  new frame and a worker change, not small, so the line is not built. The design when it is:
  a worker frame `git_count {repo, since_commit, paths}` answering the number, shown as a
  neutral fact beside `depends`.
* **Stage 3 orchestration**: waiting for sessions, fan-out of parallel attempts, automatic
  adopt. A smarter model does these with the tools above; a mechanism would fix today's
  workflow in place.
* **Time-based re-checks, counts of verifications, colours by age**: the date of the last
  check is a fact the model weighs; a threshold would be a rule that ages badly.
* **Recording corrections from a diff**: see §39.1.

### 39.11 Checked (M35 notes, 2026-12-04)

Tests: the migration and the alias (`internal/records/work_test.go`), managed attempts,
a session writing only its own attempt, `session_start` always asking (with a grant and
`auto_allow_all`), the edit before approval, the cap, the first message and the caller's
ids, byte-stable definitions across sessions and a project change, the hub draft from the
transcript, the API, the correction with history, flags, review and reader tags, and the
archive round trip (`internal/hub/m39_test.go`). End to end on a scratch hub with a fake
Messages API (tools in `mado-scratch/tools`: `start.sh`, `seed.py`, `flow.py`,
`modcheck.py`): the main-line chat read an item and called `session_start`, the card was
edited and approved in the browser, the started chat read the page, corrected a section
and wrote its attempt summary, the main line read it with `session_status`; the citing
pages were flagged and showed in Review. Headless Firefox at 1440 px and 500 px; not on a
phone, not with the real CLI.

### 39.12 One notion of task (2026-12-07)

The inbox's tasks and the digest's proposed tasks were rows of `inbox_tasks`, a second
notion of task next to the work items. They are work items of kind `task` now:

* `work` is `project_optional`: an item may have no project (`Query.NoProject` lists them);
  those are the inbox's. Defaults still take the session's or the page's project, so
  `type:work` tables in project pages are unchanged. The status `proposed` is added (enums
  only grow) for a task the owner has not accepted; `due` is a new date field.
* The inbox digest's `propose_task` (name and definition unchanged, for old workers)
  stores a work item: kind task, status proposed, the items as links `inbox:N`, source
  `inbox_digest:<id>`, editor job.
* At start the hub copies every `inbox_tasks` row without a work item (`source_ref
  inbox_task:<id>`) to one, with a revision by `job`: proposed → proposed, open → planned,
  done → done, dismissed → closed, body → summary, due, items → links. It copies nothing
  twice; the rows stay as they were (nothing is deleted).
* The inbox's Tasks tab is the Work view of the items without a project
  (`GET /api/inbox/work`), with the status filter "Not done" including proposed; the old
  task list and its accept and dismiss buttons are gone (the item sheet edits the status).
  `GET/POST/PATCH /api/inbox/tasks` still answer for the old rows.
* The chat digest's `tasks` stay strings in the digest (§29.10).
* **Node status and work items.** `map_write op=status` sets a project map node's
  verification or progress (§33.17): a fact about a concept on the map, shown on the map.
  A work item is a unit of work with its own state and attempts; a node may be what an
  item works on, but neither writes the other.

## 40. Theme and the Files tab (decided 2026-12-07)

### 40.1 Theme

Colours only, modelled on Obsidian's default theme; fonts, sizes and the map's hue formulas
are unchanged. The light page is pure white. The tokens are on `:root` (light) and
`:root[data-theme="dark"]` in `app.css`; `kb/map.css`, `kb/page.css` and `kb/nav.css` key
their dark values on the same attribute. Two tokens are new: `--faint` for line numbers and
idle dots (2.3:1 on white, never for text that must be read) and `--selection` for
`::selection`. The accent is violet, so the code-session kind and credentials (`--cred`)
moved to blue, where they do not read as links. `--ok` and `--warn` are darker than the
reference so the Running and Waiting chips reach 4.5:1 on their tints.

`TestThemeContrast` reads `app.css` and requires 4.5:1 for every text token on every
background and for the accent on the page, in both themes.

**The setting.** Light, Dark or System (the default), on the Settings page next to the
language. It is stored with the user (`users.theme`, `PATCH /api/me {theme}`, returned by
`GET /api/me`) and mirrored in `localStorage` (`mado.theme`); the SPA copies the user's
value to the device at start. `theme_boot.js` is a classic script in the `<head>` of the
shell (also the offline shell, the same document) and the login page: it runs before the
body is parsed, so the first paint has the right colours, and it sets `data-theme` on
`<html>` to the resolved `light` or `dark`, follows the system while the setting is System,
updates the `theme-color` meta and fires `mado-theme` on `window`. The CSS keys only on the
attribute; a media-query copy of the dark tokens would serve only a browser that runs no
script, where the SPA does not run either. Widget frames get the theme as CSS variables
from their parent (§33.18) and are sent new ones on `mado-theme`; the location map reads
the attribute. The manifest's colours are the light page's (a manifest cannot follow a
setting).

Colours left as literals on purpose: the search highlight (`mark`, yellow), the page-type
glyphs in `kb/nav.css` (a fixed palette, dimmed in dark), the scrims behind drawers and
dialogs (black at 30-35 %), the QR code's white ground, shadows, the movement colours of
the location map (`locutil.js`) and the warning and refuted tones of the maps (OKLCH,
§33.15).

### 40.2 The Files tab of a code session

A session with a machine (code sessions and digest jobs) gets two tabs under its title,
Transcript and Files. Files shows the working directory as a tree on the left and the file
viewer on the right; below 900 px one of them at a time (a file opens full width, "‹ Files"
returns). Chats keep their attachments as they are. This is a person's UI: the model gets
no new tool.

**Tree.** Folders load when opened (`fs_list`, one directory per request), directories
first, then names case-insensitively. `.git`, `node_modules`, `build`, `dist`, `target`,
`out`, `vendor`, `__pycache__`, virtualenvs and caches are greyed with "ignored" and closed
like every folder, still openable. A link shows with "→"; one that resolves outside the
allowed directories (or not at all) says "outside" and cannot be opened. The filter matches
the names already loaded, with their folders. A breadcrumb names the selected entry; arrows
move, Right opens, Left closes or goes up, Enter opens. A path link in the transcript opens
the Files tab with that file and opens its folders when it lies below the cwd. The viewer
is §27's (Markdown rendered, text with line numbers in `--faint`, anything else a download)
with Download and Copy path. "Changed in this session" marks are not built: the hub keeps
tool calls only as raw stored events, and deriving written paths from them is not cheap.

**Uploads.** An Upload button on the root and on each folder (always visible on a phone),
and files dropped on a folder (highlighted while dragged over). Each upload shows a
progress row; a refusal stays as a row until dismissed: the name exists, too large,
outside the working directory, a folder was dropped, or the worker is too old (the tab
then lists but offers no upload). The folder is listed again after an upload. Dropping a
file on a code session's composer puts it into `.mado/inbox/` below the cwd and inserts
`.mado/inbox/<name>` into the message.

Owner's decisions: writes only below the session's cwd; an existing name is refused (no
overwrite, rename or backup); one size cap, refusals above it; single-file downloads only.

**Frames.** Capabilities `fs_list`, `fs_write` and `fs_range` in the hello; without them
the hub answers 503 "too old", as the viewer does.

* `fs_list {request_id, session_id, path, cwd}` → `FSListing {path, entries[{name, kind
  dir|file|link|other, size, modified, target dir|file}], truncated}`. The scope is
  `fs_read`'s (§27.2: roots, cwd, home, lexical check and again after `EvalSymlinks`, no
  `.git/objects`); entries come from `ReadDir`, so links are not followed, and a link's
  target is reported only when it resolves inside that scope. At most 2000 entries
  (`proto.FSListMax`), then `truncated`.
* `fs_write {request_id, upload, session_id, off, data, last, abort}`; the first piece
  (`off` 0) also carries `cwd`, `dir` (absolute or relative to the cwd) or `inbox`, and
  `name`. The worker refuses a session without a cwd and a name that is empty, `.` or
  `..`, holds `/`, `\` or a control character, or exceeds 255 bytes. It opens the cwd as
  an `os.Root`, resolves the folder and the cwd with `EvalSymlinks` and requires the
  folder inside the cwd, then creates the file through the root with
  `O_CREATE|O_EXCL|O_NOFOLLOW` and mode 0644: an existing file, folder or symlink (even
  a dangling one) fails atomically with `exists`, and the root refuses any way out by a
  symlink or `..`, also one made between the check and the open. Only `.mado` and
  `.mado/inbox` are created, one level at a time through the root. Pieces must arrive in
  order; a gap, an abort, an error or two minutes without a piece close the file and
  remove it. The last piece's answer is `{path, size}`.
* `fs_read` gains `offset` and `chunk`: a worker with `fs_range` returns that piece and
  the whole file's size and time; the hub streams the pieces to the browser and ends the
  response early (a failed download) if the size, time or path changes on the way.

**How the bytes travel.** One WebSocket per worker carries the live session traffic too
(§34.3). Uploads and ranged downloads go in pieces of 256 KiB (`proto.FSChunk`), each
answered before the next is sent, so a live frame waits for at most one piece: about 3.5 s
on the 100 KB/s link of §34.3, against minutes for a whole file in one frame, which would
also exceed the worker's 16 MiB read limit and the writers' 15 s and 30 s write timeouts.
The worker sends download pieces on the bulk path (`sendBulk`), so a waiting live frame
goes first; the hub writes upload pieces under the worker connection's lock, between
which live frames are written. The cap is 32 MiB for an upload (`proto.FSUploadMax`; the
hub reads the body into memory and refuses a larger `Content-Length` before reading) and
stays 16 MiB for a download.

**API.** Owner only (404 otherwise), sessions with a machine (400 for a chat).

* `GET /api/sessions/{id}/files/list?path=<p>` → `{path, entries, truncated, cwd,
  upload_max, writable}`.
* `POST /api/sessions/{id}/files/upload?dir=<p>&name=<n>` (or `?inbox=1&name=<n>`) with the
  file as the body → 201 `{path, rel, size}`; 409 when the name exists, 413 above the cap,
  403 outside the cwd, 404 for a missing folder or cwd.

Audit rows: `file_upload` with `<session id> <path> <size> sha256:<hex>` (the hub hashes
the bytes it relayed), `file_download` and `file_view` as in §27.3. Refusals write none.

**Tests.** `internal/worker/fsfiles_test.go` on a real file system: traversal in the folder
and the name, separators and control characters, an absolute folder outside, `~`, a
symlinked parent leading out, a symlink (and a dangling one) at the name, an existing file
and folder, a missing folder and cwd, no cwd, the size cap, a gap and an abort (partial
file removed), 16 concurrent uploads of one name (exactly one wins), the inbox through a
`.mado` symlink that leads out, a listing with a symlink loop and a self link, listings
outside the scope, and the entry cap. `files_e2e_test.go` runs list, upload, refusal,
inbox and a ranged download through the real hub and daemon. `internal/hub/m40_files_test.go`
covers another user's session, a chat session, an old worker, the size cap before any
frame, the pieces, the inbox reply and the audit rows.

## 41. Everything through the folders: homes, view nodes, mounts, people (decided 2026-12-07)

The owner: everything should be reachable through the folders. The top-level folders are
data, not code (the owner's will be Projects, Knowledge, Courses, Reading, Thoughts,
People, Life, Inbox, and Archive for archived projects); the only names in code are the
mounts' defaults below, and the user can move or hide each of them.

### 41.1 The rule

**Content lives in the tree; settings stay outside it.** A page, a session, a work item, a
map, a person, a meeting, the day's records: each is reachable by walking the folders.
What configures the app (Settings, Usage, Model access, Audit, the admin pages) is not
content and sits in the user menu. The sidebar keeps what is an action or a queue, top to
bottom: New chat, New code session, Today (one tap for the daily log); then compact rows
Home, Pages (the tree) and Approvals, whose count badge appears and the row turns bold while
something waits; then the search box and the recents, which scroll on their own. Without the
knowledge base there is no tree, so those rows are Home, Approvals, All sessions and Records,
and Inbox joins the buttons. The drawer (narrow windows) and the explorer's overlay are the
same sidebar in the same order. The reading order (`/kb/reading`,
now titled Unread) is reached from Home's Continue reading ("All unread"), not from the tree,
because the owner's `Reading` folder is content about other people's writing.

### 41.2 A session's home

A session belongs to at most one folder, its home (`session_opts.home`, a folder path; ""
is unfiled). It generalises §37.3's primary project:

* A project session's home is its project's folder (§38.1), followed live: a moved
  project page takes its sessions along. The column is still written, so the backfill at
  start (`backfillHomes`: project sessions without a home get their project's folder) and
  later filters see it.
* Filing a session under a project's folder makes it the project's session; any other
  folder clears the project. Work items, attempts and the archive stay project-only and
  read `session_opts.project` as before.
* API: `POST /api/sessions` takes `home` (ignored when `project` is given; the new-session
  forms pass `?home=`); `PATCH /api/sessions/{id}` takes `home` (audit `session_home`);
  `project` keeps working and sets the home too. Session views carry `home`. A resumed
  session keeps project and home.
* **The context note** for a folder home (no project) names the folder as the search prefix
  and, when the folder has an index page, that page (read it, nothing pasted). The index
  page is the simplest existing notion: the project page of a project folder, else the page
  named like the folder inside it (`Courses/cs6290/cs6290`, the same shape as
  `Projects/x/x`). `ContextFolder` now reads "Folder: … (use it as the prefix for search)",
  which serves both the project and the folder case.
* UI: the session panel's Project select became a Folder select (Unfiled and every
  folder). The sidebar's recents group by home: projects first, then the other folders, each
  in the order of its most recently active session (the session's newest event, kept in
  `sessions.last_activity_at` and sent as `last_activity`), Unfiled last; a group's heading links to the project
  page or the folder's Sessions node, its + starts a chat there; collapsing works as in §37.5.
  A folder listing has "Chat here".

### 41.3 View nodes and mounts

The explorer's tree shows, besides folders and pages, view nodes: rows with their own glyph
that open an existing view in the centre (`views/tree_nodes.js`; the model is
`viewNodes` in `kb/tree_model.js`, checked by `tree_model_test.js`). They are not pages: not
counted, not filtered, not searched.

| node | where | opens |
|---|---|---|
| All sessions | the root | the sessions view (§34.11) |
| Sessions | every folder some session calls home, and every project folder | the folder's sessions with New chat and New code session for it |
| Work | a project folder | the Work block (§39.6) |
| a map | its folder (below); a project's map in its folder | the map view |
| Today, Records, Location | the Life mount | `/day`, `/records`, `/location` |
| Inbox items, Work without a project, Unfiled sessions | the Inbox mount | the inbox, the work items without a project, sessions without a home |

Folders without sessions show no Sessions node (their listing has Chat here). A mounted or
session-only folder appears in the tree even when it holds no page. A folder listing shows
its view nodes as links above its pages.

**Routes.** `/kb?folder=<path>&view=<v>[&id=<x>]` (`view` sessions, work, map, today,
records, location, inbox, unfiled; `id` a map or project, or the day or inbox tab, whose
moves stay in the tree). The tree highlights the node; back, forward and reload work
because the state is the URL. The old routes (`/sessions`, `/records`, `/day`, `/inbox`,
`/approvals`, `/kb/reading` …) are unchanged.

**The folder of a map.** A map belongs to the folder set in its settings (the map admin's
Folder field; `kb_map_folders(user_id, map_id, folder)`, `PUT /api/kb/maps/{id}/folder`,
"" returns to the derived one), else to the deepest folder that holds every page describing
an item placed on it, else to none. A map with no folder is listed under the Maps mount.
`GET /api/kb/maps` adds `folder`, `folder_set` and `nodes`. The Folders/Maps switch above
the tree is gone: maps are nodes in their folders, and the Maps mount lists every map with
its folder, node count and understanding tally.

**Mounts.** A mount shows a view at a folder path; the folder can still hold ordinary pages
and subfolders (`People/Meetings/…`, `Life/Health`, unsorted pages in `Inbox`), each with
their own Sessions nodes. Per user, in `users.mounts` (JSON view → path, "" hides), with
these defaults; `GET /api/me` returns the effective list, `PATCH /api/me {mounts}` changes
it, and Settings has a Folders card. A mount whose feature is off is not returned.

| view | default | shows | needs |
|---|---|---|---|
| people | People | the person records with their last meeting | records |
| life | Life | Today, Records, Location nodes | records |
| inbox | Inbox | Inbox items, Work without a project, Unfiled sessions | the inbox |
| archive | Archive | the archived projects (§38.5) with Restore | |
| maps | Maps | every map; maps without a folder as nodes | |

**The order of the top-level folders.** Per user, in `users.folder_order` (a JSON list of
top-level folder names, '' for the default); `GET /api/me` returns the effective list as
`folder_order`, `PATCH /api/me {folder_order}` sets it (names without `/`, no duplicates, at
most 200; `[]` returns to the default). The default is `folderOrderDefault` in `hub/nav.go`;
its mount names stand for the top folder of the mount's path, so a moved mount keeps its
place. Folders in the list come first in that order, names that do not exist are skipped,
the rest follow in name order (`orderTop` in `kb/tree_model.js`). It applies to the
explorer's tree, the home's compact tree and the folder pickers (a session's folder, the
search scope); sub-folders keep their name order, and the sidebar's recents stay grouped by
recency. Settings' Folders card lists the top-level folders with up and down buttons (the
moved folder's button keeps the focus). The SPA mirrors the list in localStorage
(`mado.folder_order`), like the theme, so the tree keeps its order offline.

**Offline.** The tree, folder listings and kept pages draw from the offline store as before
(§37.4); map nodes open the stored map. Every other view node, and a mount's list, needs the
hub: shown disabled (and the centre says so) while offline.

### 41.4 People and meetings

* **`person`**, a built-in record type (`internal/records/builtin/person.toml`): name,
  reading, organisation, title, contacts (kind, value), met, tags, notes. Default access
  label `ask` (`kb.DefaultTypeLabels`), like the health and location types.
* **`meeting`**, a page type (`internal/kb/pagetypes/meeting.toml`): 概要, 話した内容,
  次にやること, optional 出典; header properties 日付, 場所, 参加者. People are linked with
  `<a href="record:N">` in the header (the page vocabulary gains `record:N` links anywhere).
* **The index.** Record links are collected into `kb_refs` with kind `record` (the header's
  under section ""), filled at save like the other refs, so "pages that link person N" is
  one indexed query (`kb_refs_ref`); a meeting's date is its header's 日付, read from the
  page's HTML for those pages only. Cost: one row per link per page, no new table.
  `GET /api/kb/records/{id}/pages` lists them (meetings by date, newest first) and the record
  editor shows them as "Pages that link here"; `GET /api/kb/people` returns the people with
  their meeting count and last meeting date for the People mount.
* **A header-only edit now saves.** Before, a save that changed no section was dropped as
  "no change" even when the title or a header property changed; a changed header now counts.
* **Labels.** There is no folder-level label, so a page created under the People mount
  without a label gets `ask` at creation (`mountLabel`); a page moved there keeps its label.
* **Models** use `record_write`, `page_write`, `search` and `read`; `guide topic=people`
  (`prompts.GuidePeople`) says how. The tool definitions are unchanged.

### 41.5 Left out and not verified

* No per-type record nodes under Life (Records links to them); no drag and drop of sessions
  onto folders; no folder rename that moves stored homes of non-project sessions.
* Checked with the hub tests, the tree model checks in Firefox and on the scratch hub in
  headless Firefox at 1440 px and 500 px, English and Japanese; offline behaviour of the view
  nodes was not exercised, nor a real phone.

### 41.6 Page lists and header properties (2026-12-08)

The owner: progress and status tables should not be pasted into pages as text; mado shows
them itself. So the status lives once, in each page's header (状態, 期間, a meeting's 日付),
and mado lists it.

* **The index.** At every save the header's `dt`/`dd` pairs go into `kb_refs` (kind
  `property`, section "", ref the name, title the value text), beside the record links of
  §41.4, so listing a folder's statuses is one query, not a parse per page. No new table or
  column. Pages saved before are filled at start (`BackfillPropertyRefs`, logged as `kb:
  header properties backfill pages=N`; pages already indexed are skipped). The home's
  project cards still read 状態 from the page's HTML (one page each).
* **Values are free text** and sort as text with empty values last; no page type defines an
  order of statuses, so there is none (a smarter model writes consistent words; no enum).
* **The folder listing** (`FolderView`) is a table: the sub-folders first, each with its
  index page's 状態 and 期間, its page count, the open work items when the index page is a
  project (`open_work` in `GET /api/kb/projects`: proposed, planned, active, waiting), the
  newest change and the unread count; then the folder's pages with type glyph, title and
  lead, 状態, 期間, 日付, last change and unread. Empty columns are hidden; a header click
  sorts both tables. `GET /api/kb/pages` carries each page's `props`, so the listing works
  offline from the stored list. The model is `listRows`, `sortRows`, `shownCols` in
  `kb/tree_model.js` (checked in `tree_model_test.js`), the table `kb/page_list.js`.
* **The embed.** `<figure><div data-pages="FOLDER?type=…&amp;sort=…&amp;cols=…"></div>
  <figcaption>…</figcaption></figure>` (docs/page-vocabulary.md, "Page lists"): FOLDER is
  `.` for the page's own folder, `./SUB` or a path; `recursive=1` adds sub-folders; the page
  itself is left out. The checker validates the reference; `GET …/records` resolves it under
  the key `pages:REF`, so it is cached offline with the record tables; the page view renders
  a sortable table of links. A model's reader view gets a compact table (at most 30 rows and
  the count, `page:ID` per row): `never` pages are absent, `ask` pages show their title only.

### 41.7 Done sessions (2026-12-15)

The owner marks a session done when nothing more is expected of it; the recents keep only
what is still open.

* **The mark** is `session_opts.done_at` (Unix ms, 0 = not done), for every kind of session
  and independent of its state. Only the owner sets it: `PATCH /api/sessions/{id}
  {"done": true|false}`, the switch in Details ("Mark done" / "Reopen") or the button on a
  session start card (below). Nothing marks a session by time or by itself.
* **A message clears it.** A send the owner makes through `POST …/send` (hub chat, Claude
  Code chat, code session) clears the mark after the message went out; the owner's Resume
  starts the continuation without it, a scheduled resume (§26.2) carries it over. Worker
  events, approval notes and the model's own turns leave it alone. A change goes to the
  session's open pages as an SSE `session` event `{id, done}`.
* **The sidebar** shows each group's done sessions in a sub-section at the end of that
  group, under its live rows, labelled `done` with the count and indented one level. It
  is closed by default, remembered per group (`:done:` + the group key in
  `mado.side.collapsed`), open while the current session is in it or a search is typed,
  and hidden with its group. Groups keep their order over all sessions, so a project
  whose sessions are all done stays with only its `done` sub-section. Without folders the
  flat list has one `done` section at the bottom.
* **The approval card.** An approved session start (session_start, or propose kind
  session) that ran shows "Mark this chat done" on its card in the calling chat; the button
  only sets the mark on that chat. It runs no turn and the outcome note is unchanged.
* **The work item.** A session started from a work item is titled by its approach alone
  (sessions titled `#N approach` before keep their titles). The list and single session
  views carry `item`, the work item of the session's attempt, read for the whole list in
  one query over the attempt records by source session. Details shows it as `#N`; in the
  sidebar it is only in the row's tooltip.
* Checked with the hub tests and in headless Firefox on a scratch hub with the local login
  and a fake Messages API (English and Japanese, 1440 px); phones were not exercised.

### 41.8 Session titles on request (2026-12-15)

A session's subject drifts; the owner retitles it from Details, optionally with a suggestion.

* **The title field** in Details (also for terminal sessions) saves through `PATCH
  /api/sessions/{id} {"title"}` like the top bar's click-to-rename, which stays.
* **Suggest title** calls `POST /api/sessions/{id}/title/suggest` and puts the answer
  `{"title"}` into the field; nothing is saved until the owner presses Save. Nothing retitles
  a session by itself.
* **Input**: the session kind, the current title, the attempt's approach and outcome when
  the session has one, the first user message (at most 1.5 KB) and the newest messages
  (from the last 400 events) that fit, about 10 KB of transcript in all, built with the
  digest's line format and secret redaction. Any kind of session qualifies, but an
  unrecorded one is refused before anything is read.
* **Model**: the `[records.digest]` model (prompt `prompts.SessionTitle`, `max_tokens`
  2048 for a reasoning model's thinking). The answer's first line is kept without quotes,
  label, `#N` prefix or final period, cut at 120 runes. Usage is recorded under the kind
  `session_title`, paid by the owner like the digest. Without a digest model the endpoint
  answers "not configured", and `GET /api/sessions/{id}` reports `can_suggest_title`
  (false then, or for an unrecorded session) so the button is hidden.

### 41.9 Started sessions in the sidebar (2026-12-16)

The owner starts sessions from chats (an approved session start, §39) and must see later
which chat started what, to judge whether the chat can be marked done.

* **Data.** The attempt record of a started session has the session as its source and the
  asking session in `started_by`. `GET /api/sessions` and the single view carry
  `started_from`, the starter's id, from one query over the owner's attempts plus one over
  the owner's sessions. Both ends are mapped to the newest link of their resume chain (a
  Resume does not move the attempt, which stays with the first link), so a resumed child
  keeps its starter and a resumed starter keeps its children. A deleted starter, or one
  that is not the owner's, leaves no id.
* **Nesting.** Within one list of a group (its live rows, or its `done` sub-section; the
  flat list likewise) a session whose starter is in the same list is shown under it,
  children oldest first, recursively, indented at most two levels; starters keep their
  place. A child whose starter is elsewhere (another group, the other list, beyond the 200
  listed sessions) stays at the top level, its tooltip naming the starter when it is
  listed. While a search is typed the matches are shown flat, so none hides under a row
  that does not match.
* **Count.** A starter shows `d/n` at the end of its row: done children over all its
  listed direct children in any group, in the check colour when all are done. It only
  informs; nothing is marked done by it.
* The Details section planned first was dropped before it had a UI; the attempt card's
  "Mark this chat done" button (§41.7) stays as it was.

## 42. Share links and HTML/PDF export (decided 2026-12-21)

The owner can show a page or a session to someone without a mado account, and keep a copy
as an HTML file or a PDF. Both rest on one artifact: a standalone HTML document that needs
neither the SPA nor a login.

**Decisions.**
* *Push, never pull.* The hub renders a static snapshot and uploads it to a static file
  host; nothing outside reaches the hub. The host is a plain web server over a directory
  (a VPS on the tailnet is the intended one).
* Every share is a fresh snapshot with a new random id (24 of `[a-z0-9]` from
  `crypto/rand`). There is no expiry and no update in place: publish again for a newer
  state. The owner lists the shares and revokes them.
* Creating, listing and revoking are owner-only browser actions on `requireAPI` routes.
  No hub tool shares anything (`TestShareIsNoTool`), like the archive actions (§38.5).
* A session's export holds the main thread's human and assistant prose. Tool calls and
  results, and the images tools generated (shown as the assistant's), are added only when
  the owner asks for them (`options.tools`). Thinking, subagents (`parent_tool_use_id` or
  an imported line's `isSidechain`), system lines, mado's notes to the model (which may
  carry approved restricted reads), `isMeta` and compaction lines and user text made only
  of Claude Code wrapper tags are left out. Known secret patterns are masked (the chat
  digest's `redactSecrets`); the rest is published as written, so the dialog asks the
  owner to read the preview. A link stays only when it is an absolute http(s) URL outside
  the hub; file path, relative and in-page links become plain text. Owned attachment
  images are inlined as `data:` URIs (5 MB each, 25 MB in all); other files show their
  name, and remote or inline images an "image omitted" note.
* A page's body comes from the browser: the SPA already renders pages (formulas, maps,
  diagrams, record tables), so it sends the rendered body fragment and the hub only wraps
  it. A session's transcript is rendered by the hub (`render.Blocks`, `render.Markdown`).
* PDF is the browser's print of the preview tab (`@media print` in `share.css`); the hub
  makes no PDF.

**Formats** (`internal/share`). `Build` writes the plaintext document: a strict CSP meta
(`default-src 'none'; style-src 'unsafe-inline'; img-src data:`, no script at all),
`share.css` and `page.css` inlined, and `<main class="share share-page|share-session">`
with the title and the snapshot time. This is what the owner previews, prints and
downloads. `Seal` makes the published file from it: a small shell whose only script is an
inline decrypt script allowed by its CSP hash. The payload is AES-256-GCM over the gzipped
JSON `{t, c, b, l}` (title, css, main HTML, lang). Without a password the 32-byte key goes
into the link's fragment (`#k=`, never sent to the host); with one the key is
PBKDF2-HMAC-SHA256 (600 000 iterations, random 16-byte salt, both in the shell) and the
link has no key. The script uses WebCrypto and `DecompressionStream`, then sets the title
and injects the HTML; it says so when the key is missing or wrong, the password is wrong,
or the page is not on https. The shell has `noindex` and `no-referrer`. A host that only
serves the files learns nothing but sizes and times. A host that served a modified shell
could capture the key or the password as the reader opens the page, so the host must be
one the owner controls.

**Flow.** `POST /api/shares/preview {kind, ref, title, html, options}` builds the document
and keeps it in memory under a token (owner-bound, 15 minutes, eight per user, 256 MB
across users) with the warnings the owner should see: the page's effective view label
(`label_ask`, `label_never`), or for a session `scope_unrecorded`, `restricted_reads`
(approved read grants) and `vault_releases`; for both, `private_links` when the body
links to a tailnet, single-label, local or private address. `label_never`,
`scope_unrecorded` and `vault_releases` need an extra confirmation. A page list embed
leaves out pages whose own label is not normal (`pages_hidden`). `GET /share-preview/{token}` serves it with
`Content-Security-Policy: sandbox; ...` and `no-store` (`?download=1` as an attachment).
`POST /api/shares {token, password}` seals exactly the previewed bytes, stores the row as
`uploading` and uploads in the background; the row becomes `live` or `failed` with the
error, and a restart turns rows left `uploading` into `failed`. `DELETE /api/shares/{id}`
removes the directory on the host: `revoked` (the stored key is cleared), or
`revoke_failed` with a 502 so the UI can say the file may still be public.
`POST /api/shares/check` compares the host's directories with the live rows and deletes
nothing. The `shares` table keeps the key of a share without a password so the list can
show the whole link; the audit log (`share_create`, `share_revoke`) never holds it.

**Config.** `[share]` with `base_url` (https, or a loopback host for tests: WebCrypto
needs a secure context), `target` (`dir:/abs/path` or `sftp://user@host[:port]/abs/path`),
`key_file`, `known_hosts_file`, `timeout` (60s) and `max_mb` (32, one published file).
Without a target publishing is off: `GET /api/shares` says `enabled: false` and publish,
revoke and check answer 404, while preview, print and download work as with a host.

**Why SFTP through the system client.** It needs only an ssh account on the host, no
daemon or API of ours there, and adds no Go dependency. The hub runs `sftp -b -` with
`BatchMode`, `IdentitiesOnly`, the configured key and strict host key checking; the batch
is built from validated ids and paths only, and each file is uploaded to a temporary name
and renamed into place. A delete ignores missing entries and then lists the directory to
confirm the id is gone.
