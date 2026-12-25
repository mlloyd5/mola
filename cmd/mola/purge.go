package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/store"
)

func cmdPurge(ctx context.Context, st *store.Store, args []string, in io.Reader, out io.Writer) error {
	fs := newFlags("purge")
	prompts := fs.Bool("prompts", false, "delete the saved text of prompts; their hashes stay")
	day := fs.String("before", "", "only prompts last used before this date (YYYY-MM-DD, local time)")
	yes := fs.Bool("yes", false, "don't ask first")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*prompts || fs.NArg() != 0 {
		return fmt.Errorf("usage: mola purge -prompts [-before YYYY-MM-DD] [-yes]")
	}
	before, err := parseDay("-before", *day)
	if err != nil {
		return err
	}
	n, size, err := st.CountPrompts(ctx, before)
	if err != nil {
		return err
	}
	if n > 0 && !*yes {
		fmt.Fprintf(out, "Delete the text of %s (%d KB)? This can't be undone. [y/N] ", count(n, "saved prompt"), (size+1023)/1024)
		if !confirmed(in) {
			return fmt.Errorf("nothing deleted; answer y, or pass -yes in a script")
		}
	}
	// With nothing to count, a purge still clears copies that an earlier one
	// had to leave in the log.
	deleted, err := st.PurgePrompts(ctx, before)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "deleted the text of %s\n", count(int(deleted), "prompt"))
	return nil
}

// parseDay is the start of a day in local time, or zero for "".
func parseDay(flag, day string) (time.Time, error) {
	if day == "" {
		return time.Time{}, nil
	}
	t, err := time.ParseInLocation(time.DateOnly, day, time.Local)
	if err != nil {
		return t, fmt.Errorf("%s %q: want a date such as 2026-12-31", flag, day)
	}
	return t, nil
}

func confirmed(in io.Reader) bool {
	line, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
