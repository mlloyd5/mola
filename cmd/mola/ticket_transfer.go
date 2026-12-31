package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// operatorOnly refuses a run: export and import move the whole backlog.
func (c *ticketCmd) operatorOnly(what string) error {
	if c.by.Run != "" {
		return fmt.Errorf("a run can't %s tickets; the operator does that", what)
	}
	return nil
}

// export writes every ticket with its history, one JSON line each, sorted by
// ID. A project with no tickets.db exports nothing and creates nothing, and
// -o never writes into the state directory.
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
	if *out != "" {
		if err := c.outsideState(*out); err != nil {
			return err
		}
	}
	s, err := c.existing()
	if err != nil {
		return err
	}
	if s == nil {
		if *out != "" {
			_, err = fmt.Fprintf(c.out, "there is no tickets.db, so there is nothing to export; %s was not written\n", displayName(*out))
		}
		return err
	}
	defer s.Close()
	if *out == "" {
		_, err := s.Export(ctx, c.out)
		return err
	}
	n, err := writeFileAtomic(*out, func(w io.Writer) (int, error) { return s.Export(ctx, w) })
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "exported %s to %s\n", countTickets(n), displayName(*out))
	return err
}

// outsideState refuses an export file that is the store, or anything in the
// state directory, where it could replace tickets.db or mola.db. Directories
// are compared by identity, not by name, so a symbolic link or another
// spelling on a case-insensitive filesystem is caught too.
func (c *ticketCmd) outsideState(path string) error {
	refused := fmt.Errorf("won't write the export to %s: it is in the state directory (%s); write it elsewhere", displayName(path), displayName(c.p.Settings.StateDir))
	if fi, err := os.Stat(path); err == nil {
		if db, err := os.Stat(c.path()); err == nil && os.SameFile(fi, db) {
			return refused
		}
	}
	state, err := os.Stat(c.p.Settings.StateDir)
	if errors.Is(err, fs.ErrNotExist) {
		// Then there is no store to replace, and nowhere in it to write.
		return nil
	} else if err != nil {
		return err
	}
	dir, err := realPath(filepath.Dir(path))
	if err != nil {
		return err
	}
	for ; ; dir = filepath.Dir(dir) {
		if fi, err := os.Stat(dir); err == nil && os.SameFile(fi, state) {
			return refused
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

// realPath is path made absolute with symbolic links resolved, as far as it
// exists.
func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for p := abs; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest), nil
		}
		if filepath.Dir(p) == p {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// writeFileAtomic writes path through a temporary file beside it, so a failed
// export never leaves half a file where a good one was. A file that is
// replaced keeps its mode; a new one gets 0666 less the umask. A symbolic
// link at path is replaced, not followed.
func writeFileAtomic(path string, fn func(io.Writer) (int, error)) (int, error) {
	f, err := createTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	n, err := fn(f)
	if fi, serr := os.Stat(path); err == nil && serr == nil && fi.Mode().IsRegular() {
		err = f.Chmod(fi.Mode().Perm())
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	return n, err
}

// createTemp is os.CreateTemp with mode 0666 less the umask, like any new
// file, rather than 0600.
func createTemp(dir, prefix string) (*os.File, error) {
	for {
		name := filepath.Join(dir, prefix+strconv.FormatUint(rand.Uint64(), 36))
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
		if !errors.Is(err, fs.ErrExist) {
			return f, err
		}
	}
}

// importTickets fills a store that has no tickets, from an export or from
// Beads. Everything is checked before tickets.db is opened, so a refused
// file creates nothing.
func (c *ticketCmd) importTickets(ctx context.Context, args []string) error {
	fs := newFlags("ticket import")
	beads := fs.Bool("from-beads", false, "import bd export output: from the file named, or by running bd export in the project")
	defType := fs.String("default-type", "", "with -from-beads, the type for tickets whose Beads type Mola lacks")
	const usage = "usage: mola ticket import <file|-> | import -from-beads [-default-type T] [file|-]"
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := c.operatorOnly("import"); err != nil {
		return err
	}
	if *beads {
		if len(pos) > 1 {
			return errors.New(usage)
		}
		return c.importBeads(ctx, *defType, pos)
	}
	if len(pos) != 1 || flagSet(fs, "default-type") {
		return errors.New(usage)
	}
	in, err := c.input(pos[0])
	if err != nil {
		return err
	}
	defer in.Close()
	recs, err := ticketdb.ReadExport(c.options(), in)
	if err != nil {
		return err
	}
	ready, err := c.fill(ctx, recs)
	if err != nil {
		return err
	}
	events := 0
	for _, r := range recs {
		events += len(r.Events)
	}
	fmt.Fprintf(c.out, "imported %s with %s into %s\n", countTickets(len(recs)), count(events, "event"), c.path())
	c.printReady(ctx, ready)
	c.printAssigned(ticketdb.Assigned(recs))
	// See "Decisions" in docs/ticket-store.md.
	if _, err := os.Stat(c.molaDB()); err == nil {
		fmt.Fprintln(c.errOut, revisionsWarning)
	}
	return nil
}

// revisionsWarning is printed when imported tickets may reuse revisions that
// mola.db saw handled. See "Decisions" in docs/ticket-store.md.
const revisionsWarning = "mola.db remembers which ticket revisions were handled. If an earlier tickets.db got further than these tickets, a ticket can be at, or reach when edited again, a revision that already ran, and is skipped as done until it changes once more; check mola route."

func (c *ticketCmd) molaDB() string { return filepath.Join(c.p.Settings.StateDir, "mola.db") }

// input opens the file to import, or stdin for "-".
func (c *ticketCmd) input(name string) (io.ReadCloser, error) {
	if name == "-" {
		return io.NopCloser(c.in), nil
	}
	return os.Open(name)
}

// handledNatively reports whether mola.db has a delivery <id>@<revision> for
// any of recs: a native store had these tickets before, so a redone import
// can reuse revisions that ran. Deliveries made through the Beads adapter end
// in a 16-hex-digit hash of the ticket, which no native revision is that
// long, so they are skipped and stay in mola.db as history. Deliveries from
// a script trigger that used bd's own revision can match, and then the
// warning is right: those revisions ran.
func (c *ticketCmd) handledNatively(ctx context.Context, recs []ticketdb.Record) (bool, error) {
	if _, err := os.Stat(c.molaDB()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	st, err := store.Open(c.molaDB())
	if err != nil {
		return false, err
	}
	defer st.Close()
	ids, err := st.EventIDs(ctx)
	if err != nil {
		return false, err
	}
	imported := map[string]bool{}
	for _, r := range recs {
		imported[r.ID] = true
	}
	for _, eid := range ids {
		i := strings.LastIndexByte(eid, '@')
		if i < 0 || !imported[eid[:i]] || len(eid)-i-1 >= 16 {
			continue
		}
		if n, err := strconv.ParseInt(eid[i+1:], 10, 64); err == nil && n > 0 {
			return true, nil
		}
	}
	return false, nil
}

// fill imports recs into the project's store, creating it if needed, and
// returns how many of them are approved and ready.
func (c *ticketCmd) fill(ctx context.Context, recs []ticketdb.Record) (int, error) {
	if len(recs) == 0 {
		return 0, errors.New("nothing to import: there are no tickets in the input")
	}
	s, err := ticketdb.Open(c.path(), c.options())
	if err != nil {
		return 0, err
	}
	defer s.Close()
	if err := s.Import(ctx, recs); errors.Is(err, ticketdb.ErrNotEmpty) {
		return 0, fmt.Errorf("%w. To import again, stop serve and delete %s (and any -wal and -shm file beside it) first", err, displayName(c.path()))
	} else if err != nil {
		// An import stopped part way (Ctrl-C, a full disk) leaves its empty
		// store: another process may have written to it by now, and an empty
		// one neither counts as moved (CheckMoved) nor stops another import.
		return 0, err
	}
	ready, err := s.Ready(ctx)
	if err != nil {
		return 0, err
	}
	approve := c.options().ApproveLabel
	n := 0
	for _, t := range ready {
		if slices.Contains(t.Labels, approve) {
			n++
		}
	}
	return n, nil
}

// printReady says how many imported tickets serve may start on: labels,
// assignees and actors are imported as written, approval included. The owner's
// settings can approve more of them.
func (c *ticketCmd) printReady(ctx context.Context, n int) {
	fmt.Fprintf(c.out, "approved and ready: %d (mola route shows which of them serve starts on)\n", n)
	ids, err := readApprovable(ctx, c.p)
	if err != nil { // the import is done all the same
		fmt.Fprintln(c.errOut, "warning: can't tell which tickets your settings approve:", err)
	}
	if len(ids) > 0 {
		fmt.Fprintf(c.out, "your settings approve %d more by themselves, and mola serve starts them\n", len(ids))
	}
}

// printAssigned names the imported open or deferred tickets that have an
// assignee. Release leaves a deferred ticket deferred, so it names reopen,
// which clears the assignee too.
func (c *ticketCmd) printAssigned(ids []string) {
	if len(ids) > 0 {
		fmt.Fprintf(c.out, "\nThese open or deferred tickets have an assignee, so they wait; mola ticket release <id> clears it from an open one, mola ticket reopen <id> from a deferred one: %s\n", displayName(strings.Join(ids, " ")))
	}
}

// importBeads copies a bd export's tickets into tickets.db: from the file
// named in from, or stdin for "-", or else by running bd export in the
// project. Beads is only read.
func (c *ticketCmd) importBeads(ctx context.Context, defType string, from []string) error {
	var data []byte
	var err error
	if len(from) == 1 {
		var in io.ReadCloser
		if in, err = c.input(from[0]); err != nil {
			return err
		}
		data, err = io.ReadAll(in)
		in.Close()
	} else {
		data, err = bdExport(ctx, c.p.Dir)
	}
	if err != nil {
		return err
	}
	recs, sum, err := ticketdb.FromBeads(ctx, c.options(), data, defType)
	if err != nil {
		return err
	}
	ready, err := c.fill(ctx, recs)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "imported %s with %s from Beads into %s\n", countTickets(sum.Tickets), count(sum.Events, "event"), c.path())
	c.printReady(ctx, ready)
	fmt.Fprintln(c.out)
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
	for _, k := range slices.SortedFunc(maps.Keys(sum.LinksDropped), func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[1], b[1]), cmp.Compare(a[0], b[0]))
	}) {
		fmt.Fprintf(w, "link not imported\t%s %s\t%d\n", displayName(k[0]), displayName(k[1]), sum.LinksDropped[k])
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(sum.LinksDropped) > 0 {
		fmt.Fprintln(c.out, "\nbd export leaves out the targets of the links not imported, so a ticket that waited for one no longer does.")
	}
	c.printAssigned(sum.Assigned)
	if _, err = fmt.Fprintln(c.out, "\nCheck mola route before starting serve."); err != nil {
		return err
	}
	// The tickets are in; a mola.db that can't be read gets the warning.
	if again, err := c.handledNatively(ctx, recs); err != nil || again {
		fmt.Fprintln(c.errOut, revisionsWarning)
	}
	return nil
}

// bdExport runs bd export in dir, which is how a project moves from Beads
// when bd is installed. bd finds the .beads/ in dir or in a parent, as it
// always does. Like any program Mola runs, it gets the environment that
// turns off Beads' metrics and tracing (internal/proc).
func bdExport(ctx context.Context, dir string) ([]byte, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: "bd", Args: []string{"export"}, Dir: dir, Timeout: 2 * time.Minute})
	if errors.Is(err, exec.ErrNotFound) {
		return nil, fmt.Errorf("bd export: %w (without bd here, run bd export > file where it is installed and pass the file)", err)
	}
	if err != nil {
		return nil, fmt.Errorf("bd export: %w", err)
	}
	if r.ExitCode != 0 {
		msg, _, _ := strings.Cut(strings.TrimSpace(r.Stderr), "\n")
		if msg == "" {
			msg = "no error message"
		}
		return nil, fmt.Errorf("bd export: exit code %d: %s", r.ExitCode, msg)
	}
	return []byte(r.Stdout), nil
}
