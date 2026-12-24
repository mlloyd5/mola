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
	var before time.Time
	if *day != "" {
		var err error
		if before, err = time.ParseInLocation(time.DateOnly, *day, time.Local); err != nil {
			return fmt.Errorf("-before %q: want a date such as 2026-12-31", *day)
		}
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

func confirmed(in io.Reader) bool {
	line, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
