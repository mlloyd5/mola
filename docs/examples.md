---
title: Runnable examples
nav_order: 7
---

# Runnable examples

The Mola repository has complete projects that you can run and take apart. All of them work offline, without an API key: scripts or the `echo` harness, which returns its prompt, stand in for the models. Only [some flows of starter](#starter) are for real models.

Work on a copy, so that nothing stays in the repository. From its top directory, with `mola` [on your `PATH`](getting-started.md#put-mola-on-your-path):

```bash
dir=$(mktemp -d)
cp -R examples/inbox-watch/. "$dir"
cd "$dir"
```

Those marked with Git need a repository with a commit. Make one in the copy. The name is for the commits here and in the examples:

```bash
git init -q -b main
git config user.name Demo
git config user.email demo@example.invalid
git add .
git commit -q -m "Start"
```

Check the project with `mola validate`. If it warns that an agent works outside Git, this repository is missing. Then follow the section of the example below.

## All projects

| Project | Shows | Needs |
|---|---|---|
| [feature-delivery](#feature-delivery) | A plan, from tickets to reviewed commits | Git |
| [guarded-change](#guarded-change) | Tests that send an agent back, and protected files | Git |
| [hands-off](#hands-off) | A plan that is built, reviewed, fixed, merged and closed while nobody looks | Git |
| [accept](#accept) | Bugs that Mola approves, checks and closes by itself | Git |
| [cross-review](#cross-review) | Another vendor's model reviews, and one round of fixes | Git |
| [swarm](#swarm) | Workers that share out a job on a message board, and a council that accepts it | Git |
| [review](#review) | Three reviewers, and proof for what they find | Git |
| [ticket-council](#ticket-council) | Agents that vote on where a ticket goes | nothing |
| [tickets](#tickets) | Routing, approval and claims | nothing |
| [plans](#plans) | A plan's way through its stages | nothing |
| [model-bakeoff](#model-bakeoff) | A pool that learns which model wins | nothing |
| [experiment](#experiment) | A named experiment and promotion | Git |
| [memory](#memory) | A run that uses what earlier runs recorded | nothing |
| [inbox-watch](#inbox-watch) | A run for each new file, and a daily digest | nothing |
| [starter](#starter) | Loops, pools, votes and hooks, one small flow each | some flows: real models |

New to Mola? Start with `climb-demo` in starter, then guarded-change, then feature-delivery.

## feature-delivery

A plan of three tasks becomes three tickets. For each one, a script changes a small shell tool, the tests run, a step commits, and a second script reviews the commit. You accept the work between the stages, and in the end the tool does what the plan asked for.

The copy needs a Git branch, because the build flow refuses to work on `main`:

```bash
git switch -q -c finish-items
mola plan apply finish-items -yes
mola plan start finish-items -yes
```

Look at `flows/build.yaml` for the way from ticket to commit, and at `plans/finish-items.md` for the plan. [Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/feature-delivery) · Guides: [Plans](plans.md), [Tickets](tickets.md)

## guarded-change

An agent's first change fails a test. The `after` hook refuses it, the agent gets the test's output, and its second try passes. A `before` hook stops the agent on `main`, so make a branch first:

```bash
git switch -q -c slug-dashes
mola run change
git commit -q -a -m "Join words with a dash"
```

A second flow, `shortcut`, tells the agent to change the expected results instead, and `protect` ends that call: the run fails, on purpose. It has to start from the old tool on `main`, where there is something to cheat about:

```bash
git switch -q -c shortcut main
mola run shortcut
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/guarded-change) · Guides: [Hooks and checks](hooks.md), [Agent limits](agent-limits.md)

## accept

Bugs with the label `auto-ok` need no word from you: Mola approves them, a script fixes them, another reviews the commit, the tests run, and the ticket closes. For the second bug the review finds a problem, so its ticket waits for you.

```bash
export MOLA_SETTINGS="$PWD/settings.yaml"
mola ticket new "Greet people by their whole name" -type bug -label auto-ok
mola ticket new "Say something without a name" -type bug -label auto-ok
mola settings
```

Mola leaves a new ticket alone for two minutes, since its author may still be writing. After that:

```bash
mola poll fix
mola ticket list -all
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/accept) · Guides: [Let Mola decide](autonomy.md), [Your settings](settings.md)

## hands-off

The plan of feature-delivery once more, but nobody accepts anything by hand. Each ticket is built in a worktree and reviewed. For the first one the review finds a problem, so there is a second round. Then Mola runs the tests, merges the work into `origin`, updates the checkout, closes the ticket and starts the next one. `origin` is only a directory here:

```bash
git init -q --bare -b main .mola/origin.git
git remote add origin "$PWD/.mola/origin.git"
git push -q -u origin main
export MOLA_SETTINGS="$PWD/settings.yaml"
mola plan apply finish-items -yes
mola validate
```

Then `mola serve` needs about five minutes, most of them waiting. Its README also says what to switch on first in a project of your own, and what later. [Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/hands-off) · Guides: [Let Mola decide](autonomy.md), [Your settings](settings.md)

## cross-review

An author writes a change, and a reviewer that could be from another company looks at it. A command, not a model, decides which findings are real. The author gets one round to fix those, and a second review looks at the result.

The flow refuses to work on `main` and wants to know what to do:

```bash
git switch -q -c pages
mola run deliver -set task="Add a command pages ITEMS SIZE to paginate.sh"
mola findings
```

Its README shows the settings for Codex or Antigravity as the reviewer. **Neither adapter has ever run with its real CLI.** [Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/cross-review) · Guides: [Reviews](reviews.md), [Vendors](vendors.md)

## review

Three reviewers with different questions look at the same change, without seeing each other's answers. Another agent then tries to prove what they found, and one finding turns out to be about lines that don't exist.

```bash
mola run review
mola findings
mola finding show 1
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/review) · Guide: [Reviews](reviews.md)

## swarm

Three workers write a page for each of three functions. Nobody assigns the pages: each worker claims the next free one on the message board. A council of three then votes. It objects to one page, any worker takes that one again, and the second vote accepts.

```bash
id=$(mola run swarm | cut -d' ' -f1)
mola board read "$id"
mola board claims "$id"
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/swarm) · Guide: [Message board](board.md)

## ticket-council

Three agents judge the effort and scope of each ticket. The majority picks the flow: one step for a small ticket, a plan first for a hard one, and questions for the author if they disagree. You still approve each ticket.

```bash
mola ticket new "Fix a typo in the help text" -type bug -d "It says databse."
mola triage
mola route
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/ticket-council) · Guide: [Routing by council](councils.md)

## tickets

The smallest project with tickets: bugs go to the flow `fix`, and features and tasks to `plan`. Each flow claims its ticket first and leaves a note at the end. The agents only repeat their prompt.

```bash
bug=$(mola ticket new "Crash on empty input" -type bug)
mola ticket label "$bug" approved
mola route
mola poll fix
mola ticket show "$bug"
```

[Files](https://github.com/mlloyd5/mola/tree/main/examples/tickets) · Guide: [Tickets and routing](tickets.md)

## plans

The way of a plan through `apply`, `start`, `advance` and `close`, with agents that only repeat their prompt, so nothing is really built. The flow `draft` shows how an agent writes a plan. The [tutorial](tutorial.md) uses this project.

```bash
mola plan apply csv-export -yes
mola plan start csv-export -yes
mola plan status csv-export
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/plans) · Guide: [Plans](plans.md)

## model-bakeoff

Three scripts play models that make different mistakes. A pool picks two for each task, the better answer wins, and the pool learns, separately for sums and for words. The numbers differ each time, because the pool draws at random. In the flow `slogan`, a judge picks without knowing who wrote what.

```bash
for i in 1 2 3 4 5 6 7 8 9 10; do mola run sums; mola run words; done
mola arms -class sums models
```

[Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/model-bakeoff) · Guides: [Pools](pools.md), [Parallel steps](parallel.md)

## experiment

Two workers raise the number in a file, each in its own worktree. You promote the winner, and the next run goes on from there. Your own `value.txt` stays at 0: a promotion changes only Mola's record.

```bash
id=$(mola run improve | cut -d' ' -f1)
mola promote "$id" 1
mola run improve
mola experiments -name counter
```

[Files](https://github.com/mlloyd5/mola/tree/main/examples/experiment) · Guide: [Experiments](experiments.md)

## memory

The first run fails, on purpose. The second one searches what was recorded, has one agent write a brief of it, and gives that to the agent that does the work.

```bash
mola run check -set size=12
mola run task -set task="raise the size limit"
```

`scripts/fixes.sh` shows a search program that an agent could write for itself. It needs `jq`; the flows don't. [Files](https://github.com/mlloyd5/mola/tree/main/examples/memory) · Guide: [Memory](memory.md)

## inbox-watch

A script trigger looks into `inbox/`, and each new or changed file gets a run that writes a summary to `outbox/`. The second `poll` finds nothing new. A cron flow puts all summaries into one text each day.

```bash
mola poll summarize
mola poll summarize
mola run digest
```

Its README also shows what happens with a file that fails, and how to keep strange file names out of your commands. [Files and full walk-through](https://github.com/mlloyd5/mola/tree/main/examples/inbox-watch) · Guide: [Triggers](triggers.md)

## starter

A collection of small flows for one project. **Don't run `mola serve` or `mola poll` here:** two flows have triggers that ask GitHub and call Claude.

These run offline:

| Flow | Shows |
|---|---|
| `climb-demo` | A loop that improves a score until it reaches the goal |
| `best-of-n` | Parallel branches, of which the best score wins |
| `hook-demo` | A check that refuses the first answer |
| `bandit-demo` | A pool that learns. It fails on purpose when the pool picks `dry`, and picks `dry2` more often over time |

**These call real models and cost money:**

| Flow | Calls |
|---|---|
| `ask` | Pi or OpenCode, with the model that you set up there |
| `best-of-models` | Claude: three answers and an Opus judge |
| `triage-council` | Claude: three models that vote |
| `pr-review` | Claude, for each open pull request of a GitHub repository. It saves its review as `reviews/<run-id>.json` and writes nothing to GitHub. Needs `gh`, signed in, and `jq`. Set your own repository under `repos` first |
| `pr-digest` | Claude, on weekdays at 17:00. Needs `gh`, signed in |

```bash
mola run climb-demo
mola runs
```

[Files](https://github.com/mlloyd5/mola/tree/main/examples/starter) · Guides: [Flows and steps](flows.md), [Agents](agents.md)
