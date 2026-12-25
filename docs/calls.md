---
title: Agent calls and saved prompts
parent: Reference
nav_order: 5
---

# Agent calls and saved prompts

Every prompt an agent answers is one call: an ordinary prompt step, one branch of a parallel step, or a judge. This page covers how a call ended, the prompts Mola keeps, and what happens when Mola stops a call.

`mola show <run-id>` has a line for each call, with the agent, how it ended, and turns and session if the CLI reports them. `mola run` prints the run ID, and `mola runs` lists earlier ones.

```text
── 1. build (prompt) ok → done cost=$0.0120  [1.064s]
call: builder · ok · 2 turns · session s-1  [404ms]
   Done.
```

| Command | What it does |
|---|---|
| `mola show <run-id>` | Each step with its calls: outcome, turns, session |
| `mola calls <run-id>` | Everything recorded, as JSON |
| `mola calls -prompts <run-id>` | The prompt each call was given |
| `mola calls -hooks <run-id>` | Results of the hooks around the calls |
| `mola purge -prompts` | Deletes saved prompts |

- [Outcomes](#outcomes)
- [What a record has](#what-a-record-has)
- [Saved prompts](#saved-prompts)
- [How Mola stops a call](#how-mola-stops-a-call)
- [Git variables](#git-variables)

## Outcomes

| Outcome | Meaning |
|---|---|
| `ok` | The agent answered. It may still have been refused a tool on the way: see `denials`. |
| `error` | It failed in a way that isn't listed below, or the model refused to answer. `detail` has the CLI's own message. |
| `limit_turns`, `limit_cost` | It reached the CLI's turn or spending limit, such as `--max-turns` or `--max-budget-usd`. |
| `rate_limited` | The provider refused the request because of too much use. Wait before trying again. |
| `auth` | The provider refused the login or API key. |
| `incomplete` | The answer was cut off at the output token limit or because the context window was full, or never matched the requested JSON schema. For Codex and Antigravity also: the CLI ended early or gave no answer. `detail` says which. Also a [review](reviews.md) that doesn't count. |
| `denied` | The CLI ended the call because it refused a tool. Only Antigravity's calls end this way. |
| `violation` | Something changed that [the agent's limits](agent-limits.md#what-mola-compares) don't allow. `detail` lists what, and how the call itself ended if that wasn't `ok`. |
| `timeout` | Mola stopped it at the step's or agent's `timeout`. |
| `cancelled` | Mola stopped it because the run ended: `max_duration`, you stopped the run in the [dashboard](dashboard.md), or Mola itself was stopped. `detail` says which. |
| `interrupted` | The worker disappeared, so nobody knows how the call ended. |

Any outcome but `ok` fails the call. An `ok` call can still be refused by an [`after` hook](hooks.md), which has its own result. `violation`, `timeout` and `cancelled` are Mola's own reasons. They are never guessed from the exit code or from what the CLI printed on its way out.

## What a record has

`mola calls <run-id>` prints one JSON object for each call. Here is one, shortened:

```json
{
    "seq": 1,
    "branch": -1,
    "step": "look",
    "agent": "reviewer",
    "harness": "claude-code",
    "model": "claude-opus-5-5",
    "started_at": "2026-12-25T09:20:54.644617Z",
    "finished_at": "2026-12-25T09:20:54.925985Z",
    "outcome": "violation",
    "cost_usd": 0.012,
    "cost_known": true,
    "input_tokens": 900,
    "output_tokens": 50,
    "cache_read_tokens": 4000,
    "session_id": "s-1",
    "turns": 2,
    "detail": "changed during the call, by the agent or by something else (nothing was reverted): although access is read: extra.txt"
}
```

`seq` is the step's number in the run. `branch` is the branch's index in a parallel step, -1 for an ordinary prompt and -2 for a judge. Most fields that Mola doesn't know are left out. A cost that it doesn't know is 0, with `"cost_known": false`. `prompt_sha256` and `agent_sha256`, not shown here, are hashes of the prompt and of the agent's settings, so you can tell whether two calls had the same. **The agent's `env` isn't part of its hash:** two calls with the same `agent_sha256` can have had different environment variables.

Only the Claude Code adapter reports the full list of outcomes, with `turns`, `denials` and `cache_read_tokens`. [Codex](vendors.md#codex) has no limits on turns or cost, and doesn't report turns. Mola reads `rate_limited` and `auth` from the text of its message, so either can also show up as `error`. [Antigravity](vendors.md#antigravity) also reports `denials` and `cache_read_tokens`. It has no limits on turns or cost and doesn't report turns either, and says why it failed only in text, as Codex does. Pi, OpenCode and custom commands end as `ok`, `error`, `incomplete` (reviews only), `violation`, `timeout`, `cancelled` or `interrupted`. All but `echo` and custom commands report a `session_id`. A call that Mola stopped usually has none, because these CLIs report it with their result. Codex reports it at the start.

`cost_known` says whether `cost_usd` is the whole cost. `cost_estimated` means that Mola worked it out from the call's tokens and your [`prices`](vendors.md#prices), because the CLI doesn't report a cost.

`input_tokens` leaves out tokens read from the prompt cache, which are counted in `cache_read_tokens`. For Claude Code both cover every model the call used, including subagents, as the cost does.

Mola doesn't copy the CLI's transcript. Use `session_id` with the CLI itself, such as `claude --resume <id>`, for as long as it keeps the session. Mola runs Pi with `--no-session`, and Codex with `--ephemeral` if the agent has `access: read` or `edit`, so those keep none.

## Saved prompts

Mola saves each prompt as the agent received it, after the template was filled in. The same text is stored once, however many calls used it. Likely secrets are replaced first, as in [other saved data](security.md), and with the same gaps. If a later run uses the same prompt and knows of another secret in it, such as a newly set variable, that is replaced in the saved copy too. A prompt can contain anything the event, earlier outputs or `.Vars` put in it.

To save only a hash of each prompt:

```yaml
settings:
  log:
    prompts: false
```

This doesn't delete what is already saved. To do that:

```bash
mola purge -prompts
```

It asks first. `-before 2026-12-01` deletes only prompts that were last used before that day, and `-yes` doesn't ask, for scripts.

Purged prompts also leave the [search index](memory.md). The calls and their hashes stay, so you can still tell which runs used the same prompt. Purging also rewrites `mola.db` without the unused space where SQLite can leave old copies. That briefly needs up to twice the file's size in free disk space, and running flows can't save while it happens, so purge a large database when nothing is running. If the rewrite fails, or another Mola process is reading the database, a copy can remain in `mola.db` or `mola.db-wal`; the command says so, and purging again removes it. `purge` is for you, not for a run: with `MOLA_RUN_ID` set it refuses. Purging doesn't touch events, outputs, backups or the CLI's own transcripts.

## How Mola stops a call

A call, script or trigger that Mola stops is asked to exit first (`SIGTERM`), along with everything it started. Whatever is still running after 5 seconds is killed. This gives an agent CLI time to save its session and end its own commands.

The same goes for what an agent CLI leaves running in the background when it exits by itself: a dev server, or a script that would edit a file later. Mola ends it before it [compares the workspace](agent-limits.md#what-mola-compares). What a script or hook of yours leaves running goes on.

Neither signal reaches a process that has moved to its own process group. **Claude Code does this for command hooks**, so a hook that is running when Mola stops the call can finish later. Make such hooks short, or give them their own timeout.

## Git variables

Git sets `GIT_DIR`, `GIT_WORK_TREE` and `GIT_INDEX_FILE` for hooks and for `git rebase --exec`. They override the directory a command runs in, so Mola removes them, and the other variables that locate a repository, from everything it starts: its own Git commands, agents, scripts and triggers. Each one uses the repository of its working directory. If a script needs one of these values, pass it under another name. For an agent, set it in the agent's `env`.
