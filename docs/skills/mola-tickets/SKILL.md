---
name: mola-tickets
description: Read, claim, note and file tickets in a Mola project with the `mola ticket` command. Use when a task mentions a Mola ticket ID, when MOLA_TICKETS or MOLA_RUN_ID is set, or when you find work outside your ticket's scope that should be recorded rather than done.
---

# Working with Mola tickets

Draft. The `mola ticket` command described here is proposed in
`docs/ticket-store.md` and does not exist yet.

Tickets are Mola's backlog and its long-term memory. Use `mola ticket`, never
the database file directly. Add `--json` when you parse output.

## At the start of a step

```bash
mola ticket context "$TICKET"
```

This prints the ticket, its acceptance criteria, open blockers, its parent,
recent notes and related tickets. Read the notes before starting: they hold
what earlier attempts tried and learned.

## Rules

- **Work only on the ticket your run claimed.** Its ID is in the event file
  (`.issue` in `$MOLA_EVENT_FILE`). Don't claim other tickets.
- **Never add or remove the `approved` label, and never close tickets.** The
  operator decides both. The command refuses these when `MOLA_RUN_ID` is set.
- **Exit code 13 means the ticket changed since you read it.** Nothing was
  written. Read it again with `mola ticket show` and decide whether your
  change still makes sense; don't retry blindly.
- **No secrets in ticket text.** Writes containing a likely credential are
  refused. Describe where a value lives, not the value.

## Recording what you learned

Before you finish, append a note with what you did, what you found and what
is left:

```bash
mola ticket note "$TICKET" "Fixed the parser for empty input. Tests in parse_test.go. Still slow on files over 10 MB; see mo-8k2p."
```

Keep notes short and specific: file names, commands, decisions and reasons.
A later agent will read them instead of repeating your work.

## Filing work you found

If you find a bug or task outside your ticket's scope, file it instead of
doing it:

```bash
mola ticket new "Parser is slow on files over 10 MB" -type bug -p 2 \
  -d "Measured 40 s on a 12 MB file with mola run parse." -from "$TICKET"
```

`-from` links it to your ticket. New tickets wait for the operator's approval
before any flow runs them, so filing is safe.

If your ticket can't be finished until another one is done, say so:

```bash
mola ticket link "$TICKET" -blocked-by mo-8k2p
```

## Finding related work

```bash
mola ticket search "parser timeout"
mola ticket ready
```
