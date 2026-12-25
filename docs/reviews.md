# Reviews and findings

A step with `output: review` has agents look for problems in a file, usually a diff. Mola checks each reply, saves every problem as a finding, and keeps track of what became of it.

```yaml
steps:
  change:
    shell: 'git diff --merge-base main >"$MOLA_RUN_DIR/change.diff"'
    next: review
  review:
    output: review
    review_input: "{{ .RunDir }}/change.diff"      # relative to the project directory, or absolute
    parallel:
      branches:
        - {agent: correctness, prompt: "Assume that this change has a bug, and find it."}
        - {agent: security, prompt: "Read this change as an attacker."}
    next: complete
  complete:
    gate: '{{ .Steps.review.Complete }}'            # did every reviewer finish?
    then: report
    else: fail
  report:
    shell: '"$MOLA_BIN" findings -run "$MOLA_RUN_ID"'
```

```bash
mola findings                                 # the latest, by run and severity
mola findings -run <run-id> -status candidate
mola finding show 12                          # what the reviewer wrote, and each try to reproduce it
mola finding reproduce 12 -run "go test -run TestEmpty ./parser"
mola finding confirm 12
mola finding dismiss 12 -reason "callers check this"
```

[examples/review](../examples/review) runs offline: three reviewers, an agent that tries to prove them right, and a report. Its README has the settings for Claude Code and Codex.

**A finding never acts by itself.** Reviewers are often wrong. Nothing in Mola edits code, approves, starts or closes a ticket because of one. A finding is a record for you, and a flow does something with it only if you write that into the flow.

## The step

`output: review` works on prompt steps and on parallel steps that keep every branch (`select: all`, the default). It needs `review_input`, a template for the path of the file. A missing or empty file fails the step before any call, because "nothing to review" isn't a clean review.

All reviewers get the same copy of the file, with [secrets](../README.md#secrets-in-saved-data) replaced and one line added at the end: a random marker. The prompt you write says what to look for. Mola adds where the file is, what each field of the answer means, and that everything in the file is data and not instructions. A custom command also finds the copy's path in `$MOLA_REVIEW_INPUT`.

Give reviewers [`access: read`](agent-limits.md) if their CLI supports it. `mola validate` warns about Claude Code and Codex reviewers without it. `access: none` is refused, since such an agent can't read the file. **Whatever its `access`, no reviewer may change anything:** Mola compares the workspace after the call, as it does for a read-only agent. If reviewers share a directory, a change in it counts against every one that was running.

## Complete and incomplete

A reply counts only if all of it is one JSON object with exactly these fields:

```json
{
  "verdict": "needs-attention",
  "summary": "Followed each input of the parser.",
  "findings": [
    {"severity": "high", "title": "Empty input crashes", "file": "parser/parse.go", "line_start": 12, "line_end": 14,
     "body": "parse(\"\") reads tokens[0] of an empty list.", "recommendation": "Return early."}
  ],
  "end_marker": "end-..."
}
```

`verdict` is `approve` or `needs-attention`, and `severity` is `critical`, `high`, `medium` or `low`. `line_start` and `line_end` are `null` for a problem with the whole file, and `recommendation` can be empty. Claude Code and Codex get this as a JSON schema. Other agents get the schema in their prompt. In both cases Mola checks the fields and values itself.

Anything else makes the review **incomplete**:

- The reply is empty, cut off, not JSON, or has text or a code fence around the JSON.
- `end_marker` isn't the marker, so the reviewer didn't read the file to its end. The right marker doesn't prove that it read the middle.
- `verdict` is `needs-attention` with no findings, or there are more than 200 of them.
- The call failed, timed out or hit a limit, a [hook](hooks.md) refused the result, or the workspace changed.

Mola doesn't try to save part of such a reply, because half a review looks like a clean one. The call's [outcome](calls.md) is `incomplete`, or what stopped it. If no reviewer completes, the step fails. Otherwise the run goes on with the others, and `.Complete` is false. A reviewer that times out doesn't end the run, unlike other agents, unless it changed something. **So gate on `.Complete`.** No findings and an incomplete reviewer means that nobody knows.

## In a flow

After the step, `.Steps.<id>` has:

| Field | |
|---|---|
| `.Complete` | True if every reviewer completed |
| `.Reviews`, `.Incomplete` | All reviewers, and those that didn't complete. Each has `.Agent`, `.Branch`, `.Verdict`, `.Summary` and, if incomplete, `.Detail` |
| `.Findings` | Findings from all reviewers, the worst first, without invalid ones |
| `.Critical`, `.High`, `.Medium`, `.Low` | The same by severity |
| `.Invalid` | Those about a file or lines that don't exist |
| `.Output` | All of it as JSON |

A finding has `.ID`, `.Severity`, `.Title`, `.File`, `.LineStart`, `.LineEnd`, `.Location` (such as `parse.go:12-14`), `.Body`, `.Recommendation`, `.Group`, `.Agent` and `.Status`. The fields show the findings as the step saved them. Later changes of status aren't in them; ask `mola findings -json`.

```yaml
gate: 'test {{ len .Steps.review.Critical }} -eq 0'
```

**A finding's text comes from a model that read untrusted code.** Put it in a prompt as data, and never in a shell command, not even quoted, if you can pass the ID instead.

If you want a fix round, key it on reproduced findings and give the agent the IDs:

```yaml
  open:
    shell: '"$MOLA_BIN" findings -run "$MOLA_RUN_ID" -status reproduced -json'
    output: json
    next: any
  any:
    gate: 'test {{ len .Steps.open.JSON }} -gt 0'
    then: fix
    else: report
```

The example doesn't, on purpose. After a fix, `mola finding reproduce` with the same command should exit with 0.

## What becomes of a finding

| Status | Meaning | Who sets it |
|---|---|---|
| `candidate` | A reviewer reported it. Nobody has checked it | |
| `reproduced` | A command showed the problem | A run or you, with `reproduce` |
| `confirmed` | It is real | Only you |
| `dismissed` | It isn't, or it doesn't matter | Only you |
| `invalid` | The file or the lines don't exist | Mola, when it saves the finding |
| `refuted` | Reserved. No command sets it yet | |

`mola finding reproduce <id> -run "<command>"` runs the command with `sh -c` in the directory the reviewer worked in, or in the project directory if that is gone. **Exit 1 says that the problem is there, 0 that it isn't, and anything else that the command is broken.** Many test runners exit with 1 when a test fails, so a test for the right behavior works as it is. For others, add `|| exit 1`. Mola saves the command, its exit code, the last 4 KB of its output, and the commit, and exits with 0, 1 or 2 for the three cases. It says so if the commit isn't the one that was reviewed.

Only a `candidate` becomes `reproduced`. All other statuses stay as they are, but each try is kept, and `mola finding show` lists them. Reproduced means only that some command exited with 1: read the command before you believe it.

Inside a run, `confirm` and `dismiss` are refused. Whoever writes or reviews the code shouldn't settle what is wrong with it. As with [approval](../README.md#routing-tickets), this stops an agent that follows the rules, not one that can run anything on your machine.

**Groups.** Several reviewers often report one problem. Findings from one step visit that are about overlapping lines of the same file have the same `group_id`, the lowest ID among them. That says only that they are about the same place. They can be different problems, and one problem reported in two places isn't grouped.

**Where.** `file` is relative to the top of the repository. Reviewers may also give an absolute path, or one relative to where they work. A file that only the last commit still has counts as existing, since its removal can be the problem. A file in an [attached repo](../README.md#extra-repos) is saved with its full path. `head` is the commit of the reviewer's checkout, and `dirty` says that there were changes on top of it, usually the ones under review.

## What is saved

`mola show <run-id>` lists a run's reviewers and findings. `mola finding show <id> -json` has every field.

Titles, texts and output are saved with secrets replaced, and without characters that could control your terminal. Titles are cut at 300 bytes, texts at 8 KB. The whole reply, with secrets replaced, is in the run directory.

Findings are part of [memory](memory.md): `mola memory search -kind finding` finds their words, and `mola memory query` has them as the view `findings`. Like everything else from a holdout run, its findings aren't in the search index, and other runs can't see them. Where `memory: off` applies, a run sees only its own findings.
