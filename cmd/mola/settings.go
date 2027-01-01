package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

// needsSettings lists the commands that start work, or that are about the
// settings. The others go on with everything off if settings.yaml has a mistake.
func needsSettings(cmd string, args []string) bool {
	switch cmd {
	case "run", "poll", "serve", "triage", "validate", "settings":
		return true
	case "ticket", "plan":
		return len(args) > 0 && args[0] == "start"
	}
	return false
}

// checkSettings reads settings.yaml once for a command, and stops one that
// needs it if there is a mistake.
func checkSettings(p *config.Project, scan *secret.Scanner, cmd string, args []string) error {
	err := p.CheckSettings()
	if asksHelp(args) {
		return nil
	}
	if p.SettingsFile() == "" && cmd != "validate" && needsSettings(cmd, args) { // validate says it itself
		fmt.Fprintln(os.Stderr, "warning: "+config.NoSettingsFile)
	}
	if err == nil {
		return nil
	}
	if needsSettings(cmd, args) {
		return err
	}
	fmt.Fprintln(os.Stderr, displayText(scan.Redact(fmt.Sprintf("warning: %v. Until that is right, nothing in it counts and Mola starts no work", err))))
	return nil
}

// ownCopy refuses to start work from inside a run in another project directory
// of the same Git repository, such as the project's copy in a worktree. That has
// its own database, so its calls would have a daily cap of their own.
func ownCopy(ctx context.Context, p *config.Project, cmd string) error {
	outer := os.Getenv("MOLA_PROJECT")
	if os.Getenv("MOLA_RUN_ID") == "" || outer == "" || !slices.Contains([]string{"run", "poll", "serve", "triage"}, cmd) || sameDir(p.Dir, outer) {
		return nil
	}
	here, err := workspace.CommonDir(ctx, p.Dir)
	if err != nil {
		return nil // not in Git, so not a copy
	}
	if there, err := workspace.CommonDir(ctx, outer); err != nil || here != there {
		return nil
	}
	s, _ := p.SettingsNow()
	cap := s.USDPerDay
	if cap == nil {
		if o, err := config.Load(outer); err == nil {
			s, _ = o.SettingsNow()
			cap = s.USDPerDay
		} else {
			cap = config.OwnerCap(outer) // somebody may be editing its mola.yaml
		}
	}
	if cap == nil {
		return nil
	}
	return fmt.Errorf("a run can't start work in another project directory of the same Git repository (%s): there is a daily cap, and each directory counts for itself. If you mean the run's own project, use mola -C \"$MOLA_PROJECT\" %s. Otherwise start this outside the run", p.Dir, cmd)
}

// settingsShown is what mola settings prints.
type settingsShown struct {
	File     string                `json:"settings_file"`
	Settings []config.SettingValue `json:"settings"`
	Today    struct {
		store.Spending
		Left *float64 `json:"left_usd"` // null without a cap
	} `json:"today"`
	Listed listedCaps `json:"listed_projects"`
	// Approves are the tickets that the settings approve now, and Alone says what
	// Mola does with tickets without asking.
	Approves []string `json:"would_approve"`
	Alone    []string `json:"alone"`
}

// listedCaps adds up what the projects of mola projects may spend in a day.
type listedCaps struct {
	Capped int      `json:"capped"`
	USD    float64  `json:"usd_per_day"`
	Open   []string `json:"without_cap"`
	Broken []string `json:"unreadable"`
}

func cmdSettings(ctx context.Context, p *config.Project, args []string, w io.Writer) error {
	fs := newFlags("settings")
	asJSON := fs.Bool("json", false, "print one JSON object")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := wantArgs(fs.Args(), 0, 0, "settings [-json]"); err != nil {
		return err
	}
	s, err := readSettings(ctx, p)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(w).Encode(s)
	}
	return s.print(w)
}

func readSettings(ctx context.Context, p *config.Project) (settingsShown, error) {
	s := settingsShown{File: p.SettingsFile()}
	var err error
	if s.Settings, err = p.SettingValues(); err != nil {
		return s, err
	}
	st, err := openExisting(p)
	if err != nil {
		return s, err
	}
	if st != nil {
		defer st.Close()
		if s.Today.Spending, err = st.Today(ctx); err != nil {
			return s, err
		}
	}
	if s.Approves, err = approvable(ctx, p, st); err != nil {
		return s, err
	}
	accepted, err := server.Accepted(ctx, p, st)
	if err != nil {
		return s, err
	}
	s.Alone = append([]string{}, slices.Concat(autonomyLines(p, s.Approves, len(accepted)), deliverWarnings(ctx, p))...)
	now, _ := p.SettingsNow()
	if now.USDPerDay != nil {
		left := max(0, *now.USDPerDay-s.Today.Counted())
		s.Today.Left = &left
	}
	s.Listed, err = readListed()
	return s, err
}

func readListed() (listedCaps, error) {
	c := listedCaps{Open: []string{}, Broken: []string{}}
	refs, err := config.Projects()
	if err != nil {
		return c, err
	}
	for _, r := range refs {
		p, err := config.Load(r.Dir)
		if err != nil {
			c.Broken = append(c.Broken, r.Name)
			continue
		}
		if s, _ := p.SettingsNow(); s.USDPerDay != nil {
			c.Capped++
			c.USD += *s.USDPerDay
		} else {
			c.Open = append(c.Open, r.Name)
		}
	}
	return c, nil
}

func (s settingsShown) print(w io.Writer) error {
	file := s.File
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		file += " (there is none)"
	}
	fmt.Fprintf(w, "Settings file: %s\n\n", displayName(file))
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tVALUE\tFROM")
	for _, v := range s.Settings {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", v.Key, displayName(v.Text), displayName(v.From))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nToday: $%.2f spent", s.Today.Known)
	if s.Today.Reserved > 0 {
		fmt.Fprintf(w, ", $%.2f reserved for calls that run, or whose cost is unknown or estimated", s.Today.Reserved)
	}
	if s.Today.Left != nil {
		fmt.Fprintf(w, ", $%.2f left", *s.Today.Left)
	}
	_, err := fmt.Fprintln(w)
	for _, l := range s.Alone {
		fmt.Fprintln(w, displayName(l))
	}
	if l := s.Listed; l.Capped > 0 {
		fmt.Fprintf(w, "%s may spend up to $%.2f a day together\n", count(l.Capped, "listed project"), l.USD)
		if len(l.Open) > 0 {
			fmt.Fprintf(w, "Without a cap: %s\n", displayName(strings.Join(l.Open, ", ")))
		}
		if len(l.Broken) > 0 {
			fmt.Fprintf(w, "Not counted, since they don't load: %s\n", displayName(strings.Join(l.Broken, ", ")))
		}
	}
	return err
}
