---
title: Worktrees and other repositories
parent: Guides
nav_order: 16
---

# Worktrees and other repositories

With worktrees, several agents can change the same repository at once without getting in each other's way, and without touching your checkout. This page covers where these copies are, what Mola removes and what it keeps, and how agents can use other repositories.

<!-- {% raw %} -->

```yaml
steps:
  attempts:
    parallel:
      count: 3
      agent: coder
      prompt: "{{ .Event.task }} Commit your work."
      worktree: true
      select: best
      score: echo "$MOLA_BRANCH_INDEX"      # yours would run the tests or a benchmark here
    next: report
  report:
    shell: |
      cd {{ quote .Steps.attempts.WinnerWorkdir }} || exit 1
      git log --oneline -1
      echo {{ quote .Steps.attempts.WinnerBranch }}
```

Each of the three branches works in a worktree of its own. The last step prints where the winner is:

```text
── 1. attempts (parallel) ok → report score=2  [1.28s]
call: b2 coder · ok  [271ms]
call: b1 coder · ok  [333ms]
call: b0 coder · ok  [435ms]
   committed in attempts-2

── 2. report (shell) ok → done  [27ms]
   8a895c7 Attempt 2
   mola/20261225-092318-246177/attempts-2
```

**Worktrees keep files apart, and nothing else.** They share your credentials, network, ports, databases and running processes, and an agent can still write to any other directory that you can write to. They aren't a sandbox. See [Security](security.md).

- [What is in a worktree](#what-is-in-a-worktree)
- [Where worktrees are](#where-worktrees-are)
- [Use the winner's work](#use-the-winners-work)
- [What Mola removes and what it keeps](#what-mola-removes-and-what-it-keeps)
- [Clean up](#clean-up)
- [Work with other repositories](#work-with-other-repositories)
- [Worktrunk](#worktrunk)

## What is in a worktree

A new worktree has the last commit of the repository that the agent's workdir is in. So you need a Git repository with at least one commit.

**What isn't committed isn't there**: your uncommitted changes, new files, and what Git ignores, such as `.env`, `node_modules` or a build directory. Submodules aren't checked out either. If the agent needs dependencies, install them in a [`before` hook](hooks.md) or tell the agent to.

**Don't rely on a `post-checkout` hook of Git for that.** Once an [agent with limits](agent-limits.md#new-worktrees) has started, Mola creates worktrees with Git hooks off, and runs only the [filters](agent-limits.md#filters) that it knew before. If a file needs another one, for example because an agent set up Git LFS during the run, the branch fails. A `before` hook runs in every worktree.

All branches of one step start from the same commit, even if you commit in between. If the project is in a subdirectory of the repository, the agent works in the same subdirectory of its worktree.

`worktree` is a key of the `parallel` block. To give a single agent a worktree, use one branch:

```yaml
steps:
  build:
    parallel:
      count: 1
      agent: coder
      prompt: Fix it.
      worktree: true
    next: report
  report:
    shell: |
      cd {{ quote .Steps.build.WinnerWorkdir }} || exit 1
      git log --oneline -1
```

## Where worktrees are

| | |
|---|---|
| Directory | `.mola/runs/<run-id>/worktrees/<step>-<i>` |
| Git branch | `mola/<run-id>/<step>-<i>` |

The number `i` is the branch's index and starts at 0. If the run visits the step again, the name has the visit in it, such as `attempts-v2-0`. If you set another `state_dir`, the directory is in there.

`git worktree list` shows them, and `mola experiments <run-id>` has the paths, commits and state of each as JSON. An agent finds its own in `MOLA_BRANCH_WORKDIR` and `MOLA_BRANCH`, a prompt in `{{ .Branch.Workdir }}` and `{{ .Branch.Branch }}`.

## Use the winner's work

Mola commits none of the work itself, and merges or pushes only what an accept step has accepted, if [your settings](autonomy.md#deliver-the-work) allow it. Otherwise the winner's work stays in its worktree until a later step or you take it from there.

- **A shell, gate or score step** runs in the project directory. Go to the worktree first, as in the example at the top.
- **A prompt step** can work there: `workdir: "{{ .Steps.attempts.WinnerWorkdir }}"`.
- **You** can merge the Git branch. If the agent didn't commit, do that in its worktree first.

```bash
git merge mola/20261225-092318-246177/attempts-2
```

With `select: all` and several branches, or a vote that misses its `quorum`, there is no winner, and `WinnerWorkdir` is empty. A single branch that succeeded is always the winner. A step whose `workdir` comes out empty fails before it starts. **A shell command doesn't**: in most shells, `cd ''` stays in the project directory. So in a flow where that can happen, send that case elsewhere with `else`, or test `{{ .Steps.attempts.Winner }}`, which is then `-1`.

## What Mola removes and what it keeps

When a parallel step has a winner, Mola removes the losing worktrees that are clean. It keeps everything that could be the only copy of something:

| Worktree | |
|---|---|
| of the winner | kept |
| of a loser with nothing uncommitted | removed. Its commits stay on its Git branch |
| of a loser with a changed, new or ignored file | kept |
| of a branch that failed | kept |
| of any branch, if there is no winner | kept, also if the step [runs again](settings.md#another-try-after-a-forbidden-change) |
| that is locked, or has a submodule checked out | kept, because Git refuses to remove it |
| whose state Mola couldn't read | kept |

An ignored file is enough: an agent that ran `npm install` leaves a worktree that Mola keeps. The log says so with "keeping worktree" and the path.

If a new worktree can't get all of its files, it is removed again, since no agent has worked in it. That happens if a file needs a [filter that is off](agent-limits.md#filters), or if a Git LFS download fails.

**Mola never deletes a Git branch**, so `mola/...` branches pile up, also those of worktrees that are gone.

To keep the clean ones too:

```yaml
settings:
  workspace:
    retention: all      # default: keep-dirty
```

## Clean up

`mola cleanup` removes the clean losers that are still there, for example with `retention: all` or if a removal failed. By itself it only shows what it would do:

```bash
mola cleanup <run-id>
```

To remove them, add `--apply`:

```bash
mola cleanup <run-id> --apply
```

```text
[{"path":"/path/to/project/.mola/runs/20261225-091954-caeca9/worktrees/attempts-0","decision":"eligible"},
 {"path":"/path/to/project/.mola/runs/20261225-091954-caeca9/worktrees/attempts-1","decision":"eligible"},
 {"path":"/path/to/project/.mola/runs/20261225-091954-caeca9/worktrees/attempts-2","decision":"keep"}]
```

It keeps the same worktrees as the table above, and checks each one again before it removes it. It works only for runs that succeeded. A worktree that had changes when its step ended stays `keep`, even if you clean it up later.

The rest is yours to remove, with Git. Look at what is in a worktree first:

```bash
cd /path/to/project
git worktree remove .mola/runs/<run-id>/worktrees/attempts-2
git branch -d mola/<run-id>/attempts-2
git branch --list 'mola/*'
```

The second command refuses if the worktree has changes, and the third if the Git branch isn't merged. The last one lists what is left. `git worktree remove --force` and `git branch -D` don't refuse, and what they delete may be the only copy.

Don't delete the directory `.mola/runs/<run-id>` to get rid of worktrees: Git still lists them, and changes that weren't committed are lost.

For these checks, Mola doesn't run a [Git filter](agent-limits.md#filters) that is new or has changed since the first agent with limits started. Git hooks don't run either.

## Work with other repositories

An agent often needs code outside the project: a shared library next to it, an SDK, or documents to read. Name these directories in `mola.yaml` and attach them where they are needed:

```yaml
repos:
  lib: ../shared-lib                      # to read
  sdk: {path: ~/code/sdk, write: true}    # agents may change it
agents:
  coder:
    harness: claude-code
    repos: [lib]                          # for every call by this agent
```

```yaml
steps:
  fix:
    agent: coder
    prompt: "Fix the bug. The library is at {{ .Repos.lib }}, the SDK at {{ .Repos.sdk }}."
    repos: [sdk]                          # added to the agent's own
```

- A path is relative to the project, absolute, or starts with `~/`. It can't be a template. The directory has to exist when a call uses it, and doesn't have to be a Git repository unless a worktree of it is needed.
- A name starts with a letter and has only letters, digits and `_`.
- Every template has the paths of all repos as `{{ .Repos.<name> }}`, and the scripts, hooks and agents of a flow have them as `MOLA_REPO_<NAME>`, attached or not. A template that names an unknown repo fails the step. Trigger scripts and an experiment's `verify` command don't get these variables.

Attaching a repo tells the agent's CLI that it may go there:

| Harness | Gets |
|---|---|
| `claude-code`, `antigravity` | `--add-dir` for each attached repo |
| `codex` | `--add-dir` only for those with `write: true`, because Codex makes these directories writable |
| `pi`, `opencode` | nothing. They see the paths only in the prompt and the variables |
| your own | what [`{{.Dirs}}` and `{{.WriteDirs}}`](agents.md#your-own-command) in its `command` say |

**Without `write: true`, a repo is meant to be read, but that alone stops nobody from changing it.** Claude Code with `--permission-mode acceptEdits`, for example, may edit every attached repo. Give the agent [`access: edit`](agent-limits.md#access) or less: then the call fails if [something in a read-only repo changed](agent-limits.md#what-mola-compares), also in a [directory outside Git](agent-limits.md#directories-outside-git). With `access: full`, Mola checks only control files.

### In worktrees

List the repos that the branches may change in `parallel.repos`. Each branch then gets a worktree of those too:

```yaml
steps:
  attempts:
    parallel:
      count: 2
      agent: coder
      prompt: "Change the SDK at {{ .Repos.sdk }}."
      worktree: true
      repos: [sdk]
      select: best
      score: echo "$MOLA_BRANCH_INDEX"
    next: later
  later:
    shell: |
      echo "original: {{ .Repos.sdk }} has $(cat {{ quote .Repos.sdk }}/version.txt)"
      echo "winner: {{ .Steps.attempts.WinnerRepos.sdk }} has $(cat {{ quote .Steps.attempts.WinnerRepos.sdk }}/version.txt)"
```

```text
── 2. later (shell) ok → done  [11ms]
   original: /path/to/sdk has v1
   winner: /path/to/project/.mola/runs/20261225-092002-a3d2a5/worktrees/attempts-1.sdk has by 1
```

In a branch, `.Repos.sdk` and `MOLA_REPO_SDK` lead to the branch's copy. The directory is named `<step>-<i>.<repo>` and its Git branch, which is in the other repository, `mola/<run-id>/<step>-<i>.<repo>`. All branches start from the same commit of each repo. `mola experiments <run-id>` lists these worktrees under `repos`.

**Later steps get the original again, not the winner's copy.** After the parallel step, `.Repos.sdk`, `MOLA_REPO_SDK` and what agents are given are the path in `mola.yaml`, even in a step whose `workdir` is the winner's. An agent that edits `sdk` there changes your checkout, and a later parallel step starts from the original's commit, unless the repo is in the workdir's own Git repository. The winner's copies are only in `.Steps.<id>.WinnerRepos.<name>`, and each branch's in its `.Repos`. Put that path in a prompt or a script, or make it a step's `workdir`.

Some more rules:

- With `worktree: true`, a repo with `write: true` that an agent brings along has to be in `parallel.repos` as well. Otherwise the project doesn't load, since the branches would share it.
- Repos without `write: true` stay shared. One can't be inside a writable repo's directory, or the other way round.
- A repo in the same Git repository as the workdir doesn't get another worktree: the branch uses the one it has. If the repo's path is in a different worktree of that repository, its commit has to be part of the workdir's history, or the branch fails.
- Mola looks up all listed repos before it creates any worktree.
- A branch's worktrees are kept or removed together: if one of them has changes, all stay. If Git fails to remove one, Mola stops there and keeps the rest.
- `checkpoint: tracked` and [named experiments](experiments.md) save a patch of the main workdir only, so they don't accept writable repos.

## Worktrunk

Mola uses Git itself to create worktrees. If you use [Worktrunk](https://worktrunk.dev/), it can create them instead. This is experimental.

```yaml
settings:
  workspace:
    backend: worktrunk      # default: git
    project_vars: true      # optional
```

- `wt` has to be on the `PATH` that Mola runs with. If it is missing or too old, the branches fail. Mola doesn't go back to Git by itself.
- It needs a `wt switch` with `--create`, `--base`, `--path`, `--no-cd` and `--no-hooks`. Because of the last one, your Worktrunk hooks don't run. Git hooks run as with `git`, so not [after an agent with limits](agent-limits.md#new-worktrees) has started. From then on Mola creates worktrees with Git itself, and `wt list` shows them as usual.
- Mola removes worktrees with `git worktree remove`. That keeps the Git branch and what Worktrunk recorded about it.
- Directories, names and what is kept are the same as with Git. Mola checks that the new worktree is on the right branch and commit before an agent starts.

With `project_vars: true`, Mola writes a short label to each Git branch, as the Worktrunk variable `mola`: the run, step number and branch, then `winner` or `failed`, and the score. Read one with:

```bash
wt config state vars get mola --branch mola/20261225-092016-016d66/attempts-2
```

```text
20261225-092016-016d66:1:2 winner 2
```

To see it in `wt list`, add a custom column with `template = "{{ vars.mola }}"`. The label is only for you to look at. Mola goes by its own database.

<!-- {% endraw %} -->
