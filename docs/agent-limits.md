---
title: Agent limits
parent: Guides
nav_order: 3
---

# Agent limits

An agent can say in `mola.yaml` what it may do. Mola turns that into flags for the agent's CLI, refuses what the CLI can't express, and compares the workspace after every call. To run your own checks around calls, see [Hooks and checks](hooks.md).

```yaml
agents:
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read                    # none, read, edit or full
```

This agent can read files and nothing else. If a file changed during its call all the same, the call fails. Most agents need one of two sets of limits:

```yaml
agents:
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {turns: 30, usd: 2}     # for one call
    effort: high
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["go test *", "go vet *"]
    protect: ["**/*_test.go", "scripts/checks/**"]
    timeout: 45m
```

```bash
mola validate
mola agents
```

`mola validate` refuses what can't work, and warns about what is only partly covered. `mola agents` prints what each agent may do, the flags its CLI gets, and what nothing enforces.

Every field is optional. For an agent without them, Mola adds no flag and checks nothing.

**This is not a sandbox.** It catches mistakes by a well-meaning agent and shows you when something it shouldn't touch has changed. It doesn't limit the network or the rest of the machine, and Mola doesn't undo a change it finds.

- [Fields](#fields)
- [Access](#access)
- [Harnesses](#harnesses): which CLI can take which limit
- [When something changed](#when-something-changed)
- [What Mola compares](#what-mola-compares), [directories outside Git](#directories-outside-git), [changes by something else](#changes-by-something-else) and [what isn't compared](#what-isnt-compared)
- [Isolation](#isolation), [credentials](#credentials) and [memory](#memory)
- [Special cases in Git](#special-cases-in-git): links, submodules, filters, partial clones, worktrees, and the hooks of Husky and Git LFS

## Fields

| Field | Meaning |
|---|---|
| `access` | What the agent may do to files. See below. |
| `commands` | With `access: edit`: shell commands that run without asking, as patterns. Others are denied, except the few that the CLI allows by itself. |
| `limits.turns`, `limits.usd` | The most turns and dollars one call may use. The CLI enforces both, and the call ends as `limit_turns` or `limit_cost`. |
| `isolate` | Ignore the CLI settings, hooks and MCP servers of both the user and the repository. The default is `true` for `none` and `read`, otherwise `false`. |
| `effort` | The model's effort: `low`, `medium`, `high`, `xhigh` or `max`. Codex also has `ultra`. |
| `protect` | Files the agent may not change, as patterns relative to its workdir. `tests/**` is all of one directory, `**/tests/**` every directory of that name. |
| `env_pass` | Names of other vendors' credentials that the agent may see. |
| `memory` | `off` keeps this agent from using memory. A flow can set it too. |

The agent's `timeout` applies to one call as well. Set these fields on a pool's members, not on the pool.

## Access

| Level | Claude Code gets | Mola checks after the call |
|---|---|---|
| `none` | No tools. The prompt has to contain everything. | Nothing changed |
| `read` | `Read`, `Grep` and `Glob`. No shell, web or MCP tools. | Nothing changed |
| `edit` | File edits in the workdir and attached repos, and `commands`. | No control file and no read-only repo changed, nor the project's checkout if the agent has its own worktree |
| `full` | No permission flags from Mola: set them in `args`. | No control file changed |

Codex has [its own flags for these levels](vendors.md#codex), and no `none`. Antigravity [has only `read`](vendors.md#antigravity).

Mola never passes a flag that turns off permission checks. An agent with `full` needs you to choose one in `args`, or Claude Code denies whatever it would have asked about. `mola agents` prints your `args` as "set by you, not checked".

`args` can't contradict these fields. For example, `--permission-mode` is an error on an agent with `access: edit`, and so is `--max-turns` with `limits.turns`.

Mola passes `--settings`, `--mcp-config`, `--plugin-dir` and `--agents` on without reading what they load, since you may need them, for example to turn on the CLI's sandbox. They can widen access: `--settings` with an allow rule for `Bash(*)` undoes `commands`, and settings and plugins can bring hooks. `mola agents` lists them under "not enforced".

A command pattern is compared with the text of the command. It isn't a boundary: `go test *` can run any program that a test starts.

## Harnesses

| | `access`, `commands`, `limits`, `isolate`, `effort` | `protect`, `memory` |
|---|---|---|
| `claude-code` | yes | yes |
| `echo` | accepted; it calls no model and changes nothing | yes |
| `codex` | [only what its CLI has](vendors.md#codex): `access: read`, `edit` or `full`, `isolate` and `effort`. Not tested with the real CLI. | yes |
| `antigravity` | [`access: read`](vendors.md#antigravity), which is required, and `isolate`, which refuses to start if the repository has [a folder or file](vendors.md#antigravity) that could run hooks. Not tested with the real CLI. | yes |
| `pi`, `opencode`, custom | refused | yes |

For a harness that can't take them, use its own options in `args`. `limits.usd` is Claude Code's own estimate, checked after each reply, so a call can end somewhat above it. For limits on a whole run, see [Cost and telemetry](cost.md).

## When something changed

The call ends as `violation`, its step fails and the error lists the paths. Here a builder with `protect: ["**/*_test.go"]` changed a test:

```text
── 1. build (prompt) error cost=$0.0120  [1.062s]
error: step build: changed during the call, by the agent or by something else (nothing was reverted): protected files: src/a_test.go
call: builder · violation · 2 turns · session s-1  [405ms]
```

A parallel branch becomes a failed candidate. The cost and the answer are saved as usual. **Nothing is reverted**: look at the change, then keep or undo it yourself.

If every branch of a parallel step ends like this, and only in its own worktree, the step can run once more with new worktrees. That is off unless [your settings](settings.md#another-try-after-a-forbidden-change) have `violations: retry`.

If it wasn't the agent, see [Changes by something else](#changes-by-something-else).

## What Mola compares

Mola records the workspace after any [`before` hooks](hooks.md) and before the call, and compares it afterwards, also when the call failed or timed out.

- **Everything** that Git doesn't ignore, for `none` and `read`, and for any agent in a [review](reviews.md) step: the commit, branch, branches and tags, index and files of the workdir's checkout and of each attached repo. In a worktree that Mola created, of the project or of an attached repo, other branches and tags are left out, since every worktree of a repository shares them. What Git ignores is decided by the rules from before the call. A new directory counts even if it brings a `.gitignore` that hides it, as some caches and virtual environments do, so list those in your own `.gitignore`.
- **Outside the workdir**, for `edit`: the files of attached repos without `write: true`, with the same rules for what is ignored. If the agent works in a worktree that Mola created, also the commit, branch and files of the project's own checkout. An attached repo can be a directory inside the workdir's repository: the agent may then commit, but not change those files. One that isn't in Git is compared too: see [Directories outside Git](#directories-outside-git).
- **Control files**, for every level: `mola.yaml`, `flows/`, each `prompt_file`, the scripts that [hooks and checks](hooks.md#if-the-files-change) run, Git hooks, Git config with every file that it can include, also under a condition that isn't met, `.lfsconfig`, `.git/info/exclude` and `.git/info/attributes`, what tells Git where the repository is (the `.git` file of a worktree, `commondir`), and what agent CLIs load from a repository: `.claude/`, `.codex/`, `.agents/`, `.agent/`, `_agents/`, `_agent/`, `.gemini/` and `.mcp.json`. [Your settings](settings.md) in `settings.yaml` count as well, although that file is outside the project. An [accept step](autonomy.md#the-accept-step) looks for the same files in the commits of a run. Mola looks for what agent CLIs load in the project directory and from the workdir up to the top of its checkout. Hooks and Git settings of attached read-only repos count too. If `core.hooksPath` names a directory in the repository, that is where the hooks are, and with Husky's `.husky/_` the files directly in `.husky` count as well. A branch whose config sets another `core.hooksPath` changes the hooks too, so switching to it is reported as `core.hooksPath`. See [Hooks that an install creates](#hooks-that-an-install-creates).
- **`protect`** patterns, with or without `access`: every matching file, including new ones. A file that Git ignores, such as `.env`, counts if it was there before the call. A new one doesn't, so an agent can install dependencies that come with their own tests. What Git ignores is decided by the rules from before the call. Patterns are [Git globs](https://git-scm.com/docs/gitglossary#Documentation/gitglossary.txt-glob): `*` stays inside a directory, `**/` matches any depth. A pattern that matches a directory, such as `**/fixtures`, covers everything in it, but `tests/*` covers only the files right in `tests`. They also apply inside each repo the agent may write.

Commits and the index count. An agent that stages or commits a changed test and then restores the file has still changed it. That includes whether the file is executable. Staging or committing a protected file as it already was is fine, unless Git ignores it, so one step can write tests and the next can commit them.

### Directories outside Git

An attached repo can be a plain directory. If the agent may only read it, Mola compares this, but no content:

- of a file: permissions, size, the time of the last modification and the time that the system last changed its record of the file (ctime)
- of a link: where it leads
- of a directory: permissions, and which files and directories are in it

Reading or opening a file is not a change, but writing it again with the same content is. The ctime isn't compared if the file got or lost a hard link, or if macOS noted that someone opened it, since both change it too. So a changed file goes unnoticed if it also has its old size, its modification time is set back, and one of these two happened. Nothing in there is ignored, except `.DS_Store`, Mola's state directory, `.claude/worktrees/` and what the agent may write. Links are not followed.

Git repositories inside the directory are compared like attached ones, also other worktrees of your project's repository. Files that they ignore don't count. If you attach a directory that contains your project, your own edits in it count as well.

The call doesn't start if Mola may not read all of the directory, or if it has more than 100,000 files and directories outside its repositories, or more than 50 repositories. Put it in Git, or leave it out of the agent's and the step's `repos`.

### Changes by something else

Mola can't see who changed a file, which is why the message says "by the agent or by something else". These also end a call as `violation`:

- You edit or commit in the same checkout while the agent works there. With `edit` in a worktree, that includes the project's own checkout.
- With `none` or `read` outside a worktree that Mola created, someone makes a branch or tag anywhere in the repository, including in another worktree.
- Another flow changes the same checkout. `mola validate` warns about flows with a trigger where that can happen.
- With `protect`, an install replaces ignored files that match and were already there.

Run agents that write in worktrees (`parallel` with `worktree: true`), and give a long call a checkout that nobody else is using. In a parallel step without worktrees, `validate` refuses to combine a checked agent with another one that can write in the same place: anywhere in the checkout for `none` and `read`, otherwise in the same workdir or one inside the other.

`mola ticket`, `mola memory` and `mola board` change nothing that is compared. `mola plan new` does: in a worktree it still writes to `plans/` in the project's own checkout, so if a checked agent runs it there, its call ends as `violation`. Let the agent [write a draft](plans.md#the-file) that a later step saves.

Mola's state directory, `.claude/worktrees/` and other worktrees of the same repository, the stash, branches named `mola/…` and remote-tracking branches are left out, since Mola, other sessions and background fetches change those.

### What isn't compared

- Files that Git ignores, unless they are control files, or match `protect` and were there before the call.
- The files of a submodule that isn't checked out. A new commit recorded for it counts only if a pattern matches the submodule's own path.
- Anything outside the directories above, branches and tags that an agent makes, moves or deletes from a worktree that Mola created, and commits an `edit` agent makes on a branch that isn't checked out when the call ends.
- Git config that another agent of the same repository swaps and puts back while Mola compares. In a parallel step, such an agent could make Mola's Git run a filter of its own.
- With only `protect`: control files. That includes [`.lfsconfig` and `.git/info/attributes`](#new-worktrees).
- Scripts that a Git hook or a [filter](#filters) starts, apart from Husky's. List them in `protect`.
- What a process does after the call. Mola [ends what the agent left running](calls.md#how-mola-stops-a-call) before it compares, but can't find a process that moved to its own process group, such as one started with `setsid`. It can still change a file later.
- Mola's databases. Agents write to them legitimately, through `mola ticket`.
- Everything but control files in the workdir, if it isn't in a Git repository. `mola validate` says so. The same goes for the project's directory, if an agent works in a worktree of another repository. `protect` needs Git, and without it the call doesn't start.

Files over 32 MB, and files that Mola may not read, are compared by size and time, not content. A directory that Mola may not read is skipped.

## Isolation

A repository can carry settings, hooks and MCP servers that a CLI loads without asking. An isolated agent ignores them, and yours too. That includes any login helper or environment variables in your `settings.json`, so log in with the CLI itself or export the key. Settings that an administrator manages still apply.

The CLI then doesn't read the project's `CLAUDE.md` either, so Mola puts it at the start of the prompt, under the heading "Project guidance". Mola takes `CLAUDE.md`, or else `AGENTS.md`, from the top of the workdir's repository as of its last commit, up to 32 KB. An uncommitted edit by an earlier agent has no effect. Files that it imports with `@` aren't added, except that a `CLAUDE.md` with only `@AGENTS.md` in it gives you `AGENTS.md`. The prompt that Mola [saves](calls.md#saved-prompts) includes the guidance.

Antigravity is an exception, because `agy` has no flag for any of this. Mola refuses to start it if the repository could run hooks, but your own settings load, and `agy` also follows `AGENTS.md` and `GEMINI.md` as they are on disk, including an uncommitted edit by an earlier agent. See [Antigravity](vendors.md#antigravity).

## Credentials

An agent with `access` doesn't inherit other vendors' API keys from Mola. For `claude-code` these are the OpenAI, Google, OpenRouter, xAI, Groq, Mistral and DeepSeek keys; for `codex`, the Anthropic keys instead of the OpenAI ones, and for `antigravity` instead of the Google ones. To let one through, name it in `env_pass`. A key set in the agent's own `env` is kept, and so are all other variables, such as `GITHUB_TOKEN` and `AWS_*`.

## Memory

`memory: off` on an agent or a flow sets `MOLA_MEMORY=off` for it and turns off Claude Code's own auto memory. Mola doesn't change Codex's memories, which are off unless you turned them on, or anything that Antigravity keeps. On a flow it covers every agent, and its scripts get `MOLA_MEMORY=off` too. If either says `off`, memory is off. On the [message board](board.md) such an agent sees only messages of its own run, and which pieces are free, claimed or done. Use it where an earlier answer would spoil a comparison.

## Special cases in Git

You need this part only if a call fails or a worktree stays for a reason that you don't understand.

### Links and submodules

For control files and `protect`, a symlink counts together with what it leads to: a script that a Git hook links to, or a linked skills directory. A link to a directory that contains the link itself isn't followed. If the call makes, removes or redirects a link, only the link counts, unless the file it leads to was already being compared and changed too. So an ignored file outside the worktree, such as the project's own `.env`, isn't covered when an agent edits it through a link it has just made.

Submodules, and other repositories inside a checkout, are compared like the rest of it. Checking out a submodule at its recorded commit doesn't break `protect`. The first `git submodule init` in a repository writes to Git config, though, so with `access` run it yourself first. An agent may delete such a repository or clone it again: only matching files that are then missing or different count. In a directory that Git ignores, such as `.build/`, only the files on disk are compared, not that repository's index and commits. If Git refuses to open one, for example because another user owns it, no checked call starts, and the message says how to allow it with `safe.directory`. One whose `.git` leads Git to another directory is an error too.

### Git runs without surprises

Mola runs Git without the agent's limits, so when it compares, it leaves out what a repository's config could make Git run. File monitors and hooks don't run, and nothing is fetched. Mola's Git also doesn't inherit variables whose names say that they hold a credential, such as `OPENAI_API_KEY` or `GITHUB_TOKEN`. The same goes for saving a patch and for looking at a worktree afterwards. See [Filters](#filters), [Partial clones](#partial-clones) and [New worktrees](#new-worktrees).

### Filters

Git runs filters, such as those of Git LFS, when it compares files and when it checks them out. Once an agent with limits has started (one with `access` or `protect`, or a reviewer), Mola's own Git runs only the filters that it knew before:

- those in your own Git config, always. A file of it that is in one of the repositories below, or that Git reaches through a link there, counts as config of that repository. A repository that Mola got to know late can't use the filters in such a file.
- those in the config of the project, the repos in `mola.yaml` and the workdirs of all steps, from before that agent started. So its [`before` hooks](hooks.md) can still set one up.

Git decides which of these applies in a checkout, also if the config includes other files or a worktree has config of its own. A filter is off if:

- it is new
- its setting in a checkout is no longer what it was before that agent started, also if one from an include for another branch now applies, or if the checkout's own setting is gone and yours applies instead. So if you switch branches during a run and that changes a filter, new worktrees can be refused. In a worktree that Mola made, any setting that Mola knows is fine, since a `before` hook may choose one there.
- it is in a repository that Mola got to know late, for example because a `workdir` is the output of an earlier step, or because the repository is a submodule

A filter that was only ever in your own Git config is never off, also if you add or change it during the run, for example with `git lfs install` in a shell step.

The same goes for what Git LFS can start or go by in a repository's config: extensions, transfer agents, `core.sshCommand`, `credential.helper`, `lfs.storage`, `lfs.fetchinclude`, `lfs.fetchexclude` and `lfs.skipdownloaderrors`. It also goes for `attr.tree`, which tells Git to take attributes from somewhere else.

If a filter that was in use in a checkout changes or disappears, Mola still compares the files there with the old one. Where a filter is off, Mola compares files as they are on disk. If it needs the filter, it stops before it writes anything, and names the file and the filter:

- A [new worktree](#new-worktrees) isn't created if a file in it needs one that is off or gone. The same goes for a file in the patch that a [named experiment](experiments.md#where-each-run-starts) starts from.
- A call with `protect` doesn't start if a matching file needs one and isn't as it was staged.
- `checkpoint: tracked` fails if a changed file needs one.

Set the filter up before the flow, or in a `before` hook of the first agent with limits. If Mola got to know the repository late, list it under `repos:` in `mola.yaml`.

Mola trusts the command, not the program. **If a filter is a script in the repository, list it in `protect`** or keep it somewhere else: otherwise an agent can edit the script, and Mola's Git runs it.

Git LFS adds its Git hooks when its filter runs. That is [no violation](#hooks-that-an-install-creates).

Mola saves which filters it trusted with each parallel candidate, so `mola cleanup` uses the same ones. A candidate from an older version has no such record, and the filters of its repository stay off. A worktree can then seem changed although it isn't, and Mola keeps it. The message says how to check it and remove it yourself.

The attempts of a [named experiment](experiments.md#what-promote-checks) are verified and measured in a fresh clone, which has only the filters in your own Git config.

### Partial clones

A partial clone works as long as it has what is checked out. If an object is missing, the call fails and nothing is compared. A saved patch needs more: every file that changed since the base commit, also one outside a sparse checkout, for example after a merge. If one is missing, the candidate fails. Run `git fetch --refetch --no-filter` in the repository to get everything, then start a new run.

### New worktrees

Until an agent with limits starts, Mola creates worktrees as Git does, with your hooks and filters. **After that, it creates them with Git hooks off** and only the [filters](#filters) it knew before, for the rest of the run. An agent could have put its own there.

If a new worktree needs something that your `post-checkout` hook does, put it in a [`before` hook](hooks.md) of the step. That runs in every worktree, before the agent.

Git fetches nothing for such a worktree, so a [partial clone](#partial-clones) needs all files of the commit that it starts from. If one is missing, the branch fails. Git LFS can still download files. If a download fails, the worktree isn't created.

Two files can still leave LFS pointers in a new worktree instead of the real files. If an agent has changed `.lfsconfig` in the commit, LFS asks the server named there, leaves out the files that it excludes, and can be told there to go on after a failed download. If an agent has changed `.git/info/attributes`, Git may not use LFS for a file at all. Both are control files, so changing one ends a call with `access` as `violation`. With only `protect`, nothing reports it.

### Hooks that an install creates

Husky keeps its hooks in `.husky/_`, which Git ignores and every install writes again. A new worktree doesn't have them yet. A new hook there is fine if the same file was in the project's checkout, or in the main checkout of the repository, before the call. So install the dependencies there once before you let an agent do it. A hook that differs, or one that was there before and changed, ends the call as `violation`.

Git LFS adds its own hooks where they are missing or empty as soon as an agent's Git reads or adds an LFS file, and sometimes for a plain `git status`. It also updates the ones that an earlier version wrote. These are `post-checkout`, `post-commit`, `post-merge` and `pre-push`. Both are fine if the new text is exactly what Git LFS writes. Mola knows the text of version 3.8.1 and all older ones that this version updates. Git LFS doesn't change whether an existing hook is executable, so if that changes too, the call ends as `violation`. If your version writes another text, run `git lfs install --local` before the flow, or in a [`before` hook](hooks.md) of the step if the directory for hooks isn't in new worktrees.
