package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/workspace"
)

// watch records what the agent must leave alone, before its call starts. It
// returns nil if the agent has no such limit. dirs are the attached repos and
// write those of them the agent may change.
func (e *Engine) watch(ctx context.Context, a config.Agent, workdir string, dirs, write []string) (*workspace.Snapshot, error) {
	if !a.Checked() {
		return nil, nil
	}
	r := workspace.Rules{Project: e.Project.Dir, State: e.Project.Settings.StateDir, Workdir: workdir, Protect: a.Protect}
	if a.Access != "" {
		r.Control = e.Project.ControlFiles()
		if file := e.Project.SettingsFile(); file != "" {
			r.Files = []string{file}
		}
	}
	if a.ReadOnly() {
		r.Frozen = []workspace.Frozen{{Dir: workdir, Whole: true, Refs: true}}
	} else {
		r.Write = append([]string{workdir}, write...)
	}
	if a.ReadOnly() || a.Access == harness.AccessEdit {
		for _, dir := range dirs {
			if !slices.Contains(write, dir) {
				r.Frozen = append(r.Frozen, workspace.Frozen{Dir: dir, Refs: a.ReadOnly()})
			}
		}
	}
	// A worktree separates the agent's changes only if it stays in there.
	if e.confined(a, workdir) {
		r.Frozen = append(r.Frozen, workspace.Frozen{Dir: r.Project, Whole: true})
	}
	snap, err := workspace.Take(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("the call did not start, because Mola could not record the workspace first: %w", err)
	}
	return snap, nil
}

// confined reports whether the project's own checkout is compared after a call,
// because the agent has no business outside its worktree.
func (e *Engine) confined(a config.Agent, workdir string) bool {
	return a.Access == harness.AccessEdit && workspace.Within(e.Project.Settings.StateDir, workdir)
}

// checkWorkspace compares the workspace with the snapshot after a call,
// however the call ended. A forbidden change becomes the call's outcome; how
// the call itself ended stays in the detail and in the error. unchanged is true
// only if Mola could compare everything the agent must leave alone. own are the
// worktrees that Mola made for this call, if a change in there can be left behind.
func checkWorkspace(ctx context.Context, snap *workspace.Snapshot, access string, own []string, r *harness.Result, err error) (unchanged bool, _ error) {
	if snap == nil {
		return false, err
	}
	changes, inside, checkErr := snap.ChangesIn(context.WithoutCancel(ctx), own)
	if checkErr != nil && len(changes) == 0 {
		checkErr = fmt.Errorf("Mola could not check the workspace after the call: %w", checkErr)
		if r.Outcome == harness.OK {
			r.Outcome, r.Detail = harness.Failed, checkErr.Error()
		}
		return false, errors.Join(err, checkErr)
	}
	if len(changes) == 0 {
		return snap.Covers(), err
	}
	why := describe(changes, access)
	if checkErr != nil {
		why += fmt.Sprintf(". There may be more, since Mola could not check all of the workspace: %v", checkErr)
	}
	if r.Outcome != harness.OK {
		r.Detail = strings.TrimSuffix(fmt.Sprintf("%s. The call itself ended as %s: %s", why, r.Outcome, r.Detail), ": ")
	} else {
		r.Detail = why
	}
	r.Outcome = harness.Violation
	if err != nil {
		return false, &violation{fmt.Errorf("%s. The call itself failed: %w", why, err), inside}
	}
	return false, &violation{errors.New(why), inside}
}

// maxListed bounds how many paths of one kind an error names.
const maxListed = 20

func describe(changes []workspace.Change, access string) string {
	names := map[string]string{
		workspace.ChangeProtected: "protected files",
		workspace.ChangeControl:   "control files",
		workspace.ChangeFrozen:    "read-only for this agent",
	}
	switch access {
	case harness.AccessEdit:
	case harness.AccessNone, harness.AccessRead:
		names[workspace.ChangeFrozen] = "although access is " + access
	default:
		names[workspace.ChangeFrozen] = "although a reviewer must not change anything"
	}
	return "changed during the call, by the agent or by something else (nothing was reverted): " + listChanges(changes, names)
}

// listChanges lists the paths of each kind, after the kind's name.
func listChanges(changes []workspace.Change, names map[string]string) string {
	var parts []string
	for _, kind := range []string{workspace.ChangeProtected, workspace.ChangeControl, workspace.ChangeFrozen} {
		var paths []string
		for _, c := range changes {
			if c.Kind == kind {
				paths = append(paths, c.Path)
			}
		}
		if len(paths) == 0 {
			continue
		}
		list := strings.Join(paths[:min(len(paths), maxListed)], ", ")
		if more := len(paths) - maxListed; more > 0 {
			list += fmt.Sprintf(" and %d more", more)
		}
		parts = append(parts, names[kind]+": "+list)
	}
	return strings.Join(parts, "; ")
}

// withGuidance puts the project's committed guidance in front of a prompt for
// an agent whose CLI is told not to read the repository's own files.
func withGuidance(ctx context.Context, workdir, prompt string) (string, error) {
	name, text, err := workspace.Guidance(ctx, workdir)
	if err != nil {
		return "", fmt.Errorf("project guidance: %w", err)
	}
	if text == "" {
		return prompt, nil
	}
	return fmt.Sprintf("# Project guidance\n\nThis is the project's own guidance, from %s in its last commit. The task follows it.\n\n<project-guidance>\n%s\n</project-guidance>\n\n# Task\n\n%s",
		name, strings.TrimSpace(text), prompt), nil
}
