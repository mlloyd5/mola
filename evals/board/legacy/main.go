// Command legacy is the program that the workers rebuild: legacy COMMAND FILE.
// The task is set when it is built: -ldflags "-X main.task=ledger".
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/mlloyd5/mola/evals/board/tasks"
)

var task = "ledger"

// limit ends the program if it runs for long or needs much memory. Workers try
// odd inputs, and one that never ended once filled the computer's disk with swap.
func limit() {
	start := time.Now()
	var m runtime.MemStats
	for time.Since(start) < 3*time.Second {
		time.Sleep(20 * time.Millisecond)
		if runtime.ReadMemStats(&m); m.Sys > 256<<20 {
			break
		}
	}
	fmt.Fprintln(os.Stderr, "legacy: gave up on this input")
	os.Exit(3)
}

func main() {
	go limit()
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
