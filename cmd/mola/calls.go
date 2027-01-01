package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// lookupRun finds a run by ID or prefix for a command that runs may use too.
// They can't see a holdout run other than themselves, since it measures them.
func lookupRun(ctx context.Context, st *store.Store, id string) (*store.Run, error) {
	r, err := st.LookupRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if me := os.Getenv("MOLA_RUN_ID"); r.Profile.Holdout && me != "" && r.ID != me {
		return nil, fmt.Errorf("run %q not found", id)
	}
	return r, nil
}

func cmdCalls(ctx context.Context, st *store.Store, args []string, out io.Writer) error {
	fs := newFlags("calls")
	prompts := fs.Bool("prompts", false, "print the prompt of each call")
	hooks := fs.Bool("hooks", false, "print the results of the hooks around the calls")
	if err := fs.Parse(args); err != nil {
		return err
	}
	const usage = "calls [-prompts | -hooks] <run-id>"
	if err := wantArgs(fs.Args(), 1, 1, usage); err != nil {
		return err
	}
	if *prompts && *hooks {
		return fmt.Errorf("usage: mola %s", usage)
	}
	run, err := lookupRun(ctx, st, fs.Arg(0))
	if err != nil {
		return err
	}
	if *hooks {
		results, err := st.HookResults(ctx, run.ID)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(results)
	}
	calls, err := st.Invocations(ctx, run.ID)
	if err != nil {
		return err
	}
	if !*prompts {
		return json.NewEncoder(out).Encode(calls)
	}
	return printPrompts(ctx, st, run.ID, calls, out)
}

// printPrompts prints each distinct prompt once, at the first call that used
// it. Parallel branches often share one.
func printPrompts(ctx context.Context, st *store.Store, run string, calls []store.Invocation, out io.Writer) error {
	texts, err := st.Prompts(ctx, run)
	if err != nil {
		return err
	}
	first := map[string]string{}
	for _, c := range calls {
		name := displayName(fmt.Sprintf("%d. %s · %s", c.Seq, c.Step, callName(c)))
		fmt.Fprintf(out, "── %s  [sha256 %.12s]\n", name, c.PromptHash)
		text, saved := texts[c.PromptHash]
		switch {
		case first[c.PromptHash] != "":
			fmt.Fprintf(out, "same prompt as %s\n\n", first[c.PromptHash])
			continue
		case !saved:
			fmt.Fprint(out, "not saved: settings.log.prompts is off, it was purged, or an older Mola made this call\n\n")
		default:
			fmt.Fprintf(out, "%s\n\n", strings.TrimRight(displayText(st.Secrets.RedactJSON(text)), "\n"))
		}
		first[c.PromptHash] = name
	}
	return nil
}

func callName(c store.Invocation) string { return branchName(c.Branch) + c.Agent }

// branchName says which of a step's calls this is, "" for its only one.
func branchName(branch int) string {
	switch {
	case branch >= 0:
		return fmt.Sprintf("b%d ", branch)
	case branch == -2:
		return "judge "
	}
	return ""
}

// callLine sums up a call for mola show. The outcome is printed as saved, so
// one from a newer Mola still shows.
func callLine(c store.Invocation) string {
	parts := []string{callName(c), c.Outcome}
	if c.Turns > 0 {
		parts = append(parts, count(c.Turns, "turn"))
	}
	if len(c.Denials) > 0 {
		parts = append(parts, count(len(c.Denials), "tool call")+" refused")
	}
	if c.SessionID != "" {
		parts = append(parts, "session "+c.SessionID)
	}
	return strings.Join(parts, " · ") + "  [" + c.Duration(time.Now()).Round(time.Millisecond).String() + "]"
}

// work is what one step did: its agent calls and the hooks around them, and
// what reviewers found.
type work struct {
	step     string
	calls    []store.Invocation
	hooks    []store.HookResult
	reports  []store.Report
	findings []store.Finding
	accepted *accepted // of an accept step
}

// readWork returns a run's work by step sequence number.
func readWork(ctx context.Context, st *store.Store, run string) (map[int]work, error) {
	calls, err := st.Invocations(ctx, run)
	if err != nil {
		return nil, err
	}
	hooks, err := st.HookResults(ctx, run)
	if err != nil {
		return nil, err
	}
	out := map[int]work{}
	for _, c := range calls {
		w := out[c.Seq]
		w.step, w.calls = c.Step, append(w.calls, c)
		out[c.Seq] = w
	}
	for _, h := range hooks {
		w := out[h.Seq]
		w.step, w.hooks = h.Step, append(w.hooks, h)
		out[h.Seq] = w
	}
	if err := readAccepted(ctx, st, run, out); err != nil {
		return nil, err
	}
	return out, readReviews(ctx, st, run, out)
}

// show prints each call between its hooks, then the hooks that stopped a call.
// A reason is left out if the step's error already gives it.
func (w work) show(stepError string, out io.Writer) {
	line := func(what, detail string) {
		fmt.Fprintln(out, displayName(what))
		if detail != "" && !strings.Contains(stepError, detail) {
			fmt.Fprintln(out, "      "+displayName(truncate(strings.Join(strings.Fields(detail), " "), 500)))
		}
	}
	left := w.hooks
	hooks := func(on string, branch int) {
		for _, h := range left {
			if h.On == on && h.Branch == branch {
				line("hook: "+hookLine(h), h.Reason)
			}
		}
		left = slices.DeleteFunc(slices.Clone(left), func(h store.HookResult) bool { return h.On == on && h.Branch == branch })
	}
	for _, c := range w.calls {
		hooks(config.Before, c.Branch)
		line("call: "+callLine(c), c.Detail)
		hooks(config.After, c.Branch)
	}
	for _, h := range left {
		line("hook: "+hookLine(h), h.Reason)
	}
	w.showReviews(line)
	if w.accepted != nil {
		for _, l := range w.accepted.lines() {
			line(l, "")
		}
	}
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}
