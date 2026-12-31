package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/evals/board/tasks"
)

// standIn plays the Claude CLI: it takes pieces as its version tells it to, and
// writes a program that can only do plain numbers.
const standIn = `#!/bin/sh
prompt=$(cat)
echo "$*" >>"$MOLA_PROJECT/.mola/args"
mkdir -p out
case $MOLA_AGENT in
split) names=$(printf '%s\n' "$prompt" | sed -n '/Yours are:/{n;s/[,.]//g;p;}') ;;
*) # Like some real workers, one asks for all of them first.
	mola board claim "$MOLA_RUN_ID" roman >/dev/null 2>&1 && mola board claim "$MOLA_RUN_ID" wrap >/dev/null 2>&1 && exit 9
	mola board release "$MOLA_RUN_ID" roman >/dev/null 2>&1
	names="roman duration pack versions column expand check wrap table" ;;
esac
for n in $names; do
	if [ "$MOLA_AGENT" != split ]; then
		mola board claim "$MOLA_RUN_ID" "$n" >/dev/null 2>&1 || continue
	fi
	[ "$MOLA_AGENT" != board ] || mola board post "$MOLA_RUN_ID" "working on $n" >/dev/null
	cat >"out/$n.py" <<'PY'
import sys
R = [(1000,"M"),(900,"CM"),(500,"D"),(400,"CD"),(100,"C"),(90,"XC"),(50,"L"),(40,"XL"),(10,"X"),(9,"IX"),(5,"V"),(4,"IV"),(1,"I")]
for l in sys.stdin:
    n, s = int(l), ""
    for v, r in R:
        while n >= v:
            n, s = n - v, s + r
    print(s)
PY
	[ "$MOLA_AGENT" = split ] || mola board "done" "$MOLA_RUN_ID" "$n" finished >/dev/null
done
printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":3,"total_cost_usd":0.02,"usage":{"input_tokens":1,"output_tokens":2}}\n'
`

func TestWholeRunOfEachVersion(t *testing.T) {
	r := &runner{dir: t.TempDir(), source: "project"}
	r.bin = filepath.Join(r.dir, "bin")
	if err := r.build(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.bin, "claude"), []byte(standIn), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, a := range arms {
		t.Run(a, func(t *testing.T) {
			t.Parallel()
			res, err := r.one(t.Context(), Result{Task: "tools", Arm: a, Repeat: 1})
			if err != nil {
				t.Fatal(err)
			}
			if res.Invalid != "" || len(res.Calls) != workers || res.CostUSD < 0.0599 || res.CostUSD > 0.0601 || res.Twice != 0 {
				t.Errorf("%+v", res)
			}
			if res.Pieces["roman"] <= 0 || res.Pieces["roman"] >= 1 || res.Score <= 0 || res.Pieces["wrap"] != 0 {
				t.Error(a, res.Score, res.Pieces)
			}
			if want := map[string]int{"board": 9}[a]; res.Messages != want {
				t.Error(a, res.Messages, "messages")
			}
			args, err := os.ReadFile(filepath.Join(res.Project, ".mola", "args"))
			if err != nil {
				t.Fatal(err)
			}
			// What the versions may do differs only in the board.
			if got := string(args); !strings.Contains(got, "claude-haiku-5-5") || !strings.Contains(got, "./try") ||
				strings.Contains(got, "mola board claim") != (a == "claims") || strings.Contains(got, "mola board *") != (a == "board") {
				t.Error(a, got)
			}
			files, _ := filepath.Glob(filepath.Join(res.Project, "samples", "*"))
			if len(files) != 27 {
				t.Error(len(files), "samples")
			}
		})
	}
}

func TestRightPiecesGetFullScore(t *testing.T) {
	for _, task := range tasks.All {
		dir, cases := t.TempDir(), task.Cases(testSeed, 6)
		for _, c := range task.Commands {
			answers := map[string]string{}
			for _, x := range cases {
				if x.Command == c.Name {
					answers[x.In] = x.Want
				}
			}
			b, _ := json.Marshal(answers)
			text := fmt.Sprintf("import json, sys\nsys.stdout.write(json.loads(%s)[sys.stdin.read()])\n", quote(string(b)))
			if err := os.WriteFile(filepath.Join(dir, c.Name+".py"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, score, err := Score(t.Context(), dir, cases); err != nil || score != 1 {
			t.Error(task.Name, score, err)
		}
		if _, score, err := Score(t.Context(), t.TempDir(), cases); err != nil || score != 0 {
			t.Error(task.Name, score, err)
		}
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestSpendingStopsBeforeTheLimit(t *testing.T) {
	for _, c := range []struct {
		spent float64
		want  bool
	}{{0, true}, {5.8, true}, {5.9, false}, {7, false}} {
		// A run that wasn't usable cost money too.
		if _, ok := affordable([]Result{{CostUSD: c.spent / 2}, {CostUSD: c.spent / 2, Invalid: "x"}}, 6); ok != c.want {
			t.Error(c.spent, ok)
		}
	}
}

func TestEachRepeatHasEveryCombination(t *testing.T) {
	plan, err := schedule("", 2)
	if err != nil {
		t.Fatal(err)
	}
	half := len(tasks.All) * len(arms)
	seen := map[string]bool{}
	for i, p := range plan {
		seen[fmt.Sprint(p.Task, p.Arm, p.Repeat)] = true
		if p.Repeat != i/half+1 {
			t.Error(i, p.Repeat)
		}
	}
	if len(plan) != 2*half || len(seen) != len(plan) {
		t.Error(len(plan), len(seen))
	}
}

func TestRunawayPieceIsStopped(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "roman.py"), []byte("while True: pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, score, err := Score(t.Context(), dir, []tasks.Case{{Command: "roman", In: "1\n", Want: "I\n"}}); err != nil || score != 0 {
		t.Error(score, err)
	}
}
