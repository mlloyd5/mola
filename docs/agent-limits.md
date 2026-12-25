# Agent limits

An agent can say in `mola.yaml` what it may do. Mola turns that into flags for the agent's CLI, refuses what the CLI can't express, and compares the workspace after every call. To run your own checks around calls, see [Hooks and checks](hooks.md).

```yaml
agents:
  reviewer:
    harness: claude-code
    model: claude-opus-5-6
    access: read                    # none | read | edit | full
    limits: {turns: 30, usd: 2}     # for one call
    effort: high
  builder:
    harness: claude-code
    access: edit
    commands: ["go test *", "go vet *"]
    protect: ["**/*_test.go", "scripts/checks/**"]
    timeout: 45m
```

```bash
mola validate          # refuses what can't work, and warns about what is only partly covered
mola agents            # what each agent may do, the flags its CLI gets, and what nothing enforces
```

Every field is optional. An agent without them runs as it did before: Mola adds no flag and checks nothing.

**This is not a sandbox.** It catches mistakes by a well-meaning agent and shows you when something it shouldn't touch has changed. It doesn't limit the network or the rest of the machine, and Mola doesn't undo a change it finds.

## Fields

| Field | Meaning |
|---|---|
| `access` | What the agent may do to files. See below. |
| `commands` | With `access: edit`: shell commands that run without asking, as patterns. Others are denied, except the few that the CLI allows by itself. |
| `limits.turns`, `limits.usd` | The most turns and dollars one call may use. The CLI enforces both, and the call ends as `limit_turns` or `limit_cost`. |
| `isolate` | Ignore the CLI settings, hooks and MCP servers of both the user and the repository. The default is `true` for `none` and `read`, otherwise `false`. |
| `effort` | The model's effort: `low`, `medium`, `high`, `xhigh` or `max`. Codex also has `ultra`. |
| `protect` | Files the agent may not change, as patterns relative to its workdir. |
| `env_pass` | Names of other vendors' credentials that the agent may see. |
| `memory` | `off` keeps this agent from using memory. A flow can set it too. |

`timeout` works as before and applies to one call as well. Set these fields on a pool's members, not on the pool.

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

## What Mola compares

Mola records the workspace after any [`before` hooks](hooks.md) and before the call, and compares it afterwards, also when the call failed or timed out.

- **Everything** that Git doesn't ignore, for `none` and `read`, and for any agent in a [review](reviews.md) step: the commit, branch, branches and tags, index and files of the workdir's checkout and of each attached repo. In a worktree that Mola created, of the project or of an attached repo, other branches and tags are left out, since every worktree of a repository shares them.
- **Outside the workdir**, for `edit`: the files of attached repos without `write: true`. If the agent works in a worktree that Mola created, also the commit, branch and files of the project's own checkout. An attached repo can be a directory inside the workdir's repository: the agent may then commit, but not change those files.
- **Control files**, for every level: `mola.yaml`, `flows/`, each `prompt_file`, the scripts that [hooks and checks](hooks.md#if-the-files-change) run, Git hooks, Git config with every file that it can include, also under a condition that isn't met, `.lfsconfig`, `.git/info/exclude` and `.git/info/attributes`, what tells Git where the repository is (the `.git` file of a worktree, `commondir`), and what agent CLIs load from a repository: `.claude/`, `.codex/`, `.agents/`, `.agent/`, `_agents/`, `_agent/`, `.gemini/` and `.mcp.json`. Mola looks for the last group in the project directory and from the workdir up to the top of its checkout. Hooks and Git settings of attached read-only repos count too. If `core.hooksPath` names a directory in the repository, that is where the hooks are. See [Hooks that an install creates](#hooks-that-an-install-creates).
- **`protect`** patterns, with or without `access`: every matching file, including new ones. A file that Git ignores, such as `.env`, counts if it was there before the call. A new one doesn't, so an agent can install dependencies that come with their own tests. What Git ignores is decided by the rules from before the call. Patterns are [Git globs](https://git-scm.com/docs/gitglossary#Documentation/gitglossary.txt-glob): `*` stays inside a directory, `**/` matches any depth. They also apply inside each repo the agent may write.

For control files and `protect`, a symlink counts together with what it leads to: a script that a Git hook links to, or a linked skills directory. A link to a directory that contains the link itself isn't followed. If the call makes, removes or redirects a link, only the link counts, unless the file it leads to was already being compared and changed too. So an ignored file outside the worktree, such as the project's own `.env`, isn't covered when an agent edits it through a link it has just made.

Submodules, and other repositories inside a checkout, are compared like the rest of it. Checking out a submodule at its recorded commit doesn't break `protect`. The first `git submodule init` in a repository writes to Git config, though, so with `access` run it yourself first. An agent may delete such a repository or clone it again: only matching files that are then missing or different count. In a directory that Git ignores, such as `.build/`, only the files on disk are compared, not that repository's index and commits. If Git refuses to open one, for example because another user owns it, no checked call starts, and the message says how to allow it with `safe.directory`. One whose `.git` leads Git to another directory is an error too.

Mola runs Git without the agent's limits, so it leaves out what a repository's config could make Git run. File monitors and hooks don't run, and nothing is fetched. Mola's Git also doesn't inherit variables whose names say that they hold a credential, such as `OPENAI_API_KEY` or `GITHUB_TOKEN`. The same goes for saving a patch and for looking at a worktree afterwards. See [Filters](#filters), [Partial clones](#partial-clones) and [New worktrees](#new-worktrees).

Commits and the index count. An agent that stages or commits a changed test and then restores the file has still changed it. Staging or committing a protected file as it already was is fine, unless Git ignores it, so one step can write tests and the next can commit them.

If something changed that shouldn't have, the call ends as `violation`, its step fails and the error lists the paths. A parallel branch becomes a failed candidate. The cost and the answer are saved as usual. **Nothing is reverted**: look at the change, then keep or undo it yourself.

### Filters

A `clean` filter, such as Git LFS uses, always runs if it is in your own Git config. One in the config of a repository runs only in that repository, and only if it was there before the first agent with limits started: one with `access` or `protect`, or a reviewer. So the [`before` hooks](hooks.md) of that agent can set one up. Later hooks and shell steps can't. The same goes for the attached repos and workdirs of later steps. If Mola can't tell yet where a step will work, for example because its `workdir` is the output of a script, that repository has no filters. Extensions of Git LFS (`lfs.extension.…`) and `lfs.storage` are treated the same way.

A filter that appears later is turned off, one that changed runs as it was before, and one that only a submodule or another repository inside the checkout has is off too. Where a filter is off, Mola compares the files as they are on disk. A patch would have the wrong content then, so `checkpoint: tracked` fails if a changed file needs that filter. Set the filter up before the flow, or in a `before` hook of its first agent, and run it again.

Mola saves which filters it trusted with each parallel candidate, so `mola cleanup` uses the same ones. A candidate from an older version has no such record, and the filters of its repository stay off. A worktree can then seem changed although it isn't, and Mola keeps it. The message says how to check it and remove it yourself.

### Partial clones

A partial clone works as long as it has what is checked out. If an object is missing, the call fails and nothing is compared. A saved patch needs more: every file that changed since the base commit, also one outside a sparse checkout, for example after a merge. If one is missing, the candidate fails. Run `git fetch --refetch --no-filter` in the repository to get everything, then start a new run.

### New worktrees

When Mola creates a worktree, Git runs your repository's own hooks and filters, such as `post-checkout`. With Git LFS, that can download files from the server that the repository names. If a relative `core.hooksPath` is set, the hooks are those on disk in the checkout that the worktree is made from, or in the project's if that is itself a worktree that Mola made.

An agent may have changed all that. So once an agent with limits has started, Mola creates no more worktrees of a repository in that run, and a step that needs one fails with the reason, if:

- a call changed control files, also only in the index or a commit, or moved the commit or a branch of a checkout that had to stay as it was. This stops worktrees of all repositories that the call could reach.
- its Git config, hooks, `.lfsconfig`, `.git/info/exclude` or `.git/info/attributes`, or what tells Git where it is, are no longer as they were before that agent. This also holds if the agent has only `protect`, and if a shell step, a hook, an agent without limits or you changed them.
- Mola sees it for the first time, for example because an agent or a shell step made it.

Install dependencies and set up repositories before the flow, or before its first agent with limits. A new run doesn't know what happened in this one: undo a wrong change first.

### Hooks that an install creates

Husky keeps its hooks in `.husky/_`, which Git ignores and every install writes again. A new worktree doesn't have them yet. A new hook there is fine if the same file was in the project's checkout, or in the main checkout of the repository, before the call. So install the dependencies there once before you let an agent do it. A hook that differs, or one that was there before and changed, ends the call as `violation`.

### Changes by something else

Mola can't see who changed a file, which is why the message says "by the agent or by something else". These also end a call as `violation`:

- You edit or commit in the same checkout while the agent works there. With `edit` in a worktree, that includes the project's own checkout.
- With `none` or `read` outside a worktree that Mola created, someone makes a branch or tag anywhere in the repository, including in another worktree.
- Another flow changes the same checkout. `mola validate` warns about flows with a trigger where that can happen.
- With `protect`, an install replaces ignored files that match and were already there.

Run agents that write in worktrees (`parallel` with `worktree: true`), and give a long call a checkout that nobody else is using. In a parallel step without worktrees, `validate` refuses to combine a checked agent with another one that can write in the same place: anywhere in the checkout for `none` and `read`, otherwise in the same workdir or one inside the other.

`mola ticket` and `mola memory` change nothing that is compared. `mola plan new` does: in a worktree it still writes to `plans/` in the project's own checkout, so if a checked agent runs it there, its call ends as `violation`. Let the agent [write a draft](plans.md#the-file) that a later step saves.

Mola's state directory, `.claude/worktrees/` and other worktrees of the same repository, the stash, branches named `mola/…` and remote-tracking branches are left out, since Mola, other sessions and background fetches change those.

### What isn't compared

- Files that Git ignores, unless they are control files, or match `protect` and were there before the call.
- The files of a submodule that isn't checked out. A new commit recorded for it counts only if a pattern matches the submodule's own path.
- Anything outside the directories above, branches and tags that an agent makes from a worktree that Mola created, and commits an `edit` agent makes on a branch that isn't checked out when the call ends.
- Git config that another agent of the same repository swaps and puts back while Mola compares. In a parallel step, such an agent could make Mola's Git run a filter of its own.
- With only `protect`: control files. A server that the agent commits to `.lfsconfig` can then be asked for files when Mola creates the next worktree from that commit.
- What a process does after the call. Mola [ends what the agent left running](calls.md#how-mola-stops-a-call) before it compares, but can't find a process that moved to its own process group, such as one started with `setsid`. It can still change a file later.
- Mola's databases. Agents write to them legitimately, through `mola ticket`.
- Everything but control files, if the workdir isn't in a Git repository. `mola validate` says so. `protect` needs Git, and without it the call doesn't start.

Files over 32 MB, and files that Mola may not read, are compared by size and time, not content. A directory that Mola may not read is skipped.

## Isolation

A repository can carry settings, hooks and MCP servers that a CLI loads without asking. An isolated agent ignores them, and yours too. That includes any login helper or environment variables in your `settings.json`, so log in with the CLI itself or export the key. Settings that an administrator manages still apply.

The CLI then doesn't read the project's `CLAUDE.md` either, so Mola puts it at the start of the prompt, under the heading "Project guidance". Mola takes `CLAUDE.md`, or else `AGENTS.md`, from the top of the workdir's repository as of its last commit, up to 32 KB. An uncommitted edit by an earlier agent has no effect. Files that it imports with `@` aren't added, except that a `CLAUDE.md` with only `@AGENTS.md` in it gives you `AGENTS.md`. The prompt that Mola [saves](calls.md#saved-prompts) includes the guidance.

Antigravity is an exception, because `agy` has no flag for any of this. Mola refuses to start it if the repository could run hooks, but your own settings load, and `agy` also follows `AGENTS.md` and `GEMINI.md` as they are on disk, including an uncommitted edit by an earlier agent. See [Antigravity](vendors.md#antigravity).

## Credentials

An agent with `access` doesn't inherit other vendors' API keys from Mola. For `claude-code` these are the OpenAI, Google, OpenRouter, xAI, Groq, Mistral and DeepSeek keys; for `codex`, the Anthropic keys instead of the OpenAI ones, and for `antigravity` instead of the Google ones. To let one through, name it in `env_pass`. A key set in the agent's own `env` is kept, and so are all other variables, such as `GITHUB_TOKEN` and `AWS_*`.

## Memory

`memory: off` on an agent or a flow sets `MOLA_MEMORY=off` for it and turns off Claude Code's own auto memory. Mola doesn't change Codex's memories, which are off unless you turned them on, or anything that Antigravity keeps. On a flow it covers every agent, and its scripts get `MOLA_MEMORY=off` too. If either says `off`, memory is off. Use it where an earlier answer would spoil a comparison.

## Harnesses

| | `access`, `commands`, `limits`, `isolate`, `effort` | `protect`, `memory` |
|---|---|---|
| `claude-code` | yes | yes |
| `echo` | accepted; it calls no model and changes nothing | yes |
| `codex` | [only what its CLI has](vendors.md#codex): `access: read`, `edit` or `full`, `isolate` and `effort`. Not tested with the real CLI. | yes |
| `antigravity` | [`access: read`](vendors.md#antigravity), which is required, and `isolate`, which refuses to start if the repository has [a folder or file](vendors.md#antigravity) that could run hooks. Not tested with the real CLI. | yes |
| `pi`, `opencode`, custom | refused | yes |

For a harness that can't take them, use its own options in `args`. `limits.usd` is Claude Code's own estimate, checked after each reply, so a call can end somewhat above it. For limits on a whole run, see [Limits](../README.md#limits).
