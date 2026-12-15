// Command mola runs AI flows: triggers fire events, steps run prompts through
// agent harnesses, gates and scores route between steps.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/trigger"
)

const usage = `mola: a small AI factory

Usage:
  mola [-C dir] <command> [flags]

Commands:
  validate               load and check the project
  flows                  list flows and their triggers
  run <flow>             run a flow once (-event file.json | -data '{...}' | -set k=v)
    -pin pool=agent      force a configured pool member for this run (repeatable)
  poll <flow>            poll the flow's trigger once and run new events
  serve                  poll all triggered flows forever
  runs [-flow f] [-n N]  list recent runs
  show <run-id>          show a run and its steps (id prefix ok)
  experiments <run-id>   print parallel candidates as JSON (id prefix ok)
  arms [pool]            show agent pool (bandit) statistics

The project dir defaults to $MOLA_DIR or the current directory.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mola:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	global := flag.NewFlagSet("mola", flag.ContinueOnError)
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	dir := global.String("C", envOr("MOLA_DIR", "."), "project directory")
	verbose := global.Bool("v", false, "debug logging")
	if err := global.Parse(args); err != nil {
		return err
	}
	rest := global.Args()
	if len(rest) == 0 {
		global.Usage()
		return nil
	}
	cmd, cargs := rest[0], rest[1:]

	lvl := slog.LevelInfo
	if *verbose {
		lvl = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))

	if cmd == "help" || cmd == "-h" {
		global.Usage()
		return nil
	}
	proj, err := config.Load(*dir)
	if err != nil {
		return err
	}
	if cmd == "validate" {
		fmt.Printf("ok: %d agents, %d flows\n", len(proj.Agents), len(proj.Flows))
		return nil
	}
	if cmd == "flows" {
		return listFlows(proj)
	}

	st, err := store.Open(filepath.Join(proj.Settings.StateDir, "mola.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	eng := &engine.Engine{Project: proj, Store: st, Log: log}
	srv := &server.Server{Engine: eng, Log: log}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "run":
		return cmdRun(ctx, eng, cargs)
	case "poll":
		fs := flag.NewFlagSet("poll", flag.ContinueOnError)
		if err := fs.Parse(cargs); err != nil {
			return err
		}
		fl, err := flowArg(proj, fs.Args())
		if err != nil {
			return err
		}
		p, err := trigger.New(fl.Trigger, proj.Dir, proj.Settings.PollInterval.D())
		if err != nil {
			return err
		}
		if p == nil {
			return fmt.Errorf("flow %s has a manual trigger; use mola run", fl.Name)
		}
		runs, err := srv.PollOnce(ctx, fl, p)
		for _, r := range runs {
			printRunLine(r)
		}
		if err == nil && len(runs) == 0 {
			fmt.Println("no new events")
		}
		return err
	case "serve":
		err := srv.Serve(ctx)
		if ctx.Err() != nil {
			return nil
		}
		return err
	case "runs":
		fs := flag.NewFlagSet("runs", flag.ContinueOnError)
		flow := fs.String("flow", "", "filter by flow")
		n := fs.Int("n", 20, "how many")
		if err := fs.Parse(cargs); err != nil {
			return err
		}
		runs, err := st.ListRuns(ctx, *flow, *n)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "RUN\tFLOW\tSTATUS\tSTEPS\tCOST\tSTARTED\tEVENT")
		for _, r := range runs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t$%.4f\t%s\t%s\n", r.ID, r.Flow, r.Status, r.Steps, r.CostUSD,
				r.StartedAt.Local().Format("Jan 02 15:04"), truncate(r.EventID, 50))
		}
		return w.Flush()
	case "show":
		if len(cargs) != 1 {
			return fmt.Errorf("usage: mola show <run-id>")
		}
		return cmdShow(ctx, st, cargs[0])
	case "experiments":
		if len(cargs) != 1 {
			return fmt.Errorf("usage: mola experiments <run-id>")
		}
		r, err := st.LookupRun(ctx, cargs[0])
		if err != nil {
			return err
		}
		candidates, err := st.RunCandidates(ctx, r.ID)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(candidates)
	case "arms":
		return cmdArms(ctx, eng, cargs)
	}
	return fmt.Errorf("unknown command %q (try mola help)", cmd)
}

func cmdRun(ctx context.Context, eng *engine.Engine, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	evFile := fs.String("event", "", "event JSON file ('-' for stdin)")
	data := fs.String("data", "", "event JSON inline")
	id := fs.String("id", "", "event id (default manual:<time>)")
	var sets, pins multi
	fs.Var(&pins, "pin", "force pool=agent for this run (repeatable)")
	fs.Var(&sets, "set", "event field k=v (repeatable)")
	// Allow `mola run <flow> -flags` as well as `mola run -flags <flow>`.
	var flowName string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		flowName, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if flowName == "" {
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: mola run <flow> [-event file] [-data json] [-set k=v] [-pin pool=agent]")
		}
		flowName = fs.Arg(0)
	}
	fl, err := flowArg(eng.Project, []string{flowName})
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

func cmdShow(ctx context.Context, st *store.Store, id string) error {
	r, steps, err := st.GetRun(ctx, id)
	if err != nil {
		return err
	}
	fmt.Printf("run      %s\nflow     %s\nstatus   %s\nsteps    %d\ncost     $%.4f\nevent    %s\nstarted  %s\n",
		r.ID, r.Flow, r.Status, r.Steps, r.CostUSD, r.EventID, r.StartedAt.Local().Format(time.DateTime))
	if r.FinishedAt != nil {
		fmt.Printf("took     %s\n", r.FinishedAt.Sub(r.StartedAt).Round(time.Millisecond))
	}
	if r.Error != "" {
		fmt.Printf("error    %s\n", r.Error)
	}
	for _, s := range steps {
		extra := ""
		if s.Score != nil {
			extra = fmt.Sprintf(" score=%g", *s.Score)
		}
		if s.CostUSD > 0 {
			extra += fmt.Sprintf(" cost=$%.4f", s.CostUSD)
		}
		next := s.Next
		if next == "" {
			next = "done"
		}
		fmt.Printf("\n── %d. %s (%s) %s → %s%s  [%s]\n", s.Seq, s.Step, s.Kind, s.Status, next, extra,
			s.FinishedAt.Sub(s.StartedAt).Round(time.Millisecond))
		if s.Error != "" {
			fmt.Printf("error: %s\n", s.Error)
		}
		if out := strings.TrimSpace(s.Output); out != "" {
			fmt.Println(indent(truncate(out, 4000)))
		}
	}
	return nil
}

func cmdArms(ctx context.Context, eng *engine.Engine, args []string) error {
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
		stats, sums, err := eng.PoolStats(ctx, name)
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

func flowArg(p *config.Project, args []string) (*config.Flow, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("expected exactly one flow name")
	}
	fl := p.Flows[args[0]]
	if fl == nil {
		return nil, fmt.Errorf("unknown flow %q", args[0])
	}
	return fl, nil
}

func printRunLine(r *store.Run) {
	fmt.Printf("%s  %s  %s  steps=%d  cost=$%.4f\n", r.ID, r.Flow, r.Status, r.Steps, r.CostUSD)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func indent(s string) string {
	return "   " + strings.ReplaceAll(s, "\n", "\n   ")
}
