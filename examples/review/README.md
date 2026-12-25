# An adversarial review

Three reviewers read the same change, each looking for something else, and none sees what the others wrote. A fourth agent then tries to show each problem with a command. What is left is a list of findings for you. Nothing here edits code, approves anything or touches a ticket.

It runs offline, with scripts in place of the agents:

```bash
cp -R examples/review /tmp/review && cd /tmp/review   # so that its records don't stay in the repository
mola run review
mola findings
mola finding show 1
mola finding confirm 1
mola finding dismiss 3 -reason "one person pays all of it"
```

The change adds `share.sh`, which splits a bill, and `test.sh`, which passes. The findings show what you get from real reviewers too:

| Finding | What became of it |
|---|---|
| 1, the shares don't add up | `reproduced`: a command showed it |
| 2, an error with 0 people | `reproduced`. It is in the same `GROUP` as 1, because both are about line 6 |
| 3, one person pays nothing | Still `candidate`: the command showed that it isn't so |
| 4, about line 40 | `invalid`: the file has 6 lines |

The flow in [flows/review.yaml](flows/review.yaml) runs the tests first, writes the change to a file, and has it reviewed. If a reviewer fails, times out or doesn't read to the end, the run fails and says which one. To see that, make `scripts/reviewer.sh` print something else.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml`. **From then on, each run sends your code to these companies and costs money.**

```yaml
vendors: [anthropic, openai]       # without codex, leave this line out

agents:
  correctness: {harness: claude-code, model: claude-opus-5-5, access: read, limits: {usd: 2}}
  security:    {harness: codex, access: read, timeout: 20m}
  skeptic:     {harness: claude-code, model: claude-sonnet-5-5, access: read, limits: {usd: 1}}
  prover:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["mola finding *"]
    limits: {usd: 2}
```

- `access: read` keeps a reviewer from changing files. Mola compares the workspace after each review, and doesn't count one that changed something. It needs Git for that: in a directory outside a repository, like the copy above, it notices only changes to [control files](../../docs/agent-limits.md#what-mola-compares), and `mola validate` warns about it. See [Limits on agents](../../docs/agent-limits.md).
- Reviewers from two companies are less likely to miss the same thing. **Mola's `codex` adapter has never run against the real CLI**, only against stand-ins that print what its documentation describes. Try it alone first with `mola doctor -live security`, which makes real calls. See [Vendors](../../docs/vendors.md).
- The prover needs `mola` on its `PATH`. `mola finding reproduce` runs any shell command it is given, so allowing it means that this agent can run anything as you. If you don't want that, take the step out of the flow and reproduce findings by hand.

To use the flow in your own project, copy `flows/review.yaml`, `scripts/change.sh` and the agents, and replace `./test.sh` with your tests. Then name the branch or commit to compare with:

```bash
mola run review -set base=main
```

That reviews what your checkout has and `main` doesn't, uncommitted changes included. Files that Git doesn't track yet aren't in it, so `git add` them first.

How reviews work, and what else a flow can do with findings: [docs/reviews.md](../../docs/reviews.md).
