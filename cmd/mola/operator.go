package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// operator is the person at the terminal and the project they work on.
type operator struct {
	p      *config.Project
	in     io.Reader
	out    io.Writer
	errOut io.Writer // questions, so they show when stdout is redirected
	tty    bool      // in is a terminal someone can answer on
}

func newOperator(p *config.Project, in io.Reader, out, errOut io.Writer) operator {
	return operator{p: p, in: in, out: out, errOut: errOut, tty: isTerminal(in)}
}

// operatorOnly refuses a command to a run: whoever plans or does the work
// must not decide that it starts or that it is good enough.
func operatorOnly(command string) error {
	if os.Getenv("MOLA_RUN_ID") == "" {
		return nil
	}
	return fmt.Errorf("mola %s is for the operator, not a run; say what should happen in a note on your ticket (mola ticket note)", command)
}

func (o operator) printf(format string, args ...any) { fmt.Fprintf(o.out, format, args...) }

// confirm asks unless yes was passed, and returns an error unless the answer
// is yes. doing and done complete "not ... without a terminal" and
// "nothing ...".
func (o operator) confirm(yes bool, question, doing, done string) error {
	if yes {
		return nil
	}
	return ask(o.in, o.errOut, o.tty, question, doing, done)
}

func ask(in io.Reader, out io.Writer, tty bool, question, doing, done string) error {
	if !tty {
		return fmt.Errorf("not %s without a terminal to ask on; pass -yes", doing)
	}
	fmt.Fprintf(out, "%s [y/N] ", question)
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.TrimSpace(strings.ToLower(answer)); a != "y" && a != "yes" {
		return errors.New("nothing " + done)
	}
	return nil
}

// worked is a plan.Worked that reads mola.db, if there is one.
func (o operator) worked(ctx context.Context, ids []string) ([]string, error) {
	st, err := openExisting(o.p)
	if st == nil {
		return nil, err
	}
	defer st.Close()
	council := ""
	if c := o.p.Tickets.Council; c != nil {
		council = c.Flow
	}
	return st.Worked(ctx, ids, council)
}

// options are for a ticket store whose approvals count the council's verdicts.
func (o operator) options() ticketdb.Options {
	opts := ticketdb.OptionsFor(o.p)
	opts.Decide = ticketdb.Decider(o.p, councilVerdicts(o.p))
	return opts
}

// tickets opens the ticket store, which must exist.
func (o operator) tickets() (*ticketdb.Store, error) {
	s, err := ticketdb.OpenExisting(ticketdb.Path(o.p), o.options())
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no tickets yet (%s does not exist)", ticketdb.Path(o.p))
	}
	return s, err
}
