package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/mlloyd5/mola/internal/store"
)

func cmdStatus(ctx context.Context, st *store.Store, args []string) error {
	fs := newFlags("status")
	watch := fs.Bool("watch", false, "refresh every second until interrupted")
	asJSON := fs.Bool("json", false, "print a JSON array per snapshot")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: mola status [-watch] [-json]")
	}
	info, err := os.Stdout.Stat()
	clear := *watch && !*asJSON && err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("TERM") != "dumb"
	for {
		rows, err := st.Active(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if clear {
			fmt.Print("\033[H\033[2J")
		}
		if *asJSON {
			err = json.NewEncoder(os.Stdout).Encode(rows)
		} else {
			err = printActivity(os.Stdout, rows, time.Now())
		}
		if err != nil || !*watch {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func printActivity(out io.Writer, rows []store.Activity, now time.Time) error {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintf(w, "Mola  %s  ·  %d unfinished runs\n", now.Format(time.TimeOnly), len(rows))
	if len(rows) > 0 {
		fmt.Fprintln(w, "FLOW\tSTATE\tRUN\tSTEP\tKIND\tVISIT\tSTEP TIME\tDONE\tCOST\tELAPSED")
	}
	for _, a := range rows {
		step, elapsed := "-", "-"
		if a.Seq != 0 {
			step = fmt.Sprintf("%d:%s", a.Seq, displayName(a.Step))
			elapsed = now.Sub(a.StepStartedAt).Truncate(time.Second).String()
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%d\t$%.4f\t%s\n", displayName(a.Flow), a.State, a.RunID, step, a.Kind, a.Visit, elapsed, a.Completed, a.CostUSD, now.Sub(a.StartedAt).Truncate(time.Second))
	}
	return w.Flush()
}

// Flow filenames and YAML step IDs need not be safe terminal text.
func displayName(s string) string {
	return strings.Map(func(r rune) rune {
		if unsafeRune(r) {
			return '?'
		}
		return r
	}, s)
}

// unsafeRune reports runes that change how a terminal shows what follows
// (control characters, line and paragraph separators, bidi controls) and ones
// it shows as nothing, such as tag characters and zero-width spaces. An agent
// reads those, so the operator must see that they are there.
func unsafeRune(r rune) bool {
	switch {
	case r == '\u200c' || r == '\u200d':
		return false // joiners, needed by some scripts and by emoji
	case r < 32 || r >= 127 && r < 160 || r == '\u2028' || r == '\u2029':
		return true
	case r >= 0xe0100 && r <= 0xe01ef:
		return true // variation selectors no plain text needs
	}
	return unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point) &&
		!unicode.Is(unicode.Prepended_Concatenation_Mark, r) // format characters with a shape
}
