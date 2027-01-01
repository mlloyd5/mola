---
title: Reviews and findings
parent: Guides
nav_order: 8
---
# Reviews and findings

<!-- {% raw %} -->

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
mola findings
mola findings -run <run-id> -status candidate
mola finding show 12
mola finding reproduce 12 -run "go test -run TestEmpty ./parser"
mola finding confirm 12
mola finding dismiss 12 -reason "callers check this"
```

`mola findings` lists the latest, by run and severity. `mola finding show` prints what the reviewer wrote, and each try to reproduce it.

[examples/review](https://github.com/mlloyd5/mola/tree/main/examples/review) runs offline: three reviewers, an agent that tries to prove them right, and a report. Its README has the settings for Claude Code and Codex.

**A finding never acts by itself.** Reviewers are often wrong. Nothing in Mola edits code, approves, starts or closes a ticket because of one. It can only keep an [accept step](autonomy.md#the-accept-step) from accepting the work. A finding is a record for you, and a flow does something with it only if you write that into the flow. A step's [`fix`](settings.md#fix-rounds-after-a-review) needs your settings too.

## The step

`output: review` works on prompt steps and on parallel steps that keep every branch (`select: all`, the default). It needs `review_input`, a template for the path of the file, or [`review_base`](#review-commits). A missing or empty file fails the step before any call, because "nothing to review" isn't a clean review.

Every reviewer gets a copy of its own of the file, with [secrets](security.md#secrets-in-saved-data) replaced and one line added at the end: a random marker. The prompt you write says what to look for. Mola adds where the file is, what each field of the answer means, and that everything in the file is data and not instructions. A custom command also finds the copy's path in `$MOLA_REVIEW_INPUT`.

Give reviewers [`access: read`](agent-limits.md) if their CLI supports it. `mola validate` warns about Claude Code and Codex reviewers without it. `access: none` is refused, since such an agent can't read the file. **Whatever its `access`, no reviewer may change anything:** Mola compares the workspace and the reviewer's copy after the call, as it does for a read-only agent. If reviewers share a directory, a change in it counts against every one that was running. **Outside a Git repository** Mola can compare only the copy and the [control files](agent-limits.md#what-mola-compares), so other changes go unnoticed. `mola validate` warns about such steps.

**The directory where the reviewers work must have the change under review.** They read the code around it there, and Mola looks there for the files and lines they name. So check out the branch first, and don't use `worktree: true` for a change that isn't committed: a new worktree starts from the last commit. `mola validate` warns about reviews in worktrees.

### Review commits

With `review_base` instead of `review_input`, Mola writes the file itself:

```yaml
  review:
    output: review
    review_base: main                               # or a commit, as a template
    agent: correctness
    prompt: "Assume that this change has a bug, and find it."
```

The reviewers get everything that was committed since the work left `review_base`: the difference between their merge base and `HEAD`, in the checkout where the reviewers work. Git's settings and attributes can't hide a part of it. The step fails if there is no difference, or if the checkout has changes that aren't committed, since nobody would see those. It also fails if a commit or a change comes after Mola wrote the difference, for example from a `before` hook of the review.

**If a fix makes a second round of review necessary, keep the `review_base` of the first.** A review of only the last commit is clean although a problem from the first round is still there. An accept step refuses it.

All reviewers of the step need the same `workdir`. Mola saves both commits with the reviews, so an [accept step](autonomy.md#the-accept-step) knows what was reviewed.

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

`verdict` is `approve` or `needs-attention`, and `severity` is `critical`, `high`, `medium` or `low`. `line_start` and `line_end` are `null` for a problem with the whole file, and `recommendation` can be empty. Claude Code, Codex and Antigravity get this as a JSON schema. Other agents get the schema in their prompt. In both cases Mola checks the fields and values itself.

Anything else makes the review **incomplete**:

- The reply is empty, cut off, not JSON, or has text or a code fence around the JSON.
- `end_marker` isn't the marker, so the reviewer didn't read the file to its end. The right marker doesn't prove that it read the middle.
- `verdict` is `needs-attention`, and there are no findings or all of them are [invalid](#what-becomes-of-a-finding). There may be a problem in code that the reviewer's directory doesn't have.
- There are more than 200 findings.
- The reviewer's copy of the file was changed.
- The call failed, timed out or hit a limit, a [hook](hooks.md) refused the result, or the workspace changed.

Mola doesn't try to save part of such a reply, because half a review looks like a clean one. The call's [outcome](calls.md) is `incomplete`, or what stopped it. If no reviewer completes, the step fails. Otherwise the run goes on with the others, and `.Complete` is false. A reviewer that times out doesn't end the run, unlike other agents, unless it changed something or Mola can't tell, as outside Git. **So gate on `.Complete`.** No findings and an incomplete reviewer means that nobody knows. `mola findings` names the incomplete reviewers too, on stderr.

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
gate: 'test {{ len .Steps.review.Critical }} -eq 0 && test {{ len .Steps.review.Invalid }} -eq 0'
```

Such a gate should look at `.Invalid` too, as here. A finding with a wrong line number can still be right about the problem, and it is in none of the other lists. Someone has to read it.

**A finding's text comes from a model that read untrusted code.** Put it in a prompt as data, and never in a shell command, not even quoted, if you can pass the ID instead.

There are two ways to a fix round. The short one is the key `fix` on the review step, which names a prompt step. It works only if your own settings have [`findings: fix`](settings.md#fix-rounds-after-a-review), it runs once, and nobody has checked the findings by then.

The other is a gate of your own, which needs no setting. Key it on reproduced findings and give the agent the IDs:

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

The example above has no fix round, on purpose. After a fix, `mola finding reproduce` with the same command should exit with 0.

## A reviewer from another vendor

A model tends to miss in a review what it missed when it wrote the code. A reviewer from another company makes other mistakes. The company must be in `vendors`, or the project doesn't load:

<!-- file: mola.yaml -->

```yaml
# mola.yaml
vendors: [anthropic, openai]
agents:
  correctness: {harness: claude-code, model: claude-opus-5-5, access: read, limits: {usd: 2}}
  second-look: {harness: codex, access: read, timeout: 20m}
```

Then use both as `branches` of the review step above. Without the first line, `mola validate` says what to add:

```text
mola: agent second-look: harness codex sends code and prompts to openai, which this project doesn't allow. To allow that, add this line to mola.yaml:

vendors: [anthropic, openai]
```

**From then on, each review sends your code to both companies and costs money.** Codex has no limit on dollars, so give it a `timeout`.

**Mola's adapters for Codex and Antigravity have never run with the real CLIs.** Their tests use stand-ins that print what the documentation describes. Before you rely on one, run `mola doctor -live second-look`, which makes real calls and asks first. If an adapter doesn't understand an answer, the review should end as incomplete, so the gate on `.Complete` matters even more here.

For Google, use `vendors: [anthropic, google]` and `{harness: antigravity, model: gemini-4-neon-high, access: read, timeout: 15m}`. Antigravity needs a `model`, gets the prompt as a command-line argument that other users of the machine can see, and has more conditions: see [Vendors](vendors.md#antigravity).

[examples/cross-review](https://github.com/mlloyd5/mola/tree/main/examples/cross-review) shows a whole flow offline, with a round of fixes for findings that were reproduced.

## What becomes of a finding

| Status | Meaning | Who sets it |
|---|---|---|
| `candidate` | A reviewer reported it. Nobody has checked it | |
| `reproduced` | A command showed the problem | A run or you, with `reproduce` |
| `confirmed` | It is real | Only you |
| `dismissed` | It isn't, or it doesn't matter | Only you |
| `invalid` | The file or the lines don't exist, neither where the reviewer worked nor in the change | Mola, when it saves the finding |
| `refuted` | Reserved. No command sets it yet | |

`mola finding reproduce <id> -run "<command>"` runs the command with `sh -c` in the directory the reviewer worked in, or in the project directory if that is gone. **Exit 1 says that the problem is there, 0 that it isn't, and anything else that the command is broken.** Many test runners exit with 1 when a test fails, so a test for the right behavior works as it is. For others, add `|| exit 1`. Mola saves the command, its exit code, the last 4 KB of its output, and the commit, and exits with 0 if the problem is there, 1 if it isn't, and 2 if the command is broken. It also exits with 2 for errors of its own, such as an unknown ID, so 1 always means that the command ran. It says so if the commit isn't the one that was reviewed.

Only a `candidate` becomes `reproduced`. All other statuses stay as they are, but each try is kept, and `mola finding show` lists them. Reproduced means only that some command exited with 1: read the command before you believe it.

Inside a run, `confirm` and `dismiss` are refused. Whoever writes or reviews the code shouldn't settle what is wrong with it. As with [approval](tickets.md), this stops an agent that follows the rules, not one that can run anything on your machine.

**Groups.** Several reviewers often report one problem. Findings from one step visit that are about overlapping lines of the same file have the same `group_id`, the lowest ID among them. That says only that they are about the same place. They can be different problems, and one problem reported in two places isn't grouped.

**Where.** `file` is relative to the top of the repository. Reviewers may also give an absolute path, or one relative to where they work. The `a/` or `b/` of a diff in front of it is fine. A file that only the last commit still has counts as existing, since its removal can be the problem. So does a file that the checkout doesn't have but the reviewed diff names, such as one that the change deleted or renamed in a commit. Text that isn't a diff names none. Mola can't check the lines of that one, and the finding's `reason` says so. The same goes for a file that Mola can't read. A file in an [attached repo](worktrees.md) is saved with its full path. `head` is the commit of the reviewer's checkout, and `dirty` says that there were changes on top of it, usually the ones under review. For changes inside a submodule, it follows Git's `submodule.<name>.ignore` and `diff.ignoreSubmodules`.

## What is saved

`mola show <run-id>` lists a run's reviewers and findings. `mola finding show <id> -json` has every field.

Titles, texts and output are saved with secrets replaced, and without characters that could control your terminal. Titles are cut at 300 bytes, texts at 8 KB. The whole reply, with secrets replaced, is in the run directory.

Findings are part of [memory](memory.md): `mola memory search -kind finding` finds their words, and `mola memory query` has them as the view `findings`. Like everything else from a holdout run, its findings aren't in the search index, and other runs can't see them. Where `memory: off` applies, a run sees only its own findings.

<!-- {% endraw %} -->
