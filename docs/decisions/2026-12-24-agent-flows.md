# Decisions: agent flows, limits, plans and memory

2026-12-24. Two members, Fable 5.2 (high effort) and Opus 5.6, answered the
same twelve questions without seeing each other's answers. Where they
disagreed, this records which view won and why. Sources read first: the
AI-native SDLC playbook, four Claude engineering posts, two Hatchery posts on
agent memory, the Codex, Antigravity and Claude Code docs, and a review of
the five open pull requests.

| # | Question | Decision | Agreement |
|---|---|---|---|
| 1 | How does a flow wait for a person? | The run ends and its ticket waits in `review`. An operator decision, **advance**, moves the ticket to its next stage label and releases it in one guarded write, so routes send it to the next flow. The engine gets no pause or resume. | Opus wanted run state saved at an approval step. Fable's version won, with medium confidence: it uses the guarded write and routes that exist, while saving run state means reworking the fenced code around leases and finalization. Cost: one task can span several runs. |
| 2 | What is logged for memory? | Redacted rendered prompts are saved **by default**, once per hash, with an opt-out and a purge command. Session IDs and a typed outcome are saved for every call. Transcripts stay with the vendor CLI. | Both. This reverses an earlier choice to save only prompt hashes. The event and outputs a prompt is built from are already saved with the same redaction. |
| 3 | How do agents reach memory? | One command, `mola memory describe\|search\|query`. An agent without a shell gets a brief written by an earlier step. No MCP server yet. | Both |
| 4 | What does `access` guarantee? | It is a promise about the workspace that Mola **checks after every call**; the CLI's own flags are the first layer. `validate` refuses a level or limit the CLI can't express, and any `args` that contradict it. It is not a machine or network boundary, and the docs say so. | Opus had flags and refusal only. Fable's check was added because every vendor's flags have gaps. |
| 5 | Is a repository's own agent config ignored? | Yes for `access: none` and `read`, no for `edit` and `full`, and either can be set explicitly. Changes to control files are always detected. Agents with `access` set don't inherit other vendors' credentials. | Both, extended by Fable, who also wanted an environment allowlist and isolation for any workdir in an attached outside repository. Neither is in this round: an allowlist would break tools, and the second is still to do. |
| 6 | Does `Space` mark or peek? | Mark. The preview follows the selection on wide terminals and needs no key. | Both |
| 7 | Which copy of a plan counts after approval? | Tickets. The epic records the file's hash. Editing the file changes nothing until `mola plan apply` shows the difference and you confirm it. Started tickets are never rewritten. Applying a plan creates **unapproved** tickets. | Both |
| 8 | Can a reviewer's finding act on its own? | No. Findings are records for a person. Only checks named in the project's config can send work back automatically. A run may mark a finding `reproduced`, with the command and its output kept, but only a person can confirm or dismiss it. A flow may opt in to a fix round for reproduced findings. | Both |
| 9 | When does another vendor review? | When the owner's flows and routes say so, at completion, never at the author agent's choice. A vendor must be listed in the project's `vendors`. Only Anthropic is allowed by default. | Both |
| 10 | How do hooks fail? | `before`: any failure stops the call. `after`: 0 passes, 1 refuses with a reason and may be retried, anything else (including a timeout or a missing script) is a broken hook and stops the run. Project hooks can't be skipped unless marked `optional`. In a parallel step they run per branch, before scoring. | Both |
| 11 | What is in this round? | The five open pull requests in the order 2, 5, 6, 4, 3, then: outcomes and log; agent limits; hooks; plans and kickoff; dashboard; Codex; review records; memory; Antigravity. | Fable would cut Antigravity and free-form memory queries first. They stay because the owner asked for both. Antigravity ships marked unqualified. |
| 12 | What is left to the owner? | See below. | Both |

## Left to the owner

Each has a safe default, so nothing waits on the answer.

1. **Which other vendors may receive code and prompts from which projects.** Default: none.
2. **What "safe" should resist.** Default: accidents by a well-meaning agent, plus detection of tampering. An agent steered by hostile text could still get around Mola, because the state directory and config sit in a tree it can write. Resisting that means moving state out of the project and adding an OS sandbox.
3. **How much unattended flows may spend per day.** Default: no daily cap. The per-run cap counts unpriced calls as $0, and `validate` warns about it; the per-objective cap stops on them.

## Smaller decisions made while merging

- A run whose event names a ticket may claim only that ticket. A run without one may claim any **approved** ticket.
- Council verdicts are keyed by a hash of what the council judged, not by the ticket's event ID, which changes on every approval.
- An approval covers the flow the operator saw. If the route changes, the ticket needs approval again.

## Not building

Per-step model reviewers, a vector store or automatic wiki, other vendors rewriting Claude's code, approval by model agreement, ACP as the base transport, a Gemini CLI adapter (Antigravity replaced it for individual accounts), automatic push or merge (reversed a week later, see
[Let the owner's settings decide](2026-12-31-autonomy.md)), and an unattended
chaos loop.

## Second round

Fable then reviewed the build spec against the code and found 31 defects. All
were accepted but one: the Plans screen does offer apply, through the
dashboard's existing scrollable question. The ones that changed the design:

- The workspace check compares `HEAD` and refs as well as `git status`, since an agent can commit a change to a protected file.
- Hook scripts run from the project directory's copy, not the agent's, and are compared with the hashes recorded when the config was loaded.
- Stop is a flag the run's heartbeat reads. Signalling the worker would stop every flow under `serve`.
- Advance is a `release` event with extra data. A new event kind would need a `tickets.db` schema change.
- `mola memory query` uses SQLite's authorizer. Offering only views doesn't stop a query from reading the tables.
- Antigravity runs a repository's hooks without a trust check, so the adapter refuses to start where such a folder exists.

## New worktrees after an agent with limits

In a run, once an agent with limits has started, Mola makes worktrees with Git
hooks off and runs only filters that it knew before that agent. If a file needs
a filter that is off, the worktree isn't made and the message says what helps.

Mola makes the worktree without files first and reads the config there, since
includes and a worktree's own config can make it differ from the project's. It
turns off what it doesn't know and sets nothing else. If it put an old value in
place of a new one, Git LFS could leave pointers where the files should be, and
nobody would notice. For the same reason a setting counts as changed if it
isn't what it was in that checkout, also if Mola knows the new value from
somewhere else.

With hooks off, Git LFS can't add its own while Mola makes the worktree. It does
so in the agent's call, so Mola knows their text and accepts exactly that. It
doesn't ask the installed Git LFS, which would mean running a program to decide
what to trust.

Creating a worktree runs Git outside the agent's limits, and Git can take a
hook from many places: the Git directory, a commit, an include that only
worktrees use, a file that Husky starts. With hooks off there is no list of
places to keep complete. What a project needs in a new worktree goes in Mola's
own `before` hooks.

Before this, Mola recorded config and hooks before the first such agent and
refused to make a worktree if anything differed, but each review found another
place to plant a hook, and the refusals stopped ordinary flows, such as one
that installs dependencies after planning.
