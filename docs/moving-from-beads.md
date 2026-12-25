---
title: Moving a project from Beads
parent: Guides
nav_order: 18
---

# Moving a project from Beads

Mola used to read tickets from [Beads](https://github.com/steveyegge/beads). Now it keeps them itself. If your project has tickets in Beads, one command copies them all.

```bash
mola ticket import -from-beads
mola route
```

The first command runs `bd export` and copies what it prints. The second shows where the tickets would go.

**The move is one way.** Mola can't read Beads any more, and nothing you change in Mola afterwards reaches Beads. The import only reads Beads, so your old tickets stay as they are.

You need this page if a command says:

```text
mola: found Beads tickets in /path/to/project/.beads but none in /path/to/project/.mola/tickets.db: Mola no longer reads Beads. Run mola ticket import -from-beads to move them, or set tickets: {source: native} in mola.yaml to start without them
```

- [Move the tickets](#move-the-tickets)
- [Start without the old tickets](#start-without-the-old-tickets)
- [What becomes what](#what-becomes-what)
- [What is different afterwards](#what-is-different-afterwards)
- [Import again](#import-again)
- [Project paths with special characters](#project-paths-with-special-characters)

## Move the tickets

1. **Stop `mola serve`** and anything else that uses the project.

2. **Save what is ready now**, to compare later:

   ```bash
   bd ready --unassigned --limit 0 --json > ready-beads.json
   ```

   If you still have the version of Mola that read Beads, `mola route | sort > route-beads.txt` with that version is better.

3. **Remove `source: beads`** from `tickets` in `mola.yaml`. With it, the project doesn't load.

4. **Import.** This runs `bd export` in the project, which finds the same `.beads/` as any `bd` command, perhaps in a parent directory:

   ```bash
   mola ticket import -from-beads
   ```

   On a computer without `bd`, import a file that was made elsewhere with `bd export > export.jsonl`. `-` reads stdin:

   ```bash
   mola ticket import -from-beads export.jsonl
   ```

   Either all tickets are imported or none.

5. **Read what it prints.** It shows how many tickets there were of each kind, what it had to change, and what it left out:

   ```text
   imported 3 tickets with 5 events from Beads into /path/to/project/.mola/tickets.db
   approved and ready: 1 (mola route shows which of them serve starts on)

   status             blocked → deferred  1
   status             open                2
   type               bug                 2
   type               decision → task     1
   link               blocks → waits_for  1
   note               from comments       1
   note               from notes          1
   not imported       external_ref        1
   link not imported  blocks external:x   1
   ...
   ```

6. **Compare.** `mola ticket ready -json` should name the tickets that `bd ready` did, and `mola route | sort | diff route-beads.txt -` should show no other flows. The exceptions are under [What is different afterwards](#what-is-different-afterwards).

7. **Change your flows.** Replace their `bd` commands with `"$MOLA_BIN" ticket claim` and `"$MOLA_BIN" ticket note`, as in [Claim in the first step](tickets.md#claim-in-the-first-step). Install [the ticket skill](tickets.md#the-ticket-skill) for your agents, so that they stop using `bd`.

8. **Hold what shouldn't run**, with `mola ticket label <id> approved -remove`. **Every ticket that is approved, ready and not assigned is new work now, also if it already ran under Beads.** `mola route` shows these as `→ <flow>`.

9. **Start `mola serve` again.**

### If the import stops

Nothing was imported. The message names each ticket, by line, that needs a decision:

| Message | What to do |
|---|---|
| `unknown ticket type decision` | Mola has the types `bug`, `feature`, `task`, `chore` and `epic`. Pass `-default-type task`, or another of these, for all types it doesn't know |
| A status it can't map (`pinned`, `hooked`) | `bd update <id> --status open`, then import again |
| A likely secret, with ticket and field | Remove it from the Beads ticket. Change the credential too: it was saved in plain text |
| `use mola ticket import -from-beads` | You left out `-from-beads` for a file from `bd export` |
| A file from `mola ticket export` | That isn't Beads. Use `mola ticket import <file>` |

An import that stops can leave an empty `tickets.db`. That doesn't count as moved. Correct the problem and run the command again.

## Start without the old tickets

```yaml
tickets: {source: native}
```

With this in `mola.yaml`, Mola ignores `.beads/` and starts with no tickets. `native` is the default and the only value.

Without it, Mola refuses to start on an empty board. That applies to a project that has a `mola.yaml`, no tickets in `tickets.db`, and a `.beads/` directory, in the project itself or in a parent up to the top of its Git checkout. `mola route`, `mola triage` and every `mola ticket` command except `import` and `help` then stop with the message above. If the project has ticket flows or a council, so do `mola validate`, `mola poll`, `mola serve` and the dashboard.

## What becomes what

IDs, titles, descriptions, acceptance criteria, labels, priorities, assignees and times are kept. Times are cut to the second, in UTC. The approval label is a label, so **approved tickets stay approved**, for the flow that your routes give them at the import. A claim by a Mola run stays too, so that run is still found.

| In Beads | In Mola |
|---|---|
| Status `open`, `in_progress`, `closed` | The same |
| Status `blocked` | `deferred`, until you run `mola ticket reopen <id>` |
| Status `deferred` with a date | `open`, and waits until that date |
| Status `deferred` without a date | `deferred` |
| Status `in_progress` without an assignee | `deferred` |
| Link `blocks`, `conditional-blocks`, `waits-for` | `waits_for`: the ticket waits until the other one is closed |
| Link `parent-child` | `parent` |
| Link `discovered-from` | `discovered_from` |
| Any other link | `related` |
| A link to something that `bd export` leaves out, such as `external:` | Dropped, and listed as `link not imported` |
| Design text | A note that starts with `Design:` |
| Each comment | A note by its author |
| Notes | One note |
| A reason for closing, except the standard one | A note that starts with `Closed:` |
| Owner, start time and counts | Dropped without a message |
| Any other field, such as `external_ref` | Dropped, and listed as `not imported` |

A ticket that is open or deferred and has an assignee waits. The import lists these tickets. `mola ticket release <id>` clears the assignee of an open one, and `mola ticket reopen <id>` that of a deferred one.

## What is different afterwards

These tickets can show another state in `mola route` than they had under Beads:

- **A ticket that already ran** (`done (fix)` before) shows `→ fix`. Mola's IDs for events have a new form, so it doesn't know that the ticket was handled. It would run once more, within the limit for runs of the same ticket, which still counts the old runs.
- **A child of a ticket that waits** isn't held back by its parent any more. Beads held back all levels below. If such a child shows `→ plan`, remove its approval, or let it wait too: `mola ticket link <child> -blocked-by <ticket>`.
- **A child of a ticket that is deferred to a date** isn't held back either. Remove its approval, or give it the date: `mola ticket defer <child> -until <date>`, with a date like `2027-02-01T09:00:00Z`.
- **A ticket with a `waits-for` link** waits until the other ticket is closed. In Beads it was enough that the other one's children were closed.
- **A ticket that waited only for a dropped link** doesn't wait any more.
- **A ticket deferred to a date** is listed as `waiting`. Beads didn't list it.

A label or link you change on a ticket is now a new revision of it, and so new work if the ticket is approved, ready and not claimed. Under Beads it wasn't.

The history of old runs stays in `.mola/mola.db`, and `mola runs` still shows it.

## Import again

The import works only in a project without tickets. To repeat it, stop everything that uses the project, delete `.mola/tickets.db` and the files `tickets.db-wal` and `tickets.db-shm` beside it, and import again. **This deletes every change made in Mola since the first import.**

Revisions then start again from the Beads history. A ticket that already ran in Mola can reach a revision number that ran before, and then shows as `done` and doesn't run. The import warns when that can happen. Edit such a ticket until its revision is past the old one.

## Project paths with special characters

This has nothing to do with Beads, but matters when you update from the same old versions. If the path of your project contains `#`, `?` or a `%` followed by two hexadecimal digits, they kept `mola.db` in another place: SQLite cut the path at `#` or `?`, and decoded `%20` and the like. A project in `proj #2`, for example, has a file `proj ` beside it.

Mola now always uses `.mola/mola.db`. Without the old file it wouldn't know what ran, and would run old events again. Stop `mola serve`, and move the old file to `.mola/mola.db` before you start the new version. If the old file has others beside it that end in `-wal` and `-shm`, move them too, with the same new name.

## Check the import yourself

To test the import against the `bd` you have installed, run this in a checkout of Mola. It uses a temporary repository:

```bash
MOLA_TEST_BEADS=1 go test ./cmd/mola -run TestBeadsImport -count=1
```

If scripts of yours still write to Beads, they can check a text for secrets first. `mola scan` reads stdin, prints the kind and line of each likely secret, and exits with 1 if there is one:

```bash
printf '%s' "$text" | mola scan
```
