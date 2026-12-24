# mado

A self-hosted base for a personal AI assistant. One hub on your own server (one SQLite
database) holds your Claude Code sessions on many machines (also sessions whose models are
open-weight models behind vLLM / SGLang / llama.cpp), your chats, a knowledge base of pages
and maps, and a life log of records. You and the models read and write the same records;
only what a model is given as input leaves the host. Spec: `DESIGN.md`. Verified CLI facts:
`docs/claude-code-facts.md`.

<p align="center"><img src="docs/img/home.png" width="860" alt="Home: search, project cards, where reading stopped and the folder tree"></p>

| | |
|---|---|
| <img src="docs/img/page.png" alt="A knowledge page with the basis of each section"><br>A knowledge page: each section says what it rests on | <img src="docs/img/map.png" alt="A knowledge map"><br>A knowledge map of one subject |
| <img src="docs/img/project.png" alt="A project page with its work items"><br>A project: its page, work items and conversations | <img src="docs/img/records.png" alt="Weight records as a chart and a table"><br>Records: a chart and a table per type |

Sample data from a scratch hub (`mado hub kb-fixtures`). On a phone the same views fold
into one column ([screenshot](docs/img/mobile.png)).

What it does:

* Remote control of Claude Code sessions from the browser or a phone: approval cards,
  permission modes, Web Push notifications. [Web UI](#web-ui),
  [Approvals](#approvals-and-notifications)
* Chats that run on Claude Code on a worker (or on the hub's own runner) with the hub's
  tools only. [Chats on Claude Code](#chats-on-claude-code)
* Knowledge pages in a checked HTML vocabulary, each section marked with its basis
  (settled, observed, hypothesis) and corrections kept as history. [Knowledge pages](#knowledge-pages)
* Knowledge maps: items laid out on a stable grid, coloured by understanding or
  status. [Knowledge maps](#knowledge-maps)
* Projects with work items and the attempts sessions made on them. [Records](#records)
* Records as a life log (weight, meals, people, chat digests, your own types) and a
  location history on a self-hosted basemap. [Records](#records), [Location history](#location-history)
* An inbox for feeds, pushed messages, Slack, mail and GitHub notifications, turned into
  digests and task proposals. [Inbox](#inbox)
* A Files tab on code sessions: browse, download and upload in the working directory. [Web UI](#web-ui)
* Offline reading of pages, maps and pinned conversations on a phone (PWA). [Knowledge views](#knowledge-views)
* Profiles that route Claude Code to other models through the worker's router, with role
  split and mado auto mode. [Profiles](#profiles)
* Usage per model and monthly budgets. [Usage and budgets](#usage-and-budgets)

One binary, `mado`:

| command | runs on | what |
|---|---|---|
| `mado local` | one computer | hub and worker in one process, loopback only, no IdP (see below) |
| `mado hub --config hub.toml` | hub host | web UI (OIDC login, Preact SPA + SSE), chat sessions, worker WebSocket, SQLite |
| `mado hub enroll <name>` | hub host | prints a one-time enrollment code (15 min) |
| `mado hub remove-machine <name>` | hub host | removes an offline machine (ending its live sessions) and revokes its token |
| `mado hub kb-fixtures --user <sub>` | hub host | loads the knowledge-base sample content for a user (scratch hubs) |
| `mado hub kb-import vault\|latex <dir> --user <sub>` | hub host | imports an Obsidian vault or a LaTeX lecture-notes book |
| `mado hub project list\|plan\|archive\|restore\|delete … --user <sub>` | hub host | archives, restores or deletes a project |
| `mado hub compact` | hub host | VACUUMs the database once (hub stopped) |
| `mado hub tiles fetch\|list\|base` | hub host | fetches and lists the self-hosted basemap files |
| `mado hub tooleval --profile P \| --chat-model M` | hub host | scores a model on the hub tools (throwaway hub; calls the model) |
| `mado enroll --hub URL --name N --code C` | each machine | trades the code for a machine token (`~/.config/mado/machine.token`, 0600) |
| `mado worker` | each machine | systemd user service: hub connection, `tmux -L mado`, shim discovery, loopback model router |
| `mado shim --session ID` | inside tmux | owns one `claude -p` stream-json child, spool, unix socket, readable log |
| `mado approve-tool --socket S [--hub-tools] [--tools …]` | spawned by claude | MCP server for `--permission-prompt-tool mcp__mado__approve` and the hub's tools (`--hub-tools`, as workers pass it) |
| `mado vault check [--account N]` | the browser VM | checks the credential broker's Bitwarden setup without printing secrets, refreshes its list of logins |
| `mado vault log` | the browser VM | the worker's own log of credential releases |
| `mado browser build-image [--tag T] [--pull]` | the browser VM | builds the browser image (Chromium in Docker) from the build context inside the binary |
| `mado browser check` | the browser VM | Docker, the image, a throw-away browser: sandbox, policies, the proxy refusing a private address and loading a public page |
| `mado browser status` / `stop [--user U] [--clear]` | the browser VM | the users' browser containers; stop one or all (`--clear` deletes the profile) |
| `mado session-models <spool>` | anywhere | models, turns, Agent calls and tokens of one session |
| `mado guard-tool --enforce M` | spawned by claude | PreToolUse hook: denies the main model's edit tools (roles.enforce) |
| `mado print-argv --profile P --cwd D` | anywhere | prints the claude argv and env the worker would spawn (debugging) |
| `mado version` | anywhere | prints the `git describe` it was built from |

## Build

    make build          # bin/mado; GO defaults to ~/.local/go-sdk/go/bin/go
    make test           # MADO_NO_TMUX_TESTS=1 skips the tmux integration tests
    make vet            # go vet + gofmt check
    make check          # vet, test and a darwin build
    make release        # static binaries plus SHA256SUMS in dist/
    make check-deploy   # the units embedded in the install scripts match deploy/*.service

## Run it on one computer (no server)

`mado local` runs the hub and a worker in one process on the computer in front of you:
no separate hub host, no Pocket ID, no enrollment. The hub listens on `127.0.0.1:8740` only and the
sign-in page has one "Continue" button for the local user (an admin).

    brew install tmux
    curl -fsSL https://claude.ai/install.sh | bash   # Claude Code; log in once with `claude`
    # the binary: dist/mado-<version>-darwin-arm64 from `make release` (darwin-amd64 for
    # Intel Macs), or `go build -o mado ./cmd/mado` in a checkout
    mado local                                       # opens http://127.0.0.1:8740

Flags: `--port 8740`, `--no-browser`, `--config ~/.config/mado/hub.toml`. The first run
writes, and prints the paths of, the first two:

* `~/.config/mado/hub.toml`: local defaults, with an AI& chat model and router profile
  commented out as examples.
* `~/.config/mado/secrets.toml` (0600): an empty `[keys]` table.
* `~/.config/mado/machine.token` (0600): the in-process worker's credential.

The database is `~/.local/share/mado/hub.db`, sockets live in `$XDG_RUNTIME_DIR/mado` (else
`~/.local/state/mado/run`, as on macOS), spools in `~/.local/state/mado/spool`. Code sessions on the built-in `subscription` profile
(your normal Claude Code login) work with no key. For chat models and router profiles, put
the key in `secrets.toml` as `aiand = "sk-..."` under `[keys]`, uncomment the examples in
`hub.toml` (`key_ref = "aiand"`) and restart `mado local`. An optional
`~/.config/mado/worker.toml` takes any worker key, e.g. `project_roots` (default: your home
directory), `claude_bin` or `tmux_bin`; the hub URL, machine name and token file are
replaced by the local ones, and `[ingest]` is off unless the file turns it on.

No key at all: with [Ollama](https://ollama.com) running on the same computer, a chat model needs
only `kind = "openai"` (and chats turned on):

```toml
[chat]
enabled = true

[[chat.models]]
name = "ollama-qwen"
label = "Qwen3 8B (Ollama)"
kind = "openai"
base_url = "http://127.0.0.1:11434/v1"
model = "qwen3:8b"                        # as `ollama list` shows it
context_window = 32768                    # Ollama's default context is small: raise
max_output = 8192                         # OLLAMA_CONTEXT_LENGTH to match
timeout_first_byte = "120s"
default = true
```

Sessions run only while the computer is awake; claude keeps running in tmux across a restart of
`mado local` and the session is resumed. Reaching the computer from a phone over Tailscale
(`tailscale serve` with header login) is coming in M10b (DESIGN §19.5); until then the
hub is reachable from this computer only.

## Deploy

Build once (any machine with Go): `make release` writes static `linux/amd64`,
`linux/arm64`, `darwin/arm64` and `darwin/amd64` binaries plus `SHA256SUMS` to `dist/`. Copy the matching binary to each
machine; `mado version` prints the `git describe` it was built from. On hosts where linger or `tailscale serve` need root, run `sudo loginctl enable-linger <user>` and `sudo tailscale set --operator=<user>` once, then rerun.

**Hub host** (any always-on Linux machine).

    deploy/install-hub.sh --binary dist/mado-<ver>-linux-amd64 \
        --base-url https://hub.<tailnet>.ts.net --issuer https://id.<tailnet>.ts.net
    tailscale serve --bg --https=443 http://127.0.0.1:8740

The script installs the binary as `~/.local/bin/mado`, writes `~/.config/mado/hub.toml` and
`secrets.toml` (0600, only if missing; `--client-id` defaults to `mado`; the client secret is
read from the file `client_secret_file` names, `--client-secret-file`, or `--public-client`
for a PKCE client without one), creates `~/.local/share/mado` (database), installs and starts `mado-hub.service` as a systemd
user unit and enables linger. In Pocket ID create the OIDC client: callback URL
`<base_url>/callback`, scopes `openid profile email groups` (the `groups` scope must be
allowed), allowed user groups `mado_users` and `mado_admins`, and put yourself in
`mado_admins`.

**Worker on each machine.**

    deploy/install-worker.sh --binary dist/mado-<ver>-linux-<arch> \
        --hub wss://hub.<tailnet>.ts.net/ws/worker --name gpu1 --root ~/work

**Enrollment.** On the hub run `mado hub enroll gpu1 --config ~/.config/mado/hub.toml` (or, as
an admin, use "Enroll machine" in the UI); it prints a one-time code valid 15 minutes. On the
machine run the printed `mado enroll --hub https://hub.<tailnet>.ts.net --name gpu1 --code ...`,
then `systemctl --user start mado-worker.service`. The machine shows as online in New code
session and on `/admin/machines`.
To decommission a machine, stop its worker (or destroy the host), then run
`mado hub remove-machine gpu1 --config ~/.config/mado/hub.toml` (or use Remove on the admin
"Machines" page, `/admin/machines`); the hub refuses while the worker is connected. Sessions
on it that are still idle or running are marked ended ("machine removed"); the CLI prints how
many and the UI warns before removing. Its token stops working, its old sessions stay readable,
and the name can be enrolled again.

**First login.** Open `https://hub.<tailnet>.ts.net`, sign in through Pocket ID; your user is
created on that first login, and membership in `mado_admins` makes you an admin. Start a
session from New chat or New code session.

## Hub

Copy `deploy/hub.toml.example` to `~/.config/mado/hub.toml`, set the Pocket ID issuer and
client id, and profiles. Upstream keys go in `secrets.toml` (mode 0600).
Put it behind `tailscale serve` so `base_url` is https (cookies are then `Secure`).

Who may log in is decided in Pocket ID: give the client the allowed user groups `mado_users`
(everyone who may use mado) and `mado_admins`. Users are created on their first login. Members
of `oidc.admin_group` (default `mado_admins`, from the `groups` claim, rechecked at every login)
are admins: they get the user list with budgets (`/admin/users`), the profile and chat model
editor (`/profiles`), the Claude Code history (`/history`), the machine list with removal (`/admin/machines`), web enrollment (`/admin/enroll`),
everyone's usage and the hub-wide `/audit`. Everyone else sees only their own sessions, usage
and audit rows; admins also never see other users' sessions. An optional `[allow]` list in `hub.toml` narrows logins further.
The optional sections and their defaults are in `deploy/hub.toml.example`.

Without an IdP: `mado hub --local-login` (refused unless the listen address is loopback;
`--dev-login` is the old name) offers the local login, an admin user `local`, to direct
loopback requests only. `mado local` turns it on by itself.

## Web UI

The hub serves a single-page app (`internal/hub/ui`, Preact 10 + htm as vendored ES
modules, no build step) at `/` (Home), `/s/{id}`, `/new`, `/sessions`, `/approvals`, `/usage`,
`/settings`, `/kb…`, `/day`, `/records`, `/location`, `/inbox`, `/machines/{name}` and the
admin pages; it talks to the JSON API under `/api` and the session event stream
`/s/{id}/events`. Only the login page is rendered on the server. Layout as in the Claude
web app:

* **Sidebar**: New chat (with `[chat] enabled`), New code session, Today; then Home, Pages
  and Approvals (with a count badge); a search box that filters Recents by title; Recents
  (chat and code, with a live state dot, the most recently active first) grouped by home
  folder: projects first, then folders, each group ordered by its latest activity, then
  Unfiled, each group collapsible with a + that starts a chat there, and
  toggles that show digest runs and terminal sessions; sessions the owner marked done sit
  in a collapsed `done` sub-section at the end of their group until the next message; a
  session started from a chat sits under that chat (most recently active first, and its
  activity counts for the chat's place), which shows how many of its started
  sessions are done (`1/2`). The user menu holds Settings, Model
  access, Usage, Audit, the admin pages (Users, Profiles & chat models, History, Machines)
  and Log out. Below 900 px the sidebar is a drawer behind the ☰ button.
* **Home** (`/`): one search over projects, folders and pages, the project cards, where
  reading stopped and the folder tree in short. The New session form is at `/new`.
* **Session home folders**: every session belongs to a home folder (a project's sessions
  to the project), set in the details panel's Folder field or in the New chat and New code
  session forms; the + beside a folder in the sidebar starts a chat in it.
* **All sessions** (`/sessions`): every session, those mado started and those recorded
  from terminals, filtered by origin, machine, project directory, time and text.
* **Transcript**: Markdown rendered by the hub, tool calls grouped into chunks ("Bash ×3"),
  subagent work nested under its Agent call, web_search results as links, generated
  images inline with a Download link, approval cards (Allow / Allow for session / Deny), a chat answer streaming as raw text until the stored message replaces it, a Copy
  button on code blocks. "diagnostics" shows hidden stderr lines and auto-allowed approvals.
  In a code session, file paths in messages (`~/x/NOTES.md`, `internal/hub/api.go`) are links
  that open the file from the session's machine in the Files tab: Markdown rendered,
  other text as is, anything else as a download (DESIGN §27).
* **Files tab** (code sessions): the working directory as a tree beside the file viewer;
  download a file, or upload new files into a folder below the working directory (an
  existing name is refused, 32 MiB per file). Workers must be updated together with the
  hub; an older worker answers that it is too old to show files.
* **Composer**: Cmd+Enter (macOS) or Ctrl+Enter (Windows, Linux) sends, Enter is a new line,
  on a phone the send button sends, Esc interrupts a running turn. In a chat session: attach
  files with the clip button, by pasting or by dropping them on the transcript (a file
  attached but never sent is deleted after 24 h); a Light chat also switches the model for
  the next turn. In a code session the permission mode is shown,
  dropped or pasted files go to `.mado/inbox/` in the working directory with their path put
  in the message, and `/new <machine> <project> [profile] [mode]` starts another session.
  Chats and code sessions also accept `/new plan`, which opens a Plan session.
* **Details panel** (right; a sheet behind the ⓘ button below 900 px): on top the title,
  state, done mark, machine, directory, Folder (its home folder or project; every session
  but Plan and digest sessions) and the permission mode (a select that changes it
  mid-session), then pending approvals when there are any. The rest are collapsible
  sections whose closed line sums them up, remembered per section: Session (profile, main
  model, "New session here", Resume), "Auto decisions" with the auto switch (mado auto
  sessions), "Limits" (subscription sessions), Models, and for chats Usage (tokens and cost
  this session and this month), Attachments (generated images included) and grants.
  Rename, Stop (ends the current turn, while one runs), End session (code sessions and
  Claude Code chats: claude exits, continuing needs Resume) and Delete (Light chats always;
  others once ended).
* **New session** (`/new`): a Chat tab (the backend, Claude Code or Light, its profile or
  model, the knowledge scope and an optional first message; see "Chats on Claude Code"),
  a Code tab (machine, project from the machine's list, profile, main model, permission mode)
  and, when chats are on and a concierge model is set, a Plan tab: the concierge looks at
  your machines and projects and proposes directories and sessions, and nothing is written
  before you approve the plan.
* **Projects**: a page of type `project` opens as the page, its Work table (see
  [Records](#records)) and a conversations panel; a session started there runs docked
  beside the page. From the project page (or `mado hub project … --user <sub>`) a project
  is archived (a dry run first, `plan` on the CLI; the bundle goes to `[archive] dir`,
  default `archive` beside the database), restored, or deleted (type the title; the CLI
  needs `--confirm <title>`). `mado hub compact` VACUUMs the database once, with the hub
  stopped.
* **Browser** (a chat with the browser switch on, when a browser machine is online for you;
  DESIGN §36): a panel above the transcript (on a phone a sheet above the composer: small,
  half or full screen) shows the browser live. "Take control" lets you click, scroll and
  type into the page (a click into the picture sends your keys there until Esc; a text box
  and on-screen keys work on phones, Japanese input included); "Hand back to AI" returns it,
  with an optional note. Payments and other consequential clicks wait on an approval card
  with a picture of the button. `/browser` has the instance, allowed and blocked sites, the
  hosts it connected to, downloads, and "Clear the profile".

* **Usage** (`/usage`): tokens (input, cache read and write, output) and cost of a UTC
  month by model, with a month picker and a CSV export of the month's rows
  (`/api/usage.csv`). Admins pick any user or see everyone, with totals per user.
* **Settings** (`/settings`): Language (English, the default, or 日本語; only the app's own
  words change, pages keep their language), Theme (System, Light or Dark), Folders (where the
  People, Life, Inbox, Archive and Maps views sit in the folder tree; empty hides one) with
  the order of the top-level folders, your account and role, notifications, time zone,
  digest status, location, this month's spending and budget.
* **Admin pages**: `/admin/users` (users, last login, this month's cost, budget; edit a
  user's budget, the admin flag is read-only), `/profiles` (profiles, chat models and prices as JSON,
  validated by the hub, plus the classifier and concierge model; a `hub.toml` entry saved
  there becomes an override in the hub's database with "Revert to hub.toml", and the file
  itself is never written), `/history`, `/audit`, `/admin/enroll`.

The theme follows the system setting unless Settings → Theme picks Light or Dark.

## Knowledge views

The knowledge views (DESIGN §33.18), in English or Japanese as set in Settings:

* **Pages** (`/kb`): an explorer with the folder tree on the left. The tree also holds view
  nodes: a folder's sessions, a project's work, the maps, and the mounted views (Today,
  records and location under Life, the inbox, people, archived projects). A folder listing
  shows the sub-folders (their index page's status, page count, open work) and the pages
  with their header properties, sortable by column. At the root: search over headings and
  text (optionally under one folder), Continue reading, unread counts, the maps with their
  understanding tallies, links to the reading list and the aggregation view, a sessions ×
  pages table, and on a desktop New page (a type's skeleton, opened in the source editor).
* **A page** (`/kb/pages/{id}`): the page drawn from its checked HTML by an allow-list
  renderer, TeX as MathML (vendored KaTeX), widgets in the hub's sandboxed widget host
  (`/kb/widget-host`: no network, no storage, no access to the app), record embeds, the map
  chips, mini-maps and the generated related block (関連) from the maps, the outline, the
  history timeline (linking to a session's transcript when the hub has it) and change marks.
  Sections are marked read automatically when read through (or by hand), changed sections
  show Updated, bookmarks and the reading position are kept, marks set offline are sent
  later, and a change made elsewhere shows "This page was updated elsewhere". Recall
  (also `?recall=1`) hides everything but the headings and the map position, then asks
  "Could you explain it?". "Model's view" shows the reader view in the parts a model reads.
  Each section shows its basis (see [Knowledge pages](#knowledge-pages)). On a
  desktop a double click corrects a paragraph in place, Source edits one section's HTML
  with the hub's checker running as you type, Versions compares versions, restores a
  section or brings back a deleted one, the Page menu sets the model access label (Normal,
  Ask first, Never), moves or deletes the page, and lists, uploads and deletes attachments.
* **Reading** (`/kb/reading`): unread sections in map order, pages in progress, bookmarks.
* **A session** (`/kb/sessions/{id}`): what it created, edited, read or discussed, and a
  link to its transcript when it is a session of this hub.
* **A map** (`/kb/maps/{id}`, DESIGN §33.15): the sheet drawn from the hub's grid, the
  colour showing understanding (subject maps) or each node's status (project maps:
  verified, refuted, done, in progress). A node opens its page section beside the map (a
  bottom sheet on a phone) where understanding or status is set; `?focus={item}` links to
  a node. On a phone the map opens whole, then offers region chips; a double tap zooms
  to a block, Here returns to the last node. On a desktop Edit changes the structure
  (the hub reports what moved), freezes the layout, compares new editions with their
  cost before adoption, and previews and decides an AI's structure proposals.
* **Links** (`/kb/links`): items × maps × pages, tallies per map and the colour report.
* **Model access** (`/kb/access`, in the user menu): what models may read. Labels
  on record types and map branches, the provider rules matrix, and the list of what models
  read, with the session, model and provider.

* **Offline** (`/kb/offline`, DESIGN §33.22): reading without the hub, for the phone.
  Every page opened is kept on the device; Offline on a map, a folder or a page ("Keep this
  conversation on this device" on a session) keeps it and what it shows in sync while the
  app is open (at start, on reconnect, every 10 minutes, Sync now), fetching only what
  changed. Offline the knowledge views, the reading list, mini-maps, the related block, math,
  widgets, record tables as last synced and pinned transcripts open from the store with
  "Offline · synced 12/01 18:20"; read marks, bookmarks, understanding and recall
  work and are sent later; search looks through the pages on the device. The view shows
  the pins, storage against the budget (100 MB by default, least recently used first),
  the last sync, unsent marks, "Never kept here" exclusions, whether the browser keeps
  the data persistently, and "Delete this device's data". The app also starts without the
  hub (a VPN that is off is not a logout) and opens the knowledge home.

Read marks and the offline store are kept in the browser per user. Logging out deletes
them, after offering to send unsent marks (or asking before discarding them offline).

## Tools

`[chat.tools]` in `hub.toml` enables tools on the hub (see `deploy/hub.toml.example`):

* `web_search(query)`: SearXNG (`kind = "searxng"`, `base_url`) or the Brave Search API
  (`kind = "brave"`, `key_ref`); the top 8 hits with title, URL and snippet. A local
  SearXNG: [docs/searxng.md](docs/searxng.md).
* `fetch_url(url)`: on by default; 10 s, at most 2 MB, HTML turned into readable text
  (go-readability), truncated at `fetch_max_chars` (20000). An RSS or Atom feed (up to
  10 MB) comes back as a list of its items, newest first, fitted to the same limit.
* `generate_image(prompt, size?)`: the OpenAI Images API (`kind = "openai"`, `model`
  default `gpt-image-1`, `key_ref`). The image is stored as the user's file and shown in
  the chat; the model only hears that it was shown. Its token counts are priced through
  `[[prices]]`.

Light chats offer every enabled tool (at most `max_tool_rounds` rounds per message; a
tool set may raise it for its own turns, `[concierge] max_tool_rounds` sets the
concierge's). At the limit the turn ends with a notice, and the model gets one more call
without tools to say what is done and what is left.
Claude Code chats and code sessions get the hub tools (`search`, `read`, `record_write`,
`record_query`, `page_write`, `map_write`, `propose`, `guide`; see
[Knowledge tools for models](#knowledge-tools-for-models)) plus `fetch_url`, and Claude
Code chats `web_search` too (code sessions use Claude Code's own `WebSearch`), as
`mcp__mado__<name>`, but no `generate_image` and no credential tools: the worker's MCP server relays each call to the hub, which runs it (keys and backends never
reach the worker). In a code session only `fetch_url` asks first, like `WebFetch`. A Plan
session gets `search`, `read` and its own planning tools; a digest job only `propose_task`. `fetch_url` and SearXNG refuse loopback, private, CGNAT (the
tailnet), link-local and ULA addresses, checked on every connection and redirect, unless
`allow_private = true` (`[chat.tools]` for fetch, `[chat.tools.search]` for SearXNG).
While a search backend is configured, `fetch_url` refuses search engine result pages and
points the model to the web search tool instead. `fetch_url` trims GitHub API search answers (`api.github.com/search/`
repositories, issues, code, users) to `total_count` and each item's name or title,
description, stars, `html_url` and `updated_at`.

### Approvals and notifications

Some chat tools act only after you approve (DESIGN §31): the reply says nothing has run
yet and a card shows what the tool wants to do, how risky it is (payment, credential,
irreversible or other), and Approve and Reject. Approve once, or, where the tool allows it,
for the rest of the chat or for a time, so later calls of the same tool for the same
target run without asking; payments and credential releases are always approved one at
a time. Reject takes an optional reason the assistant reads. After your decision the
assistant is told the outcome and replies. **Approvals** (`/approvals`, with a count in
the sidebar) lists what waits in all your sessions and the recent decisions; the details
panel of a chat lists what runs without asking, with Revoke. A request expires after its
time (an hour by default) and then never runs. A model's `propose` (a record type, a map
structure change, a session on a work item) uses the same card.

**Notifications.** Under Settings, *Turn on notifications on this device* subscribes the
browser to Web Push: you get "Approval needed" with the chat's title (never the action,
amounts or links), and "Reply ready" when the assistant has answered after your
decision while the chat is not open. On an iPhone, add mado to the Home Screen first
(Safari, Share → Add to Home Screen), open it from there, then turn notifications on;
iOS asks for permission only from a tap. *Send test notification* checks the device;
devices the push service reports gone are removed by themselves.

```toml
[push]
enabled = true                     # default
subject = "https://mado.example"   # the VAPID contact; default base_url
```

`[chat.tools.demo_approval] enabled = true` adds `demo_approval`, a harmless tool that
writes a line into a scratch table after approval, for trying the card.

### The browser: what it may do on its own

In a chat with the browser switched on, the assistant opens pages, reads them and fills
ordinary fields by itself. It never acts on a page's say-so: page text reaches it
between `<untrusted_page_content>` markers, and the system prompt tells it so. Anything
consequential waits for you on a card with a picture of the button: paying or ordering
(also any button on a checkout step, and the form of a card), deleting, cancelling,
sending, posting, applying, transferring money, uploading a file, downloading a program,
granting a site access, changing account settings, accepting terms or every cookie, and
following a link outside the chat's allowed sites. While a card waits the browser is
paused. Approve runs exactly that click once, and only if the page has not changed in the
meantime; deletes, sends and the like can be allowed for the rest of the chat per site,
payments never. The assistant cannot type into password, one-time-code or card fields
at all: sign-ins go through the credential broker below, and card details you type
yourself after **操作を引き継ぐ** (take control). Taking control rejects a waiting card;
handing back with a note gives the assistant a turn. A page's text that the assistant
read on one site and tries to send to another (in a URL or a field) also needs your
approval: a tripwire for the obvious case, not a guarantee. Limits: 40 actions per turn
and 400 per chat (`[browser] max_actions_per_turn`, `max_actions_per_session`).

### The browser machine (DESIGN §36)

A worker with `[browser]` (see `deploy/worker.toml.example`) runs one Chromium per mado
user it serves, each in its own Docker container with no network at all: the worker's
egress proxy is the only way out, and it refuses private, loopback, tailnet and link-local
addresses, the hub itself and the domains on the owner's deny list. Logins persist in a
profile directory per user until the owner clears it on the settings page.

    mado browser build-image      # once, and after Debian ships a new chromium
    mado browser check            # Docker, image, sandbox, policies, proxy
    systemctl --user restart mado-worker

The machine needs Docker (the worker's user in the `docker` group, or rootless Docker)
and unprivileged user namespaces, which Chromium's own sandbox uses inside the container
(`kernel.unprivileged_userns_clone=1` on Debian; on Ubuntu the container's
`docker-default` AppArmor profile allows them). Without them `mado browser check` says so,
and `sandbox = "off"` runs Chromium with `--no-sandbox`, leaving the container as the only
boundary. An instance takes about 0.3 s to start and 230 MB of memory idle.

### Signing in to sites (credential broker)

For the browser the assistant drives on a VM (a later milestone), a worker there can type
logins from Bitwarden into the page without the assistant or the hub ever seeing a
password (DESIGN §32). The broker exists; the browser agent does not yet. In a Light chat
the assistant gets `site_logins` (references: a ref, the login's
name, its sites, whether it has a one-time code) and `site_login(ref)`, which shows a
**Credential** card: the login, a masked username, the exact site it will be typed into
and the machine. Each sign-in is approved on its own (never "for this chat"), the card
expires after 5 minutes, and the worker checks again right before typing that the page
is still on that site. Both tools appear only while that worker is online with a browser
attached for you, so until the browser milestone they stay hidden.

Setup, per person: a separate Bitwarden account for the agent, a collection in your
organization shared with it ("Can view") holding only the logins it may use, and its API
key (web vault → Settings → Security → Keys). One-time codes need Premium on the agent
account or a paid organization plan. On the VM, install the Bitwarden CLI (`bw`), copy
`deploy/vault.toml.example` to `~/.config/mado/vault.toml`, fill it in, `chmod 600` it, add
`vault_file = "~/.config/mado/vault.toml"` to `worker.toml`, run `mado vault check` and
restart the worker. Revoke by removing the item from the collection or rotating the agent's
API key. `mado vault check` again refreshes the list after you add logins (every sign-in
refreshes it too). `[vault] enabled = false` in `hub.toml` turns the tools off hub-wide;
`releases_per_hour` (default 10) limits sign-ins per person.

## Chats on Claude Code

A new chat runs on Claude Code by default (DESIGN §35): `claude -p` on a worker, on the
subscription or on a router profile, with no files, shell or other local tools, only the
hub's tools (the hub tools, `web_search`, `fetch_url`, and `demo_approval` when enabled; no
image generation, no credential tools) through the mado MCP server. The transcript, usage, stop and Resume, the usage-limit auto-resume and the
chat digests work as for any session. "Light" in the form is the hub's own chat runner,
which starts at once and takes a system prompt.

Set up a chat worker:

1. In `hub.toml`: `[chat] enabled = true` (`[chat.claude] enabled` defaults to true).
2. In `worker.toml`: `chat = true` (optional `chat_dir`, default
   `~/.local/state/mado/chat`). Restart the worker.
3. For the subscription: log Claude Code in once in the chats' own config dir,
   `CLAUDE_CONFIG_DIR=~/.local/state/mado/chat/config/subscription claude`, then `/login`.
   It is a second login of your account; your normal `~/.claude` (CLAUDE.md, memory, skills,
   settings) never reaches a chat. Router profiles need no login.
4. Optional in `hub.toml`: `[chat.claude] machine = "box"` to pin chats to one worker,
   `profile` for the form's default.

Each chat has a **knowledge scope**, chosen in the form and changeable in the details
panel: *Normal*; *Restricted* to some record types, maps and page folders; *None* (no
knowledge tools); *Unrecorded* (as None, never summarised into
a digest and never found from other chats; marked "off record"). An action that needs your
approval shows the same card as in a Light chat, and your decision goes back to Claude Code as
a message it answers.

`mado print-argv --chat --cwd <chat_dir>` prints what the worker runs for a chat.

## Inbox

The inbox collects feeds, pushed messages, Slack, mail and GitHub
notifications into mado, read-only, and turns the new items into a digest and task
proposals (DESIGN §23). Items are visible to the account's owner only; admins create and
edit accounts. Enable it in `hub.toml`:

```toml
[inbox]
enabled = true

[inbox.digest]
executor = "claude"            # default: a claude job on a worker with jobs; "chat" = the hub's chat models only
model = ""                     # chat executor and fallback: a [[chat.models]] name; omit = the concierge model
machine = ""                   # claude executor: pin a worker by name; omit = first online worker with jobs
main_model = "sonnet"          # claude executor: --model (fable, opus, sonnet, haiku or a claude-* id)
schedule = ["08:00", "20:00"]
timezone = "Asia/Tokyo"
language = "ja"

[[inbox.accounts]]             # seeded at every start, read-only in the UI
name = "x-ai"
kind = "rss"
owner = "me@example.org"       # a user's sub or e-mail (resolved at their login)
interval = "15m"
[inbox.accounts.config]
url = "http://home-twitter-rss.example.ts.net:1200/twitter/home_latest"
allow_private = true           # needed for tailnet/LAN hosts (SSRF guard)
```

**An rss account** (RSS, Atom, JSON Feed; any RSSHub route) needs only `url`; add it under
`[[inbox.accounts]]` or on Inbox → Accounts → New account (admins) with
`{"name": "x-ai", "kind": "rss", "owner_sub": "me@example.org", "interval_s": 900,
"config": {"url": "…", "allow_private": true}}`. It is polled every interval with
conditional GET; Poll now fetches at once.

**A push account** receives items instead of polling. Put a random token (at least 16
characters) in the secrets file, name it in `key_ref`, and POST JSON (an object or an
array of objects, at most 256 KiB, 60 requests per minute):

```sh
curl -X POST https://mado.example/api/inbox/ingest/angel \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"text": "hello", "author": "bob", "url": "https://x.com/bob/status/1", "ts": 1760918400}'
```

`{account}` is the account id (shown on Inbox → Accounts) or its name when only one push
account has it. Each object becomes an item: `text` from `text`/`body`/`message`/`title`,
`author` from `author`/`from`/`user`, `ts` from `ts`/`time`/`created_at` (RFC 3339 or Unix
seconds), `url` from `url`/`link`; the object is kept verbatim and a repeat is ignored.

Digests run at the scheduled times for every owner with new items, or on Digest now; the
consumed items become read, and task proposals become work items without a project, under
Tasks for you to accept (status Proposed). Chat, code and concierge sessions search and
read your own inbox with `search` and `read`; tasks are work items (`record_write`,
`record_query type=work`). Size and age limits (`max_item_bytes`, `retention_days`,
`[inbox.digest] max_items` and `max_bytes`) are in `deploy/hub.toml.example`.

**Where a digest runs.** With `executor = "claude"` (the default) the hub starts a *job
session* on a worker that offers jobs (see [Worker](#worker)): one `claude -p` turn on that
machine's subscription login, `--model <main_model>`, no built-in tools (`--tools ""`), only
`propose_task` through the mado MCP server, at most 12 turns. It shows in the sidebar under
the "digests" filter like a code session (machine, transcript, Models panel). When no
worker with jobs is online, the pinned `machine` is offline, the start is refused or not
acknowledged within 60 s, or claude ends without a good result (the subscription's usage
limit makes claude exit 2 without one; `is_error`; no result within 20 min), the same items
run on the chat executor and the digest row says `chat`, with the claude reason in its
note. `executor = "chat"` never uses a worker.

### Slack

A `slack` account reads one workspace with your own user token; nothing is ever posted,
marked read or changed. Create the token once per workspace:

1. On <https://api.slack.com/apps> choose Create New App → From scratch, name it (e.g.
   `mado-inbox`) and pick the workspace.
1. OAuth & Permissions → Scopes → **User Token Scopes** (not Bot Token Scopes): add
   `channels:history`, `groups:history`, `im:history`, `mpim:history`, `channels:read`,
   `groups:read`, `im:read`, `mpim:read`, `users:read`.
1. Install to Workspace, allow, and copy the **User OAuth Token** (`xoxp-…`). Leave token
   rotation off (rotating `xoxe.xoxp-` tokens expire after 12 hours and are refused).
1. Put it in the secrets file: `[keys]` `slack-myws = "xoxp-…"`.

Channel ids: open the channel → its name (channel details) → the id `C…` is at the bottom
of the About tab. A private channel's id also starts with `C` (old ones with `G`); you must
be a member. Then:

```toml
[[inbox.accounts]]
name = "slack-myws"
kind = "slack"
owner = "me@example.org"
key_ref = "slack-myws"
interval = "10m"
[inbox.accounts.config]
channels = ["C0123456789", "C0987654321"]
dms = true                     # every open DM and group DM, list refreshed hourly
replies = true                 # thread replies (default true)
initial_hours = 24             # how far back the first poll reaches (default 24)
```

Collected: new messages of the listed channels and, with `dms`, of your DMs and group DMs;
thread replies of threads whose parent is younger than 7 days; bot messages that have text.
Names (`@user`, `#channel`) and links are written out in the text, each item links back
to Slack. Not collected: edits and deletions (the first version stays), joins and leaves,
reactions, file contents (only file names), channels not listed, other workspaces (one
account per workspace).

### Mail (IMAP)

An `imap` account collects mail read-only: the collector only EXAMINEs folders and
fetches with `BODY.PEEK`, so it never sets flags (mail stays unread in Gmail), never
moves and never deletes anything. It is built for Gmail with an app password:

1. Turn on 2-Step Verification for the Google account (required for app passwords).
1. Create an app password at https://myaccount.google.com/apppasswords and put it in
   `secrets.toml`:

   ```toml
   [keys]
   gmail_app_password = "abcdabcdabcdabcd"
   ```

1. Add the account (IMAP is always on for personal Gmail accounts):

   ```toml
   [[inbox.accounts]]
   name = "gmail"
   kind = "imap"
   owner = "me@example.org"
   key_ref = "gmail_app_password"
   interval = "10m"
   [inbox.accounts.config]
   host = "imap.gmail.com"
   port = 993                  # implicit TLS; plaintext is refused (143 needs starttls = true)
   username = "me@gmail.com"
   folders = ["INBOX"]         # Gmail labels: "[Gmail]/Starred", "[Gmail]/All Mail", "my-label"
   initial_days = 7            # how far back the first poll goes
   max_per_poll = 200          # per folder per request; the rest follows at once
   ```

Gmail labels appear as folders: system labels under `[Gmail]/…`, your own labels by
name (nested ones as `parent/child`). A message with several labels is collected once per
listed folder. Each item has the subject as title, `Name <address>` of the sender as
author, the `text/plain` part as text (else the HTML part converted to text), charsets
such as Shift_JIS and ISO-2022-JP decoded, the thread from `References`/`In-Reply-To`,
and a link that opens the message in Gmail. Attachments are listed (name, type, size) in
the item's raw data but never downloaded.

**Mail from another provider.** A mailbox you cannot read over IMAP (a school or employer
Microsoft 365 account, say) can be forwarded into Gmail by its own forwarding feature. To keep
it apart, create a Gmail filter on `to:<the forwarded address>` that applies a label such as
`forwarded` (optionally skipping the inbox) and list `"forwarded"` in `folders`. Forwarded mail
keeps its original sender.

### GitHub

A `github` account collects your GitHub notifications (the bell), one item per thread
**update**: a pull request that gets a new comment tomorrow is a new item in the same
thread. Nothing is ever marked read or changed on GitHub; the collector only sends GETs.

1. Create a fine-grained token: GitHub → Settings → Developer settings → Personal access
   tokens → Fine-grained tokens → Generate new token. Resource owner: your account; pick
   an expiry. Under **Account permissions** set **Notifications: Read-only**. To have the
   bodies of private issues and pull requests fetched, also give **Repository access** to
   those repositories with **Issues**, **Pull requests** and **Contents: Read-only**
   (public repositories need nothing more).
1. Put it in `secrets.toml`: `github_pat = "github_pat_…"` under `[keys]`.
1. Add the account in `hub.toml` (or Inbox → Accounts → New account):

```toml
[[inbox.accounts]]
name = "github"
kind = "github"
owner = "me@example.org"
key_ref = "github_pat"
interval = "5m"
[inbox.accounts.config]
participating_only = false   # true: only threads you take part in
fetch_bodies = true          # fetch the issue/PR body and the latest comment (first 4 KiB each)
received_events = false      # not implemented yet; true is rejected
initial_days = 7             # how far the first poll looks back
```

Each item's kind is the notification reason: `review_requested`, `mention`,
`team_mention`, `assign`, `author`, `comment`, `state_change`, `subscribed`,
`ci_activity`, `security_alert`, `manual`, `invitation`, …. The title is
`owner/repo: subject [Type]`, the link goes to the issue, pull request, commit, release
or discussion page (the latest comment when one was fetched), and the text holds the
state, the body and the latest comment. The digest proposes a task (`owner/repo#N: …`)
for review requests, mentions, assignments and threads where someone waits for you;
accept it under Tasks. mado never polls faster than GitHub's `X-Poll-Interval`; when the
rate limit runs out the account backs off and the error names the reset time.

## Records

Records are a life log in the hub database (DESIGN §29): weights, meals, workouts, chat
digests, stays and trips, people, work items and attempts, and any type you add. Chat and
code sessions get `record_write`, `record_query` (which also aggregates a numeric field:
avg, sum, min, max, count or last per day, week or month), `guide topic=record-types` and
`propose kind=record_type`, so the model
writes what you tell it ("72.4 kg this morning") and answers from the log instead of
guessing; you correct values in the UI and every change is kept as a revision. A new type
the model proposes is shown as a card and becomes usable when you approve it. On by
default; times are read in your time zone (`PATCH /api/me {"timezone": "Asia/Tokyo"}`),
else the hub default:

```toml
[records]
enabled = true                 # default
timezone = "Asia/Tokyo"        # users without their own zone; default UTC
```

Built-in types are TOML files in `internal/records/builtin/`; a type of your own is the same
definition as JSON (`POST /api/record-types`). The API is listed in DESIGN §29.6.

In the browser: **Today** in the sidebar opens the day page (tap a record to correct it,
Add for a new one, History for who changed what), **Records** lists the types, each with a
table and a chart, and your own types as JSON. Today, Records and Location are also under
the Life folder of the tree. Set
your time zone under Settings. On an iPhone, open mado in Safari and use Share → Add to
Home Screen: it starts as a standalone app. The service worker caches only the app's
static files; the offline copies of pages and conversations (see
[Knowledge views](#knowledge-views)) are kept in the browser's IndexedDB per user.

**Work items** (DESIGN §39). A record of type `work` (kind issue, task, investigation or
design; statuses in `internal/records/builtin/work.toml`) lives in a project's Work table
or, without a project, under the inbox's Tasks tab. Each session on an item leaves one
`attempt` record: its approach, what it verified (with evidence) and what it only
inferred. The item's sheet lists its attempts and offers Adopt, Drop and Start session. A
model asks to start a session on an item with `propose kind=session`; it starts only after
you approve the card, at most `[work] starts_per_day` (default 5) per chat per day.

**People and meetings.** People are `person` records. A page of type `meeting` names in its
header the date, the place and the participants, each a link to a person record; the
People folder lists each person with their last meeting.

**Chat digests** (DESIGN §29.10). With `[records.digest] model` set, every chat (and code)
session leaves a `chat_digest` record per day of activity: a title, a summary, decisions,
facts, tasks, people and projects, in the language of the conversation. A session is
digested once it has been quiet for `idle` (30 minutes), and at `daily_at` (03:00 in your
zone) whatever is still pending; a day that grows later is digested again in place, unless
you edited its record, which then stays as you left it. The model sees your and the
assistant's text and the names of the tools that ran, never tool inputs or outputs; very
short sessions ("hi") get no call and no record. Digests appear on the day page (with a link
to the session), are found by `record_query` ("what did we decide about X last week?"),
and cost the session owner (usage kind `chat_digest`; skipped until the next day when the
budget is used up). **Summarise now** in a session's details panel
(`POST /api/sessions/{id}/digest`) digests it at once; the panel also lists the days it
has digests for (`GET /api/sessions/{id}/digests`), and Settings shows what is pending and
the last error (`GET /api/records/digest-status`).

```toml
[records.digest]
model = "glm-5.3-flash"        # a [[chat.models]] name; omit = no digests
idle = "30m"
daily_at = "03:00"
```

## Knowledge pages

Pages in the knowledge base (DESIGN §33) are HTML in the fixed vocabulary of
`docs/page-vocabulary.md`: an `article` of `section`s with stable ids and roles (概要,
要点, 定義, …), checked on every save and kept as versions. The checker refuses anything
outside the vocabulary with a code, a line and a column (`POST /api/kb/check` validates
without saving), so stored pages are safe to show; widgets run only in a sandboxed frame.
Page types are TOML files in `internal/kb/pagetypes/` (`concept`, `comparison`,
`procedure`, `project`, `meeting`, `note`); a new type is a new file. Create a page from a type's
skeleton (`POST /api/kb/pages {"id", "path", "type", "title"}`), edit it section by section
(`PATCH` with the versions you read; a stale version answers 409 with the current ones),
replace it whole (`PUT`), or fix a typo in place
(`POST /api/kb/pages/{id}/sections/{sid}/text {"version", "old", "new"}`). Your own edits
and reviews count as read; a model's edits show up as unread. Versions, a per-section diff,
the provenance of every change, PDF and image attachments, record embeds and search
(Japanese two-character terms included) are under `/api/kb/…` (DESIGN §33.11, §33.16).
Models read pages as light text (`GET /api/kb/pages/{id}/reader`).

**Basis of statements** (`docs/page-vocabulary.md`, DESIGN §39.7). Each section is
`settled`, `observed` (with the date, commit, environment and what it depends on) or
`hypothesis`, inherited from the parent section, then the article, then a default set per
folder. Re-verifications and corrections are kept as history beside the text, and a
correction flags the sections of other pages that cite the corrected one for review.

**Header properties and live lists.** The properties in a page's header (状態, 期間, …) are
indexed, so `data-pages="FOLDER?type=…&sort=…&cols=…"` embeds a live, sortable list of a
folder's pages with them. `data-record="type:NAME?…"` embeds a live record table (query
keys `project`, `sort`, `cols`, `limit`, field filters, and `view=table|map`); `view=map`
pins rows with `lat`/`lon` or `start_lat`/`start_lon` (to `end_*`) on the basemap, while
models still read the table. Both are described in `docs/page-vocabulary.md`.

## Knowledge tools for models

Chats (Claude Code and Light) and coding sessions get a few general tools (DESIGN §35.1):
`search` (words across pages, records, work items, the inbox and map items), `read` (the
outline of your maps, a map, a page or section, a record, a work item with its attempts,
an inbox item, a session's state, the rest of a long result), `record_write`,
`record_query`, `page_write` (create with properties and basis, section patches guarded
by versions, `op=header` for title, properties and basis, verify and correct), `map_write`
(items, `op=link` of a page section to its item, and a project node's status), `propose` (a
record type, a map structure change or a session start, which always wait for your
approval) and `guide` (how to write pages, records and work items, and your record types).
The old tool names (`kb_*`, `record_add` and the other `record_*` tools, the task tools) are
still read as the new ones for one release. Every result is at most 16 KB;
longer ones continue with `read more:…`. What a model may read is decided by the
hub, never by the prompt, in this order: the session's scope, the label (**Normal**, `normal`;
**Ask first**, `ask`: the read becomes an approval card, once or for the session;
**Never**, `never`: absent for every model), then the rules per model provider (`anthropic`,
`anthropic-api`, `chat:<model>`, `router:<profile>/<upstream>`), which only tighten. Stays,
trips, weight, meals, workouts and people start as ask. Everything a model reads is recorded with
its session, model and provider (`/kb/access`, `GET /api/kb/access/audit`). A model's edits
show as unread to you until you read them.

## Knowledge maps

A map is a flat sheet of items laid out on a row grid (DESIGN §33.6, §33.17); it may
belong to a folder, where the tree shows it. Create one
from an outline in one call (`POST /api/kb/maps` with `outline`), change it while it is a
draft (it is laid out afresh each time), then freeze it (`POST /api/kb/maps/{id}/freeze`):
from then on new items only push their later siblings down one row inside their block, and
a region that runs out extends outward and is flagged. Propose an edition
(`POST …/editions {kind: conservative|grow-only, arrangement?}`), compare it with the
current layout and its stability metrics, then adopt or discard it. A model's structure
changes arrive as approval cards. `mado hub kb-fixtures` loads the sample maps laid out,
grown and frozen (DESIGN §33.17).

In the map view (see Knowledge views) arrow keys walk siblings, parent and child, Enter
opens the side view and the search box centres a node; Edit (desktops) adds, renames,
moves (drag onto a node, or onto its upper or lower edge), reorders and removes nodes and
sets group kinds, axes and cross-links. New map… in the ⋯ menu creates a map from an
indented outline (`日本語 / English {id} [手順]`).

## Importing notes into the knowledge base

An Obsidian vault or a LaTeX lecture-notes book (the `lnotes` class) becomes knowledge
pages by mechanical conversion; every page passes the page checker, its versions are
authored by `import`, and its sections start unread (DESIGN §33.20).

```
mado hub kb-import vault ~/Notes --user <sub> --prefix メモ --mapping rules.toml --dry-run
mado hub kb-import vault ~/Notes --user <sub> --prefix メモ --mapping rules.toml --report vault.json
mado hub kb-import latex ~/books/os-notes --user <sub> --report os-notes.json
```

The first prints what would happen and stores nothing. Re-running an import updates only
pages whose source changed, keeps sections someone edited since the last import, and never
brings back a section deleted since. `--source` names the import set (a re-import with the
same name updates it); `--include`/`--exclude` take globs (`**` crosses
folders); `--tag-items` makes an item per tag; the mapping file sets page type and access
label per folder or file (the longest matching path wins), skips it (`skip = true`) or
moves it (`to`, the target path):

```toml
[[rule]]
path = "Daily"
label = "never"

[[rule]]
path = "Projects/Plan.md"
type = "project"
```

A book's TikZ figures are compiled in the TeX Live Docker image (`--tex-image`, default
`latex-lecture-notes:tl2025`; `--no-figures` skips them); `--english` adds the English
edition under `en/`, `--chapters 1,2` limits the chapters and `--no-map` skips the draft
map `<book>-import`. From the browser, `POST /api/kb/import/markdown` (a path or a zip)
and `/latex` start background runs; a server path must lie under a directory listed in

```toml
[kb_import]
allow = ["/srv/notes"]
tex_image = "latex-lecture-notes:tl2025"   # omit: books without figures
```

## Usage and budgets

Every model response is a row in the `usage` table (code sessions from claude's stream,
chat sessions from the hub's own runner). `[[prices]]` and `[budgets]` in `hub.toml` are
plain numbers in `[budgets] currency` (default USD; `JPY` shows `¥1,234`). A user's budget
is their own (set by an admin on `/admin/users`) or `[budgets] default_monthly`; with
neither there is no limit. Once the month-to-date cost reaches it, chat messages, new chats,
new code sessions on router profiles and messages into them are refused (HTTP 402, with the
amounts) until the next UTC month; subscription sessions are never refused.

## Location history

A private timeline (DESIGN §30): phones post their position to the hub, which turns the
points into `stay` and `trip` records that appear on the day pages and answer
`record_query`. A journey with several modes (a walk to the station, then the train)
becomes one trip per leg. Phones cannot tell a train from a car and neither can the
speed in a city, so a vehicle leg is `driving` unless a motion hint or Google says transit
or its median speed is above 120 km/h; correct the mode on the trip when it is wrong, and
detection keeps your correction. A stay that runs past midnight counts towards each day
in the per-day totals. Each user sees only their own locations.

Everything below is on the **Location** page (Settings → Location settings, or `/location`);
the API calls are named for scripts.

1. Add a phone (`POST /api/loc/devices {"name": "iPhone", "kind": "owntracks"}`). The page
   shows a button that opens the app's setup link and a QR code of it for setting up a
   phone from a desktop screen. The answer carries the token (shown once) and two links that configure the apps:
   `owntracks_config_link` for [OwnTracks](https://owntracks.org) (HTTP mode) and
   `overland_setup_link` for [Overland](https://github.com/aaronpk/Overland-iOS). Open the
   link on the phone, or enter the URL and the token by hand. In OwnTracks, leave payload
   encryption off: the hub does not decrypt.
2. Past history: export it from Google Maps (Timeline, "Export timeline data" on the phone:
   `location-history.json` from an iPhone, `Timeline.json` from Android; or the older
   Takeout `Records.json` and `Semantic Location History` files) and upload the
   files with `POST /api/loc/imports` (multipart). Uploading a file twice adds nothing.
3. Name places: tap an unnamed stay on its day page and give it a name
   (`POST /api/loc/places`); stays within a place's radius take its name.

The day page shows a map of the day when the hub has location data for it. Tiles come
through the hub (`GET /api/loc/tiles/…`), which caches them on disk for at least 7 days
(300 MB at most by default), so phones never talk to a tile server.

**Vector basemap.** With Protomaps files in the tiles directory (`tiles` beside the
database, or `[basemap] dir`) the maps switch to a labelled vector basemap served
entirely by the hub; it also works with `[location]` off (record maps on pages). Run on
the hub, as the hub's user:

    mado hub tiles base --dry-run          # sizes: the world to z8 (~0.5 GB), Japan at all zooms (~3.5 GB)
    mado hub tiles base                    # fetch both from the newest Protomaps build
    mado hub tiles fetch --bbox 2.2,48.8,2.45,48.92 --name paris   # a destination, all zooms
    mado hub tiles list

Each tile comes from the most detailed file that has it. Where the files are shallow
the map shows the low zoom enlarged, and an admin sees **Fetch this area**, which fetches
the visible area in the background (at most `[basemap] fetch_max_mb`, 500 by default,
within `fetch_timeout`, 1 h; use the CLI for more). Nothing is fetched from Protomaps
except on these commands and that button. `[basemap] source` replaces the newest Protomaps
build with a fixed URL or local path of a basemap archive. `tiles fetch` also takes
`--min-zoom`, `--max-zoom` (15), `--source`, `--dry-run` and `--max-bytes`; `tiles base`
takes `--world-zoom` (8), `--source` and `--dry-run`.

```toml
[location]
enabled = true            # default; needs [records]
min_interval = "10s"      # thinning: a point closer than both of these to the last kept one
min_distance_m = 15       #   is not stored
stay_radius_m = 100       # detection: a stay stays within this radius
stay_min = "5m"           #   for at least this long
max_import_mb = 1024      # per uploaded file

[location.map]
tiles = "https://tile.openstreetmap.org/{z}/{x}/{y}.png"   # "" turns the map off
cache_mb = 300            # on-disk tile cache cap
```

Every key and the API are in DESIGN §30.

## Worker

    deploy/install-worker.sh --hub wss://hub.example.ts.net/ws/worker --name gpu1 --root ~/work
    mado enroll --hub https://hub.example.ts.net --name gpu1 --code <code>
    systemctl --user start mado-worker.service

If `systemctl --user` says "Failed to connect to bus", the shell lacks the user session
environment (typically after `su`). Fix it with

    export XDG_RUNTIME_DIR=/run/user/$(id -u) DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus

or log in via ssh instead.

Watch a session in a terminal: `tmux -f /dev/null -L mado attach`. Ctrl-C in a window detaches
the session (the hub will not restart it; continue with `claude --resume <id>` by hand).

**Usage limits on the subscription.** When Claude Code reports that the 5-hour or 7-day
window is used up, the turn ends and the transcript shows "Usage limit reached (5-hour
window). Resumes automatically at 02:30 (JST) · in 2 h 14 m" in your browser's time; the
details panel shows the windows ("5 h: 26 % · resets 11:30"). You may keep typing. About
two minutes after the reset the hub sends again, word for word, the messages that hit the
limit or came while it lasted, or asks claude to continue the interrupted work when the
limit struck mid-turn; a stopped session is resumed first. At most 6 automatic attempts in
a row. Untick "Resume automatically when the limit resets" in the banner or the panel to
continue by hand. Router sessions are not affected.

Recovery: the router listens on a fixed port (`router_listen`, default `127.0.0.1:8742`), so a
daemon restart does not break running sessions; the shim keeps the session's router token in
`spool_dir/<session>.token` (0600) and the hub pushes profile and keys again on reconnect, then
resyncs events from the spool. If a session's window is gone (tmux killed, reboot), the hub
has the worker recreate it as `mado shim --resume <claude-session-id>`. Spools live in
`spool_dir` (default `~/.local/state/mado/spool`), sockets in `runtime_dir` (default
`$XDG_RUNTIME_DIR/mado`, else `$XDG_STATE_HOME/mado/run`). Under
systemd the tmux server runs in its own `mado-tmux.scope`, outside the worker service.

**Jobs (inbox digests on the subscription).** On the machine whose `claude` is logged in to
the Claude subscription (e.g. the always-on host), add to `worker.toml`

```toml
jobs = true
# job_dir = "~/.local/state/mado/jobs"   # default $XDG_STATE_HOME/mado/jobs, created at start
```

and restart the worker (`systemctl --user restart mado-worker`). The worker offers the
capability `jobs` only when `jobs = true` and `<claude_home>/.credentials.json` (default
`~/.claude`) exists (on macOS
the login is in the keychain, so `jobs = true` is enough). Job sessions run in `job_dir`
(outside `project_roots`) with the default Claude Code config dir, so their transcripts land
in `~/.claude/projects/` like any session. Pin the machine with `[inbox.digest] machine =
"<name>"` in `hub.toml`; check the argv with `mado print-argv --job digest --cwd <job_dir>`.

Spools and token files of sessions the hub reports as ended or unknown are deleted by the
worker once they are older than `spool_retention` (default `168h`, at least `1h`).

The optional worker keys and their defaults are in `deploy/worker.toml.example`; an unknown
key stops the worker at start.

## Profiles

`subscription` (always present) runs plain `claude` with the normal login. A `router` profile
points Claude Code at the worker's loopback router (`ANTHROPIC_BASE_URL`, per-session bearer,
`ANTHROPIC_DEFAULT_{FABLE,OPUS,SONNET,HAIKU}_MODEL`, `CLAUDE_CONFIG_DIR=~/.mado/claude-<profile>`);
the router maps the names to upstream models and adds the upstream key. Claude never sees a key.
Upstreams may declare `context_window` and `max_output`; for the session's main model they
become `CLAUDE_CODE_MAX_CONTEXT_TOKENS` and `CLAUDE_CODE_MAX_OUTPUT_TOKENS`.

**OpenAI-compatible upstreams.** An upstream (or a `[[chat.models]]` entry) with
`kind = "openai"` is any chat-completions server: vLLM or tt-inference-server, Ollama,
LM Studio, llama.cpp. `base_url` is the API root with `/chat/completions` under it, the
key is optional (sent as `Authorization: Bearer`), and the router translates Claude Code's
Messages API traffic both ways (tool calls, images, reasoning as thinking blocks, usage
with cached tokens; `count_tokens` is estimated). Here the director (`fable`, the main
model) runs on a local server and the implementers stay on AI&:

```toml
[[profiles]]
name = "local-director"
kind = "router"
main = "local-glm"
[profiles.aliases]
fable = "local-glm"
opus = "ai-ds"
sonnet = "ai-ds"
haiku = "ai-flash"
[profiles.upstreams.local-glm]
kind = "openai"
base_url = "http://gpu1:8000/v1"          # vLLM; Ollama: http://127.0.0.1:11434/v1
model = "zai-org/GLM-5.1-FP8"             # the server's model name
timeout_first_byte = "180s"               # default 60s; a cold prefill takes longer
timeout_total = "20m"                     # default 10m
context_window = 131072                   # the server's limits, not the model card's
max_output = 16000
[profiles.upstreams.ai-ds]
base_url = "https://api.aiand.com"
model = "deepseek-ai/deepseek-v4-pro"
key_ref = "aiand"
[profiles.upstreams.ai-flash]
base_url = "https://api.aiand.com"
model = "deepseek-ai/deepseek-v4-flash"
key_ref = "aiand"
```

The server must support tool calls (vLLM: `--enable-auto-tool-choice
--tool-call-parser <parser>`, plus `--reasoning-parser` for reasoning models) and a
context window large enough for Claude Code's system prompt and tools (about 20k tokens
before any work). Price the local model with a `[[prices]]` entry (zero is fine) keyed on
its `model` string. Workers must run the same mado version as the hub: an older worker
ignores `kind` and would send the Messages API to the server.

**Role split.** By default every profile starts claude in a code session with three subagents
(`--agents`): `implementer` and `researcher` on the `opus` alias, `simple` on `sonnet`,
and a short prompt (`--append-system-prompt`) telling the main model to direct, delegate
through the Agent tool and review instead of writing the code itself. For a router profile
the aliases resolve through the profile's `aliases`, so e.g. GLM directs and DeepSeek
implements; an alias the profile does not set resolves to the main model. Chats and digest
jobs run without roles. Tune it per profile:

```toml
[profiles.roles]
enabled = true          # false: one model does everything
implementer = "opus"    # fable | opus | sonnet | haiku | inherit
researcher  = "opus"
simple      = "sonnet"
prompt = ""             # empty: mado's default delegation prompt
enforce = "edits"       # off | edits | all
```

The prompt alone is not enough (a GLM main model answered a "look into this directory"
question with its own Bash and Read calls), so the split is also enforced: a PreToolUse
hook passed with `--settings` runs `mado guard-tool`, which denies `Edit`, `Write` and
`NotebookEdit` (`all`: also `Bash` and `PowerShell`) when the **main** model calls them and tells it to
delegate to `implementer`, `researcher` or `simple`. Subagents are not affected: Claude Code
marks their hook calls with `agent_id`. `off` keeps only the prompt. Under `edits` the main
model can still read and run commands, as the user's rule allows for checks.

The New session form (Code tab) preselects the profile's `main` (subscription: `fable`), shows the
profile's alias and role tables and its `enforce` value, and allows only the profile's own
upstream names as an override. Permission mode is `default` (ask in the browser),
`acceptEdits` or `auto`, and `auto` is the default for new sessions on every profile. On
the subscription profile `auto` is Claude Code's own auto mode ("auto (claude decides)":
its classifier decides, and what it still escalates reaches you as an approval card). On a
router profile it is **mado auto mode** ("auto (mado decides)"), below. `dontAsk`, `plan`
and `bypassPermissions` are refused by hub and worker.

**Changing the mode while a session runs.** The details panel's permissions row is a
select. A change is stored and sent to the running claude at once through Claude Code's
stream-json control protocol (`set_permission_mode`), so the next tool call already uses
it; for a router session `auto` puts claude in `acceptEdits` and turns mado's policy on.
When claude cannot be told (an older worker, the machine offline, no answer in 5 s) the
panel offers "Restart to apply", which stops claude and resumes the conversation in the new
mode. A stopped session keeps the new mode for its next Resume.

**mado auto mode.** Claude Code's auto mode needs an Anthropic classifier, so with an
open-weight main model it silently starts in `default` and every tool call waits for you.
mado owns the permission prompt, so for a router session in `auto` ("auto (mado
decides)" in the form and the panel) the hub decides instead: claude runs with `--permission-mode
acceptEdits` (edits inside the project pass; git can undo them) and every other approval
request goes through, in order,

1. an earlier "Allow for session" for the same call;
2. **deny rules** that nothing overrides: `sudo`, `su`, recursive `rm` of `/`, `~`, `..`,
   `*` or `$HOME`, force pushes, `git reset --hard`, `git clean -f`, `git checkout -- .`,
   `curl … | sh`, `chmod -R 777`, `mkfs`, `dd of=/dev/…`, fork bombs, `shutdown`/`reboot`,
   `systemctl stop|disable|mask`, `kill -9`, `pkill`, `killall`, `tmux kill-server`,
   `claude login`, any path with `.ssh/`, `.env`, `*.token`, `secrets.toml`,
   `.config/mado/`, `.claude/settings.json` or a private key name, and writes under `/etc`,
   `/usr`, `/boot` or `/var/lib`. Claude is told "mado policy denied this: <rule>; ask the
   user in your reply if it is needed" and carries on;
3. **allow rules**: Read, Glob, Grep, WebFetch, the hub's web tools, TodoWrite, Task/Agent,
   and Bash lines whose every command (split on `;`, `&&`, `||`, `|`) is a read-only one
   (`ls`, `cat`, `grep`, `rg`, `find`, `git status|diff|log|show`, …) or a build step
   (`go build|test|vet`, `make [target]`, `pytest`, `cargo`, `npm test|run`, `git add|commit`,
   `mkdir -p`, `cp`, `mv`, `touch`, `cd`) whose paths and redirections stay inside the
   machine's project roots or `/tmp`. Anything the lexer cannot follow (`$(…)`, subshells)
   is never allowed by rule;
4. the **classifier**, a chat model named in `[auto] classifier`, called with a forced
   `decide` tool (allow, deny or ask, with a reason). 20 s per call, one retry; any
   failure means ask. Its tokens are
   usage rows of kind `auto`, paid by the session's owner;
5. you, as before. The card shows why mado asked.

Every automatic decision is a collapsed card in the transcript ("auto-allowed by mado: git
status", "auto-denied by the classifier: …") and a row in the audit log. Auto-allowed cards
are hidden unless "diagnostics" is ticked; denied ones always show. The details panel counts
the decisions and has a switch that sends every approval to you while claude keeps running
(`PATCH /api/sessions/{id}` with `{"auto": false}`). `/new <machine> <project> <profile>
auto` starts such a session from the composer. `[auto] allow` and `deny` add RE2 regexes to
the defaults (see `deploy/hub.toml.example`); without `classifier` only the rules run.
`auto_allow_all = true` on a router profile (a subscription profile refuses it) skips all of that for its sessions: in auto
mode every request is allowed at once (still recorded as an auto-allowed card and in the
audit log); questions still come to you (DESIGN §18.7).

**Which model did the work.** The session's details panel has a Models panel (turns per
model, main vs subagent, Agent calls, tokens), and `GET /api/sessions` carries the same
summary (`models`, e.g. `glm-5.3 ×15, deepseek-v4-flash ×14 (sub)`). On a worker, `mado session-models
~/.local/state/mado/spool/<session>.spool` prints the same table. Tool calls between two
texts collapse into one chunk ("Bash ×3"); a subagent's work nests under its Agent call.
Tick "diagnostics" to see hidden stderr lines such as `[claude-code:unrecognized_model]`.

In a session, the composer also accepts `/new <machine> <project> [profile] [mode]` (exact names from
the machine's project list; default profile `subscription`, default mode `auto`; double-quote a path with spaces:
`/new gpu1 "/home/me/my app"`). "New session here" in the details panel opens the form with
the session's project and folder preselected. Stop ends the current turn (also Esc in the
composer); the session takes the next message. End session ends the turn and lets claude
exit; a message sent after that is refused until you Resume.

## Every Claude Code session (complete session record)

The hub keeps the record of every AI session, also Claude Code sessions started in a terminal
on any machine that runs a worker (DESIGN §34). The worker tails the JSONL transcripts (not
subagent transcripts in subdirectories) under
`claude_home` (default `~/.claude`), mado's per-profile dirs (`mado_config_dirs`, default
on) and any `[ingest] config_dirs`,
every `poll` (10 s), and ships new complete lines in batches; each batch waits for the hub's
acknowledgement, so a slow or absent hub only makes the worker wait. Live session frames always
go first on the worker's connection, and the batch size follows the link (`pace = "auto"`, the
default; `batch_kb` and `max_kb_per_sec` are optional caps), so a backfill over a slow link does
not hold up running sessions and needs no manual throttling. The
worker remembers per file its offset, inode and hashes of the first and last bytes in
`[ingest] state_file`: an appended line is sent once, a truncated, rotated or rewritten file is
read again from the start (the hub stores only the lines it does not have yet). Conversations
of mado's own sessions are not stored twice. In `worker.toml` `[ingest]`, `include` and
`exclude` take directories or globs (`exclude = ["~/work/secret"]` keeps a project off the
hub); `backfill_days` limits the first run. It is on by default (off under `mado local`);
`[ingest] enabled = false` turns it off.

On the hub such a session is an ordinary session of the machine's owner with a terminal mark
(sidebar, `/sessions`), read-only: no composer, no stop or resume. The owner is set on the
machine's page (`/machines/<name>`, admins), else in `[ingest] owners` in `hub.toml`, else it is
the hub's only user; a machine without one keeps its transcripts until an owner is set. Large
tool results and other long bodies are stored compressed and shared by content; the transcript
shows a preview with "Show full". `/sessions` filters every session by origin, machine,
project directory, time and text; the machine's page shows the ingestion status (a progress bar
with the rate and an estimate of the time left while the worker catches up, files, backlog, last
sync, unreadable files, errors) and the storage its sessions use; `/admin/machines` has the hub-wide storage
summary. Recorded sessions get chat digests like other sessions (`[records.digest]
include_external_sessions`); lines older than `backfill_days` there count as digested, so the
first run does not send years of transcripts to the model. Nothing expires unless `retention_days`
is set in `hub.toml` `[ingest]`. For links from other pages: `GET /api/sessions/lookup?claude_session_id=`,
`GET /api/sessions/find?…`, `GET /api/sessions/{id}/summary` and `/s/{id}?seq=N`.

### The older one-shot import

With `claude_history = true` and `[ingest] enabled = false` in `worker.toml` (with both on,
only `[ingest]` runs) the worker ships the transcripts of the
user's own Claude Code (`~/.claude/projects/*/*.jsonl`, or `claude_home`) and of mado's
per-profile config dirs (`~/.mado/claude-*/projects/*/*.jsonl`) to the hub. Nothing is ever
written to those files. After each connect the hub tells the worker how far it has each file;
the worker then sends only the tail of files whose size or mtime changed (every 60 s, or at
once with "Rescan now" on `/history`). A last line without a newline is held back until it is
complete; a file that shrank is sent again from the start. Every line is stored raw; lines
that are not JSON are kept and shown as "unparsable", unknown entry types as collapsed JSON.

`/history` (admins only) lists transcripts by machine with
a search over title and directory; `/history/{id}` renders one with the session view's
transcript (same blocks and tool chunks), 300 lines per page. "Resume in mado" starts a subscription session with
`claude --resume <id>` in the transcript's directory (which must lie inside one of the
machine's projects); it is offered only for transcripts from `~/.claude`.
