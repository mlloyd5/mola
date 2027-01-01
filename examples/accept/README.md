# Bugs that fix themselves, or wait for you

Small bugs with the label `auto-ok` are approved, fixed, reviewed, checked and closed without a question. If the review finds something, the ticket waits for you instead.

It runs offline, with scripts in place of both agents. Start in a copy with Git, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/accept/. "$dir"
cd "$dir"
git init -q -b main
git config user.name Demo
git config user.email demo@example.invalid
git add .
git commit -q -m "Start"
```

What Mola may decide by itself is in [settings.yaml](settings.yaml). It stands in for `~/.config/mola/settings.yaml`, the file with your settings for all projects:

```bash
export MOLA_SETTINGS="$PWD/settings.yaml"
mola ticket new "Greet people by their whole name" -type bug -label auto-ok
mola ticket new "Say something without a name" -type bug -label auto-ok
mola ticket new "Greet people in French" -type bug
mola settings
```

`mola settings` says that it approves no ticket yet: for two minutes after the last change to a ticket, its author may still be writing. The third ticket has no `auto-ok`, so it waits for your approval in any case.

Two minutes later:

```bash
mola poll fix
mola ticket list -all
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
20261231-074922-2b1724  fix  succeeded  steps=6  cost=$0.0000
20261231-074923-9cd2db  fix  succeeded  steps=6  cost=$0.0000
2 runs succeeded
```

The first ticket is `closed`: `mola ticket show <id>` has a note with the run and the commit. The second is `in_progress`, and the last step of its run says why:

```text
── 6. accept (accept) ok → done  [147ms]
not accepted: commit cd3892fce1d6
reason: high finding 1: It greets nobody before it complains (greet.sh:4)
check: tests · pass
left to you: Ticket demo-92d0 waits for you: look at the reasons, then accept the work yourself or send it back.
```

The commit is on `main` all the same, because this flow works in your checkout. Take it back with `git revert HEAD`, or fix it yourself, and then close or release the ticket.

`mola serve` instead of `mola poll fix` does the same for every ticket from now on.

## What to look at

- [flows/fix.yaml](flows/fix.yaml): `start` stops if you have changes that aren't committed, and prints the commit where the work begins. `review_base` is that commit, and Mola writes the diff for the reviewer. `accept` is the last step.
- The check in [mola.yaml](mola.yaml) runs every file in `tests/`. The author may add tests. It couldn't change the check itself: work that changes `mola.yaml`, a flow or a script that a check runs is never accepted.
- Without `MOLA_SETTINGS` the same flow runs only after you approve a ticket, and `accept` only reports.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each run sends your code to Anthropic and costs money**, and with the settings above nobody asks you first.

```yaml
agents:
  author:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["sh tests/*"]
    protect: [tests/one-name.sh]  # it may add tests, and not change this one
    limits: {turns: 40, usd: 2}
    timeout: 20m
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {usd: 2}
```

More: [Let Mola decide](../../docs/autonomy.md) and [Your settings](../../docs/settings.md).
