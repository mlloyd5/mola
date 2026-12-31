// Package engine executes a flow for one event: it walks steps along their
// edges (cycles allowed), renders templates, calls harnesses and scripts, and
// enforces run limits.
package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	mrand "math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

const defaultStepTimeout = 30 * time.Minute

var heartbeat = store.HeartbeatInterval // shorter in tests

type Engine struct {
	Project *config.Project
	Store   *store.Store
	Log     *slog.Logger
	Rand    *mrand.Rand // agent pool sampling; nil = seeded from time
	Settler Settler     // for the tickets of accepted work; can be nil
}

// StepState is what templates see under .Steps.<id> and .Last.
type StepState struct {
	OutputFile string
	Judgment   string
	Scores     []float64
	Best       float64
	HasBest    bool
	Minimize   bool
	Seq        int
	ID         string
	Output     string
	JSON       any // parsed output when the step has output: json
	Exit       int
	Score      float64
	Visits     int
	Cost       float64
	Agent      string // concrete agent a prompt step ran (a pool's chosen arm)
	// Parallel steps (see parallel.go).
	experiment    *store.Experiment
	Branches      []BranchResult
	Winner        int // -1 if none
	WinnerWorkdir string
	WinnerBranch  string
	// select: vote. Agreement is the share of successful branches behind the
	// winning answer (the lowest across vote_fields); Votes has one entry per
	// vote field.
	Agreement   float64
	Votes       map[string]Vote
	WinnerRepos map[string]any // the winner's paths for every repo

	ReviewState // output: review (see review.go)
}

// String makes {{.Steps.foo}} print the output.
func (s *StepState) String() string { return s.Output }

// Context is the data available to every template.
type Context struct {
	Flow      string
	RunID     string
	RunDir    string
	Event     map[string]any
	EventID   string
	Vars      map[string]any
	Steps     map[string]*StepState
	Last      *StepState
	Iteration int // steps executed so far in this run
	// Repos maps each repo in mola.yaml to its path. Inside a parallel branch
	// a writable repo it isolates points at that branch's worktree.
	// The values are strings, but a map[string]string would render a missing
	// one as "", and an empty workdir means the project directory.
	Repos map[string]any
	Cost  float64
	// Hill-climbing state (from score steps).
	Scores  []float64
	Best    float64
	HasBest bool
	// Parallel steps: set only inside a branch / judge prompt.
	Branch     *BranchInfo
	Candidates []BranchResult
}

type stepResult struct {
	output string
	exit   int
	cost   float64
	score  *float64
	next   string
	status string // set to end the run with a specific status (plateau)
	// refused is why a hook sends the step back, "" if none does.
	refused string
}

type runState struct {
	timedOut  atomic.Bool
	taskClass string
	memory    string                 // the flow's memory setting
	denied    atomic.Pointer[error]  // why no call may start any more
	changed   atomic.Pointer[string] // files behind the hooks, edited meanwhile
	flow      *config.Flow
	trust     workspace.Trust   // which Git filters may run
	again     map[string]again  // steps a hook sent back
	retried   map[[2]string]int // by step and hook
	redone    map[string]bool   // steps that ran again after a forbidden change
	ctx       *Context
	noImprov  map[string]int // per score step
	pools     poolRun        // agent pool choices (pool.go)
	review    *review        // while a step with output: review runs

	projectHead string   // the project's commit at the start, for a flow with an accept step
	tips        []string // what every branch and worktree was at then
	accepted    *verdict // what the accept step found good, see accept.go

	start atStart // if the settings let the run deliver work
}

// Run executes flow for ev and returns the finished run record.
func (e *Engine) Run(ctx context.Context, fl *config.Flow, ev event.Event) (*store.Run, error) {
	r, _, err := e.run(ctx, fl, ev, "", nil)
	return r, err
}

// RunStep is Run that also returns the last state of one step, or nil if the
// step never ran.
func (e *Engine) RunStep(ctx context.Context, fl *config.Flow, ev event.Event, step string) (*store.Run, *StepState, error) {
	r, c, err := e.run(ctx, fl, ev, "", nil)
	if c == nil {
		return r, nil, err
	}
	return r, c.Steps[step], err
}

// RunClaim runs fl for a queued event. It calls started, which can be nil, once
// nothing can refuse the run any more.
func (e *Engine) RunClaim(ctx context.Context, fl *config.Flow, c *store.Claim, started func()) (*store.Run, error) {
	r, _, err := e.run(ctx, fl, c.Event, c.Token, started)
	if errors.Is(err, errConfigChanged) {
		// Nothing has started. Keep the event for the restarted Mola.
		err = errors.Join(err, e.Store.Release(context.WithoutCancel(ctx), c, false))
	}
	return r, err
}

func (e *Engine) run(ctx context.Context, fl *config.Flow, ev event.Event, token string, started func()) (*store.Run, *Context, error) {
	if ev.Data == nil {
		ev.Data = map[string]any{}
	}
	evJSON, err := json.Marshal(ev.Data)
	if err != nil {
		return nil, nil, fmt.Errorf("event JSON: %w", err)
	}
	savedEvent, ok := e.Store.Secrets.RedactEvent(string(evJSON))
	if !ok {
		return nil, nil, fmt.Errorf("refusing event: redaction removed the entire payload")
	}
	if err := e.CheckConfig(fl); err != nil {
		return nil, nil, err
	}
	run := &store.Run{Profile: store.Profile{TaskClass: fl.TaskClass, Constraints: fl.Constraints, Description: fl.Description, Holdout: fl.Holdout}, ID: newRunID(), Flow: fl.Name, EventID: ev.ID, Event: savedEvent,
		Outer: os.Getenv("MOLA_RUN_ID"), Status: store.StatusRunning, StartedAt: time.Now()}
	runDir := filepath.Join(e.Project.Settings.StateDir, "runs", run.ID)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := writeArtifact(filepath.Join(runDir, "event.json"), savedEvent); err != nil {
		return nil, nil, err
	}
	lock, err := holdRunLock(ctx, e.Project.Settings.StateDir)
	if err != nil {
		return nil, nil, fmt.Errorf("wait for Mola to update the project's checkout: %w", err)
	}
	defer lock.Close()
	if err := e.Store.StartRun(ctx, run, token); err != nil {
		return nil, nil, err
	}
	if started != nil {
		started()
	}
	log := e.Log.With("flow", fl.Name, "run", run.ID)
	log.Info("run started", "event", ev.ID)

	rs := &runState{taskClass: fl.TaskClass, memory: fl.Memory, flow: fl, again: map[string]again{}, retried: map[[2]string]int{}, redone: map[string]bool{},
		ctx: &Context{Flow: fl.Name, RunID: run.ID, RunDir: runDir, Event: readable(ev.Data).(map[string]any), EventID: ev.ID,
			Vars: fl.Vars, Steps: map[string]*StepState{}, Repos: e.repoPaths()},
		noImprov: map[string]int{},
	}

	if slices.ContainsFunc(fl.Steps, func(st *config.Step) bool { return st.Kind == config.KindAccept }) {
		if rs.projectHead, err = workspace.Head(ctx, e.Project.Dir); err == nil && rs.projectHead != "" {
			rs.tips, err = workspace.Tips(ctx, e.Project.Dir)
		}
		if err != nil {
			rs.projectHead = "" // the accept step fails if it needs it
			log.Warn("find the project's commits", "err", err)
		}
		if e.allowed().Delivers() != config.Never {
			if rs.start, err = e.lookAtStart(ctx, run.StartedAt); err != nil {
				log.Warn("look at origin", "err", err) // the accept step delivers nothing then
			}
		}
	}

	runCtx, stopRun := context.WithCancelCause(ctx)
	defer stopRun(nil)
	if d := fl.Limits.MaxDuration.D(); d > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeoutCause(runCtx, d, fmt.Errorf("max_duration %s exceeded", d))
		defer cancel()
	}

	monitorCtx, stopMonitor := context.WithCancel(runCtx)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		tick := time.NewTicker(heartbeat)
		defer tick.Stop()
		for {
			select {
			case <-monitorCtx.Done():
				return
			case <-tick.C:
				stop, err := e.Store.Heartbeat(monitorCtx, run.ID)
				if err != nil && monitorCtx.Err() == nil {
					log.Warn("heartbeat", "err", err)
				}
				if stop {
					stopRun(errStopped)
				}
			}
		}
	}()
	runErr := e.admit(runCtx, fl, run.ID, ev.Data)
	status := store.StatusFailed
	if runErr == nil {
		status, runErr = e.loop(runCtx, fl, rs, run, log)
	} else if errors.Is(runErr, store.ErrBudget) {
		status = store.StatusLimit
	}
	stopMonitor()
	<-monitorDone
	if runCtx.Err() != nil && runErr == nil {
		status, runErr = store.StatusFailed, runCtx.Err()
	}
	if runErr != nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		status, runErr = store.StatusLimit, fmt.Errorf("max_duration %s exceeded", fl.Limits.MaxDuration.D())
	}
	if errors.Is(context.Cause(runCtx), errStopped) {
		status, runErr = store.StatusFailed, errStopped
	}
	interrupted := runCtx.Err() != nil || errors.Is(runErr, proc.ErrTimeout) || rs.timedOut.Load()
	if interrupted && status == store.StatusSucceeded {
		status, runErr = store.StatusFailed, fmt.Errorf("timed out worker: check effects before retrying")
	}
	// Nothing comes after an accept step. Once it has pushed the work, a stop is
	// too late, and a failed run would have its ticket done again.
	if rs.accepted != nil && rs.accepted.delivery.done() && status != store.StatusSucceeded {
		log.Warn("the work is delivered, so the run succeeded", "ended", runErr)
		status, runErr, interrupted = store.StatusSucceeded, nil, false
	}
	run.Status = status
	var rewards map[int64]float64
	// The daily cap says nothing about the agents of the run that it ends.
	if !interrupted && !fl.Holdout && !errors.Is(runErr, store.ErrDailyCap) {
		rewards = e.rewards(rs, status)
	}
	if runErr != nil {
		run.Error = e.Store.Secrets.Redact(runErr.Error())
	}
	run.CostUSD = rs.ctx.Cost
	run.Steps = rs.ctx.Iteration
	fin := time.Now()
	run.FinishedAt = &fin
	// Record the outcome even if the parent context was cancelled.
	var accepted *store.Acceptance
	if v := rs.accepted; status == store.StatusSucceeded && v != nil {
		accepted = e.acceptance(ctx, rs, v, v.delivery)
	}
	if err := e.Store.Finalize(context.WithoutCancel(ctx), run, rewards, interrupted, accepted); err != nil {
		return run, rs.ctx, err
	}
	lock.Close() // or this run would keep the project's checkout from its own work
	if status == store.StatusSucceeded {
		if accepted != nil {
			e.settle(ctx, accepted)
		}
		if ctx.Err() == nil {
			e.autoPromote(ctx, fl, rs)
		}
	}
	log.Info("run finished", "status", run.Status, "steps", run.Steps, "cost_usd", run.CostUSD, "error", run.Error)
	return run, rs.ctx, nil
}

func (e *Engine) loop(ctx context.Context, fl *config.Flow, rs *runState, run *store.Run, log *slog.Logger) (string, error) {
	cur := fl.Start
	lim := fl.Limits
	for {
		switch cur {
		case config.Done, "":
			return store.StatusSucceeded, nil
		case config.Fail:
			return store.StatusFailed, fmt.Errorf("flow reached fail")
		}
		if lim.MaxSteps > 0 && rs.ctx.Iteration >= lim.MaxSteps {
			return store.StatusLimit, fmt.Errorf("max_steps %d reached before step %s", lim.MaxSteps, cur)
		}
		if lim.MaxCostUSD > 0 && rs.ctx.Cost >= lim.MaxCostUSD {
			return store.StatusLimit, fmt.Errorf("max_cost_usd %.2f reached (spent %.4f) before step %s", lim.MaxCostUSD, rs.ctx.Cost, cur)
		}
		if err := ctx.Err(); err != nil {
			return store.StatusFailed, err
		}
		st := fl.Step(cur)
		state := rs.ctx.Steps[st.ID]
		if state == nil {
			state = &StepState{ID: st.ID, Winner: -1}
			rs.ctx.Steps[st.ID] = state
		}
		if st.MaxVisits > 0 && state.Visits >= st.MaxVisits {
			return store.StatusLimit, fmt.Errorf("step %s hit max_visits %d", st.ID, st.MaxVisits)
		}
		state.Visits++
		rs.ctx.Iteration++
		state.Seq = rs.ctx.Iteration

		started := time.Now()
		if err := e.Store.StartStep(ctx, run.ID, rs.ctx.Iteration, st.ID, st.Kind, state.Visits, started); err != nil {
			return store.StatusFailed, err
		}
		log.Info("step", "step", st.ID, "kind", st.Kind, "visit", state.Visits)
		res, err := e.exec(ctx, fl, st, rs)
		rec := &store.StepRecord{RunID: run.ID, Seq: rs.ctx.Iteration, Step: st.ID, Kind: st.Kind, Status: "ok",
			Judgment: state.Judgment, Next: res.next, Output: res.output, Score: res.score, CostUSD: res.cost, StartedAt: started, FinishedAt: time.Now()}
		if err != nil {
			rec.Status, rec.Error = "error", err.Error()
		} else if res.refused != "" {
			rec.Status, rec.Error = "refused", res.refused
		}
		rs.ctx.Cost += res.cost
		// The retry has the same task, so it sees the same step before it. In a
		// step that loops to itself, that is its own last accepted visit.
		if res.refused != "" && rs.ctx.Last == state {
			accepted := *state
			accepted.Branches = nil // of the refused visit; a parallel step clears them when it starts
			rs.ctx.Last = &accepted
		}
		state.Output, state.Exit, state.Cost = res.output, res.exit, state.Cost+res.cost
		state.JSON = nil
		if st.Output == "json" && err == nil && res.refused == "" {
			v, perr := extractJSON(res.output)
			if perr != nil {
				err = fmt.Errorf("step %s: output is not JSON: %w", st.ID, perr)
				rec.Status, rec.Error = "error", err.Error()
			}
			state.JSON = readable(v)
		}
		if res.score != nil {
			state.Score = *res.score
		}
		if res.refused == "" {
			rs.ctx.Last = state
		}
		state.OutputFile = filepath.Join(rs.ctx.RunDir, fmt.Sprintf("%03d-%s.out", rs.ctx.Iteration, st.ID))
		if writeErr := writeArtifact(state.OutputFile, e.Store.Secrets.RedactJSON(res.output)); writeErr != nil {
			err = errors.Join(err, fmt.Errorf("step output: %w", writeErr))
			rec.Status, rec.Error = "error", err.Error()
		}
		recordCtx := context.WithoutCancel(ctx)
		candidates := e.candidates(ctx, st, state)
		if serr := e.Store.AddStep(recordCtx, rec, candidates...); serr != nil {
			return store.StatusFailed, serr
		}
		for i := range candidates {
			candidates[i].RunID, candidates[i].Seq = run.ID, rec.Seq
		}
		// A persistence failure must never discard the only copy of a candidate.
		e.retireLosers(ctx, state, candidates)
		if rs.timedOut.Load() && err == nil {
			return store.StatusFailed, fmt.Errorf("step %s: worker timed out; check effects before retrying", st.ID)
		}
		if reason := rs.denied.Load(); reason != nil {
			return store.StatusLimit, *reason
		}
		if lim.MaxObjectiveCost > 0 {
			b, berr := e.Store.Budget(recordCtx, run.ID)
			if berr != nil {
				return store.StatusFailed, berr
			}
			if berr = b.Check(); berr != nil {
				return store.StatusLimit, berr
			}
		}
		if err != nil {
			return store.StatusFailed, err
		}
		if lim.MaxCostUSD > 0 && rs.ctx.Cost > lim.MaxCostUSD {
			return store.StatusLimit, fmt.Errorf("max_cost_usd %.2f exceeded (spent %.4f) after step %s", lim.MaxCostUSD, rs.ctx.Cost, st.ID)
		}
		if res.status != "" {
			return res.status, fmt.Errorf("step %s: %s", st.ID, res.status)
		}
		cur = res.next
	}
}

func (e *Engine) exec(ctx context.Context, fl *config.Flow, st *config.Step, rs *runState) (stepResult, error) {
	timeout := st.Timeout.D()
	if st.Output == config.OutputReview {
		return e.execReview(ctx, st, rs, timeout)
	}
	switch st.Kind {
	case config.KindPrompt:
		return e.execPrompt(ctx, st, rs, timeout)
	case config.KindShell:
		r, err := e.script(ctx, st.ID, st.Shell, rs, timeout)
		if err != nil {
			return stepResult{output: r.Stdout}, err
		}
		if r.ExitCode != 0 {
			return stepResult{output: r.Stdout, exit: r.ExitCode},
				fmt.Errorf("step %s: shell exited %d: %s", st.ID, r.ExitCode, e.tail(r.Stderr))
		}
		return stepResult{output: r.Stdout, next: st.Next}, nil
	case config.KindGate:
		r, err := e.script(ctx, st.ID, st.Gate, rs, timeout)
		if err != nil {
			return stepResult{output: r.Stdout}, err
		}
		res := stepResult{output: r.Stdout, exit: r.ExitCode}
		switch r.ExitCode {
		case 0:
			res.next = st.Then
		case 1:
			res.next = st.Else
		default:
			return res, fmt.Errorf("step %s: gate exited %d (0=then, 1=else): %s", st.ID, r.ExitCode, e.tail(r.Stderr))
		}
		return res, nil
	case config.KindScore:
		return e.execScore(ctx, st, rs, timeout)
	case config.KindParallel:
		return e.execParallel(ctx, st, rs, timeout)
	case config.KindAccept:
		return e.execAccept(ctx, st, rs)
	}
	return stepResult{}, fmt.Errorf("step %s: unknown kind %q", st.ID, st.Kind)
}

func (e *Engine) execPrompt(ctx context.Context, st *config.Step, rs *runState, timeout time.Duration) (stepResult, error) {
	src, name, err := e.promptSource(st.ID, st.Prompt, st.PromptFile)
	if err != nil {
		return stepResult{}, err
	}
	r, agentName, err := e.runPrompt(ctx, rs, true, st.ID, st.Agent, src, name, st.Workdir, st.Repos, rs.ctx, e.env(st.ID, rs), timeout)
	if agentName != "" {
		rs.ctx.Steps[st.ID].Agent = agentName
	}
	res := stepResult{output: r.Text, cost: r.CostUSD, next: st.Next}
	if err != nil && rs.retry(st.ID, err) {
		res.next, res.refused = st.ID, err.Error()
		return res, nil
	}
	delete(rs.again, st.ID)
	if err != nil {
		return res, fmt.Errorf("step %s: %w", st.ID, err)
	}
	return res, nil
}

// promptSource returns the template source and name for an inline prompt or
// a prompt file (relative to the project dir).
func (e *Engine) promptSource(stepID, prompt, promptFile string) (src, name string, err error) {
	if promptFile == "" {
		return prompt, stepID, nil
	}
	b, err := os.ReadFile(filepath.Join(e.Project.Dir, promptFile))
	if err != nil {
		return "", "", err
	}
	return string(b), promptFile, nil
}

// runPrompt renders promptSrc against tctx and runs it with the named agent.
// workdirTmpl overrides the agent's workdir; env is extended with the agent's
// env. Pools are resolved to a concrete agent here (sticky reuses the run's
// arm; parallel branches pass sticky=false to pick independently). It returns
// the harness result and the name of the concrete agent that ran. repos are
// the step's attached repos; the agent's own are added to them.
func (e *Engine) runPrompt(ctx context.Context, rs *runState, sticky bool, stepID, poolOrAgent, promptSrc, promptName, workdirTmpl string, repos []string, tctx *Context, env []string, timeout time.Duration) (harness.Result, string, error) {
	agent, agentName, selected, err := e.resolveAgent(ctx, stepID, poolOrAgent, rs, sticky)
	if err != nil {
		return harness.Result{}, "", err
	}
	if selected != nil {
		selected.branch = tctx.Branch
		if tctx.Branch != nil {
			tctx.Branch.pull = selected
		}
	}
	prompt, err := render(promptName, promptSrc, tctx)
	if err != nil {
		return harness.Result{}, agentName, err
	}
	prompt += rs.again[stepID].note()
	if tctx.Branch != nil {
		tctx.Branch.promptHash = digest([]byte(prompt))
	}
	wdTmpl := agent.Workdir
	if workdirTmpl != "" {
		wdTmpl = workdirTmpl
	}
	workdir, err := e.resolveWorkdir(stepID, wdTmpl, tctx)
	if err != nil {
		if selected != nil {
			selected.void, selected.known = true, true // no call, so no cost
		}
		return harness.Result{}, agentName, err
	}
	dirs, writeDirs, err := e.repoDirs(tctx, repos, agent.Repos)
	if err != nil {
		return harness.Result{}, agentName, err
	}
	if agent.ReadOnly() || rs.review != nil {
		writeDirs = nil
	}
	// First of all that looks at the workspace: what a before hook changes or
	// commits is the project's doing, not the agent's.
	hooks := e.callHooks(rs, tctx, stepID, poolOrAgent, agentName, workdir, env)
	if err := hooks.before(ctx); err != nil {
		if selected != nil {
			selected.void, selected.known = true, true // no call, so no cost
		}
		return harness.Result{}, agentName, err
	}
	seen := append([]string{workdir, e.Project.Dir}, dirs...)
	limited := agent.Checked() || rs.review != nil
	if limited {
		seen = append(seen, e.workdirs(rs)...)
	}
	ctx = rs.trust.Begin(ctx, limited, seen...)
	h, err := e.Project.Harness(agent.Harness)
	if err != nil {
		return harness.Result{}, agentName, err
	}
	var reviewed *reviewCall // nil unless the step has output: review
	if rs.review != nil {
		if reviewed, err = rs.review.call(callBranch(tctx)); err != nil {
			return harness.Result{}, agentName, err
		}
		prompt += reviewed.prompt(h)
		if tctx.Branch != nil {
			tctx.Branch.promptHash = digest([]byte(prompt))
		}
	}
	if agent.Isolated() {
		if prompt, err = withGuidance(ctx, workdir, prompt); err != nil {
			return harness.Result{}, agentName, err
		}
		if tctx.Branch != nil {
			tctx.Branch.promptHash = digest([]byte(prompt))
		}
	}
	if timeout == 0 {
		timeout = agent.Timeout.D()
	}
	if timeout == 0 {
		timeout = defaultStepTimeout
	}
	env = append(env[:len(env):len(env)], "MOLA_AGENT="+agentName)
	env = append(append(env, agentEnv(agent)...), e.fixedEnv(rs)...)
	if config.MemoryOff(rs.memory, agent.Memory) {
		env = append(env, "MOLA_MEMORY=off", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}
	var unset []string
	if agent.Access != "" {
		unset = harness.OtherKeys(agent.Harness, agent.EnvPass)
	}
	call := store.Invocation{RunID: tctx.RunID, Seq: tctx.Iteration, Step: stepID, Branch: callBranch(tctx), Agent: agentName, Harness: agent.Harness, Model: agent.Model, PromptHash: digest([]byte(prompt)), AgentHash: e.agentHash(agent)}
	if selected != nil {
		pool := e.Project.Agents[poolOrAgent]
		call.PullID, call.RewardMode, call.CostWeight = selected.id, pool.PoolReward(), pool.CostWeight
		if pool.Reward == config.RewardImprovement || pool.Reward == config.RewardVerified {
			call.Range = pool.RewardRange
			if len(call.Range) == 0 {
				call.Range = []float64{0, 1}
			}
		}
	}
	if e.Project.Settings.Log.SavePrompts() {
		call.Prompt = prompt
	}
	if reason := rs.denied.Load(); reason != nil {
		return harness.Result{}, agentName, *reason
	}
	watched := agent
	if reviewed != nil {
		// A reviewer has no business changing anything, whatever its CLI lets
		// it do.
		if !agent.ReadOnly() {
			watched.Access = harness.AccessRead
		}
		if err := e.startReport(ctx, reviewed, callBranch(tctx), agentName, workdir); err != nil {
			if selected != nil {
				selected.void, selected.known = true, true // no call, so no cost
			}
			return harness.Result{}, agentName, err
		}
	}
	snap, err := e.watch(ctx, watched, workdir, dirs, writeDirs)
	if err != nil {
		return harness.Result{}, agentName, err
	}
	call = e.reservation(call, agent)
	if err = e.Store.StartInvocation(ctx, call); err != nil {
		if errors.Is(err, store.ErrBudget) || errors.Is(err, store.ErrDailyCap) {
			err = e.refused(err, call, rs)
			rs.denied.Store(&err)
		}
		return harness.Result{}, agentName, err
	}
	req := harness.Request{Prompt: prompt, Model: agent.Model, Args: agent.Args, Workdir: workdir, Dirs: dirs, WriteDirs: writeDirs, Env: env, Unset: unset, Timeout: timeout,
		Policy: agent.ForHarness(), Price: e.Project.Price(agent), Redact: e.Store.Secrets.Redact}
	if reviewed != nil {
		reviewed.request(&req)
	}
	r, err := h.Run(ctx, req)
	call.Cost, call.Known, call.Estimated, call.Input, call.Output, call.CacheRead = r.CostUSD, r.CostKnown, r.CostEstimated, r.InputTokens, r.OutputTokens, r.CacheReadTokens
	call.SessionID, call.Turns, call.Denials = r.SessionID, r.Turns, r.Denials
	r.Outcome, r.Detail = callOutcome(ctx, r, err, timeout)
	timedOut := r.Outcome == harness.Timeout
	var own []string
	if tctx.Branch != nil && reviewed == nil && e.confined(agent, workdir) {
		own = tctx.Branch.worktrees
	}
	unchanged, err := checkWorkspace(ctx, snap, agent.Access, own, &r, err)
	// After a timeout the run stops, because nobody knows what the agent was in
	// the middle of. A reviewer that certainly changed nothing is only
	// incomplete.
	if timedOut && (reviewed == nil || !unchanged) {
		rs.timedOut.Store(true)
	}
	if reviewed != nil {
		err = reviewed.check(ctx, dirs, &r, err)
	}
	call.Outcome, call.Detail = string(r.Outcome), r.Detail
	if selected != nil {
		selected.cost, selected.known = call.Cost, call.Known
	}
	if saveErr := e.Store.EndInvocation(context.WithoutCancel(ctx), call); saveErr != nil {
		err = errors.Join(err, saveErr)
	}
	if err == nil {
		err = hooks.after(ctx, r.Text)
		if selected != nil {
			selected.void = undecided(err)
		}
	}
	return r, agentName, err
}

// judgeBranch is the branch index recorded for a judge's call.
const judgeBranch = -2

// callBranch is a call's branch index in the store, -1 for an ordinary prompt.
func callBranch(tctx *Context) int {
	switch {
	case tctx.Branch != nil:
		return tctx.Branch.Index
	case tctx.Candidates != nil:
		return judgeBranch
	}
	return -1
}

func agentEnv(a config.Agent) []string {
	var env []string
	for k, v := range a.Env {
		env = append(env, k+"="+v)
	}
	return env
}

// errNoWorkdir is what resolveWorkdir returns for a template that gives nothing.
var errNoWorkdir = errors.New("gave an empty path, so there is nowhere to work. .WinnerWorkdir, for example, is empty if a parallel step has no winner")

// resolveWorkdir renders a workdir template; no template means the project dir and
// relative paths are relative to it.
func (e *Engine) resolveWorkdir(stepID, wdTmpl string, tctx *Context) (string, error) {
	if wdTmpl == "" {
		return e.Project.Dir, nil
	}
	wd, err := render(stepID+".workdir", wdTmpl, tctx)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	if wd = strings.TrimSpace(wd); wd == "" {
		return "", fmt.Errorf("workdir: the template %q %w", wdTmpl, errNoWorkdir)
	}
	if wd = expandHome(wd); !filepath.IsAbs(wd) {
		wd = filepath.Join(e.Project.Dir, wd)
	}
	return wd, nil
}

// workdirs lists the directories that any step of the flow may use, as far as
// that can be told now. A template can need the result of an earlier step.
func (e *Engine) workdirs(rs *runState) []string {
	var dirs []string
	for _, r := range e.Project.Repos {
		dirs = append(dirs, r.Path)
	}
	add := func(st *config.Step, agent, tmpl string, tctx *Context) {
		for _, name := range append([]string{agent}, e.Project.Agents[agent].Pool...) {
			if dir, err := e.resolveWorkdir(st.ID, cmp.Or(tmpl, e.Project.Agents[name].Workdir), tctx); err == nil {
				dirs = append(dirs, dir)
			}
		}
	}
	for _, st := range rs.flow.Steps {
		add(st, st.Agent, st.Workdir, rs.ctx)
		if st.Accept != nil {
			add(st, "", st.Accept.Workdir, rs.ctx)
		}
		if pa := st.Parallel; pa != nil {
			add(st, pa.Judge, "", rs.ctx)
			for i, b := range pa.Resolved() {
				add(st, b.Agent, b.Workdir, e.branchContext(rs.ctx, &BranchInfo{Index: i, Agent: b.Agent}))
			}
		}
	}
	return dirs
}

func (e *Engine) execScore(ctx context.Context, st *config.Step, rs *runState, timeout time.Duration) (stepResult, error) {
	c := rs.ctx
	objective := c.Steps[st.ID]
	// During the command and until the next score step, expose this
	// objective's history. Other objectives remain under .Steps.
	c.Scores, c.Best, c.HasBest = objective.Scores, objective.Best, objective.HasBest
	r, err := e.script(ctx, st.ID, st.Score, rs, timeout)
	res := stepResult{output: r.Stdout, exit: r.ExitCode}
	if err != nil {
		return res, err
	}
	if r.ExitCode != 0 {
		return res, fmt.Errorf("step %s: score exited %d: %s", st.ID, r.ExitCode, e.tail(r.Stderr))
	}
	score, err := parseScore(r.Stdout)
	if err != nil {
		return res, fmt.Errorf("step %s: %w", st.ID, err)
	}
	res.score = &score
	better := func(a, b float64) bool {
		if st.Minimize {
			return a < b
		}
		return a > b
	}
	improved := !c.HasBest || better(score, c.Best)
	regressed := c.HasBest && better(c.Best, score)
	c.Scores = append(c.Scores, score)
	if improved {
		c.Best, c.HasBest = score, true
		rs.noImprov[st.ID] = 0
	} else {
		rs.noImprov[st.ID]++
	}
	objective.Scores, objective.Best, objective.HasBest, objective.Minimize = c.Scores, c.Best, c.HasBest, st.Minimize
	if st.Goal != "" {
		op, target, _ := config.ParseGoal(st.Goal)
		if meets(score, op, target) {
			res.next = st.Then
			return res, nil
		}
	}
	if st.Patience > 0 && rs.noImprov[st.ID] >= st.Patience {
		if st.Plateau != "" {
			res.next = st.Plateau
		} else {
			res.status = store.StatusPlateau
		}
		return res, nil
	}
	if regressed && st.Regress != "" {
		res.next = st.Regress
		return res, nil
	}
	res.next = st.Else
	return res, nil
}

// script renders cmd and runs it via sh -c in the project dir.
func (e *Engine) script(ctx context.Context, stepID, cmdTmpl string, rs *runState, timeout time.Duration) (proc.Result, error) {
	cmd, err := render(stepID, cmdTmpl, rs.ctx)
	if err != nil {
		return proc.Result{}, fmt.Errorf("step %s: %w", stepID, err)
	}
	if timeout == 0 {
		timeout = defaultStepTimeout
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: "sh", Args: []string{"-c", cmd}, Dir: e.Project.Dir, Env: e.env(stepID, rs), Timeout: timeout})
	if err != nil {
		return r, fmt.Errorf("step %s: %w", stepID, err)
	}
	return r, nil
}

// Callers redact data first. Never follow a pre-existing output symlink or reuse stale evidence.
func writeArtifact(path, data string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(data)
	return errors.Join(err, f.Close())
}

// maxEnvEvent is the largest event passed as MOLA_EVENT. The system refuses
// to start a process whose arguments and environment are too large: on Linux
// 128 KB for any one string, on macOS 1 MB for all of them.
const maxEnvEvent = 64 << 10

// fixedEnv is what an agent's env in mola.yaml can't change. A mola that the
// agent starts must know that it is inside this run, and must find the same
// settings, also if the agent has a HOME of its own: with others it would have
// no daily cap.
func (e *Engine) fixedEnv(rs *runState) []string {
	return []string{"MOLA_RUN_ID=" + rs.ctx.RunID, "MOLA_PROJECT=" + e.Project.Dir, "MOLA_SETTINGS=" + e.Project.SettingsForAgents()}
}

// env exposes run state to scripts and agents.
func (e *Engine) env(stepID string, rs *runState) []string {
	c := rs.ctx
	ev, _ := json.Marshal(c.Event)
	if len(ev) > maxEnvEvent {
		ev = nil // set but empty, or an outer run's event would show through
	}
	env := []string{
		"MOLA_FLOW=" + c.Flow,
		"MOLA_RUN_ID=" + c.RunID,
		// mola ticket finds the scheduler's store from a worktree or any workdir.
		"MOLA_PROJECT=" + e.Project.Dir,
		"MOLA_RUN_DIR=" + c.RunDir,
		"MOLA_STEP=" + stepID,
		"MOLA_EVENT_ID=" + c.EventID,
		"MOLA_EVENT=" + string(ev),
		"MOLA_EVENT_FILE=" + filepath.Join(c.RunDir, "event.json"),
		"MOLA_ITERATION=" + strconv.Itoa(c.Iteration),
		"MOLA_COST_USD=" + strconv.FormatFloat(c.Cost, 'f', -1, 64),
	}
	// Lets scripts call "$MOLA_BIN" scan without mola on PATH.
	if bin, err := os.Executable(); err == nil {
		env = append(env, "MOLA_BIN="+bin)
	}
	// A relative path would lead a mola that a step starts to another file, and
	// to no daily cap. The settings are next to the project list.
	for _, name := range []string{"MOLA_SETTINGS", "MOLA_PROJECTS"} {
		if v := os.Getenv(name); v != "" && !filepath.IsAbs(v) {
			if abs, err := filepath.Abs(v); err == nil {
				env = append(env, name+"="+abs)
			}
		}
	}
	if c.Last != nil {
		env = append(env, "MOLA_LAST_STEP="+c.Last.ID, "MOLA_LAST_OUTPUT_FILE="+c.Last.OutputFile)
	}
	env = append(env, repoEnv(c.Repos)...)
	if config.MemoryOff(rs.memory, "") {
		env = append(env, "MOLA_MEMORY=off")
	}
	if c.HasBest {
		env = append(env, "MOLA_BEST_SCORE="+strconv.FormatFloat(c.Best, 'f', -1, 64))
	}
	return env
}

func meets(v float64, op string, t float64) bool {
	switch op {
	case ">=":
		return v >= t
	case "<=":
		return v <= t
	case ">":
		return v > t
	case "<":
		return v < t
	case "==":
		return v == t
	}
	return false
}

// parseScore accepts a bare number on the last non-empty line or a JSON
// object with a "score" field.
func parseScore(out string) (float64, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if v, err := strconv.ParseFloat(last, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		return v, nil
	}
	var obj struct {
		Score *float64 `json:"score"`
	}
	if err := json.Unmarshal([]byte(last), &obj); err == nil && obj.Score != nil {
		return *obj.Score, nil
	}
	return 0, fmt.Errorf("score output must end with a number or {\"score\": n}, got %q", last)
}

// extractJSON parses s as JSON, falling back to a ```json fenced block or the
// outermost {...} / [...] span (agents like to wrap JSON in prose).
func extractJSON(s string) (any, error) {
	var v any
	t := strings.TrimSpace(s)
	if err := json.Unmarshal([]byte(t), &v); err == nil {
		return v, nil
	}
	if i := strings.Index(t, "```json"); i >= 0 {
		rest := t[i+7:]
		if j := strings.Index(rest, "```"); j >= 0 {
			if err := json.Unmarshal([]byte(strings.TrimSpace(rest[:j])), &v); err == nil {
				return v, nil
			}
		}
	}
	for _, p := range [][2]string{{"{", "}"}, {"[", "]"}} {
		i, j := strings.Index(t, p[0]), strings.LastIndex(t, p[1])
		if i >= 0 && j > i {
			if err := json.Unmarshal([]byte(t[i:j+1]), &v); err == nil {
				return v, nil
			}
		}
	}
	return nil, errors.New("no JSON value found")
}

// tail redacts before cutting, so a cut can't leave part of a secret behind.
func (e *Engine) tail(s string) string {
	s = e.Store.Secrets.Redact(strings.TrimSpace(s))
	if len(s) > 1000 {
		return "…" + s[len(s)-1000:]
	}
	return s
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func newRunID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}
