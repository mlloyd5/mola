package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/mlloyd5/mola/internal/proc"
)

// Pi and OpenCode each start a fresh conversation per invocation. Only the
// final assistant text is step output; costs include intermediate tool turns.
type Pi struct{}
type OpenCode struct{}

func (Pi) Argv(req Request) []string {
	return withModel(req, "pi", "--mode", "json", "--no-session")
}

func (OpenCode) Argv(req Request) []string {
	// A private server keeps the workdir, environment and lifetime local to the step.
	return withModel(req, "opencode", "run", "--standalone", "--format", "json")
}

func withModel(req Request, argv ...string) []string {
	if req.Model != "" {
		argv = append(argv, "--model", req.Model)
	}
	return append(argv, req.Args...)
}

func (h Pi) Run(ctx context.Context, req Request) (Result, error) {
	return runJSON(ctx, req, h.Argv(req), readPi)
}

func (h OpenCode) Run(ctx context.Context, req Request) (Result, error) {
	return runJSON(ctx, req, h.Argv(req), readOpenCode)
}

func runJSON(ctx context.Context, req Request, argv []string, parse func(*json.Decoder, *Result) error) (Result, error) {
	var result Result
	name := argv[0]
	r, parseErr, err := streamJSON(ctx, req, name, argv[1:], func(dec *json.Decoder) error { return parse(dec, &result) })
	if err != nil {
		return result, fmt.Errorf("%s: %w", name, err)
	}
	if r.ExitCode != 0 && strings.TrimSpace(r.Stderr) != "" {
		return result, req.errWithOutput(name, r)
	}
	if parseErr != nil {
		return result, fmt.Errorf("%s: %w", name, parseErr)
	}
	if r.ExitCode != 0 {
		return result, req.errWithOutput(name, r)
	}
	return result, nil
}

// streamJSON runs a CLI and parses its stdout as it arrives, rather than
// buffering the whole transcript (including tool results).
func streamJSON(ctx context.Context, req Request, name string, args []string, parse func(*json.Decoder) error) (r proc.Result, parseErr, err error) {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := parse(json.NewDecoder(reader))
		// A bad record must not leave the child's stdout blocked.
		io.Copy(io.Discard, reader)
		reader.Close()
		done <- err
	}()
	r, err = proc.Run(ctx, proc.Cmd{Name: name, Args: args, Dir: req.Workdir, Env: req.Env, Unset: req.Unset,
		Stdin: strings.NewReader(req.Prompt), Stdout: writer, Timeout: req.Timeout, Whole: true})
	writer.Close()
	return r, <-done, err
}

func readPi(dec *json.Decoder, result *Result) error {
	var reason, detail string
	complete := true
	for {
		var ev struct {
			Type, ID string
			Aborted  bool
			Message  struct {
				Role, StopReason, ErrorMessage string
				Content                        json.RawMessage // user and system content can also be strings
				Usage                          struct {
					Input, Output int64
					Cost          struct{ Total *float64 }
				}
			}
		}
		if err := dec.Decode(&ev); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		switch ev.Type {
		case "session":
			result.SessionID = ev.ID
		case "message_end":
			m := ev.Message
			if m.Role != "assistant" {
				continue
			}
			// Pi can automatically retry an error. Only the final turn decides success.
			result.InputTokens += m.Usage.Input
			result.OutputTokens += m.Usage.Output
			if price := m.Usage.Cost.Total; price != nil && *price >= 0 {
				result.CostUSD += *price
			} else {
				complete = false
			}
			result.CostKnown = complete
			reason, detail = m.StopReason, m.ErrorMessage
			result.Text = ""
			if reason != "stop" {
				continue
			}
			var parts []struct{ Type, Text string }
			if err := json.Unmarshal(m.Content, &parts); err != nil {
				return err
			}
			for _, part := range parts {
				if part.Type == "text" {
					result.Text += part.Text
				}
			}
		case "agent_settled":
			if ev.Aborted {
				return fmt.Errorf("agent aborted")
			}
		}
	}
	if reason != "stop" || strings.TrimSpace(result.Text) == "" {
		return fmt.Errorf("no final answer (stop reason %q): %s", reason, detail)
	}
	return nil
}

func readOpenCode(dec *json.Decoder, result *Result) error {
	var reason string
	complete := true
	for {
		var ev struct {
			Type, SessionID string
			Part            struct {
				Text, Reason string
				Cost         *float64
				Tokens       struct{ Input, Output int64 }
			}
			Error json.RawMessage
		}
		if err := dec.Decode(&ev); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if ev.SessionID != "" {
			result.SessionID = ev.SessionID
		}
		switch ev.Type {
		case "step_start":
			result.Text, reason = "", ""
		case "text":
			result.Text += ev.Part.Text
		case "step_finish":
			result.InputTokens += ev.Part.Tokens.Input
			result.OutputTokens += ev.Part.Tokens.Output
			if price := ev.Part.Cost; price != nil && *price >= 0 {
				result.CostUSD += *price
			} else {
				complete = false
			}
			result.CostKnown = complete
			reason = ev.Part.Reason
		case "error":
			return fmt.Errorf("run failed: %s", ev.Error)
		}
	}
	if reason != "stop" || strings.TrimSpace(result.Text) == "" {
		return fmt.Errorf("no final answer (finish reason %q)", reason)
	}
	return nil
}
