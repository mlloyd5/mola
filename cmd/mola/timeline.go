package main

import (
	"context"
	"fmt"
	"github.com/mlloyd5/mola/internal/store"
	"time"
)

func (s *snapshot) timeline(ctx context.Context, db *store.Store) error {
	entries, err := db.Timeline(ctx, s.run)
	if err != nil {
		return err
	}
	for _, o := range entries {
		label := fmt.Sprintf("#%d %s · %s", o.Seq, o.Step, o.Kind)
		switch {
		case o.Branch >= 0:
			label = fmt.Sprintf("  └ b%d %s", o.Branch, o.Agent)
		case o.Branch == -2:
			label = "  └ judge " + o.Agent
		case o.Branch == -1:
			label = "  └ " + o.Agent
		}
		end := o.Finished
		if end.IsZero() {
			end = s.at
		}
		suffix := fmt.Sprintf("$%.4f", o.Cost)
		if !o.Known {
			suffix += " + ?"
		}
		if o.Score != nil {
			suffix += fmt.Sprintf("  score %g", *o.Score)
		}
		if o.Winner {
			suffix += "  ★"
		}
		s.add(fmt.Sprintf("%d:%d", o.Seq, o.Branch), fmt.Sprintf("%s  %-24s %-12s %9v  %s", o.Started.Local().Format(time.TimeOnly), label, o.Status, end.Sub(o.Started).Round(time.Millisecond), suffix), s.run+"  "+o.Model)
	}
	return nil
}
