# Does the message board help?

This compares three ways to share out work between three equal, cheap workers:

| Version | Who does what | Messages |
|---|---|---|
| `split` | each worker has three pieces from the start | no |
| `claims` | each claims the next free piece with `mola board claim` | no |
| `board` | the same | yes: `mola board post` and `read` |

If `split` does as well as `board`, there is no need for a board. `claims` shows how much of a difference comes from sharing out the work and how much from talking.

## The tasks

The workers rebuild a program of nine commands. They have the binary, but no description of its special cases, so they have to try it. Each command is one piece, a Python program.

- **`ledger`**: the commands share up to 14 special cases, such as a line that turns the sign of the next records. What one worker finds helps the others.
- **`tools`**: each command has special cases of its own. A board has little to offer.

A piece is run on 24 hidden inputs, and the score is the share of all 216 that come out exactly right. No model judges anything.

## Run it

**This calls real models and costs money.** Each call may use about $0.03, and three calls make a run. That is a little less than the work needs, so a version that wastes less gets more done. `-max-usd` is required: no run starts that could end above it, counting $0.05 for each call. A call can end slightly above its own limit. Sign in with `claude auth login` first. An API key in the environment isn't passed on.

```bash
cd evals/board
go run . -dir /path/for/results -repeats 2 -max-usd 6
go run . -dir /path/for/results -report
```

Run the first command again to go on after a stop. `-dir` has `results.jsonl`, with one line for each run, and the project of each run, where `mola show`, `mola calls` and `mola board read` work.

A run in which the CLI itself failed is marked `invalid` and stops everything, because the next one would probably fail as well. A worker that reached its limit is an ordinary result: what it saved counts.

`go test ./evals/board/...` runs each version with a stand-in for the CLI, and checks that every special case can be found and is tested.
