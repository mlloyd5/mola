// Command board compares three ways to share out work: a fixed split, claims
// on the message board, and claims with messages. See README.md.
//
// It calls real models, so it needs -max-usd, and starts no run that could end
// above it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mlloyd5/mola/evals/board/tasks"
)

const (
	workers  = 3
	callUSD  = 0.05 // limits.usd in project/mola.yaml, and what a last reply can add
	runUSD   = workers * callUSD
	perPiece = 24 // hidden tests
	testSeed = 20261231
	seed     = 1 // of the samples
)

var arms = []string{"split", "claims", "board"}

type Call struct {
	Branch    int     `json:"branch"`
	Outcome   string  `json:"outcome"`
	Detail    string  `json:"detail"`
	Turns     int     `json:"turns"`
	CostUSD   float64 `json:"cost_usd"`
	CostKnown int     `json:"cost_known"`
	Input     int     `json:"input_tokens"`
	Output    int     `json:"output_tokens"`
	CacheRead int     `json:"cache_read_tokens"`
	Denials   int     `json:"denials"`
}

type Result struct {
	Task      string             `json:"task"`
	Arm       string             `json:"arm"`
	Repeat    int                `json:"repeat"`
	Run       string             `json:"run"`
	Score     float64            `json:"score"`  // share of all hidden tests that pass
	Pieces    map[string]float64 `json:"pieces"` // the same for each piece
	Twice     int                `json:"twice"`  // pieces that more than one worker wrote
	Seconds   float64            `json:"seconds"`
	CostUSD   float64            `json:"cost_usd"` // a call of unknown cost counts as its limit
	Calls     []Call             `json:"calls"`
	Messages  int                `json:"messages"` // without those of finished pieces
	Invalid   string             `json:"invalid,omitempty"`
	Project   string             `json:"project"`
	StartedAt time.Time          `json:"started_at"`
}

type runner struct {
	dir, bin, source string
	env              []string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "board:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	dir := flag.String("dir", "", "where to keep projects and results.jsonl. An existing one is continued")
	repeats := flag.Int("repeats", 1, "runs of each task and version")
	only := flag.String("tasks", "", "comma-separated tasks; all if empty")
	maxUSD := flag.Float64("max-usd", 0, "start no run that could end above this total, with everything already in -dir")
	report := flag.Bool("report", false, "only print the results so far")
	flag.Parse()
	if *dir == "" || flag.NArg() > 0 {
		return errors.New("want -dir, and no other arguments")
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	file := filepath.Join(abs, "results.jsonl")
	results, err := load(file)
	if err != nil {
		return err
	}
	if *report {
		fmt.Print(Report(results))
		return nil
	}
	if *maxUSD <= 0 {
		return errors.New("this calls real models: say what it may cost with -max-usd")
	}
	r := &runner{dir: abs, bin: filepath.Join(abs, "bin"), source: "project"}
	plan, err := schedule(*only, *repeats)
	if err != nil {
		return err
	}
	if err := r.build(ctx); err != nil {
		return err
	}
	if err := r.signedIn(ctx); err != nil {
		return err
	}
	results, err = r.all(ctx, file, results, plan, *maxUSD)
	if err != nil {
		return err
	}
	fmt.Print(Report(results))
	return nil
}

// all does the runs of the plan that results doesn't have yet. Each is in file
// at the most it can cost before it starts, and that line counts until there is
// a result. So its cost isn't lost, however it ends.
func (r *runner) all(ctx context.Context, file string, results, plan []Result, maxUSD float64) ([]Result, error) {
	for _, p := range plan {
		if slices.ContainsFunc(results, func(x Result) bool {
			return x.Task == p.Task && x.Arm == p.Arm && x.Repeat == p.Repeat && x.Invalid == ""
		}) {
			continue
		}
		if spent, ok := affordable(results, maxUSD); !ok {
			fmt.Printf("stopped: $%.2f spent, and another run could end above $%.2f\n", spent, maxUSD)
			break
		}
		dir, err := r.project(ctx, p)
		if err != nil {
			return results, err
		}
		p.Project, p.StartedAt = dir, time.Now()
		start := p
		start.CostUSD, start.Invalid = runUSD, "it didn't finish, so it counts at its limit"
		if err := save(file, start); err != nil {
			return results, err
		}
		res, err := r.one(ctx, p)
		if err != nil {
			return append(results, start), fmt.Errorf("the run in %s didn't finish and counts as $%.2f: %w", dir, runUSD, err)
		}
		results = append(results, res)
		if err := save(file, res); err != nil {
			return results, err
		}
		fmt.Printf("%s %s %d: score %.2f, $%.3f, %.0fs %s\n", res.Task, res.Arm, res.Repeat, res.Score, res.CostUSD, res.Seconds, res.Invalid)
		if res.Invalid != "" {
			return results, fmt.Errorf("a run isn't usable: %s; look at %s before you go on", res.Invalid, res.Project)
		}
	}
	return results, nil
}

// affordable reports what was spent, and whether one more run in which every
// call reaches its limit stays within most. A call can end slightly above its
// limit, because the CLI checks it after each reply.
func affordable(results []Result, most float64) (spent float64, ok bool) {
	for _, x := range results {
		spent += x.CostUSD
	}
	return spent, spent+runUSD <= most
}

// signedIn fails if the CLI, started as the workers start it, has no account.
func (r *runner) signedIn(ctx context.Context) error {
	out, err := r.command(ctx, r.dir, "claude", "auth", "status")
	var status struct{ LoggedIn bool }
	if json.Unmarshal(out, &status) == nil && status.LoggedIn {
		return nil
	}
	return errors.Join(errors.New("Claude Code isn't signed in: run claude auth login first. Nothing was started"), err)
}

// schedule mixes tasks and versions, so that a change in speed or load over
// time doesn't fall on one version. Each repeat has every combination once.
func schedule(only string, repeats int) ([]Result, error) {
	names := strings.Split(only, ",")
	if only == "" {
		names = nil
		for _, t := range tasks.All {
			names = append(names, t.Name)
		}
	}
	rnd := rand.New(rand.NewPCG(testSeed, 0))
	var out []Result
	for i := range repeats {
		var block []Result
		for _, name := range names {
			if _, err := tasks.Find(name); err != nil {
				return nil, err
			}
			for _, a := range arms {
				block = append(block, Result{Task: name, Arm: a, Repeat: i + 1})
			}
		}
		rnd.Shuffle(len(block), func(i, j int) { block[i], block[j] = block[j], block[i] })
		out = append(out, block...)
	}
	return out, nil
}

func (r *runner) build(ctx context.Context) error {
	r.env = nil
	// Nothing of a Claude session that started this, and no API key, so that
	// the CLI uses its own sign-in.
	for _, k := range []string{"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "SHELL"} {
		if v, ok := os.LookupEnv(k); ok {
			r.env = append(r.env, k+"="+v)
		}
	}
	r.env = append(r.env, "PATH="+r.bin+string(os.PathListSeparator)+os.Getenv("PATH"), "MOLA_PROJECTS="+filepath.Join(r.dir, "projects.yaml"))
	if err := os.MkdirAll(r.bin, 0o755); err != nil {
		return err
	}
	builds := [][]string{{"build", "-o", filepath.Join(r.bin, "mola"), "../../cmd/mola"}}
	for _, t := range tasks.All {
		builds = append(builds, []string{"build", "-trimpath", "-ldflags", "-s -w -X main.task=" + t.Name, "-o", filepath.Join(r.dir, "legacy-"+t.Name), "./legacy"})
	}
	for _, args := range builds {
		if out, err := exec.CommandContext(ctx, "go", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("go %v: %w\n%s", args, err, out)
		}
	}
	return nil
}

// project makes a new Git repository for one run.
func (r *runner) project(ctx context.Context, p Result) (string, error) {
	t, err := tasks.Find(p.Task)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(r.dir, "projects", fmt.Sprintf("%s-%s-%d-%d", p.Task, p.Arm, p.Repeat, time.Now().Unix()))
	if err := os.MkdirAll(filepath.Join(dir, "samples"), 0o755); err != nil {
		return "", err
	}
	if err := os.CopyFS(dir, os.DirFS(r.source)); err != nil {
		return "", err
	}
	files := t.Samples(seed)
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, "samples", name), []byte(text), 0o644); err != nil {
			return "", err
		}
	}
	program, err := os.ReadFile(filepath.Join(r.dir, "legacy-"+t.Name))
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "legacy"), program, 0o755)
	}
	if err == nil {
		for _, a := range arms {
			err = errors.Join(err, addVars(filepath.Join(dir, "flows", a+".yaml"), t))
		}
	}
	if err != nil {
		return "", err
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."},
		{"-c", "user.name=Demo", "-c", "user.email=demo@example.invalid", "commit", "-q", "-m", "Start"}} {
		if _, err := r.command(ctx, dir, "git", args...); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// addVars adds what the prompts say about the task.
func addVars(file string, t tasks.Task) error {
	var about strings.Builder
	about.WriteString("Rebuild a program of which only the binary is left. " + t.About + " Its commands:")
	var names []string
	for _, c := range t.Commands {
		about.WriteString(" " + c.Name + ": " + c.About)
		names = append(names, c.Name)
	}
	b, err := json.Marshal(map[string]string{"task": about.String(),
		"first": strings.Join(names[:3], ", "), "second": strings.Join(names[3:6], ", "), "third": strings.Join(names[6:], ", "), "names": strings.Join(names, " ")})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "\nvars: %s\n", b)
	return errors.Join(err, f.Close())
}

func (r *runner) command(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if path := filepath.Join(r.bin, name); name == "mola" {
		name = path
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, r.env
	// Killed, mola would leave its agents running. Asked to stop, it stops them.
	// In a group of its own it is asked once, also after Ctrl-C.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Minute
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%s %s: %w\n%s", filepath.Base(name), strings.Join(args, " "), err, stderr.String())
	}
	return out, err
}

// one does the run of p in its project.
func (r *runner) one(ctx context.Context, p Result) (Result, error) {
	dir := p.Project
	// The run fails if every worker reached its limit. What they wrote counts.
	_, runErr := r.command(ctx, dir, "mola", "run", p.Arm)
	p.Seconds = time.Since(p.StartedAt).Seconds()
	if err := r.query(dir, "SELECT branch,outcome,detail,turns,cost_usd,cost_known,input_tokens,output_tokens,cache_read_tokens,CASE WHEN json_valid(denials) THEN json_array_length(denials) ELSE 0 END denials FROM calls ORDER BY branch", &p.Calls); err != nil {
		return p, errors.Join(runErr, err)
	}
	var runs []struct {
		ID string `json:"run_id"`
	}
	var messages []struct {
		N int `json:"n"`
	}
	if err := errors.Join(r.query(dir, "SELECT run_id FROM runs", &runs),
		r.query(dir, "SELECT count(*) n FROM messages WHERE kind!='result'", &messages)); err != nil {
		return p, err
	}
	if len(runs) != 1 || len(p.Calls) != workers {
		return p, fmt.Errorf("%d runs and %d calls in %s: %w", len(runs), len(p.Calls), dir, runErr)
	}
	p.Run, p.Messages = runs[0].ID, messages[0].N
	for _, c := range p.Calls {
		if c.CostKnown == 0 {
			c.CostUSD = max(c.CostUSD, callUSD)
		}
		p.CostUSD += c.CostUSD
		// Reaching a limit is a result. A CLI that didn't work isn't.
		if !slices.Contains([]string{"ok", "limit_cost", "limit_turns", "timeout"}, c.Outcome) {
			p.Invalid = fmt.Sprintf("worker %d ended as %s: %s", c.Branch, c.Outcome, c.Detail)
		}
	}
	t, err := tasks.Find(p.Task)
	if err != nil {
		return p, err
	}
	out := filepath.Join(dir, "pieces")
	if p.Twice, err = collect(filepath.Join(dir, ".mola", "runs", p.Run, "worktrees"), out, t); err != nil {
		return p, err
	}
	p.Pieces, p.Score, err = Score(ctx, out, t.Cases(testSeed, perPiece))
	return p, err
}

func (r *runner) query(dir, q string, rows any) error {
	out, err := r.command(context.Background(), dir, "mola", "memory", "query", "-json", q)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, &struct{ Rows any }{rows})
}

// collect copies each piece from the worktree of the worker that wrote it. If
// several did, the one saved last counts, as when each saves over the other.
func collect(worktrees, out string, t tasks.Task) (twice int, err error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return 0, err
	}
	for _, c := range t.Commands {
		found, err := filepath.Glob(filepath.Join(worktrees, "*", "out", c.Name+".py"))
		if err != nil {
			return 0, err
		}
		var last fs.FileInfo
		var text []byte
		for _, f := range found {
			info, err := os.Lstat(f)
			if err != nil {
				return 0, err
			}
			if !info.Mode().IsRegular() || last != nil && info.ModTime().Before(last.ModTime()) {
				continue
			}
			if text, err = os.ReadFile(f); err != nil {
				return 0, err
			}
			last = info
		}
		if len(found) > 1 {
			twice++
		}
		if last != nil {
			if err := os.WriteFile(filepath.Join(out, c.Name+".py"), text, 0o644); err != nil {
				return 0, err
			}
		}
	}
	return twice, nil
}

// Score runs a copy of each piece on the hidden tests, in an empty directory.
// The program isn't there, nor next to the piece.
func Score(ctx context.Context, dir string, cases []tasks.Case) (map[string]float64, float64, error) {
	temp, err := os.MkdirTemp("", "board-score")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(temp)
	empty, copies := filepath.Join(temp, "empty"), filepath.Join(temp, "pieces")
	if err := errors.Join(os.Mkdir(empty, 0o755), os.CopyFS(copies, os.DirFS(dir))); err != nil {
		return nil, 0, err
	}
	ok := make([]bool, len(cases))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, c := range cases {
		file := filepath.Join(copies, c.Command+".py")
		if _, err := os.Stat(file); err != nil {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			one, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(one, "sh", "-c", `ulimit -t 5; exec python3 -I "$0"`, file)
			cmd.Dir, cmd.Env = empty, []string{"PATH=" + os.Getenv("PATH"), "PYTHONIOENCODING=utf-8", "PYTHONDONTWRITEBYTECODE=1"}
			cmd.Stdin, cmd.WaitDelay = strings.NewReader(c.In), time.Second
			out, err := cmd.Output()
			ok[i] = err == nil && string(out) == c.Want
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	pieces, n, all := map[string]float64{}, map[string]float64{}, 0.0
	for i, c := range cases {
		n[c.Command]++
		pieces[c.Command] += 0
		if ok[i] {
			pieces[c.Command]++
			all++
		}
	}
	for name := range pieces {
		pieces[name] /= n[name]
	}
	return pieces, all / float64(len(cases)), nil
}

// load reads the runs. The last line of a project counts: the one before it was
// written when its run started.
func load(file string) ([]Result, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Result
	for l := range bytes.Lines(b) {
		var r Result
		if err := json.Unmarshal(l, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if i := slices.IndexFunc(out, func(x Result) bool { return x.Project == r.Project }); i >= 0 {
			out[i] = r
		} else {
			out = append(out, r)
		}
	}
	return out, nil
}

func save(file string, r Result) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// Report is the mean of each task and version. Unusable runs only add to the
// cost at the end.
func Report(results []Result) string {
	var b strings.Builder
	fmt.Fprintln(&b, "TASK    VERSION  RUNS  SCORE  LOWEST  HIGHEST  COST    TIME  AT LIMIT  TWICE  MESSAGES")
	total := 0.0
	for _, r := range results {
		total += r.CostUSD
	}
	for _, t := range tasks.All {
		for _, a := range arms {
			var n, score, cost, secs, limit, twice, messages float64
			low, high := 1.0, 0.0
			for _, r := range results {
				if r.Task != t.Name || r.Arm != a || r.Invalid != "" {
					continue
				}
				n++
				score, cost, secs = score+r.Score, cost+r.CostUSD, secs+r.Seconds
				low, high = min(low, r.Score), max(high, r.Score)
				twice, messages = twice+float64(r.Twice), messages+float64(r.Messages)
				for _, c := range r.Calls {
					if c.Outcome != "ok" {
						limit++
					}
				}
			}
			if n > 0 {
				fmt.Fprintf(&b, "%-7s %-8s %4.0f  %5.2f  %6.2f  %7.2f  $%.3f  %3.0fs  %8.1f  %5.1f  %8.1f\n", t.Name, a, n, score/n, low, high, cost/n, secs/n, limit/n, twice/n, messages/n)
			}
		}
	}
	fmt.Fprintf(&b, "spent: $%.2f\n", total)
	return b.String()
}
