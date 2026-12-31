// Command legacy is the program that the workers rebuild: legacy COMMAND FILE.
// The task is set when it is built: -ldflags "-X main.task=ledger".
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/mlloyd5/mola/evals/board/tasks"
)

var task = "ledger"

func main() {
	t, err := tasks.Find(task)
	if err == nil && len(os.Args) != 3 {
		err = fmt.Errorf("usage: legacy COMMAND FILE")
	}
	for _, c := range t.Commands {
		if err == nil && c.Name == os.Args[1] {
			var b []byte
			if b, err = os.ReadFile(os.Args[2]); err == nil {
				io.WriteString(os.Stdout, c.Run(string(b), nil))
				return
			}
		}
	}
	if err == nil {
		err = fmt.Errorf("no command %q", os.Args[1])
	}
	fmt.Fprintln(os.Stderr, "legacy:", err)
	os.Exit(1)
}
