# Agents vote on where a ticket goes

Three agents judge the effort and the scope of each ticket. What a majority agrees on picks the flow: a small ticket gets one step, a hard one a plan first, and one on which they split gets questions for its author.

It runs offline: scripts vote, and `echo` agents, which repeat their prompt, stand in for the ones that work. It needs only `mola`. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/ticket-council/. "$dir"
cd "$dir"
mola validate
```

```text
ok: 5 agents, 4 flows
```

## Judge the tickets

Make three tickets. `mola ticket new` prints the ID of each, which is random:

```bash
typo=$(mola ticket new "Fix a typo in the help text" -type bug -d "It says databse.")
format=$(mola ticket new "Store settings as TOML" -type feature -d "Change the file format from INI, and migrate the files that people have.")
slow=$(mola ticket new "Search is slow" -type bug)
mola route
```

```text
TICKET     TYPE     P  ROUTE     WHY                                TITLE
demo-0a28  feature  2  triaging  rule 1 is waiting for the council  Store settings as TOML
demo-c8sq  bug      2  triaging  rule 1 is waiting for the council  Search is slow
demo-cp7k  bug      2  triaging  rule 1 is waiting for the council  Fix a typo in the help text
```

`mola route` only shows where tickets would go. The first rule needs a verdict, so all three wait. Run the council:

```bash
mola triage
mola route
```

```text
judged 3 tickets
TICKET     TYPE     P  ROUTE                   WHY                   TITLE
demo-0a28  feature  2  unapproved (careful)    needs label approved  Store settings as TOML
demo-c8sq  bug      2  unapproved (clarify)    needs label approved  Search is slow
demo-cp7k  bug      2  unapproved (quick-fix)  needs label approved  Fix a typo in the help text
```

Ask why a ticket goes where it goes:

```bash
mola route "$slow"
```

```text
demo-c8sq  Search is slow
unapproved (clarify): needs label approved
council: effort split, scope narrow

RULE  MATCH                                      FLOW       RESULT
1     council effort easy, council scope narrow  quick-fix  no: the council split on effort
2     council effort medium or hard              careful    no: the council split on effort
3     any ticket                                 clarify    chosen
```

The three answered easy, medium and hard, so there is no majority for the effort. On the scope they agreed. Each field is decided by itself.

## Approve and run them

You approve a ticket after the verdict, so you know which flow you approve it for:

```bash
mola ticket label "$typo" approved
mola ticket label "$format" approved
mola ticket label "$slow" approved
mola route
mola poll quick-fix
mola poll careful
mola poll clarify
```

```text
TICKET     TYPE     P  ROUTE        WHY                                                TITLE
demo-0a28  feature  2  → careful    rule 2: council effort medium or hard              Store settings as TOML
demo-c8sq  bug      2  → clarify    rule 3: any ticket                                 Search is slow
demo-cp7k  bug      2  → quick-fix  rule 1: council effort easy, council scope narrow  Fix a typo in the help text
20261225-092252-99ab95  quick-fix  succeeded  steps=3  cost=$0.0000
1 run succeeded
20261225-092252-ad5d81  careful  succeeded  steps=4  cost=$0.0000
1 run succeeded
20261225-092252-b5081c  clarify  succeeded  steps=3  cost=$0.0000
1 run succeeded
```

`mola poll` runs one flow's tickets once. `mola serve` does all of this by itself, except the approval: it judges new tickets and runs approved ones until you stop it.

A finished run doesn't close its ticket. Each is `in_progress` now and has a note that names the run. If you accept the work, close it:

```bash
mola ticket show "$typo"
mola ticket close "$typo"
```

```text
status in_progress  type bug  priority 2  revision 4
...
notes:
2026-12-25T09:22:52Z mola:20261225-092252-99ab95:
   Done in one step: mola show 20261225-092252-99ab95 (awaiting review)
```

## Say more, and get another verdict

A verdict is for the ticket's text. Answer the question that `clarify` had, and the council judges the ticket again:

```bash
mola ticket release "$slow"
mola ticket edit "$slow" -d "It opens the index for each word. Replace that with one lookup for all of them."
mola triage
mola route "$slow"
mola ticket label "$slow" approved
mola poll careful
```

```text
judged 1 ticket
demo-c8sq  Search is slow
unapproved (careful): approved to run clarify, but now goes to careful; approve it again
council: effort hard, scope broad
...
1 run succeeded
```

Your first approval was for `clarify`, so it doesn't count for `careful`. The ticket ran only after you approved it again.

## What to look at

- [mola.yaml](mola.yaml): `tickets.council` names the flow, its step, and the fields with the values that count. The routes match on them. The last one, `match: {}`, takes every ticket that no other rule took. Without it, such a ticket would have no flow and stay where it is.
- [flows/size.yaml](flows/size.yaml): the vote. `quorum: 2` is a majority of three, which a council needs. With `else: done` a split ends the run normally. `max_objective_runs` limits how often one ticket is judged.
- [flows/careful.yaml](flows/careful.yaml) and [flows/clarify.yaml](flows/clarify.yaml) read the verdict as `.Event.council.effort`. A field on which the council split isn't there, so they use `default`.
- [scripts/sizer.sh](scripts/sizer.sh): goes by a few words of the ticket. Change it, or a ticket, and run `mola triage` again. If you change what a council's agents or flow say in the YAML, Mola judges every open ticket that needs it again. It doesn't notice a change inside this script.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each vote and each run sends the ticket to Anthropic and costs money.** `mola serve` pays for a vote on every new or edited ticket, before anyone has approved it.

```yaml
agents:
  # No tools: they read tickets that nobody has approved.
  sizer-1: {harness: claude-code, model: claude-haiku-5-5, access: none, limits: {usd: 0.05}}
  sizer-2: {harness: claude-code, model: claude-sonnet-5-5, access: none, limits: {usd: 0.10}}
  sizer-3: {harness: claude-code, model: claude-opus-5-5, access: none, limits: {usd: 0.20}}
  planner: {harness: claude-code, model: claude-opus-5-5, access: read, limits: {usd: 1}}
  worker:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    limits: {turns: 40, usd: 2}
    timeout: 30m
```

- Make the project a Git repository first. Mola needs it to see whether `planner` changed something.
- `worker` edits the files in your checkout and commits nothing. Have it work on a Git branch, and add your tests as a [check](../../docs/hooks.md). [examples/feature-delivery](../feature-delivery) does both.
- `mola validate` now warns about flows that can get in each other's way under `mola serve`:

  ```text
  warning: careful/plan (planner) may run while quick-fix/fix (worker) changes the same checkout, which would count as a change by planner; run worker in worktrees
  warning: clarify/ask (planner) or size/vote (sizer-1, sizer-2, sizer-3) may run while careful/work (worker) or quick-fix/fix (worker) changes the same checkout, which would count as a change by planner, sizer-1, sizer-2, sizer-3; run worker in worktrees
  ```

  The call by `planner` would end as `violation`, although `worker` made the change. Run one flow at a time with `mola poll`, or let the agents that edit work in [worktrees](../../docs/worktrees.md).
- Limit what the council may cost in a run with `max_cost_usd` under `limits` in `flows/size.yaml`. `max_objective_cost_usd` is refused for a council.

More: `mola ticket help`, and in the documentation [Routing by council](../../docs/councils.md) and [Tickets and routing](../../docs/tickets.md).
