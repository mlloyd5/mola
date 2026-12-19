package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"text/tabwriter"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

var errUseBD = errors.New("this project's tickets are in Beads (tickets.source: beads); use bd")

// fromBeadsFlag reports whether args, before any --, ask for -from-beads.
func fromBeadsFlag(args []string) bool {
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	return slices.ContainsFunc(args, func(a string) bool {
		return slices.Contains([]string{"-from-beads", "--from-beads", "-from-beads=true", "--from-beads=true"}, a)
	})
}

// operatorOnly refuses a run: export and import move the whole backlog.
func (c *ticketCmd) operatorOnly(what string) error {
	if c.by.Run != "" {
		return fmt.Errorf("a run can't %s tickets; the operator does that", what)
	}
	return nil
}

// export writes every ticket with its history, one JSON line each, sorted by
// ID. A project with no tickets.db exports nothing and creates nothing.
func (c *ticketCmd) export(ctx context.Context, args []string) error {
	fs := newFlags("ticket export")
	out := fs.String("o", "", "write to `file` instead of stdout")
	if err := noArgs(fs, args, "export [-o file]"); err != nil {
		return err
	}
	if flagSet(fs, "o") && *out == "" {
		return errors.New("usage: mola ticket export [-o file]; -o needs a file")
	}
	if err := c.operatorOnly("export"); err != nil {
		return err
	}
	s, err := c.existing()
	if err != nil {
		return err
	}
	write := func(w io.Writer) (int, error) {
		if s == nil {
			return 0, nil
		}
		return s.Export(ctx, w)
	}
	if s != nil {
		defer s.Close()
	}
	if *out == "" {
		_, err := write(c.out)
		return err
	}
	n, err := writeFileAtomic(*out, write)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "exported %d tickets to %s\n", n, displayName(*out))
	return err
}

// writeFileAtomic writes path through a temporary file beside it, so a failed
// export never leaves half a file where a good one was.
func writeFileAtomic(path string, fn func(io.Writer) (int, error)) (int, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	n, err := fn(f)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	return n, err
}

// importTickets fills a store that has no tickets, from an export or from
// Beads. Everything is checked before tickets.db is opened, so a refused
// file creates nothing.
func (c *ticketCmd) importTickets(ctx context.Context, args []string) error {
	fs := newFlags("ticket import")
	beads := fs.Bool("from-beads", false, "run bd export in the project and import its tickets")
	defType := fs.String("default-type", "", "with -from-beads, the type for tickets whose Beads type Mola lacks")
	const usage = "usage: mola ticket import <file|-> | import -from-beads [-default-type T]"
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := c.operatorOnly("import"); err != nil {
		return err
	}
	if *beads {
		if len(pos) > 0 {
			return errors.New(usage)
		}
		return c.importBeads(ctx, *defType)
	}
	if c.p.Tickets.Source == config.SourceBeads {
		return errUseBD
	}
	if len(pos) != 1 || flagSet(fs, "default-type") {
		return errors.New(usage)
	}
	var in io.Reader = c.in
	if pos[0] != "-" {
		f, err := os.Open(pos[0])
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	recs, err := ticketdb.ReadExport(c.options(), in)
	if err != nil {
		return err
	}
	if err := c.fill(ctx, recs); err != nil {
		return err
	}
	events := 0
	for _, r := range recs {
		events += len(r.Events)
	}
	fmt.Fprintf(c.out, "imported %d tickets with %d events into %s\n", len(recs), events, c.path())
	// See "Decisions" in docs/ticket-store.md.
	if _, err := os.Stat(filepath.Join(c.p.Settings.StateDir, "mola.db")); err == nil {
		fmt.Fprintln(c.errOut, "mola.db remembers which ticket revisions were handled. If this export is older than tickets.db was, a ticket edited again can reach a revision that already ran and be skipped as done until it changes once more; check mola route.")
	}
	return nil
}

// fill imports recs into the project's store, creating it if needed.
func (c *ticketCmd) fill(ctx context.Context, recs []ticketdb.Record) error {
	if len(recs) == 0 {
		return errors.New("nothing to import: there are no tickets in the input")
	}
	s, err := ticketdb.Open(c.path(), c.options())
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Import(ctx, recs)
}

// importBeads copies bd export's tickets into tickets.db. Beads is only read,
// so setting tickets.source back to beads undoes the move.
func (c *ticketCmd) importBeads(ctx context.Context, defType string) error {
	out, err := ticket.Beads{Dir: c.p.Dir}.Export(ctx)
	if err != nil {
		return err
	}
	recs, sum, err := ticketdb.FromBeads(c.options(), []byte(out), defType)
	if err != nil {
		return err
	}
	if err := c.fill(ctx, recs); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "imported %d tickets with %d events from Beads into %s\n\n", sum.Tickets, sum.Events, c.path())
	w := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, m := range sum.Mapped {
		from := m.From
		if m.What == "note" {
			from = "from " + from
		} else if m.From != m.To {
			from += " → " + m.To
		}
		fmt.Fprintf(w, "%s\t%s\t%d\n", m.What, displayName(from), m.N)
	}
	for _, k := range slices.Sorted(maps.Keys(sum.NotImported)) {
		fmt.Fprintf(w, "not imported\t%s\t%d\n", displayName(k), sum.NotImported[k])
	}
	if err := w.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.out, "\nCompare mola route -json with the copy saved before the import, then set tickets.source: native.")
	return err
}
