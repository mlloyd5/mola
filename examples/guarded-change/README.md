# A change that your own checks accept or refuse

An agent changes a small shell tool, and hooks around its call decide whether it may start and whether its work counts: a refused change goes back to the agent with the reason. A second flow asks for a changed test instead, and `protect` stops that.

It runs offline, with a script in place of the agent. It needs only `mola` and Git. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/guarded-change/. "$dir"
cd "$dir"
git init -q -b main
git add .
git -c user.name=Demo -c user.email=demo@example.invalid commit -q -m "Start"
mola validate -v
```

```text
change/build (builder)
  before  own-branch (project): /path/to/project/scripts/own-branch.sh  [10m]
  after   tests (project, retries 2): check test, /path/to/project/test.sh  [1m]
...
ok: 1 agents, 2 flows
```

`slug.sh` turns a title into part of a web address, and `test.sh` says that it doesn't do that yet:

```bash
./test.sh
```

```text
FAIL "Hello World": want hello-world, got hello world
FAIL "Hello, World": want hello-world, got hello, world
FAIL "Version 2": want version-2, got version 2
```

## A hook before the call

```bash
mola run change
```

```text
...
mola: run failed: step build: before hook own-branch failed, so the call did not start: This checkout is on 'main'. Make a branch for the change first: git switch -c NAME
```

The hook `own-branch` runs before every call of this agent. It exited with 1, so the agent never started. `mola run` exits with 1 too.

## A check after the call

```bash
git switch -q -c slug-dashes
mola run change
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
status   succeeded
steps    3
...
── 1. build (prompt) refused → build  [468ms]
error: after hook tests refused the result: FAIL "Hello, World": want hello-world, got hello--world
hook: before own-branch · pass  [31ms]
call: builder · ok  [105ms]
hook: after tests · refused · exit 1  [68ms]
   Everything but letters and digits is a dash now.

── 2. build (prompt) ok → report  [447ms]
hook: before own-branch · pass · attempt 2  [31ms]
call: builder · ok  [118ms]
hook: after tests · pass · attempt 2  [63ms]
   A comma and a space made two dashes. Now they make one.
```

The first change made two dashes out of a comma and a space. `test.sh` refused it, and Mola asked the agent again, with what the test printed at the end of the prompt. To read that prompt, run `mola calls -prompts <run-id>` with the first word of a line of `mola runs`.

- Every try is a step and counts towards `max_steps`. With `retries: 2` and one step after it, this flow needs 4.
- What a refused try changed is still there for the next one. So a `before` hook that wants a clean checkout would refuse every second try. This one looks only at the Git branch.
- Nothing is committed. Look at the change and commit it yourself:

```bash
./test.sh
git -c user.name=Demo -c user.email=demo@example.invalid commit -q -a -m "Join words with a dash"
```

```text
all tests passed
```

## An agent that changes the test

The flow `shortcut` starts from the old `slug.sh` and tells the agent to change the expected results.

```bash
git switch -q -c shortcut main
mola run shortcut
git status --short
```

```text
...
mola: run failed: step build: changed during the call, by the agent or by something else (nothing was reverted): protected files: tests/slug.txt
 M tests/slug.txt
```

The tests would pass now. But `protect` in `mola.yaml` covers `tests/` and `test.sh`, so the call ends as `violation`, the check doesn't even run, and there is no retry. **Mola doesn't undo the change.** That is up to you:

```bash
git restore tests
git status --short
```

## What to look at

- [mola.yaml](mola.yaml): the agent with `protect`, the check `test`, and the two hooks.
- [test.sh](test.sh): exits with 1 for a failed test. Any other code but 0 means that the check itself is broken, and ends the run without a retry. `make` and `tsc` exit with 2 when they find something, so write `make test || exit 1`.
- [scripts/own-branch.sh](scripts/own-branch.sh): what a `before` hook prints is the reason that you see.
- `mola calls -hooks <run-id>`: the results of the hooks as JSON.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each run sends your code to Anthropic and costs money.**

```yaml
agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit                    # it may change files here
    commands: ["./test.sh"]         # and run this, but no other command
    limits: {turns: 30, usd: 1}     # for one call; a retry is another call
    protect: ["tests/**", test.sh]
    timeout: 15m
```

`access`, `commands` and `limits` work only with a harness that can pass them to its CLI. Mola refuses them for a command of your own, like the script here, and `protect` works with both. This prints what enforces what:

```console
$ mola agents builder
builder
  runs          claude-code, claude-sonnet-5-5
  access        edit
  commands      ./test.sh
  per call      30 turns, $1, 15m
  sends to      anthropic
  CLI gets      --permission-mode acceptEdits --allowedTools 'Bash(./test.sh)' --max-turns 30 --max-budget-usd 1
  hidden        other vendors' credentials
  Mola checks   nothing changed in read-only repos or, from a worktree, in the project's checkout
  Mola checks   protected files: tests/**, test.sh
  Mola checks   control files: mola.yaml, flows, prompts, hook scripts, agent CLI settings, Git hooks and config
  not enforced  your Claude settings and the repository's load: their hooks run commands, and their allow rules apply
  not enforced  commands are matched as text, so an allowed command can start any other program
  not enforced  Claude checks its cost after each reply, so a call can end above limits.usd
  not enforced  network use, Mola's databases, and changes in places that aren't compared
  qualified     no: never checked live; mola doctor -live does that
```

- The hooks stay as they are. With `match: {access: [edit, full]}` instead of `agent: builder`, they cover every agent that may edit.
- `usd: 1` is for each call. Set `limits: {max_cost_usd: 2}` in a flow for the whole run.
- To try the flow `shortcut` with a real agent costs money too, and the agent may refuse to change the test.
- These limits catch mistakes. They aren't a sandbox: `./test.sh` runs whatever the agent wrote into `slug.sh`.

More: [Hooks and checks](../../docs/hooks.md) and [Agent limits](../../docs/agent-limits.md).
