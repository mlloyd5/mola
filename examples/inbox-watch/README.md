# A flow for each file that arrives

A script looks into `inbox/`, and Mola starts a flow for each file that it hasn't seen yet: the flow writes a summary to `outbox/`. A second flow makes a digest of all summaries once a day.

It runs offline, with a script in place of the agents. It needs only `mola`. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/inbox-watch/. "$dir"
cd "$dir"
mola validate
mola flows
```

```text
ok: 2 agents, 2 flows
FLOW       TRIGGER          STEPS  DESCRIPTION
digest     cron 0 18 * * *  3      Every day at 18:00, put all summaries into one text
summarize  script           3      Write a summary to outbox/ for each new or changed file in inbox/
```

## Look once

The trigger is an ordinary script. This is what it prints, one JSON object for each file:

```bash
sh scripts/new-files.sh
```

```text
{"id":"bug report.txt@1279783371-73","file":"bug report.txt"}
{"id":"meeting.txt@1117541762-105","file":"meeting.txt"}
```

`mola poll` runs the trigger once, and then the flow for each new object:

```bash
mola poll summarize
cat outbox/meeting.txt
```

```text
20261225-092523-257068  summarize  succeeded  steps=3  cost=$0.0000
20261225-092523-0d67d5  summarize  succeeded  steps=3  cost=$0.0000
2 runs succeeded
We move the release to Thursday. (19 words)
```

Do it again, and nothing happens. The script prints the same two objects, but Mola has seen their IDs:

```bash
mola poll summarize
```

```text
no new events
```

## Keep looking

`mola serve` runs the triggers of all flows until you stop it. Start it in the background, drop a file into `inbox/`, and wait for the summary:

```bash
mola serve >serve.log 2>&1 &
server=$!
echo "Buy a second monitor for the test bench." >inbox/.idea.txt
mv inbox/.idea.txt inbox/idea.txt
until test -f outbox/idea.txt; do sleep 1; done
cat outbox/idea.txt
kill "$server"
wait "$server"
mola runs
```

```text
Buy a second monitor for the test bench. (8 words)
RUN                     FLOW       STATUS     STEPS  COST     STARTED       EVENT
20261225-092523-e59827  summarize  succeeded  3      $0.0000  Dec 25 02:25  idea.txt@1584162596-41
20261225-092523-0d67d5  summarize  succeeded  3      $0.0000  Dec 25 02:25  meeting.txt@1117541762-105
20261225-092523-257068  summarize  succeeded  3      $0.0000  Dec 25 02:25  bug report.txt@1279783371-73
```

The file gets its final name only when it is complete. The script doesn't see names that start with a dot, so it can't find half a file. What `serve` did is in `serve.log`.

`mola serve` reads `mola.yaml` and the flows when it starts. Restart it after you change them.

## A file that fails

An empty file makes the first step fail:

```bash
: >inbox/empty.txt
mola poll summarize
mola poll summarize
mola inbox
```

```text
...
20261225-092524-89bc4d  summarize  failed  steps=1  cost=$0.0000
1 run failed
no new events
[]
```

The second `poll` doesn't try it again. A run that ended has used up its event, also if it failed, so a broken file can't run up costs all night. `mola inbox` is empty too: it lists only events that wait, or whose run was cut off. `mola poll` exits with 0 even if a run failed, so look at what it prints, or at `mola runs`.

Correct the file, and it has another checksum, so another ID, and runs:

```bash
echo "The build is green again." >inbox/empty.txt
mola poll summarize
```

```text
1 run succeeded
```

## File names

A file name can contain quotes, line breaks and text that looks like a command. This example accepts only letters, digits, `.`, `_`, `-` and spaces. For any other name the event has a `problem` instead of the name, and the run fails with it, so that you notice the file:

```bash
echo "hello" >'inbox/$(date).txt'
mola poll summarize
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
1 run failed
...
error: step read: shell exited 1: inbox/ has a file whose name has other characters than A-Z a-z 0-9 . _ - and space: rename it
```

The flow also passes every value from an event through `quote` before it becomes part of a command. Do both in your own flows.

## The daily digest

```bash
mola poll digest
mola run digest
cat digests/*.txt
```

```text
no new events
20261225-092525-fffcb7  digest  succeeded  steps=3  cost=$0.0000
- bug report.txt: The export stops at 1000 rows. (14 words)
- empty.txt: The build is green again. (5 words)
- idea.txt: Buy a second monitor for the test bench. (8 words)
- meeting.txt: We move the release to Thursday. (19 words)
4 texts came in.
```

The first `poll` of a `cron` flow only starts counting: it runs at the next 18:00 that comes after it, by the clock of this machine. `mola serve` has to be running then, or you run `mola poll digest` later. Several missed days become one run. `mola run` starts any flow now, whatever its trigger is.

## What to look at

- [scripts/new-files.sh](scripts/new-files.sh): the trigger, with the ID made of the name and a checksum. Without the checksum, a changed file would never run again.
- [flows/summarize.yaml](flows/summarize.yaml): `trigger`, `quote`, and the answer that goes to `outbox/` as a file and not as text in a command.
- [flows/digest.yaml](flows/digest.yaml): the schedule.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each new file is sent to Anthropic and costs money**, also while `mola serve` runs unattended.

```yaml
agents:
  # No tools: the text can come from anyone, and may tell the model what to do.
  summarizer: {harness: claude-code, model: claude-haiku-5-5, access: none, limits: {usd: 0.05}, timeout: 5m}
  editor:     {harness: claude-code, model: claude-sonnet-5-5, access: none, limits: {usd: 0.10}, timeout: 5m}
```

- Each file is a run, and nothing limits how many files arrive. Mola has no limit for a whole day, so set one with the vendor before you leave it alone.
- Make the project a Git repository first, or `mola validate` warns: outside one, Mola can't see whether an agent changed other files. Don't commit in it while `serve` is running. A change in the checkout during a call counts as the agent's, and ends the call as `violation`. New files in `inbox/` count too, unless Git ignores that directory: add `inbox/` to `.gitignore`.

More: [Triggers and serve](../../docs/triggers.md) and [Templates](../../docs/templates.md).
