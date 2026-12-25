# From a plan to closed tickets, with real changes

A plan of three tasks becomes three tickets. For each one an agent changes a small shell tool, the tests run, Mola commits the change with the ticket's ID, and a second agent reviews that commit. You decide between the stages, and at the end the tool can do what the plan asked for.

It runs offline, with scripts in place of the agents. They really edit the files. It needs only `mola` and Git. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/feature-delivery/. "$dir"
cd "$dir"
git init -q -b main
git config user.name Demo
git config user.email demo@example.invalid
git add .
git commit -q -m "Start"
git switch -q -c finish-items
mola validate
```

```text
ok: 2 agents, 2 flows
```

The name and address are only for this copy. The build flow makes commits too, and Git wants to know from whom. It refuses to work on `main`.

`todo.sh` keeps a list. It can add items and show them, and that is all:

```bash
./todo.sh add milk
./todo.sh list
./todo.sh done 1
```

```text
1. milk
unknown command: done
```

## The plan becomes tickets

[plans/finish-items.md](plans/finish-items.md) describes the tasks `done`, `left` and `empty`. Each waits for the one before it, because all of them change `todo.sh`.

```bash
mola plan check finish-items
mola plan apply finish-items -yes
```

```text
ok: 3 tasks, 1 with nothing to wait for
next: mola plan apply finish-items
+ epic   Finish items
+ done   Remove an item that is done  feature P1  → build  check tests · labels stage:build · line 16
+ left   Count what is left to do     feature P2  → build  after done · check tests · labels stage:build · line 28
+ empty  Say when the list is empty   bug P2      → build  after left · check tests · labels stage:build · line 39
applied to epic demo-5hwu: 4 created, 0 changed
next: mola plan start finish-items
```

Without `-yes`, `apply` shows this and asks. The same goes for `start`.

## Build the first task

```bash
mola plan start finish-items -yes
until mola plan status finish-items | grep -q 'mola show'; do sleep 1; done
mola plan status finish-items
```

```text
done   demo-vz89  Remove an item that is done  → build
left   demo-nwn3  Count what is left to do     waits for done
empty  demo-f89s  Say when the list is empty   waits for left
...
TASK   TICKET     STATE    ROUTE  BLOCKED BY  CHECK       TITLE
done   demo-vz89  review   build  -           tests pass  Remove an item that is done
left   demo-nwn3  blocked  build  done        tests       Count what is left to do
empty  demo-f89s  blocked  build  left        tests       Say when the list is empty

done: run 20261225-092656-f42faa finished; check it with mola show 20261225-092656-f42faa, then mola advance demo-vz89 (or mola ticket close demo-vz89)
```

`plan start` approves the ticket and runs it in the background, so the second line waits until the run has ended. The state `review` means that it is your turn. Look at what the run did:

```bash
id=$(mola plan status finish-items | awk '$1 == "done" { print $2 }')
git log --format=%s -1
git show --format= --stat
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
Remove an item that is done (demo-vz89)
 tests/done.sh | 4 ++++
 todo.sh       | 2 ++
 2 files changed, 6 insertions(+)
...
── 3. build (prompt) ok → commit  [447ms]
call: builder · ok  [105ms]
hook: after acceptance · pass  [68ms]
   Added done, which removes the line with that number.
```

The agent changed the files. The hook `acceptance` ran the check that the task names, `tests`, and only then did a shell step commit the change.

## Review it

`mola advance` accepts the work of a run and sends the ticket to the next stage. With `-approve` it also approves the ticket for the flow there:

```bash
mola advance "$id" -approve
mola poll review
mola findings
```

```text
demo-vz89: build → review
approved for review; mola serve runs it, or now: mola ticket start demo-vz89
1 run succeeded
ID  SEVERITY  STATUS     GROUP  REVIEWER  WHERE       TITLE                                        RUN
1   medium    candidate  1      reviewer  todo.sh:12  A number that is not on the list is ignored  20261225-092705-3d83e3
```

The review flow found the commit by the ticket's ID in its message. The reviewer has a point, but it isn't what this task was about, and a finding never changes anything by itself. You could file it with `mola ticket new`. Here you accept the work as it is:

```bash
mola finding confirm 1
mola ticket show "$id"
mola ticket close "$id"
```

```text
finding 1 is confirmed
...
notes:
2026-12-25T09:26:56Z mola:20261225-092656-f42faa:
   Built in commit b358fad: mola show 20261225-092656-f42faa
2026-12-25T09:27:06Z mola:20261225-092705-3d83e3:
   Reviewed, findings: 1 (mola findings -run 20261225-092705-3d83e3)
```

After the last stage there is nothing to advance to, so you close the ticket. Only that lets the next task start: a finished run isn't enough.

## The other two

The same steps in the foreground: approve, build, advance, review, close. In your own project, look at each result before you go on.

```bash
for task in left empty; do
  id=$(mola plan status finish-items | awk -v task="$task" '$1 == task { print $2 }')
  mola ticket label "$id" approved
  mola poll build
  mola advance "$id" -approve
  mola poll review
  mola ticket close "$id"
done
mola plan status finish-items
```

```text
TASK   TICKET     STATE   ROUTE  BLOCKED BY  CHECK       TITLE
done   demo-vz89  closed  -      -           tests pass  Remove an item that is done
left   demo-nwn3  closed  -      -           tests pass  Count what is left to do
empty  demo-f89s  closed  -      -           tests pass  Say when the list is empty

every task is closed; to finish the plan: mola ticket close demo-5hwu
```

And the tool has its new commands:

```bash
./todo.sh left
./todo.sh done 1
./todo.sh list
./test.sh
git log --format=%s main..
```

```text
1
Nothing to do.
ok   tests/add.sh
ok   tests/done.sh
ok   tests/empty.sh
ok   tests/left.sh
Say when the list is empty (demo-f89s)
Count what is left to do (demo-nwn3)
Remove an item that is done (demo-vz89)
```

The commits are on the Git branch `finish-items`. Mola merges and pushes nothing.

## What to look at

- [flows/build.yaml](flows/build.yaml): `ready` refuses a dirty checkout, because `commit` adds every file. The hook has `retries: 1`, and every try is a step, so `max_steps` is 6 for five steps.
- [flows/review.yaml](flows/review.yaml): `change` collects the ticket's commits with `git log --grep`. If the build of a ticket ran twice, the review gets both commits.
- [mola.yaml](mola.yaml): `stages`, the two routes, and `checks`.
- If a build fails, its changes stay in the checkout, and `ready` refuses the next one until you have looked at them. `mola ticket release <ticket>` lets the ticket run again.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each run sends your code to Anthropic and costs money.**

```yaml
agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["./test.sh"]
    protect: [test.sh, tests/add.sh]    # it may add tests, but not change these
    limits: {turns: 40, usd: 2}         # for one call; a retry is another call
    timeout: 30m
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {usd: 2}
    timeout: 20m
```

- `mola validate` now warns that the two flows can get in each other's way under `mola serve`:

  ```text
  warning: review/review (reviewer) may run while build/build (builder) changes the same checkout, which would count as a change by reviewer; run builder in worktrees
  ```

  The review would then end as `violation`. With the commands above only one flow runs at a time.
- A reviewer from another vendor finds other things. [examples/cross-review](../cross-review) shows how to set one up.
- To have an agent write the plan too, take the flow `draft` from [examples/plans](../plans).

More: [Plans](../../docs/plans.md), [Hooks and checks](../../docs/hooks.md) and [Reviews and findings](../../docs/reviews.md).
