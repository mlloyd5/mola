package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/store"
)

func cmdCalls(ctx context.Context, st *store.Store, args []string, out io.Writer) error {
	fs := newFlags("calls")
	prompts := fs.Bool("prompts", false, "print the prompt of each call")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: mola calls [-prompts] <run-id>")
	}
	run, err := st.LookupRun(ctx, fs.Arg(0))
	if err != nil {
		return err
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
			fmt.Fprintf(out, "%s\n\n", displayText(st.Secrets.RedactJSON(text)))
		}
		first[c.PromptHash] = name
	}
	return nil
}

// displayText makes text from an event or agent safe to print. It keeps line
// breaks, including the \r\n that issue text often has.
func displayText(s string) string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	return displayLines(strings.Split(s, "\n"))
}

func callName(c store.Invocation) string {
	switch {
	case c.Branch >= 0:
		return fmt.Sprintf("b%d %s", c.Branch, c.Agent)
	case c.Branch == -2:
		return "judge " + c.Agent
	}
	return c.Agent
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

// showCalls prints the calls of one step. The reason for a failure is left out
// if the step's error already gives it.
func showCalls(calls []store.Invocation, stepError string, out io.Writer) {
	for _, c := range calls {
		fmt.Fprintln(out, "call: "+displayName(callLine(c)))
		if c.Detail != "" && !strings.Contains(stepError, c.Detail) {
			fmt.Fprintln(out, "      "+displayName(truncate(strings.Join(strings.Fields(c.Detail), " "), 500)))
		}
	}
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}
