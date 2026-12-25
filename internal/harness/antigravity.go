package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/workspace"
)

// Antigravity runs `agy -p --output-format json` as a reader that can't change
// anything. It follows Google's documentation and issue reports of 1.6.4.
// Nobody has run it with the real CLI yet: mola doctor -live does that.
type Antigravity struct{}

// agySettings turn off everything but reading in the workdir and attached
// repos. Headless runs otherwise start in auto mode, which approves edits and
// commands. A deny rule wins over every allow rule in the user's own settings.
const agySettings = `{"agentMode":"","toolPermission":"request-review","allowNonWorkspaceAccess":false,` +
	`"permissions":{"deny":["write_file(*)","command(*)","mcp(*)","read_url(*)","execute_url(*)"]}}`

const (
	// agyMaxPrompt is what Linux allows for one argument, with the byte that
	// ends it.
	agyMaxPrompt = 128 << 10
	// agyGrace is how much later than Mola agy gives up by itself. That only
	// matters if Mola is gone by then: it reports its own timeouts.
	agyGrace = 10 * time.Second
)

func (Antigravity) Run(ctx context.Context, req Request) (Result, error) {
	if strings.HasPrefix(req.Prompt, "-") {
		req.Prompt = "\n" + req.Prompt // or agy could take a list, or text from an event, for a flag
	}
	if err := agyCheck(ctx, req); err != nil {
		return Result{Outcome: Failed, Detail: req.quote(err.Error()), CostKnown: true}, fmt.Errorf("agy was not started: %w", err)
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: "agy", Args: agyArgs(req, req.Prompt), Dir: req.Workdir, Env: req.Env, Unset: req.Unset, Timeout: req.Timeout, Whole: true})
	out, parseErr := readAgy(r.Stdout)
	res := out.result(req)
	if err != nil {
		return res, fmt.Errorf("agy: %w", err)
	}
	stderr := strings.TrimSpace(r.Stderr)
	if parseErr != nil {
		what := fmt.Sprintf("exited %d, and its JSON output could not be read: %v", r.ExitCode, parseErr)
		res.Outcome, res.Detail = agyFailure(stderr), because(what, stderr)
	} else {
		res.Outcome, res.Detail = out.outcome(r.ExitCode, stderr, len(req.Schema) > 0)
	}
	res.Detail = req.quote(res.Detail)
	if res.Outcome == OK {
		return res, nil
	}
	return res, agyError(res)
}

// Argv is the command that Run starts, with a name in place of the prompt.
func (Antigravity) Argv(req Request) []string {
	return append([]string{"agy"}, agyArgs(req, "PROMPT")...)
}

func agyArgs(req Request, prompt string) []string {
	args := []string{"-p", prompt, "--output-format", "json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if len(req.Schema) > 0 {
		args = append(args, "--json-schema", string(req.Schema))
	}
	if req.Timeout > 0 {
		args = append(args, "--print-timeout", (req.Timeout + agyGrace).String())
	}
	args = append(args, Antigravity{}.Flags(req.Policy)...)
	args = append(args, addDirs(req.Dirs)...) // none is writable, because of the settings
	return append(args, req.Args...)
}

// agyCheck refuses a call that couldn't start, or that would run code from the
// repository.
func agyCheck(ctx context.Context, req Request) error {
	if len(req.Prompt) >= agyMaxPrompt {
		return fmt.Errorf("the prompt has %d KB and must stay under %d KB, because agy only takes it as an argument; pass large inputs as files",
			(len(req.Prompt)+1023)>>10, agyMaxPrompt>>10)
	}
	if strings.ContainsRune(req.Prompt, 0) {
		return errors.New("the prompt contains a NUL byte, which an argument can't have; pass binary input as a file")
	}
	return Antigravity{}.CheckDirs(ctx, req)
}

// agyConfig can name any other folder of the repository to load like .agents,
// and set environment variables. The rest of .gemini is for Gemini CLI.
var agyConfig = filepath.Join(".gemini", "config.json")

// agyLoads are the folders that hold hooks and MCP servers, and agyConfig.
// agy -p runs those without asking whether the repository is trusted, and such
// a hook can approve writes.
var agyLoads = []string{".agents", ".agent", "_agents", "_agent", agyConfig}

// CheckDirs refuses an isolated agent whose workdir or attached repos have
// something that agy would run code from: agy has no flag to ignore it.
func (Antigravity) CheckDirs(ctx context.Context, req Request) error {
	if !req.Policy.Isolate {
		return nil
	}
	for _, dir := range append([]string{req.Workdir}, req.Dirs...) {
		found, err := agyLoaded(ctx, dir)
		if err != nil {
			return fmt.Errorf("Mola can't tell whether %s has hooks that agy would run: %w", dir, err)
		}
		if found != "" {
			what := "runs the hooks and MCP servers in " + found + " without asking"
			if strings.HasSuffix(found, agyConfig) {
				what = "follows " + found + " without asking, which can set environment variables and name a folder with hooks and MCP servers"
			}
			return fmt.Errorf("agy %s. Read what is in there, then remove it, or set isolate: false on the agent to accept it", what)
		}
	}
	return nil
}

// agyLoaded looks for agyLoads from dir up to the top of its Git checkout,
// both along the path as written and along the real one, since agy may see
// either. Outside Git it stops before the home directory, where they are the
// user's own.
func agyLoaded(ctx context.Context, dir string) (string, error) {
	written, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(written)
	if err != nil {
		return "", err
	}
	root, err := workspace.Root(ctx, real)
	if err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	for _, start := range []string{written, real} {
		for d := start; ; d = filepath.Dir(d) {
			if d != start && d != root && sameDir(d, home) {
				break
			}
			for _, name := range agyLoads {
				// The disk decides whether .AGENTS is the same name. A link counts
				// too, wherever it leads.
				path := filepath.Join(d, name)
				if _, err := os.Lstat(path); err == nil {
					return path, nil
				} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) { // .gemini can be a file
					return "", err
				}
			}
			if d == filepath.Dir(d) || (root != "" && sameDir(d, root)) {
				break
			}
		}
	}
	return "", nil
}

func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// agyResult is the object that agy prints at the end. What it says about
// refused tools and an early end is kept as it is, so a change of its form
// can't make Mola overlook it. num_turns isn't read: it counts the prompts, so
// it would show a long review as one turn.
type agyResult struct {
	Status         string
	Response       string
	Error          string
	FinishedReason json.RawMessage  `json:"finished_reason"`
	Denied         json.RawMessage  `json:"denied_actions"`
	Structured     json.RawMessage  `json:"structured_output"`
	ConversationID optional[string] `json:"conversation_id"`
	Usage          optional[agyUsage]
}

type agyUsage struct {
	Input     int64 `json:"input_tokens"`  // includes those read from the cache
	Output    int64 `json:"output_tokens"` // includes thinking
	CacheRead int64 `json:"cache_read_tokens"`
	Total     int64 `json:"total_tokens"`
}

func readAgy(stdout string) (agyResult, error) {
	var out agyResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		return out, err
	}
	if out.Status == "" {
		return out, errors.New("it has no status")
	}
	return out, nil
}

// said returns a field that agy leaves out unless there is something to say.
func said(field json.RawMessage) string {
	switch text := strings.Trim(string(field), `" `); text {
	case "null", "[]", "{}":
		return ""
	default:
		return text
	}
}

// result fills in everything but how the call ended.
func (a agyResult) result(req Request) Result {
	u := a.Usage.v
	res := Result{Text: a.Response, SessionID: a.ConversationID.v,
		InputTokens: max(u.Input-u.CacheRead, 0), OutputTokens: u.Output, CacheReadTokens: u.CacheRead}
	if said(a.Structured) != "" {
		res.Structured = a.Structured
	}
	if req.Price != nil && u != (agyUsage{}) {
		res.CostUSD, res.CostEstimated = req.Price.cost(codexUsage{Input: u.Input, CacheRead: u.CacheRead, Output: u.Output}), true
		// Some versions left out the input tokens.
		res.CostKnown = a.Status == "SUCCESS" && said(a.FinishedReason) == "" && u.Input+u.Output == u.Total
	}
	var denied optional[[]struct {
		Action string
		Name   string `json:"display_name"`
	}]
	if json.Unmarshal(a.Denied, &denied) == nil {
		for _, d := range denied.v {
			res.Denials = append(res.Denials, denial(req, d.Action, d.Name))
		}
	}
	return res
}

// outcome trusts neither exit code 0 nor SUCCESS: agy also ends that way with
// an empty answer after it refused a tool (issue 794 of antigravity-cli).
func (a agyResult) outcome(exit int, stderr string, wantJSON bool) (Outcome, string) {
	why := because(a.Error, stderr)
	if a.Error == "" {
		why = stderr
	}
	reason := said(a.FinishedReason)
	switch {
	case said(a.Denied) != "":
		return Denied, "denied_actions: " + said(a.Denied)
	case exit != 0 || a.Status != "SUCCESS" || a.Error != "" || reason != "":
		how := fmt.Sprintf("status %s, exit %d", a.Status, exit)
		if reason != "" {
			how += ", finished_reason " + reason
		}
		kind := agyFailure(why)
		if kind == Failed && (exit == 3 || reason != "" || agyUnfinished[a.Status]) {
			kind = Incomplete
		}
		return kind, because(how, why)
	case strings.TrimSpace(a.Response) == "":
		return Incomplete, because("the response is empty", why)
	case wantJSON && said(a.Structured) == "":
		return Incomplete, because("there is no structured_output for the requested schema", why)
	}
	return OK, ""
}

var agyUnfinished = map[string]bool{"CANCELED": true, "INTERRUPTED": true, "WAITING": true, "RUNNING": true}

var (
	// A 429 alone can be a line or an offset.
	agyLimited  = regexp.MustCompile(`\bRESOURCE_EXHAUSTED\b|(?i)\b(http(/[\d.]+)?|status|code|error)["' :=([]*429\b|\b429 too many requests`)
	agySignedIn = regexp.MustCompile(`(?i)\bUNAUTHENTICATED\b|authentication required`)
)

// agyFailure reads the reason from what a failed run printed. The form of its
// AGY_ERROR line isn't documented, only that it has a canonical status.
func agyFailure(text string) Outcome {
	switch {
	case agySignedIn.MatchString(text):
		return Auth
	case agyLimited.MatchString(text):
		return RateLimited
	}
	return Failed
}

func agyError(r Result) error {
	what := "agy reported an error"
	switch r.Outcome {
	case Denied:
		what = "agy refused a tool, so its answer doesn't count; tell the agent to only read files in the workdir and attached repos, and to run no commands"
	case RateLimited:
		what = "agy reached a usage limit; wait before running it again"
	case Auth:
		what = "agy could not sign in; run agy login"
	case Incomplete:
		what = "agy gave no complete answer"
	}
	return fmt.Errorf("%s: %s", what, r.Detail)
}

func (Antigravity) Supports(field, value string) error {
	switch field {
	case "access":
		if value != AccessRead {
			return errors.New("Mola runs Antigravity only as a reviewer; use access: read")
		}
	case "commands":
		return errors.New("Mola lets Antigravity run no commands")
	case "limits.turns", "limits.usd":
		return errors.New("Antigravity has no such limit; use timeout")
	case "effort":
		return errors.New("the effort is part of the model's name, as in gemini-4-neon-high")
	}
	return nil
}

// Flags are the same for every policy, so a call can't end up with more access
// because nobody asked for less.
func (Antigravity) Flags(Policy) []string {
	return []string{"--settings", agySettings, "--sandbox", "--disable-slash-commands", "--no-server"}
}

var agyModel = regexp.MustCompile(`^gemini-[a-z0-9.-]+-(low|medium|high|xhigh|max)$`)

// CheckModel wants a full name. agy also offers other vendors' models, and its
// default depends on the plan, so a review might not come from Google at all.
func (Antigravity) CheckModel(model string) error {
	if !agyModel.MatchString(model) {
		return fmt.Errorf("model must be the full name of a Gemini model with its effort, such as gemini-4-neon-high, not %q; agy models lists them", model)
	}
	return nil
}

// Conflict allows one flag by name instead of refusing a list: most of agy's
// flags can widen access, and it gets new ones almost daily.
func (Antigravity) Conflict(p Policy, args []string, _ map[string]string) error {
	if p.Access != AccessRead {
		return errors.New("harness antigravity needs access: read; Mola runs it only as a reviewer")
	}
	for i := 0; i < len(args); i++ {
		flag, value, joined := strings.Cut(args[i], "=")
		if flag != "--log-file" {
			return fmt.Errorf("%s in args could change what access allows, so Antigravity agents may only have --log-file; use model, timeout and repos for the rest", flag)
		}
		if !joined {
			if i++; i < len(args) {
				value = args[i]
			}
		}
		if value == "" || strings.HasPrefix(value, "-") {
			return errors.New("--log-file in args needs a path")
		}
	}
	return nil
}

func (Antigravity) Gaps(p Policy, _ []string) []string {
	out := []string{"other users of this machine can see the prompt in the process list, because agy only takes it as an argument",
		"your own agy settings load, with their hooks and MCP servers, which run outside its sandbox",
		"agy takes instructions from AGENTS.md and GEMINI.md as they are on disk, so also from an uncommitted edit by an earlier agent"}
	if !p.Isolate {
		out = append(out, "agy runs the repository's own hooks and MCP servers (from .agents and similar folders, or one that .gemini/config.json names) without asking, and such a hook can approve writes")
	}
	return out
}
