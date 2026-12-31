# From a plan to merged work, hands off

A plan of three tasks becomes three tickets, each of which waits for the one before. For each one, an agent changes a small shell tool in a worktree, a second agent reviews the commit, the first one fixes what the review found, and Mola checks the result, merges it, brings your checkout up to date and closes the ticket. That starts the next one. After the first command nobody does anything.

**This pushes to your `origin` without asking.** Here `origin` is only a directory on your disk, so you can try it safely. It runs offline, with scripts in place of the agents. They really edit the files. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/hands-off/. "$dir"
cd "$dir"
git init -q -b main
git config user.name Demo
git config user.email demo@example.invalid
git add .
git commit -q -m "Start"
git init -q --bare -b main .mola/origin.git
git remote add origin "$PWD/.mola/origin.git"
git push -q -u origin main
```

What Mola may decide by itself is in [settings.yaml](settings.yaml). It stands in for `~/.config/mola/settings.yaml`, the file with your settings for all projects:

```bash
export MOLA_SETTINGS="$PWD/settings.yaml"
mola plan apply finish-items -yes
mola validate
```

```text
your settings approve 3 of the plan's tickets by themselves, and mola serve starts them
Your settings approve no open ticket at the moment
flow ticket: Mola closes a ticket by itself, once its work is accepted and is in the project's checkout. It merges accepted work into the default branch of origin and then updates the project's checkout. If it can't merge, it opens a pull request or leaves the work to you
ok: 2 agents, 1 flow
```

No ticket is approved yet, because for two minutes after the last change to a ticket its author may still be writing. Now let it work:

```bash
mola serve
```

It takes about five minutes, most of it waiting: two minutes until the first ticket is approved, and up to a minute before each run, since the flow says `every: 1m`. Watch it in another terminal with `mola` or `mola status -watch`. After the third run, stop it with Ctrl-C and look at what is there:

```bash
mola plan status finish-items
git log --first-parent --format=%s
git status --short --branch
./test.sh
```

```text
TASK   TICKET     STATE   ROUTE  BLOCKED BY  CHECK  TITLE
done   demo-vz89  closed  -      -           tests  Remove an item that is done
left   demo-nwn3  closed  -      -           tests  Count what is left to do
empty  demo-f89s  closed  -      -           tests  Say when the list is empty
Merge Say when the list is empty (demo-f89s)
Merge Count what is left to do (demo-nwn3)
Merge Remove an item that is done (demo-vz89)
Start
## main...origin/main
ok   tests/done-unknown.sh
```

In the first run the reviewer found a problem, so there was a second round: `mola findings` lists it, and `mola show <run-id>` has both reviews and what was merged:

```text
accepted: commit 0b1c2d3e4f50
check: tests · pass
delivery: merged into main on origin as 5a6b7c8d9e0f
accepted, and Mola closed the ticket or moved it on
```

## What to look at

- [flows/ticket.yaml](flows/ticket.yaml): `build` is a parallel step with one branch, because only work from a worktree that Mola made can be merged. `fix: repair` in the review leads to the fix, and `commit` leads back to the review, which then covers both commits.
- [settings.yaml](settings.yaml): without it, this flow does the same work, but only for tickets that you approve. It records the findings, merges nothing and closes nothing.
- The worktrees stay in `.mola/runs`, and their Git branches in this repository. None of these branches goes to `origin`.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each run sends your code to Anthropic and costs money**, and with the settings above nobody asks you before it starts or before it is merged.

```yaml
agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["./test.sh"]
    protect: [test.sh, tests/add.sh]    # it may add tests, but not change these
    limits: {turns: 40, usd: 2}         # for one call; a fix is another call
    timeout: 30m
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {usd: 2}
    timeout: 20m
```

Don't begin with all of it. In your own project, switch on one thing after the other, and go on when you have seen it work for a few tickets. In `~/.config/mola/settings.yaml`:

1. **Only a cap:** `project_usd_per_day`. You approve each ticket, and `mola show` says for each run whether Mola would have accepted the work. Compare that with what you think of it.
2. **`findings: fix`.** The agent gets one round for what the review found. Look whether the second version is better.
3. **`deliver: pr`.** Accepted work comes as a pull request on GitHub, and you merge it. This needs [`gh`](https://cli.github.com), signed in.
4. **`close: accepted`.** The ticket closes when you have merged and pulled.
5. **`approve`,** first with a label that you add yourself, such as `{type: bug, labels: [auto-ok]}`.
6. **`deliver: merge`,** if your checks are good enough to be the last word. Try it in one project first, with an entry under `projects`. If your CI has to pass, protect the branch on GitHub: Mola then opens a pull request instead of merging.

To stop everything at once, write `autonomy: {}` in place of the block. That counts at once, also for a running `mola serve`.

More: [Let Mola decide](../../docs/autonomy.md), [Your settings](../../docs/settings.md) and [Security](../../docs/security.md).
