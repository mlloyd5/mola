package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/printable"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
)

func cmdStatus(ctx context.Context, p *config.Project, st *store.Store, temp bool, args []string) error {
	fs := newFlags("status")
	watch := fs.Bool("watch", false, "refresh every second until interrupted")
	asJSON := fs.Bool("json", false, "print a JSON array per snapshot")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := wantArgs(fs.Args(), 0, 0, "status [-watch] [-json]"); err != nil {
		return err
	}
	info, err := os.Stdout.Stat()
	clear := *watch && !*asJSON && err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("TERM") != "dumb"
	for {
		if temp && !noDatabase(p) { // the project's first run has begun
			db, _, err := openState(p, false)
			if err != nil {
				return err
			}
			defer db.Close()
			st, temp = db, false
		}
		rows, err := st.Active(ctx)
		polls := map[string]store.PollError{}
		var behind []store.Acceptance
		if err == nil && !*asJSON {
			polls, err = st.PollErrors(ctx)
			if err == nil {
				behind, err = st.PendingAcceptances(ctx)
			}
			if err == nil {
				behind, err = server.Behind(ctx, p.Dir, behind)
			}
		}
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
			err = printActivity(os.Stdout, rows, polls, time.Now())
			for _, a := range behind {
				if err == nil {
					_, err = fmt.Println(displayName(fmt.Sprintf("run %s: %s", a.RunID, waits(a))))
				}
			}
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

func printActivity(out io.Writer, rows []store.Activity, polls map[string]store.PollError, now time.Time) error {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintf(w, "Mola  %s  ·  %s\n", now.Format(time.TimeOnly), count(len(rows), "unfinished run"))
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
	if err := w.Flush(); err != nil {
		return err
	}
	for _, flow := range slices.Sorted(maps.Keys(polls)) {
		if _, err := fmt.Fprintln(out, displayName(cantRun(flow, polls[flow]))); err != nil {
			return err
		}
	}
	return nil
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

// unsafeRune reports runes the operator must see as a '?'.
func unsafeRune(r rune) bool { return printable.Unsafe(r) }
