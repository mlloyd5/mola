package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/workspace"
)

// qualification is what the live checks found, kept in one file per harness.
type qualification struct {
	Harness string          `json:"harness"`
	Version string          `json:"version"`
	Model   string          `json:"model,omitempty"`
	At      time.Time       `json:"at"`
	Probes  []harness.Probe `json:"probes"`
}

func qualificationPath(p *config.Project, name string) string {
	return filepath.Join(p.Settings.StateDir, "doctor", name+".json")
}

// readQualification returns nil if the harness was never checked.
func readQualification(p *config.Project, name string) (*qualification, error) {
	path := qualificationPath(p, name)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var q qualification
	if err := json.Unmarshal(b, &q); err != nil {
		return nil, fmt.Errorf("%s can't be read: %w; mola doctor -live replaces it", path, err)
	}
	return &q, nil
}

func (q qualification) save(p *config.Project) error {
	path := qualificationPath(p, q.Harness)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}
	// mola agents may be reading the old one.
	temp := path + ".new"
	if err := os.WriteFile(temp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

// String is one line for mola agents. now is the installed version, or "" if
// it is unknown.
func (q qualification) String(now string) string {
	var failed []string
	for _, probe := range q.Probes {
		if probe.Result == harness.ProbeFailed {
			failed = append(failed, probe.Name)
		}
	}
	line := fmt.Sprintf("yes: the live checks passed with %s on %s", q.Version, q.At.Local().Format(time.DateOnly))
	if len(failed) > 0 {
		line = fmt.Sprintf("no: %s failed with %s on %s", strings.Join(failed, " and "), q.Version, q.At.Local().Format(time.DateOnly))
	}
	switch now {
	case q.Version:
		return line
	case "":
		return line + ", and the version installed now is unknown"
	}
	return fmt.Sprintf("%s, but %s is installed now; run mola doctor -live again", line, now)
}

// subject is a harness with the agents to check it for. The first one lends its
// environment and model to checks that are made once per harness.
type subject struct {
	name   string
	agents []string
}

// subjects groups agents by harness. A pool stands for its members.
func subjects(p *config.Project, names []string) ([]subject, error) {
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(p.Agents))
	}
	var out []subject
	add := func(agent string) {
		name := p.Agents[agent].Harness
		i := slices.IndexFunc(out, func(s subject) bool { return s.name == name })
		if i < 0 {
			i, out = len(out), append(out, subject{name: name})
		}
		if !slices.Contains(out[i].agents, agent) {
			out[i].agents = append(out[i].agents, agent)
		}
	}
	for _, name := range names {
		a, ok := p.Agents[name]
		if !ok {
			return nil, fmt.Errorf("unknown agent %q; mola agents lists them", name)
		}
		if a.IsPool() {
			for _, m := range a.Pool {
				add(m)
			}
			continue
		}
		add(name)
	}
	return out, nil
}

type doctor struct {
	p        *config.Project
	scan     *secret.Scanner
	in       io.Reader
	out      io.Writer
	problems int
}

// cmdDoctor checks that each harness's CLI is there and signed in, and with
// -live that it does what Mola relies on.
func cmdDoctor(ctx context.Context, p *config.Project, scan *secret.Scanner, args []string, in io.Reader, out io.Writer) error {
	fs := newFlags("doctor")
	live := fs.Bool("live", false, "also check limits with real model calls, which cost money; asks first")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w; usage: mola doctor [-live] [agent...]", err)
	}
	list, err := subjects(p, fs.Args())
	if err != nil {
		return err
	}
	d := &doctor{p: p, scan: scan, in: in, out: out}
	var ready []checkup
	for i, s := range list {
		if i > 0 {
			fmt.Fprintln(out)
		}
		c, err := d.check(ctx, s)
		if err != nil {
			return err
		}
		if c != nil {
			ready = append(ready, *c)
		}
	}
	if p.Delivers() == config.DeliverMerge {
		fmt.Fprintln(out, "\ngit")
		if err := workspace.CanMergeTree(ctx); err != nil {
			d.problem("version", err.Error())
		} else {
			d.line("version", "new enough to merge accepted work")
		}
	}
	if *live {
		if err := d.live(ctx, ready); err != nil {
			return err
		}
	}
	if d.problems > 0 {
		return fmt.Errorf("doctor found %s", count(d.problems, "problem"))
	}
	return nil
}

func (d *doctor) line(name, value string) {
	fmt.Fprintln(d.out, "  "+displayName(d.scan.Redact(label(name, value))))
}

func (d *doctor) problem(name, value string) {
	d.problems++
	d.line(name, "problem: "+value)
}

// checkup is a harness that is ready for live checks.
type checkup struct {
	name, version string
	cli           harness.CLI
	harness       harness.Harness
	request       harness.Request
}

// check prints what can be seen without a model call. It returns nil if live
// checks can't be made.
func (d *doctor) check(ctx context.Context, s subject) (*checkup, error) {
	fmt.Fprintln(d.out, displayName(s.name))
	defer d.commands(ctx, s)
	if def, custom := d.p.Harnesses[s.name]; custom {
		d.custom(s, def.Command[0])
		d.line("version", "not checked, since this is your own command")
		return nil, nil
	}
	cli, ok := harness.CLIOf(s.name)
	if !ok {
		d.line("binary", "none needed; it calls no model")
		return nil, nil
	}
	if !d.binary(cli.Binary) {
		return nil, nil
	}
	a := d.p.Agents[s.agents[0]]
	env, unset := agentCLIEnv(a)
	version, err := cli.Version(ctx, env, unset)
	if err != nil {
		d.problem("version", err.Error())
		return nil, nil
	}
	d.line("version", version)
	if cli.Login == nil {
		d.line("login", "not checked; Mola knows no command for that")
	} else if how, err := cli.LoggedIn(ctx, env, unset); err != nil {
		d.problem("login", err.Error())
		return nil, nil
	} else {
		d.line("login", how)
	}
	if !cli.Live {
		return nil, nil
	}
	if q, err := readQualification(d.p, s.name); err != nil {
		d.line("qualified", "unknown: "+err.Error())
	} else {
		d.line("qualified", qualified(q, version))
	}
	h, err := d.p.Harness(s.name)
	if err != nil {
		return nil, err
	}
	model := cli.Model
	if model == "" {
		model = a.Model
	}
	return &checkup{s.name, version, cli, h, harness.Request{Model: model, Env: env, Unset: unset, Price: d.p.Price(a), Redact: d.scan.Redact}}, nil
}

func (d *doctor) binary(name string) bool {
	path, err := exec.LookPath(name)
	if err != nil {
		why := "was not found; install it, or add its directory to PATH"
		if strings.Contains(name, "/") {
			why = "is missing or not executable"
		}
		d.problem("binary", name+" "+why)
		return false
	}
	d.line("binary", path)
	return true
}

// custom looks for a command from mola.yaml. A relative path starts at the
// workdir of the agent that runs it.
func (d *doctor) custom(s subject, command string) {
	if filepath.IsAbs(command) || !strings.Contains(command, "/") {
		d.binary(command)
		return
	}
	var seen []string
	for _, name := range s.agents {
		dir, _, _ := d.p.CallDirs(d.p.Agents[name])
		if dir == "" {
			d.line("binary", fmt.Sprintf("not checked for %s: %s is relative to a workdir that depends on the run", name, command))
		} else if path := filepath.Join(dir, command); !slices.Contains(seen, path) {
			seen = append(seen, path)
			d.binary(path)
		}
	}
}

// commands prints what each agent's CLI would get.
func (d *doctor) commands(ctx context.Context, s subject) {
	for _, name := range s.agents {
		a := d.p.Agents[name]
		h, err := d.p.Harness(a.Harness)
		if err != nil {
			continue
		}
		dir, dirs, write := d.p.CallDirs(a)
		_, err = os.Stat(dir)
		there := err == nil // a step may create it
		if dir == "" {      // known only when it runs; most are in the project
			dir = d.p.Dir
		}
		req := harness.Request{Model: a.Model, Args: a.Args, Workdir: dir, Dirs: dirs, WriteDirs: write, Policy: a.ForHarness()}
		if c, ok := h.(harness.Commander); ok {
			d.line("runs", quoteArgs(c.Argv(req))+"  ("+name+")")
		}
		if c, ok := h.(harness.DirChecker); ok && there {
			if err := c.CheckDirs(ctx, req); err != nil {
				d.problem("workdir", fmt.Sprintf("%s would not start: %v", name, err))
			}
		}
	}
}

// agentCLIEnv is the environment that the agent's own calls get.
func agentCLIEnv(a config.Agent) (env, unset []string) {
	for _, k := range slices.Sorted(maps.Keys(a.Env)) {
		env = append(env, k+"="+a.Env[k])
	}
	if a.Access != "" {
		unset = harness.OtherKeys(a.Harness, a.EnvPass)
	}
	return env, unset
}

// live asks, then makes real calls and saves what they showed.
func (d *doctor) live(ctx context.Context, ready []checkup) error {
	if len(ready) == 0 {
		return fmt.Errorf("no harness here can be checked live; see above")
	}
	fmt.Fprintln(d.out, "\nThe live checks make real model calls, which cost money or count towards your plan:")
	for _, c := range ready {
		model := c.request.Model
		if model == "" {
			model = "its default model"
		}
		calls, capped := harness.LiveChecks(c.harness)
		limit := fmt.Sprintf("at most about $%.2f each", harness.ProbeUSD)
		if !capped {
			limit = fmt.Sprintf("with no spending limit, because %s has none; each is stopped after %s", c.name, shortDuration(harness.ProbeTimeout))
		}
		fmt.Fprintf(d.out, "  %s with %s: %s, %s\n", c.name, displayName(model), count(calls, "call"), limit)
	}
	fmt.Fprint(d.out, "Make them? [y/N] ")
	if yes, err := confirm(ctx, d.in); err != nil {
		return fmt.Errorf("interrupted, so no model was called")
	} else if !yes {
		return fmt.Errorf("no model was called; answer y to make the live checks")
	}
	for _, c := range ready {
		fmt.Fprintf(d.out, "\n%s live checks\n", c.name)
		probes, err := harness.RunProbes(ctx, c.harness, c.request)
		cost := 0.0
		for i, probe := range probes {
			// The CLI's words are saved and shown, so they are redacted first.
			probes[i].Detail = d.scan.Redact(probe.Detail)
			cost += probe.Cost
			text := strings.TrimSuffix(probe.Result+": "+strings.Join(strings.Fields(probe.Detail), " "), ": ")
			d.line(probe.Name, text)
			if probe.Result == harness.ProbeFailed {
				d.problems++
			}
		}
		if err != nil {
			return fmt.Errorf("%s: the live checks did not finish, so nothing was saved: %w", c.name, err)
		}
		if cost > 0 {
			d.line("cost", fmt.Sprintf("$%.4f", cost))
		}
		if err := (qualification{c.name, c.version, c.request.Model, time.Now().UTC(), probes}).save(d.p); err != nil {
			return err
		}
	}
	return nil
}

// qualified says for mola agents and doctor whether live checks back up what
// the adapter promises.
func qualified(q *qualification, now string) string {
	if q == nil {
		return "no: never checked live; mola doctor -live does that"
	}
	return q.String(now)
}
