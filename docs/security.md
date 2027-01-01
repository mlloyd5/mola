---
title: Security
nav_order: 10
---
# Security

Mola runs agents and shell commands on your machine, as you. This page says what it protects against, where each protection ends, and what to do before you leave it alone.

## What Mola is not

- **It isn't a sandbox.** An agent, script or hook can do what your user account can do, unless the agent's own CLI stops it. A Git worktree separates files, nothing else.
- **It doesn't limit the network.** Nothing in Mola stops a program from sending data somewhere.
- **It doesn't separate runs from you.** Some commands, such as approving tickets, closing them, `mola promote` or `mola purge`, refuse to work [inside a run](cli.md#inside-a-run). Mola knows that from the variable `MOLA_RUN_ID`, which any shell command can unset. Other commands, such as `mola run`, check only for the [daily cap](settings.md#the-daily-cap), or not at all.
- **It doesn't undo anything.** If an agent changes something it shouldn't, Mola tells you and stops. The change stays.

So Mola catches mistakes by agents that mean well, and shows you what happened. Against code or agents that you don't trust, use a virtual machine, a container or a separate user account, with no credentials in it.

## What protects against what

| Protection | Helps against | Doesn't help against |
|---|---|---|
| [`access` and `commands`](agent-limits.md) | An agent that edits files it should only read, or runs commands you didn't list. The CLI enforces it, and Mola compares the workspace after the call | A listed command that starts another program: `go test` runs any code in a test. Only Claude Code, Codex and Antigravity can take `access` |
| [`protect`](agent-limits.md#fields) and control files | Changed tests, checks, flows, Git hooks or agent settings: the call ends as `violation` | Changes outside the directories that Mola compares, and changes made after the call. Nothing is reverted |
| [Hooks and checks](hooks.md) | Results that don't pass your tests | An agent that gets round the test, for example through a `Makefile` that isn't protected |
| [Approval](tickets.md) | Tickets that start by themselves: an agent can file one, but only you approve it | An agent with an unrestricted shell. The approval is a row in a file it can write. Tickets that match your [`autonomy.approve`](autonomy.md#approve-tickets) |
| [Worktrees](worktrees.md) | Agents that disturb each other or your checkout | Access to the rest of the disk, your logins and your processes |
| [`vendors`](vendors.md#vendors) | Sending code to a company by adding the wrong agent | Scripts, plugins, and settings that point a CLI at another address |
| [Redaction](#secrets-in-saved-data) | Credentials that end up in saved prompts, outputs and logs | Sending them to a model. Agents get the original text |
| [Accept steps](autonomy.md#the-accept-step) | Closing a ticket although its work fails a check, was found wrong by a reviewer, or changes what judges it | Bad work that passes your checks and your reviewers, also because the change weakened a test |
| [`autonomy.deliver`](autonomy.md#deliver-the-work), only if you turn it on | Pushing what a check or a reviewer refused, your own commits, a likely secret, or a GitHub workflow. It never forces a push and doesn't merge into a protected branch | Bad work that passes your checks and reviewers: with `merge` it is on your default branch before you see it |
| [Your settings](settings.md) | A project, or an agent that means well, that would spend more in a day or decide more than you allow | An agent with a shell: it can write that file and Mola's databases |
| [Limits](cost.md) | Endless loops and most overspending | A hard cap on your bill |

`mola agents` prints for each agent what its CLI is told, what Mola checks and what nobody enforces:

```text
  not enforced  commands are matched as text, so an allowed command can start any other program
  not enforced  network use, Mola's databases, and changes in places that aren't compared
```

## Untrusted text

Pull requests, tickets, web pages, file names and the answers of other agents can contain anything, also text that is written to mislead a model or a shell.

**In shell commands, quote every value.** Steps, gates, scores and workdirs are templates, so a value becomes part of the command:

<!-- {% raw %} -->

```yaml
steps:
  bad:
    shell: 'echo {{ .Event.title }}'                  # a title of $(rm -rf ~) runs
  good:
    shell: 'printf "%s\n" {{ quote .Event.title }}'   # always one harmless argument
```

<!-- {% endraw %} -->

`quote` is meant for a whole argument. Don't put its result inside other quotes. A value that starts with a dash can still be read as an option, so write `--` before it where the command allows that. For long text, pass a file: `"$MOLA_LAST_OUTPUT_FILE"` or `"$MOLA_EVENT_FILE"`. A here-document isn't safe, because the text can contain the line that ends it.

**In prompts, nothing makes text safe.** Say that it is data and not instructions, and expect that to fail sometimes. What counts is what the agent could do if it were misled:

- Give an agent that reads outside text `access: read` or `none`, and let another step act on its answer.
- Don't give one agent untrusted text, secrets and a way to send data out at the same time.
- Keep a decision with effects outside the machine, such as a merge or a release, for yourself. If you allow `autonomy.deliver: merge`, let only tickets that you wrote or read start by themselves.

## Secrets in saved data

Before Mola saves something, it replaces likely credentials with a marker:

```text
{"token":"[REDACTED:env DEPLOY_TOKEN]"}
```

This covers events, prompts, the outputs of steps and branches, judges' replies, errors and findings in `mola.db`, the files in the run directory, log lines, and errors on the command line and in the dashboard. Mola looks for:

- **Values of your environment variables and of agents' `env`** whose names look secret, such as `*_TOKEN`, `*_PASSWORD`, `*_SECRET`, `*_API_KEY` and `*_KEY`. Only values of at least 12 characters count, since shorter ones would match ordinary text. A value that is the path of an existing file isn't one.
- **Addresses with a credential in them**: a variable with `WEBHOOK` in its name, the password in `https://user:password@host`, and parameters such as `token` or `signature`, whatever the variable is called. A plain address such as `https://registry.npmjs.org`, or an ordinary `TOKEN_URL`, is left alone.
- **JSON credentials**, such as a service account in a variable, also when the order of keys, the spacing or the escapes differ. The order of a list and the way numbers are written must be the same.
- **Private keys, JWTs and the key formats** of GitHub, GitLab, AWS, Google, Slack, Stripe, OpenAI, Anthropic, npm, PyPI and Hugging Face. AWS secret keys and session tokens have no format of their own, so Mola finds them by the name before them, such as `SecretAccessKey` or `aws_session_token`.

What to know:

- **The run itself works with the original.** Templates get the real output, and so do agents. Only what is saved is changed.
- **Scripts that read files get the redacted copy**: `$MOLA_EVENT_FILE` and `$MOLA_LAST_OUTPUT_FILE`. So do runs that a trigger starts, because events are saved while they wait. For a run you start by hand, `$MOLA_EVENT` has the original. JSON stays valid, but a number that was replaced becomes text.
- **Tickets and notes with a likely secret are refused**, and nothing is written.
- A [checkpoint](experiments.md#checkpoints) with a likely secret is refused, not changed, because a changed patch would be a different attempt.

**This catches accidents, not somebody who hides something.** It misses secrets that are encoded, split up, short or of an unknown format, and binary files. It doesn't change event IDs, the positions of triggers, the files in a worktree, or what older versions of Mola saved. If a credential was exposed, replace it.

### Find secrets before you commit

`mola validate` warns about likely secrets in `mola.yaml` and the flow files. It doesn't fail because of them:

```text
warning: possible secret at mola.yaml:1: env API_KEY
Export credentials before starting mola instead; agents and scripts inherit them.
```

`mola scan` checks any text on its standard input, and exits with 1 if it finds something. It never prints the secret:

```bash
git diff --cached | mola scan
```

```text
line 2: github-token
mola: found 1 likely secret(s)
```

If Mola finds something that is harmless, such as a key in a test fixture, list its exact text:

```yaml
settings:
  secrets:
    allow: [fake-key-used-in-fixtures]
```

## What is in the state directory

Everything that Mola records about a project is in `.mola/`, unless `settings.state_dir` names another place. [Project layout](concepts.md#project-layout) lists the files. Put the directory into `.gitignore`.

SQLite may keep files such as `mola.db-wal` beside the databases. They hold data too.

**This directory holds your code, prompts and answers.** Mola creates the databases, directories and files so that only your user can read them. It doesn't change the permissions of a directory that already exists, and files that agents make in a worktree have their usual ones. Check once:

```bash
ls -ld .mola .mola/mola.db
```

```text
drwx------  ... .mola
-rw-------  ... .mola/mola.db
```

An agent with a shell can read all of it, since it runs as you.

### Delete what you don't want to keep

- **Prompts:** `mola purge -prompts` deletes the saved text, `-before 2026-12-01` only what was last used before that day. `settings.log.prompts: false` stops saving them. See [Saved prompts](calls.md#saved-prompts).
- **Worktrees:** `mola cleanup <run-id>` shows what it would remove, and `mola cleanup <run-id> --apply` removes it. See [Worktrees](worktrees.md).
- **Events, answers and errors:** there is no command for these. To get rid of them, stop everything that uses the project and delete the state directory. **That also deletes tickets, pool results and the baselines of experiments.**

None of this reaches the transcripts that the agent CLIs keep, your backups, or what a provider has received.

## No network

The repository has a small launcher that runs a command, and all it starts, without network access:

```bash
scripts/offline mola -C examples/starter run best-of-n
```

On macOS it uses `sandbox-exec`, on Linux `unshare` with user and network namespaces, which your system has to allow. If it can't cut off the network, the command fails. It never runs without the limit.

- Agents that call a remote model can't work under it. Local model servers can't be reached either, because it blocks `127.0.0.1` too.
- It limits only the network. Files stay open to the command, and so may other ways to a service on your machine, such as Unix sockets and files that were already open. Don't use it to hold back code you don't trust.

For confidential work with a real model, use a provider or a local server that you trust, turn off plugins and MCP servers that you don't need, and limit outgoing traffic in the operating system or container. The telemetry that Mola turns off by itself is listed under [Telemetry](cost.md#telemetry).

## Before you run it unattended

1. Run `mola validate` and read its warnings. Then run `mola agents` and read each line that says `not enforced`.
2. Give every agent an `access` level, or know why not. Without it the agent's CLI decides, and Mola checks nothing.
3. List your tests, checks and build files under `protect`. For a directory, write `tests/**`. If a Git filter or hook runs a script of the repository, list that script too.
4. Set `max_steps`, `max_cost_usd` and `max_duration` for each flow, a `timeout` for agents, and [objective limits](cost.md#limits-for-a-piece-of-work) for flows with a trigger. Set a spending limit at the provider.
5. Let agents that write work in worktrees, and commit first.
6. Look for unquoted event fields and answers in your shell commands.
7. Start Mola with only the credentials it needs. An agent with `access` doesn't get [other vendors' API keys](agent-limits.md#credentials), but does get everything else in the environment, such as `GITHUB_TOKEN`.
8. Keep merging, publishing and deploying out of the flow. If accepted work may leave your computer, begin with [`deliver: pr`](autonomy.md#deliver-the-work). Before you write `merge`, protect the default branch if your CI must pass, and find out what a push to it sets off, such as a deployment.
9. Run the flow a few times by hand, and look at `mola show` and the changed files.
