// Command mola runs AI flows: triggers fire events, steps run prompts through
// agent harnesses, gates and scores route between steps.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/trigger"
)

const usage = `mola: a small AI factory

Usage:
  mola [-C dir] [-v] <command> [flags]

Commands:
  validate [-v]          load and check the project; warn about likely mistakes and
                         secrets (-v lists the hooks around each agent call)
  settings [-json]       what Mola may spend and do by itself, and which file
                         says so
  scan                   fail if stdin contains a likely secret (never prints it)
  flows                  list flows and their triggers
  agents [name...]       what each agent may do, and what enforces it
  doctor [-live] [agent...]  check the agents' CLIs: installed, version, login;
                         -live tests their limits with real calls (asks first)
  route [-json] [-all]   dry run: where each open ticket would go, and why
  route <ticket>         show how every routing rule judged one ticket
  ticket <command>       native tickets: new, show, list, ready, search, context,
                         claim, note, link, edit, label, start, close... (mola ticket help)
  plan <command>         work through a plan file: new, check, apply, status,
                         start (mola plan help)
  advance <ticket>       accept a run's work and send its ticket to the next stage
  projects [add|remove]  list the projects covered by route -all
  run <flow>             run a flow once (-event file.json | -data '{...}' | -set k=v)
    -id ID               the event's ID (default manual:<time>)
    -pin pool=agent      force a configured pool member for this run (repeatable)
  poll <flow>            poll the flow's trigger once and run new events
    -ticket ID           run only this ticket (repeatable)
  serve                  poll all triggered flows forever
  triage [-force] [ticket] run the ticket council on tickets waiting for it, or on one
  ui                     interactive local mission control
  status [-watch] [-json] show active runs, current steps and elapsed time
  stop <run-id>          stop a run in the background (id prefix ok)
  runs [-flow f] [-n N]  list recent runs
  show <run-id>          show a run and its steps (id prefix ok)
  experiments            list named experiments and accepted baselines as JSON
  experiments -name NAME show one experiment's candidates across runs
  experiments <run-id>   print parallel candidates as JSON (id prefix ok)
  reconcile <full-run-id> mark a confirmed stopped, stale manual run failed
  cleanup <run-id> [--apply]  preview or remove eligible clean losing checkouts
  handoff <run-id>       portable event with baselines, attempts and budget (JSON)
  calls <run-id>         agent timings, costs, usage and outcomes (JSON)
  calls -prompts <run-id> print the prompt of each call
  calls -hooks <run-id>  results of the hooks around the calls (JSON)
  memory <command>       search and query what was recorded: describe, search,
                         query (mola memory help)
  board <command>        messages between agents, and who works on what: post,
                         read, add, claim, done, release, reopen, claims, topics
                         (mola board help)
  findings [-run ID] [-status S] [-n N] [-json]  what reviewers found
  finding <command>      show, reproduce, confirm or dismiss one (mola finding help)
  purge -prompts [-before YYYY-MM-DD] [-yes]  delete saved prompt text, keep hashes
  inbox                  pending, interrupted and quarantined deliveries (JSON)
  inbox <ack|retry> ID    reconcile a stopped delivery (quarantine: ack only)
  rollback NAME TARGET   re-verify and restore a prior attempt ID or seed
  experiments -history NAME  list baseline changes and repeated measurements
  promote <run-id> <seq> verify and accept the winning patch for a step visit
  arms [-class NAME] [pool] show agent pool (bandit) statistics
  version                the version or commit that mola was built from

-v, before the command, logs more. -h right after a command prints its flags.

The project dir defaults to $MOLA_DIR or the current directory; mola ticket,
plan, advance, memory, board, findings, finding and settings use $MOLA_PROJECT
first, which runs set for their steps, and refuse a directory with no mola.yaml.
$MOLA_PROJECTS, with an S, is the path of the projects.yaml that projects reads,
and $MOLA_SETTINGS that of your settings.yaml.
`

// noEvents is what poll prints when there was nothing to run. The dashboard
// looks for it in a worker's log.
const noEvents = "no new events"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mola:", displayText(err.Error())) // it can quote an agent or a file
		os.Exit(exitCode(err))
	}
}

// exitCode is 13 for a failed ticket guard, so a flow step can
// tell "read again" from a failure. Other errors can bring their own.
func exitCode(err error) int {
	if errors.Is(err, ticket.ErrChanged) {
		return 13
	}
	var own exitWith
	if errors.As(err, &own) {
		return own.code
	}
	return 1
}

// flag normally echoes bad arguments to stderr before returning an error.
// Keep usage available, but let run sanitize the error before printing it.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	usage := fs.Usage
	fs.Usage = func() {
		fs.SetOutput(os.Stderr)
		defer fs.SetOutput(io.Discard)
		usage()
	}
	return fs
}

func run(args []string) (result error) {
	// Not all commands use the structured logger (notably poll and promote).
	// Before a project loads, only process credentials and formats are known.
	var scan *secret.Scanner
	defer func() {
		if errors.Is(result, flag.ErrHelp) {
			result = nil // the flag package has printed it
		}
		if result == nil {
			return
		}
		if scan == nil {
			scan = secret.New(os.Environ(), nil)
		}
		result = redactErr(scan, result)
	}()
	global := newFlags("mola")
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	dir := global.String("C", envOr("MOLA_DIR", "."), "project directory")
	verbose := global.Bool("v", false, "debug logging")
	version := global.Bool("version", false, "print the version")
	if err := global.Parse(args); err != nil {
		return err
	}
	rest := global.Args()
	if *version {
		rest = append([]string{"version"}, rest...)
	}
	if len(rest) == 0 {
		global.Usage()
		return nil
	}
	cmd, cargs := rest[0], rest[1:]
	if cmd == "finding" && len(cargs) > 0 && cargs[0] == "reproduce" && !(len(cargs) == 2 && asksHelp(cargs[1:])) {
		defer func() { result = reproduceErr(result) }()
	}

	lvl := slog.LevelInfo
	if *verbose {
		lvl = slog.LevelDebug
	}
	if cmd == "help" || cmd == "-h" {
		global.Usage()
		return nil
	}
	if cmd == "version" {
		if _, err := plainArgs(cargs, 0, 0, "version"); err != nil {
			return err
		}
		fmt.Println(versionText(debug.ReadBuildInfo()))
		return nil
	}
	// The list must stay usable when the current project doesn't load.
	if cmd == "projects" {
		return cmdProjects(cargs, os.Stdout)
	}
	// A worker in a worktree or another workdir must reach the scheduler's
	// tickets and runs, not a new store beside the worktree's copy of
	// mola.yaml.
	help := map[string]func([]string, io.Writer) (bool, error){
		"ticket": ticketHelp, "plan": planHelp, "advance": advanceHelp, "memory": memoryHelp,
		"board": boardHelp, "findings": noHelp, "finding": findingHelp, "settings": noHelp,
	}[cmd]
	if p := os.Getenv("MOLA_PROJECT"); help != nil && p != "" && !flagSet(global, "C") {
		*dir = p
	}
	if help != nil {
		if done, err := help(cargs, os.Stdout); done {
			return err
		}
		if err := isProject(*dir); err != nil && !asksHelp(cargs) {
			return err
		}
	}
	// The dashboard covers every listed project, so it can open from any
	// directory that exists.
	_, noDir := os.Stat(*dir)
	if _, err := os.Stat(filepath.Join(*dir, "mola.yaml")); cmd == "ui" && noDir == nil && errors.Is(err, os.ErrNotExist) {
		if refs, err := config.Projects(); err == nil {
			*dir = uiProject(refs, *dir)
		}
	}
	proj, err := config.Load(*dir)
	if err != nil && asksHelp(cargs) {
		proj, err = &config.Project{}, nil // help needs none
	}
	if err != nil {
		return err
	}
	scan = proj.Secrets()
	if err := checkSettings(proj, scan, cmd, cargs); err != nil {
		return err
	}
	if err := ownCopy(context.Background(), proj, cmd); err != nil && !asksHelp(cargs) {
		return err
	}
	if cmd == "scan" {
		if _, err := plainArgs(cargs, 0, 0, "scan < text"); err != nil {
			return err
		}
		return cmdScan(scan, os.Stdin)
	}
	if cmd == "validate" {
		fs := newFlags("validate")
		fs.BoolVar(verbose, "v", *verbose, "list the hooks around each agent call")
		if err := fs.Parse(cargs); err != nil {
			return err
		}
		if err := wantArgs(fs.Args(), 0, 0, "validate [-v]"); err != nil {
			return err
		}
		// What route and serve would refuse. A project with no ticket flow
		// may use Beads and never look at Mola's tickets.
		if trigger.NeedsTickets(proj) {
			if err := ticketdb.CheckMoved(proj); err != nil {
				return err
			}
		}
		doubts, err := checkFlows(proj)
		if err != nil {
			return err
		}
		warnings, err := proj.SecretWarnings()
		if err != nil {
			return err
		}
		for _, w := range warnings {
			fmt.Fprintf(os.Stderr, "warning: possible secret at %s\n", w)
		}
		if len(warnings) > 0 {
			fmt.Fprintln(os.Stderr, "Export credentials before starting mola instead; agents and scripts inherit them.")
		}
		if err := warnLimits(context.Background(), proj); err != nil {
			return err
		}
		settings, err := proj.SettingWarnings()
		if err != nil {
			return err
		}
		for _, w := range slices.Concat(doubts, proj.HookWarnings(), proj.ReviewWarnings(), proj.EnvWarnings(), settings, deliverWarnings(context.Background(), proj)) {
			fmt.Fprintln(os.Stderr, "warning: "+displayName(w))
		}
		lines, err := readAutonomy(context.Background(), proj)
		if err != nil {
			return err
		}
		if *verbose {
			printHooks(proj, scan, os.Stdout)
		}
		for _, l := range lines {
			fmt.Println(displayName(l))
		}
		fmt.Printf("ok: %s, %s\n", count(len(proj.Agents), "agent"), count(len(proj.Flows), "flow"))
		return nil
	}
	if cmd == "settings" {
		return cmdSettings(context.Background(), proj, cargs, os.Stdout)
	}
	if cmd == "flows" {
		if _, err := plainArgs(cargs, 0, 0, "flows"); err != nil {
			return err
		}
		return listFlows(proj)
	}
	if cmd == "agents" {
		return cmdAgents(context.Background(), proj, scan, cargs, os.Stdout)
	}
	if cmd == "doctor" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cmdDoctor(ctx, proj, scan, cargs, os.Stdin, os.Stdout)
	}
	// Before openState: tickets never open or create mola.db.
	if cmd == "ticket" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cmdTicket(ctx, proj, scan, cargs, os.Stdin, os.Stdout, os.Stderr)
	}
	// Reading memory doesn't create mola.db either.
	if cmd == "memory" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cmdMemory(ctx, proj, scan, cargs, os.Stdin, os.Stdout, os.Stderr)
	}
	if cmd == "board" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cmdBoard(ctx, proj, scan, cargs, os.Stdin, os.Stdout)
	}
	if cmd == "findings" || cmd == "finding" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if cmd == "finding" {
			return cmdFinding(ctx, proj, scan, cargs, os.Stdout, os.Stderr)
		}
		return cmdFindings(ctx, proj, scan, cargs, os.Stdout, os.Stderr)
	}
	if cmd == "plan" || cmd == "advance" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		o := newOperator(proj, os.Stdin, os.Stdout, os.Stderr)
		if cmd == "plan" {
			return cmdPlan(ctx, o, cargs)
		}
		return cmdAdvance(ctx, o, cargs)
	}
	if cmd == "route" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cmdRoute(ctx, proj, cargs, os.Stdout)
	}
	if cmd == "serve" {
		if _, err := plainArgs(cargs, 0, 0, "serve"); err != nil {
			return err
		}
	}

	// Only what starts runs creates the database.
	starts := slices.Contains([]string{"run", "poll", "serve", "triage"}, cmd) && len(proj.Flows) > 0 && !asksHelp(cargs)
	st, temp, err := openState(proj, !starts)
	if err != nil {
		return err
	}
	defer st.Close()
	st.Secrets = scan
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl, ReplaceAttr: redactLog(st.Secrets)}))
	eng := &engine.Engine{Project: proj, Store: st, Log: log, Settler: &server.Settler{Project: proj, Store: st, Log: log}}
	srv := &server.Server{Engine: eng, Log: log}

	ctx, stop := commandContext(cmd)
	defer stop()

	switch cmd {
	case "run":
		return cmdRun(ctx, eng, cargs)
	case "poll":
		return cmdPoll(ctx, srv, cargs)
	case "triage":
		return cmdTriage(ctx, srv, cargs, os.Stdout)
	case "serve":
		err := srv.Serve(ctx)
		if ctx.Err() != nil {
			return nil
		}
		return err
	case "stop":
		return cmdStop(ctx, st, cargs, os.Stdout)
	case "reconcile":
		pos, err := plainArgs(cargs, 1, 1, "reconcile <full-run-id>")
		if err != nil {
			return err
		}
		if err := operatorOnly("reconcile"); err != nil {
			return err
		}
		return st.ReconcileManual(ctx, pos[0])
	case "cleanup":
		fs := newFlags("cleanup")
		apply := fs.Bool("apply", false, "remove the eligible checkouts")
		pos, err := parseArgs(fs, cargs)
		if err != nil {
			return err
		}
		if err := wantArgs(pos, 1, 1, "cleanup <run-id> [--apply]"); err != nil {
			return err
		}
		if *apply {
			if err := operatorOnly("cleanup --apply"); err != nil {
				return err
			}
		}
		results, err := eng.Cleanup(ctx, pos[0], *apply)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(results)
	case "handoff":
		pos, err := plainArgs(cargs, 1, 1, "handoff <run-id>")
		if err != nil {
			return err
		}
		return writeHandoff(ctx, eng, pos[0], os.Stdout)
	case "calls":
		return cmdCalls(ctx, st, cargs, os.Stdout)
	case "purge":
		return cmdPurge(ctx, st, cargs, os.Stdin, os.Stdout)
	case "inbox":
		const usage = "inbox [ack|retry ID]"
		pos, err := plainArgs(cargs, 0, 2, usage)
		if err != nil {
			return err
		}
		if len(pos) == 0 {
			items, err := st.Inbox(ctx)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(items)
		}
		if len(pos) != 2 || pos[0] != "ack" && pos[0] != "retry" {
			return fmt.Errorf("usage: mola %s", usage)
		}
		if err := operatorOnly("inbox " + pos[0]); err != nil {
			return err
		}
		id, err := strconv.ParseInt(pos[1], 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not the number of a delivery; mola inbox lists them", pos[1])
		}
		return st.Resolve(ctx, id, pos[0])
	case "ui":
		return cmdUI(ctx, eng, temp, cargs)
	case "status":
		return cmdStatus(ctx, proj, st, temp, cargs)
	case "runs":
		fs := newFlags("runs")
		flow := fs.String("flow", "", "filter by flow")
		n := fs.Int("n", 20, "how many")
		if err := fs.Parse(cargs); err != nil {
			return err
		}
		if err := wantArgs(fs.Args(), 0, 0, "runs [-flow name] [-n N]"); err != nil {
			return err
		}
		runs, err := st.ListRuns(ctx, *flow, os.Getenv("MOLA_RUN_ID"), *n)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "RUN\tFLOW\tSTATUS\tSTEPS\tCOST\tSTARTED\tEVENT")
		for _, r := range runs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t$%.4f\t%s\t%s\n", r.ID, displayName(r.Flow), r.Status, r.Steps, r.CostUSD,
				r.StartedAt.Local().Format("Jan 02 15:04"), displayName(truncate(r.EventID, 50)))
		}
		return w.Flush()
	case "show":
		pos, err := plainArgs(cargs, 1, 1, "show <run-id>")
		if err != nil {
			return err
		}
		return cmdShow(ctx, st, pos[0], os.Stdout)
	case "experiments":
		fs := newFlags("experiments")
		name := fs.String("name", "", "show this experiment's candidates across runs")
		history := fs.String("history", "", "list this experiment's baseline changes and measurements")
		pos, err := parseArgs(fs, cargs)
		if err != nil {
			return err
		}
		const usage = "experiments [<run-id> | -name NAME | -history NAME]"
		if err := wantArgs(pos, 0, 1, usage); err != nil {
			return err
		}
		if len(pos)+fs.NFlag() > 1 {
			return fmt.Errorf("usage: mola %s", usage)
		}
		var data any
		switch {
		case flagSet(fs, "history"):
			data, err = st.History(ctx, *history)
		case flagSet(fs, "name"):
			if _, err = st.Experiment(ctx, *name); err == nil {
				data, err = st.ExperimentCandidates(ctx, *name)
			}
		case len(pos) == 1:
			r, lookupErr := lookupRun(ctx, st, pos[0])
			if lookupErr != nil {
				return lookupErr
			}
			data, err = st.RunCandidates(ctx, r.ID)
		default:
			data, err = st.Experiments(ctx)
		}
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(data)
	case "rollback":
		pos, err := plainArgs(cargs, 2, 2, "rollback NAME <attempt-id|seed>")
		if err != nil {
			return err
		}
		if err := operatorOnly("rollback"); err != nil {
			return err
		}
		return eng.Rollback(ctx, pos[0], pos[1])
	case "promote":
		pos, err := plainArgs(cargs, 2, 2, "promote <run-id> <seq>")
		if err != nil {
			return err
		}
		if err := operatorOnly("promote"); err != nil {
			return err
		}
		seq, err := strconv.Atoi(pos[1])
		if err != nil || seq < 1 {
			return fmt.Errorf("expected positive step sequence number")
		}
		c, err := eng.Promote(ctx, pos[0], seq)
		if err != nil {
			return err
		}
		fmt.Printf("accepted %s for %s (score %g)\n", c.Attempt, c.Experiment, *c.Score)
		return nil
	case "arms":
		return cmdArms(ctx, eng, cargs)
	}
	return fmt.Errorf("unknown command %q (try mola help)", cmd)
}

// redactErr replaces secrets in err's text. The result is still
// ticket.ErrChanged when err was, and keeps its exit code.
func redactErr(s *secret.Scanner, err error) error {
	msg := err.Error()
	clean := s.Redact(msg)
	if clean == msg {
		return err
	}
	out := redacted{clean, errors.Is(err, ticket.ErrChanged)}
	var own exitWith
	if errors.As(err, &own) {
		return exitWith{out, own.code}
	}
	return out
}

type redacted struct {
	msg     string
	changed bool
}

func (e redacted) Error() string { return e.msg }

func (e redacted) Is(target error) bool { return e.changed && target == ticket.ErrChanged }

// redactLog covers errors that quote agent or script output: serve's log often
// ends up in a file.
func redactLog(s *secret.Scanner) func([]string, slog.Attr) slog.Attr {
	return func(_ []string, a slog.Attr) slog.Attr {
		switch v := a.Value.Any().(type) {
		case string:
			a.Value = slog.StringValue(s.Redact(v))
		case error:
			a.Value = slog.StringValue(s.Redact(v.Error()))
		}
		return a
	}
}

// cmdScan lets scripts check text before handing it to a versioned store,
// such as Git or an external tracker.
func cmdScan(s *secret.Scanner, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	found := s.Find(string(b))
	for _, f := range found {
		fmt.Fprintf(os.Stderr, "line %d: %s\n", f.Line, f.Kind)
	}
	if len(found) > 0 {
		return fmt.Errorf("found %d likely secret(s)", len(found))
	}
	return nil
}

func cmdRun(ctx context.Context, eng *engine.Engine, args []string) error {
	fs := newFlags("run")
	evFile := fs.String("event", "", "event JSON file ('-' for stdin)")
	data := fs.String("data", "", "event JSON inline")
	id := fs.String("id", "", "event id (default manual:<time>)")
	var sets, pins multi
	fs.Var(&pins, "pin", "force pool=agent for this run (repeatable)")
	fs.Var(&sets, "set", "event field k=v (repeatable)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, 1, 1, "run <flow> [-event file | -data json] [-set k=v] [-id ID] [-pin pool=agent]"); err != nil {
		return err
	}
	fl, err := flowNamed(eng.Project, pos[0])
	if err != nil {
		return err
	}
	// Narrow only this invocation's pools. Use normal selection and settlement
	// so visits, parallel branches and reward accounting stay consistent.
	if len(pins) > 0 {
		project := *eng.Project
		project.Agents = maps.Clone(project.Agents)
		for _, pin := range pins {
			name, arm, ok := strings.Cut(pin, "=")
			pool := project.Agents[name]
			if !ok || !slices.Contains(pool.Pool, arm) {
				return fmt.Errorf("invalid -pin %q: expected pool=agent with a configured pool member", pin)
			}
			pool.Pool = []string{arm}
			project.Agents[name] = pool
		}
		one := *eng
		one.Project = &project
		eng = &one
	}
	ev := event.Event{ID: *id, Data: map[string]any{}}
	var raw []byte
	switch {
	case *evFile == "-":
		raw, err = io.ReadAll(os.Stdin)
	case *evFile != "":
		raw, err = os.ReadFile(*evFile)
	case *data != "":
		raw = []byte(*data)
	}
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &ev.Data); err != nil {
			return fmt.Errorf("event must be a JSON object: %w", err)
		}
	}
	if ev.Data == nil {
		return fmt.Errorf("event must be a JSON object")
	}
	for _, kv := range sets {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("-set %q: want k=v", kv)
		}
		ev.Data[k] = v
	}
	if ev.ID == "" {
		ev.ID = "manual:" + time.Now().UTC().Format(time.RFC3339Nano)
	}
	r, err := eng.Run(ctx, fl, ev)
	if err != nil {
		return err
	}
	printRunLine(r)
	if r.Status != store.StatusSucceeded {
		return fmt.Errorf("run %s: %s", r.Status, r.Error)
	}
	return nil
}

func cmdShow(ctx context.Context, st *store.Store, id string, w io.Writer) error {
	r, err := lookupRun(ctx, st, id)
	if err != nil {
		return err
	}
	r, steps, err := st.GetRun(ctx, r.ID)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "run      %s\nflow     %s\nstatus   %s\nsteps    %d\ncost     $%.4f\nevent    %s\nstarted  %s\n",
		r.ID, displayName(r.Flow), r.Status, r.Steps, r.CostUSD, displayName(r.EventID), r.StartedAt.Local().Format(time.DateTime))
	if r.Profile.TaskClass != "" || r.Profile.Holdout {
		fmt.Fprintf(w, "class    %s (holdout=%t)\n", displayName(r.Profile.TaskClass), r.Profile.Holdout)
	}
	if r.FinishedAt != nil {
		fmt.Fprintf(w, "took     %s\n", r.FinishedAt.Sub(r.StartedAt).Round(time.Millisecond))
	}
	if r.Error != "" {
		fmt.Fprintf(w, "error    %s\n", displayText(st.Secrets.Redact(r.Error)))
	}
	bySeq, err := readWork(ctx, st, r.ID)
	if err != nil {
		return err
	}
	if a, err := st.Acceptance(ctx, r.ID); err != nil {
		return err
	} else if a != nil && a.Merged != "" && r.Status != store.StatusSucceeded && a.State != store.AcceptanceDone {
		fmt.Fprintf(w, "note     it may have merged its work into %s on origin as %.12s: look there before the work is done again\n", displayName(a.Base), a.Merged)
	}
	showSteps(st, steps, bySeq, w)
	return nil
}

func showSteps(st *store.Store, steps []store.StepRecord, bySeq map[int]work, w io.Writer) {
	for _, s := range steps {
		showStep(st, s, bySeq[s.Seq], w)
		delete(bySeq, s.Seq)
	}
	// A step is saved when it ends. Calls and hooks without one are still
	// running, or their worker was lost.
	for _, seq := range slices.Sorted(maps.Keys(bySeq)) {
		fmt.Fprintf(w, "\n── %d. %s unfinished\n", seq, displayName(bySeq[seq].step))
		bySeq[seq].show("", w)
	}
}

func showStep(st *store.Store, s store.StepRecord, did work, w io.Writer) {
	extra := ""
	if s.Score != nil {
		extra = fmt.Sprintf(" score=%g", *s.Score)
	}
	if s.CostUSD > 0 {
		extra += fmt.Sprintf(" cost=$%.4f", s.CostUSD)
	}
	// A step with an error ends the run, wherever its edge leads.
	next := ""
	if s.Status != "error" {
		next = " → " + displayName(cmp.Or(s.Next, config.Done))
	}
	fmt.Fprintf(w, "\n── %d. %s (%s) %s%s%s  [%s]\n", s.Seq, displayName(s.Step), s.Kind, s.Status, next, extra,
		s.FinishedAt.Sub(s.StartedAt).Round(time.Millisecond))
	if s.Error != "" {
		fmt.Fprintf(w, "error: %s\n", displayText(st.Secrets.Redact(s.Error)))
	}
	did.show(s.Error, w)
	if s.Judgment != "" {
		fmt.Fprintln(w, "judge: "+displayName(truncate(oneLine(s.Judgment), 2000)))
	}
	// The output of a review or an accept step is JSON with what was just printed.
	if out := strings.TrimSpace(s.Output); out != "" && len(did.reports) == 0 && did.accepted == nil {
		fmt.Fprintln(w, indent(displayText(truncate(out, 4000))))
	}
}

func cmdArms(ctx context.Context, eng *engine.Engine, args []string) error {
	fs := newFlags("arms")
	class := fs.String("class", "", "filter task class")
	if err := fs.Parse(args); err != nil {
		return err
	}
	args = fs.Args()
	if err := wantArgs(args, 0, 1, "arms [-class NAME] [pool]"); err != nil {
		return err
	}
	var pools []string
	for name, a := range eng.Project.Agents {
		if a.IsPool() && (len(args) == 0 || args[0] == name) {
			pools = append(pools, name)
		}
	}
	if len(args) > 0 && len(pools) == 0 {
		return fmt.Errorf("%q is not a pool", args[0])
	}
	sort.Strings(pools)
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "POOL\tSTRATEGY\tARM\tPULLS\tPENDING\tMEAN\tPOSTERIOR\tCOST")
	for _, name := range pools {
		stats, sums, err := eng.PoolStatsForClass(ctx, name, *class)
		if err != nil {
			return err
		}
		strategy := eng.Project.Agents[name].PoolStrategy()
		for i, a := range stats {
			post := "-"
			if strategy == "thompson" {
				post = fmt.Sprintf("%.3f", a.PosteriorMean())
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%.3f\t%s\t$%.4f\n", name, strategy, a.Arm, a.Pulls, sums[i].Pending, a.Mean(), post, sums[i].CostUSD)
		}
	}
	return w.Flush()
}

func listFlows(p *config.Project) error {
	names := make([]string, 0, len(p.Flows))
	for n := range p.Flows {
		names = append(names, n)
	}
	sort.Strings(names)
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "FLOW\tTRIGGER\tSTEPS\tDESCRIPTION")
	for _, n := range names {
		fl := p.Flows[n]
		trig := fl.Trigger.Type
		switch fl.Trigger.Type {
		case "cron":
			trig += " " + fl.Trigger.Schedule
		case "github_pr":
			trig += " " + strings.Join(fl.Trigger.Repos, ",")
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", n, trig, len(fl.Steps), fl.Description)
	}
	return w.Flush()
}

func flowNamed(p *config.Project, name string) (*config.Flow, error) {
	fl := p.Flows[name]
	if fl == nil {
		return nil, fmt.Errorf("unknown flow %q", name)
	}
	return fl, nil
}

func printRunLine(r *store.Run) {
	fmt.Printf("%s  %s  %s  steps=%d  cost=$%.4f\n", r.ID, r.Flow, r.Status, r.Steps, r.CostUSD)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// uiProject picks the first listed project whose config and local state
// open. The others still appear in Attention, where a broken one is
// reported. If none opens, the first is used so that its error is shown.
func uiProject(refs []config.ProjectRef, fallback string) string {
	for _, r := range refs {
		if uiOpens(r.Dir) {
			return r.Dir
		}
	}
	if len(refs) > 0 {
		return refs[0].Dir
	}
	return fallback
}

// uiOpens reports whether the dashboard could start in dir. A project with no
// database yet counts: the dashboard shows it from an empty in-memory store.
func uiOpens(dir string) bool {
	p, err := config.Load(dir)
	if err != nil {
		return false
	}
	if noDatabase(p) {
		return true
	}
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	if err != nil {
		return false
	}
	return st.Close() == nil
}

// openState opens p's database. Only viewing a project that has never run
// uses an empty in-memory store instead, so that it creates no state, and
// reports temp; the dashboard and mola status -watch move to the database once
// a run creates it (see site.handoff). Callers must use temp rather than check the file
// again, as a run may create it in between.
func openState(p *config.Project, viewing bool) (st *store.Store, temp bool, err error) {
	if viewing && noDatabase(p) {
		st, err = store.Open(":memory:")
		return st, true, err
	}
	st, err = store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	return st, false, err
}

// commandContext ends when a signal stops cmd.
//
// For the dashboard, Ctrl-C is a key. It is a signal only while an editor that
// leaves the terminal alone is open, such as code --wait, and then it is meant
// for the editor. The signal is caught and dropped: workers and editors would
// inherit it if it were ignored.
func commandContext(cmd string) (context.Context, context.CancelFunc) {
	if cmd != "ui" {
		return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	}
	dropped := make(chan os.Signal, 1)
	signal.Notify(dropped, os.Interrupt)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	return ctx, func() { cancel(); signal.Stop(dropped) }
}

// noDatabase reports whether p has never run, so has no local state yet.
func noDatabase(p *config.Project) bool {
	_, err := os.Stat(filepath.Join(p.Settings.StateDir, "mola.db"))
	return errors.Is(err, os.ErrNotExist)
}

// plainArgs parses the arguments of a command that has no flags but -h.
func plainArgs(args []string, least, most int, usage string) ([]string, error) {
	fs := newFlags("")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "usage: mola "+usage) }
	pos, err := parseArgs(fs, args)
	if err != nil {
		return nil, err
	}
	return pos, wantArgs(pos, least, most, usage)
}

// wantArgs refuses too few arguments, and names those that are too many.
func wantArgs(pos []string, least, most int, usage string) error {
	if len(pos) > most {
		return fmt.Errorf("unexpected argument %q; usage: mola %s", strings.Join(pos[most:], " "), usage)
	}
	if len(pos) < least {
		return fmt.Errorf("usage: mola %s", usage)
	}
	return nil
}

// asksHelp reports whether a command's arguments ask only for its help.
func asksHelp(args []string) bool {
	return len(args) > 0 && slices.Contains([]string{"-h", "-help", "--help"}, args[0])
}

// versionText is the version that the go command recorded, which ends in the
// commit for a build in a checkout. Without one it is the commit alone.
func versionText(info *debug.BuildInfo, ok bool) string {
	if !ok {
		return "mola, built without version information"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return "mola " + v
	}
	var commit, modified string
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			commit = s.Value
		case s.Key == "vcs.modified" && s.Value == "true":
			modified = ", modified"
		}
	}
	if commit == "" {
		return "mola, built without version information"
	}
	return "mola commit " + commit + modified
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// isProject refuses a directory with no mola.yaml, which config.Load takes
// as an empty project: mola ticket would read no tickets there, and new would
// start a second store.
func isProject(dir string) error {
	_, err := os.Stat(filepath.Join(dir, "mola.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		if abs, aerr := filepath.Abs(dir); aerr == nil {
			dir = abs
		}
		return fmt.Errorf("%q has no mola.yaml; run this in the project directory or pass -C <project dir>", dir)
	}
	return err
}

// truncate cuts s to n runes, which is what tabwriter counts as width.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func indent(s string) string {
	return "   " + strings.ReplaceAll(s, "\n", "\n   ")
}
