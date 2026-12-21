# Event jobs: sessions started from outside

`mado event emit <name> --at <time>` tells the hub that an event happened. The hub looks
up the jobs registered for that event name and starts their sessions through the same
path as an approved session start. mado has no clock, no cron expressions and no
scheduler: something outside (a systemd timer, a CI job, a script) decides when; the
jobs decide what.

## Registering a job

Jobs are kept in the hub database. Their owner edits them on the Schedules page (below);
the CLI opens the database directly like the other admin commands (`--config` defaults to
`hub.toml`):

```
mado event job set nightly-check --event timer.hour.03 --user <owner sub> \
    --page runbook --section nightly --kind code --item 42 [--profile P] [--folder F]
mado event job list [--event E]
mado event job rm nightly-check
```

- `--page` and `--section` name the section whose text is the session's brief, as the
  reader shows it (`read` with `section`); it must fit an approval card (4000 bytes).
- `--item` is the work item the session runs on (its project gives the machine and the
  directory of a code session, and the chat defaults).
- `--folder` places the session in that folder. Without it the item's project decides.
  A project's folder makes the session that project's; any other folder leaves it
  outside a project.
- `set` on an existing job changes only the flags given. Several jobs may share an event.

A new job, and any change to a job's fields, leaves it **unapproved**. Every change is in
the audit log (`event_job_create`, `event_job_change`, `event_job_remove`).

## The Schedules page

The account menu's **Schedules** (`/events`) lists your own jobs with their event, the
section of the brief, the work item, whether the job is approved for the section's current
text, and the last run with its detail. Below it are a form to add a job and the recent
runs of your jobs.

- **When** offers the hours of the hourly timer (`timer.hour.HH`, the local hour of the
  machine that runs the timer; the hub does not convert it), or any other event name.
- **Preview** reads the section exactly as an event would and shows the whole text with
  its version. **Add and approve** is possible only after it, for that page and section.
- Adding approves the text shown, in the same step as the job is stored
  (`event_job_approve` in the audit log). If the section changed between the preview and
  the press, the hub refuses and asks you to preview again. A job that could not start
  (no such work item, a code job without the project's machine and directory) is refused
  with the reason.
- If the section changes later, the job shows "needs approval" and the next event raises
  the card as described below. **Edit** fills the form with the job; adding it again
  approves the new text.
- **Remove** deletes the job; its log rows stay.

Job names are unique across the hub. The page lists, changes and removes only your own
jobs; a name another user's job holds is refused. When `[events] key_ref` is not set the
page still works and says that events will not arrive.

## Approval

When an event fires a job, the hub reads the section's current text and version (v=N):

- the job is approved for this version and this exact text: the session starts;
- otherwise nothing starts and the owner gets an approval card ("Run event job …") on
  the Approvals page, showing the job, the event, the section and its version, the work
  item and the full brief. While a card for the same job, version and text waits, later
  events point at it instead of raising another.

Approving the card records that version as approved (`event_job_approve` in the audit
log) and starts the session with exactly the text the card showed, even if the page
changed since. From then on the job starts on its own until the section changes or the
job is edited. A card expires after 24 hours; the next event raises a new one.

A job whose previous session is still running (starting, running or waiting for an
approval) is skipped for that event.

## Emitting

```
mado event emit timer.hour.03 --at 2026-12-10T03:00:00+09:00
```

The hub URL and the token come from `--hub` and `--token` (or `--token-file`), or from
the environment variables `MADO_HUB_URL` and `MADO_EVENT_TOKEN`. The command waits for
the starts (a code session can take up to 2 minutes to come up), prints one line per job
and exits non-zero when the request is refused or a job failed.

## Exactly once, and redoing a run by hand

The hub handles each (event name, scheduled time) pair once. The time is parsed as
RFC 3339 and stored as the instant in UTC, so `2026-12-10T03:00:00+09:00` and
`2026-12-09T18:00:00Z` are the same pair. A repeat starts nothing, adds no log rows and
answers with the first outcome. Two requests at the same moment start one session.

There is no retry and no catch-up. If a run failed, or the machine was off when the timer
should have fired, redo it by hand: start the session from the work item, or emit the
event again with a different `--at` (for example the current time).

## The log

```
mado event log [--event E] [--limit 50]
```

prints one row per event and job: `started`, `awaiting_approval`, `skipped`, `failed`,
or `no_job` for an event without jobs, with a short detail, the session id or the
approval id, and the times. When a card is decided later, its rows change in place to
`started` (with the session), `rejected`, `expired` or `superseded`, and show when they
were updated. A row left at `starting` means the hub stopped during the start.

## Deployment

1. Pick a token and add it to the secrets file (`~/.config/mado/secrets.toml`, mode 0600):
   `[keys] events = "<a long random token>"`.
2. Add to `hub.toml` and restart the hub:
   ```
   [events]
   key_ref = "events"
   ```
   Without `[events] key_ref` the route `POST /api/events/emit` answers 404. A `key_ref`
   missing from the secrets file stops the hub at start.
3. On the machine that keeps time, write `~/.config/mado/event.env` (mode 0600):
   ```
   MADO_HUB_URL=https://mado.example.org
   MADO_EVENT_TOKEN=<the same token>
   ```
4. Copy `deploy/mado-event.service` and `deploy/mado-event.timer` to
   `~/.config/systemd/user/`, then `systemctl --user daemon-reload` and
   `systemctl --user enable --now mado-event.timer`. The service emits
   `timer.hour.HH` (the local hour) with the hour's start as the time. mado's install
   scripts do not install these units.
5. Add jobs for the hours you want on the Schedules page, which approves them, or
   register them with the CLI (`--event timer.hour.03`), let the first event raise the
   card, and approve it.
