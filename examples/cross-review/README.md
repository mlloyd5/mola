# A change that another vendor's model reviews

One agent writes a change, and an agent of another company looks for what is wrong with it. A fixed command decides which findings are worth a fix, the author gets one round to do it, and a second review looks at the result.

[examples/review](../review) stops at the findings of three reviewers. This one goes on to the fix.

It runs offline, with scripts in place of both agents. It needs only `mola` and Git. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/cross-review/. "$dir"
cd "$dir"
git init -q -b main
git config user.name Demo
git config user.email demo@example.invalid
git add .
git commit -q -m "Start"
mola validate
```

```text
ok: 2 agents, 1 flows
```

The name and address are only for this copy. The flow makes commits too, and Git wants to know from whom.

`paginate.sh` says which item is the first on a page. Have the author add a command that counts the pages, on a Git branch of its own:

```bash
git switch -q -c pages
mola run deliver -set task="Add a command pages ITEMS SIZE to paginate.sh"
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
status   succeeded
steps    18
...
── 2. write (prompt) ok → test  [130ms]
call: author · ok  [54ms]
   Added the command pages, with a test.

── 3. test (shell) ok → commit  [202ms]
   all tests passed
...
── 6. review (prompt) ok → complete  [753ms]
call: reviewer · ok  [302ms]
review: reviewer · needs-attention · 2 findings
      Tried zero, one, full and partly filled pages.
finding 1: high · reproduced · paginate.sh:8 · The last page is missing if it isn't full
finding 2: low · candidate · paginate.sh:8 · A size of 0 ends in a shell error

── 7. complete (gate) ok → reproduce  [7ms]

── 8. reproduce (shell) ok → any  [477ms]
   {"reproduced": 1}

── 9. any (gate) ok → fix  [18ms]

── 10. fix (prompt) ok → test  [194ms]
call: author · ok  [90ms]
   The last page counts now, also when it isn't full.
...
── 14. review (prompt) ok → complete  [883ms]
call: reviewer · ok  [329ms]
review: reviewer · needs-attention · 1 finding
      Tried zero, one, full and partly filled pages.
finding 3: low · candidate · paginate.sh:8 · A size of 0 ends in a shell error
...
── 16. reproduce (shell) ok → any  [19ms]
   {"reproduced": 0}

── 17. any (gate) ok → report  [7ms]
```

The author's own test passed, because it tried only full pages. The reviewer found the other case, and `scripts/compare.sh` showed that the result really is wrong:

```bash
mola finding show 1
```

```text
finding   1 · high
title     The last page is missing if it isn't full
status    reproduced
where     paginate.sh:8
...
reproduced (exit 1) by run 20261225-092132-c6d2d1, 2026-12-25 02:21
command
   sh scripts/compare.sh
commit    a6137a4afc93
output
   1 items, 2 on a page: want 1 pages, got 0
```

Now it's your turn. The commits are on the Git branch `pages`, and Mola merges and pushes nothing:

```bash
git log --format=%s main..
sh scripts/compare.sh
mola finding confirm 1
mola finding dismiss 2 -reason "a size of 0 makes no sense, and the error is clear enough"
```

```text
Fix what the review found
Add a command pages ITEMS SIZE to paginate.sh
pages is right for all sizes tried
finding 1 is confirmed
finding 2 is dismissed
```

## What to look at

Everything is in [flows/deliver.yaml](flows/deliver.yaml):

- `change` writes the diff between `main` and the Git branch to a file, and `review` has it reviewed with `output: review`. The checkout has the same change, so the reviewer can read the code around it.
- `complete` asks whether the review was complete. An empty or broken answer isn't a clean review. To see that, make `scripts/reviewer.sh` print something else: the run fails at `review`.
- `reproduce` runs the same command for each finding of severity `critical` or `high`. It never puts a finding's text into a shell command, only its number. The command shows that a result is wrong, not that this finding explains why.
- The finding about a size of 0 is `low`, so no command runs for it and nobody fixes it. It stays a `candidate` until you decide.
- `fix` has `max_visits: 1`. If the second review finds something that is reproduced too, the run ends as `limit` at that point, with exit code 1. The commits and findings are still there.
- A finding keeps the status `reproduced` after the fix. `mola finding reproduce 1 -run "sh scripts/compare.sh"` now says that the problem isn't there any more.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each run sends your code to Anthropic and to OpenAI and costs money.**

```yaml
vendors: [anthropic, openai]      # who may get your code; the default is only anthropic

agents:
  author:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["./test.sh", "sh scripts/compare.sh"]
    limits: {turns: 40, usd: 2}   # for one call; a run has up to two
    timeout: 20m
  reviewer:
    harness: codex
    access: read
    timeout: 20m
```

**Mola's `codex` adapter has never run against the real CLI**, only against stand-ins that print what its documentation describes. Try it alone first with `mola doctor -live reviewer`, which makes real calls. Codex has no limit on dollars, so `timeout` is the only one here.

For a reviewer from Google instead, allow `google` and use the `antigravity` harness. **That adapter has never run against the real CLI either.**

```yaml
vendors: [anthropic, google]
agents:
  reviewer: {harness: antigravity, model: gemini-4-neon-high, access: read, timeout: 20m}
```

- `access: read` keeps the reviewer from changing files, and Mola compares the workspace after each review.
- `scripts/compare.sh` knows only this example. In your project, put a command there that tests more than the author's own tests do: slow tests, a fuzzer, a comparison with the old version. It has to exit with 1 if something is wrong. If you have none, let `complete` go on to `report`, and look at the findings yourself.
- The step `commit` adds every file that Git doesn't ignore. Look at the commits before you merge them.

More: [Reviews and findings](../../docs/reviews.md) and [Vendors](../../docs/vendors.md).
