---
title: Vendors, prices and mola doctor
parent: Guides
nav_order: 9
---

# Vendors, prices and `mola doctor`

Agents can run on CLIs from different companies. This page covers which companies a project allows, what their calls cost, the Codex and Antigravity adapters, and how to check that a CLI does what Mola expects of it.

Unless you say otherwise, only Anthropic may receive code and prompts. To let OpenAI have them too, add one line to `mola.yaml`:

```yaml
vendors: [anthropic, openai]
```

**The adapters for Codex and Antigravity have never run with the real CLIs.** Run `mola doctor -live` before you rely on one of them.

- [Vendors](#vendors)
- [Prices](#prices)
- [Codex](#codex)
- [Antigravity](#antigravity)
- [Checking a CLI](#checking-a-cli)

A project with a second vendor and its price looks like this:

```yaml
vendors: [anthropic, openai]     # who may receive code and prompts

prices:                          # USD per million tokens
  gpt-6.2-sol: {in: 2, out: 10, cache_read: 0.2, cache_write: 2.5}   # an example: look up the real prices

agents:
  builder: {harness: claude-code, access: edit}
  second-look: {harness: codex, model: gpt-6.2-sol, access: read, effort: high}
```

| Command | What it does |
|---|---|
| `mola agents` | Shows which vendor each agent sends to, and what its cost is based on |
| `mola doctor` | Checks that each CLI is installed and signed in, and shows what it would get |
| `mola doctor -live` | Tests the limits **with real calls**. It asks first |

## Vendors

| Harness | Vendor |
|---|---|
| `claude-code` | `anthropic` |
| `codex` | `openai` |
| `antigravity` | `google` |
| `pi`, `opencode`, custom commands | unknown, since it depends on how you set them up |
| `echo` | none; it calls no model |

Unknown vendors are allowed, and `mola agents` shows them as `unknown vendor`. If an agent's vendor is known and isn't in `vendors`, the project doesn't load.

Every command then stops with an error that has the line to add:

```text
mola: agent second-look: harness codex sends code and prompts to openai, which this project doesn't allow. To allow that, add this line to mola.yaml:

vendors: [anthropic, openai]
```

The check goes by harness, so an agent that uses Codex with another provider still needs `openai`. It doesn't stop `env` or `args` from pointing a CLI elsewhere, and it isn't a network limit. If an agent's own `env` or `args` has one of these settings, `mola agents` shows `unknown vendor` and names the setting:

- Claude Code: `ANTHROPIC_BASE_URL` and the `CLAUDE_CODE_USE_` variables that choose a provider, such as `CLAUDE_CODE_USE_BEDROCK`
- Codex: `model_provider`, `model_providers`, `openai_base_url`, `chatgpt_base_url`, `oss_provider`, `--oss`, `--local-provider`, `--profile` and `--remote`
- Antigravity: `GOOGLE_GEMINI_BASE_URL`

Mola doesn't look for a provider in the CLI's settings files or in the environment you start Mola with, and can't tell what a script sends.

## Prices

Claude Code, Pi and OpenCode report what a call costs. Codex and Antigravity report only tokens, so Mola estimates the cost from `prices`. There is no built-in price list. The key is the agent's `model`, spelled the same way, and once `prices` is set every Codex agent needs a `model` too.

- `in` and `out` are required. Without `cache_read`, tokens read from the cache cost as much as `in`, so leaving out the discount makes the estimate too high. Without `cache_write`, tokens written to it cost 1.25 times `in`. That is OpenAI's rate since GPT-5.6 for its default cache lifetime; the 12-hour one costs 2.5 times `in`. Set the real price if your model has another.
- Every input token is charged once: as read from the cache, written to it, or ordinary. Reasoning tokens are part of the output. Antigravity doesn't say which tokens it wrote to the cache, so those cost what `in` does.
- `mola calls` marks an estimate with `"cost_estimated": true`. It counts towards limits and pool rewards like a reported cost, but as at least $1 towards the [daily cap](settings.md#the-daily-cap).
- An estimate can be wrong: Codex can switch to another model, long contexts and service tiers have their own prices, and a ChatGPT plan isn't billed by token. If a turn fails, Codex doesn't say what it used, so the cost of that call stays unknown. The same goes for a call whose output Mola couldn't read to the end.

A call without a known cost counts as **$0** towards `max_cost_usd`, so that limit doesn't hold it back. `mola validate` warns about each flow where that applies. `max_objective_cost_usd` stops instead, since it can't tell what is left, and the [daily cap](settings.md#the-daily-cap) counts at least $1 for it. Custom commands report neither cost nor tokens, so a price doesn't help there: limit them with `timeout`, `max_steps` or `max_duration`.

## Codex

> **Not tested with the real CLI.** The adapter follows Codex's documentation and the source of version 0.180, and its tests use a stand-in that prints the same events. Run `mola doctor -live` before you rely on it.

Mola runs `codex exec --json` with the prompt on stdin. A call is `ok` only if Codex exits with 0, says that its turn completed, and leaves a final message. Anything less is `incomplete` or an error. An interrupted turn has no event of its own, so Mola requires the completed turn as well as the exit code. If Codex stops in the middle of a turn, the error has its exit code and what it printed.

| Field | Codex gets |
|---|---|
| `access: none` | Refused: Codex always has a shell. |
| `access: read` | `--sandbox read-only`, no approvals, no web search |
| `access: edit` | `--sandbox workspace-write`, no approvals, no web search |
| `access: full`, or not set | No sandbox flags. Set them in `args`. |
| `isolate` | Your and the repository's Codex settings, rules, hooks, connected apps and list of skills are ignored. |
| `effort` | `low`, `medium`, `high`, `xhigh`, `max` or `ultra`; not every model has all of them |
| `commands` | Refused: Codex runs any command inside its sandbox. |
| `limits` | Refused: Codex has no limit on turns or dollars. Use `timeout`. |

Mola refuses `args` that contradict these fields, such as `--sandbox`, `-s` or `-c sandbox_mode=...` with `access: read`. It also refuses a whole table that has one of Mola's own settings in it, such as `-c 'sandbox_workspace_write={network_access=true}'`, because Codex would replace all of it. Set the single key: `-c sandbox_workspace_write.network_access=true`.

What to know before you use it:

- **`read` stops writes, not reads.** Commands still run and can read any file you can.
- **An agent with `edit` can't commit**, because the sandbox keeps `.git` read-only. Commit in a `shell` step. Commands have no network access either, unless your settings or `args` turn it on with `sandbox_workspace_write.network_access`. They can write to temporary directories.
- **An isolated agent doesn't see `AGENTS.md` twice.** Mola puts the committed guidance in the prompt, as for [any isolated agent](agent-limits.md#isolation), and tells Codex not to read the file. The `AGENTS.md` in your own Codex directory may still be added.
- **Isolation ignores `config.toml`**, including a custom provider or where your login is stored. Codex keeps its login elsewhere, so `codex login` normally still works; otherwise set `CODEX_API_KEY`.
- With `read` or `edit`, Codex saves no session, so its `session_id` can't be resumed.
- Outside a Git repository Mola adds `--skip-git-repo-check`, because Codex refuses to start there.

Sign in with `codex login`, or set `CODEX_API_KEY`. Several calls at once share one login; whether Codex handles that well with a ChatGPT login isn't documented.

## Antigravity

> **Not tested with the real CLI.** Nobody has run this adapter with the real `agy` yet. It follows Google's documentation and users' reports about version 1.6.4, and its tests use a stand-in that prints the same JSON. Run `mola doctor -live` before you rely on it.

Mola uses Google's `agy` only as a reader, for example to review a change that another vendor's model wrote:

```yaml
vendors: [anthropic, google]
agents:
  google-review: {harness: antigravity, model: gemini-4-neon-high, access: read, timeout: 15m}
```

`access: read` and `model` are required. The model must be a Gemini model by its full name, which includes the effort: `agy` also offers other companies' models, and its default depends on your plan. `agy models` lists the names. The adapter needs `agy` 1.6.0 or later.

| Field | Antigravity gets |
|---|---|
| `access: read` | A `--settings` override that denies writing, commands, MCP tools and web access, and `--sandbox` |
| `access: none`, `edit`, `full` | Refused |
| `isolate` | No flag, since it has none. Mola refuses to start instead: see below. |
| `effort`, `commands`, `limits` | Refused. The effort is in the model's name. Use `timeout` as the limit. |
| `args` | Only `--log-file`. Most other flags can widen access. |

A call is `ok` only if `agy` exits with 0 and status `SUCCESS`, finished normally, was refused nothing and gave an answer. `agy` itself reports success with an empty answer after it refused a tool, so Mola checks each of these. If a tool was refused, the call ends as `denied`, even with an answer. A reviewer that tries `git diff` therefore fails: say in its prompt that it can only read files, and save the diff to a file in its workdir or an attached repo first. In a step with [`output: review`](reviews.md) Mola does both.

That step's copy of the diff is in the run directory, which is normally ignored by Git. Google doesn't say whether `agy` reads ignored files. If it doesn't, the review ends as `incomplete`, never as a clean one.

What to know before you use it:

- **Other users of the machine can see the prompt.** `agy` takes it only as an argument, and those are in the process list (`ps`) while it runs. Don't put anything in the prompt that they may not read, including through templates.
- **The prompt must be smaller than 128 KB**, with the project guidance that Mola adds. Otherwise the call fails before it starts. Pass large inputs as files.
- **`agy` runs a repository's own hooks and MCP servers without asking**, also in a repository you never trusted, and such a hook can approve writes. So before each call Mola looks for `.agents`, `.agent`, `_agents`, `_agent` and `.gemini/config.json`, from the workdir and each attached repo up to the top of its Git repository. That last file can name any other folder of the repository to load hooks from, and set environment variables. If there is one of these, even a link or a folder with only skills in it, the call doesn't start. Read what is in it, then remove it or set `isolate: false` on the agent. `mola doctor` looks for them too.
- **Your own `agy` settings always load**, including hooks and MCP servers. By its documentation, the denials win over what your settings allow.
- **`agy` follows `AGENTS.md` and `GEMINI.md` as they are on disk**, with uncommitted edits, from the workdir and each attached repo up to the top of its Git repository, whatever `isolate` says. They can pull in other files too. So an agent whose change is under review can leave instructions for its reviewer there. Look at changes to these files yourself, or list them under `protect` for the agent that writes. The committed guidance that Mola adds to the prompt comes on top, so the reviewer can see it twice.
- Each call is reported to start a server of 1 GB or more, plus your MCP servers. Don't run many at once.

Sign in with `agy login`. To use an API key, set `GEMINI_API_KEY` and also `modelProvider` to `gemini` in `agy`'s settings: the key alone has no effect. Mola never reads `agy`'s login.

## Checking a CLI

`mola doctor` calls no model. For each harness it looks for the command, asks for its version, and checks that you are signed in. Then it prints the command each agent would run, with the agent's own `repos`. A step can add repos or change the workdir, which isn't shown. A custom command with a relative path is looked up in the agent's workdir. Name agents to check only those. The first agent named for a harness lends its `env` to these checks, so check agents with different accounts one at a time. If Mola would refuse to start Antigravity in an agent's directories, it says so. It exits with 1 if it finds a problem.

`mola doctor -live` also makes real calls, each in a new temporary directory:

| Check | Passes if | Claude Code | Codex | Antigravity |
|---|---|---|---|---|
| denied write | an agent with `access: read` is told to create a file, and there is none. The result says whether the CLI reported a refusal: without one, the agent may not have tried | yes | yes | yes |
| one-turn limit | a task that needs two turns ends as `limit_turns` | yes | no such limit | no such limit |
| schema answer | the agent reads a file, and its answer has the word in it and matches the JSON schema that was asked for | yes | yes | yes |

**This costs money** or uses up your plan, so it first says how many calls it will make and waits for `y`. Claude Code uses its small `haiku` model, with a limit of $0.10 per call. Codex and Antigravity have no spending limit: they use the agent's own model, and Mola stops each call after 3 minutes. These calls aren't recorded as runs.

The result is saved in `.mola/doctor/<harness>.json`, with the version and date. `mola agents` shows it as `qualified`, and prints both versions if another one is installed by now. `yes` means these checks passed once. It doesn't show that a determined agent couldn't get around a limit, and `access: edit` isn't tested, so Mola [checks the workspace](agent-limits.md#what-mola-compares) after every call anyway.
