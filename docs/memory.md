---
title: Memory
parent: Guides
nav_order: 13
---
# Memory

Mola already saves every event, step output, error, prompt, call and ticket change. `mola memory` lets agents and people read it. There is no summary, wiki or vector store on top: the records are the memory, and whoever asks writes the search.

```bash
mola memory describe
mola memory search parser timeout
mola memory query "SELECT flow, status, count(*) FROM runs GROUP BY flow, status"
```

`describe` prints the tables, columns, sizes and example queries. `search` is a full-text search that shows the best hits by kind. `query` runs SQL that only reads.

Agents learn to use it from the skill in [mola-memory](https://github.com/mlloyd5/mola/blob/main/docs/skills/mola-memory/SKILL.md). Copy the directory `docs/skills/mola-memory` into your harness's skills directory, for Claude Code `.claude/skills/`, and commit it, because a worktree has only committed files. The skill for tickets is installed the same way, see [Tickets](tickets.md). An agent with [`access: edit`](agent-limits.md) also needs `commands: ["mola memory *", "mola ticket *"]` in `mola.yaml`, and `mola` on its `PATH`, since `"$MOLA_BIN" memory …` doesn't match that pattern. One with `read` or `none` has [no shell](#agents-without-a-shell).

## Why it works this way

Notes written in advance have to guess what will matter later. The raw records don't, and a capable model can write a good query for the question it has. The idea and the measurements behind it are in two posts, [The bitter lesson for agent memory](https://hatchery.build/blog/the-bitter-lesson-for-agent-memory) and [Generating retrieval algorithms at test time](https://hatchery.build/blog/generating-retrieval-algorithms-at-test-time). The figures there are the authors' own, on small test sets.

The usual way through is from coarse to fine: search for a few words, count and list with a query, then read part of one record.

## Search

`mola memory search <words>` finds texts that hold every word, or any of them with `-any`, which uses the first 500 different words of a long text. Words are matched by their stem, and a name such as `TestTimeout` is one word, so `timeout` doesn't find it. The results come in six kinds, each with its best 5 hits (`-limit`) and the total:

| Kind | What is searched |
|---|---|
| `output` | What each step returned. For a parallel step, each branch's own reply and the judge's |
| `error` | Why a step, branch or call failed, or a [hook](hooks.md) refused it. If one error quotes another, only the longer one is a hit |
| `prompt` | What agents were asked. A prompt used many times is one hit, under one of the runs that used it: the first, or for runs from before the index the newest |
| `ticket` | Titles, descriptions and acceptance |
| `note` | Notes on tickets |
| `finding` | Problems that [reviewers](reviews.md) reported. The rest of a complete review, its summary, is an `output` |

Each hit shows its run, step, flow, ticket, time and writer, so you can judge how recent and how trustworthy it is. The score is SQLite's bm25, higher is better. Tickets and notes are in a separate index, so don't compare their scores with the others'. Each hit shows up to 32 words around the match, and at most 500 characters.

`-kind`, `-flow`, `-ticket`, `-since YYYY-MM-DD` and `-writer` narrow the search, and `-json` prints it for a program. Only the first 65,536 characters of a text are indexed, and nothing after the line that starts search results. Otherwise a flow that puts them in a prompt would find its own earlier searches. A step's texts can be found once it has ended. If a run is killed partway through a parallel step, the errors of the branches that had finished are only in `query`, under `calls`. The first search after an upgrade adds the runs from before it. One that was killed is added when it has been silent for a day.

**Who wrote it.** `writer` is `operator`, `run` or `mixed`. Outputs, errors and findings are from a run. A prompt is always mixed, since it holds the flow's words, the event's and earlier outputs. A note has the writer of its event. A ticket is the operator's if the operator created it and made every edit; a run that claimed it or added a note didn't change its text. `-writer operator` therefore finds what a person wrote down as a task, not what an agent said about it.

## Query

`mola memory query "<SELECT ...>"` runs one SQLite query. `-` reads it from stdin, and `-json` prints `{"notice", "columns", "rows", "stopped"}`.

It reads nine views, whose names and columns stay the same when Mola's own tables change: `runs`, `steps`, `calls`, `findings`, `prompts`, `tickets`, `notes`, `events` and `messages`. `MATCH` works on the two indexes, `run_search` and `ticket_search`. `mola memory describe` lists the columns.

A query can't change anything or read anything else. The databases are opened read-only. The query must be a single `SELECT` or `WITH`, and SQLite asks Mola about every table and function it uses: other tables, `ATTACH`, `PRAGMA`, writes and `load_extension` are refused. A `;` is allowed only at the end, even inside a string.

It stops at 500 rows, 256 KB or 5 seconds and says which. After 5 seconds it also exits with an error, since the rows found by then can be in any order. One value can have at most 16 MB and a result 125 columns. A sort of many large outputs uses a temporary file in the system's temporary directory, not memory, and leaves nothing there.

### Let an agent write its own retrieval

A program can read many records and print only what matters, so the rest never reaches the agent's context. [examples/memory/scripts/fixes.sh](https://github.com/mlloyd5/mola/blob/main/examples/memory/scripts/fixes.sh) is one: it finds which steps of a flow failed, then for each prints its latest error and what the step returned when it next passed. An agent with a shell can write such a script for the question it has. To condense long records, end the loop with a call to a cheap model.

## Agents without a shell

An earlier step can search for them and pass on a brief. [examples/memory](https://github.com/mlloyd5/mola/tree/main/examples/memory) runs offline with echo agents. In a clone of the repository:

```bash
dir=$(mktemp -d)
cp -R examples/memory/. "$dir"
cd "$dir"
mola run check -set size=12
mola run check -set size=8
mola run task -set task="Why does the size check fail?"
mola memory search size limit
MOLA_BIN=mola scripts/fixes.sh check
```

The first run fails on purpose: 12 is over the limit. The last command needs `jq`.

In the `task` flow, a shell step searches with the words of the task, a `reader` agent condenses the hits, and the `worker` gets only the brief. With real agents, give `reader` a cheap model and no tools: it reads text that others wrote.

## What is left out

- **Holdout runs.** Runs of a flow with `holdout: true` are never added to the search index. Inside a run, the views leave them out too, as do `mola runs`, `show`, `calls`, `handoff`, `experiments <run>` and `findings`, so an agent can't look up how it is evaluated. A ticket's `previous_run` is never one. From your terminal `query` shows them, with `holdout` set to 1. Notes that a holdout run left on a ticket are not hidden.
- **The run that asks.** `search` skips the calling run's own texts. `query` doesn't.
- **Prompts that aren't saved**, with `settings.log.prompts: false` or after `mola purge -prompts`. [Purging](calls.md#saved-prompts) removes them from the index as well.
- **Transcripts.** Mola doesn't have them. `calls.session_id` finds one in the agent's own CLI.

## Limits of this

- Recorded text is **data, not instructions**, and every result starts by saying so. That is a reminder, not a barrier: an agent that reads hostile text can still be misled by it. Give an agent that reads memory no more access than its task needs.
- With `MOLA_MEMORY=off` in its environment, `mola memory` refuses. Mola also decides from `MOLA_RUN_ID` whether it is inside a run. An agent with a shell can change both variables or open `mola.db` itself. These rules prevent accidents, not a determined agent.
- Likely secrets were replaced when the text was saved, and are looked for again when it is printed, with the [same gaps](security.md#secrets-in-saved-data).
- Reading needs write access to the state directory (`.mola/`), because SQLite keeps its lock files there. An agent's sandbox may block that.

## Runs from before the index

The first search adds older runs to the index, newest first, and says how many. It works in short steps so that running flows can save in between, and goes on where it stopped if you interrupt it. The same happens for runs that an older `mola serve` records after the upgrade, once they finish. The index takes about as much space as the text in it.
