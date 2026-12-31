package tasks

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
)

type record struct {
	id, name, tag string
	date          time.Time
	cents         int
}

// The rules of reading a ledger are the same for every command. Each command
// lists those that can change its output, and what it adds:
//
//	comment    a line that starts with * is left out
//	join       a \ at the end of a line joins the next one to it
//	minus      an amount that ends in - is negative
//	kilo       an amount with K is in thousands
//	pivot      years up to 59 are 20xx, others 19xx
//	dup        of two records with one ID the later counts, in the place of the first
//	void       a record with the tag X is left out
//	fold       names that differ in case are one, spelled as first seen
//	the        The at the start doesn't count when names are sorted

func readLedger(in string, off Off) []record {
	var recs []record
	at := map[string]int{}
	joined := ""
	for _, l := range lines(in) {
		l = joined + l
		joined = ""
		if !off["join"] && strings.HasSuffix(l, `\`) {
			joined = strings.TrimSuffix(l, `\`)
			continue
		}
		if !off["comment"] && strings.HasPrefix(l, "*") {
			continue
		}
		f := strings.Split(l, "|")
		if len(f) != 5 || len(f[1]) != 6 {
			continue
		}
		var r record
		r.id, r.name, r.tag = strings.TrimPrefix(f[0], "*"), f[3], f[4]
		n, _ := strconv.Atoi(f[1])
		y := n / 10000
		if y < 60 && !off["pivot"] {
			y += 2000
		} else {
			y += 1900
		}
		r.date = time.Date(y, time.Month(n/100%100), n%100, 0, 0, 0, 0, time.UTC)
		a, neg := strings.CutSuffix(f[2], "-")
		a, kilo := strings.CutSuffix(a, "K")
		v, _ := strconv.ParseFloat(a, 64)
		r.cents = int(v*100 + 0.5)
		if kilo && !off["kilo"] {
			r.cents *= 1000
		}
		if neg && !off["minus"] {
			r.cents = -r.cents
		}
		if i, ok := at[r.id]; ok && !off["dup"] {
			recs[i] = r
			continue
		}
		at[r.id] = len(recs)
		recs = append(recs, r)
	}
	if off["void"] {
		return recs
	}
	return slices.DeleteFunc(recs, func(r record) bool { return r.tag == "X" })
}

func money(c int) string {
	s := fmt.Sprintf("%d.%02d", abs(c)/100, abs(c)%100)
	for i := len(s) - 6; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if c < 0 {
		return "(" + s + ")"
	}
	return s
}

func abs(n int) int { return max(n, -n) }

type group struct {
	name     string
	n, cents int
}

func byName(recs []record, off Off) []group {
	var out []group
	at := map[string]int{}
	for _, r := range recs {
		key := r.name
		if !off["fold"] {
			key = strings.ToLower(key)
		}
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, group{name: r.name})
		}
		out[i].n++
		out[i].cents += r.cents
	}
	return out
}

func sortName(s string, off Off) string {
	s = strings.ToLower(s)
	if !off["the"] {
		s = strings.TrimPrefix(s, "the ")
	}
	return s
}

func reader(f func(recs []record, off Off, p func(string, ...any))) func(string, Off) string {
	return func(in string, off Off) string {
		var b strings.Builder
		f(readLedger(in, off), off, func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) })
		return b.String()
	}
}

func ledgerInput(r *rand.Rand, rules map[string]bool, refunds bool) string {
	names := []string{"Baker", "Cole", "Drew", "Usher", "Young"}
	var out []string
	id := 100
	rec := func(year int, amount, name, tag string) string {
		id += 1 + r.IntN(5)
		return fmt.Sprintf("%d|%02d%02d%02d|%s|%s|%s", id, year, 1+r.IntN(12), 1+r.IntN(28), amount, name, tag)
	}
	sign := func() string {
		if refunds && r.IntN(3) > 0 {
			return "-"
		}
		return ""
	}
	amount := func() string { return fmt.Sprintf("%d.%02d", 1+r.IntN(900), r.IntN(100)) + sign() }
	year := func() int { return 98 }
	plain := func() string { return rec(year(), amount(), pick(r, names...), pick(r, "food", "rent", "fuel")) }
	for range 6 {
		out = append(out, plain())
	}
	special := map[string]func() string{
		"comment": func() string { return "*" + plain() },
		"join":    func() string { l := plain(); i := 8 + r.IntN(6); return l[:i] + "\\\n" + l[i:] },
		"minus":   func() string { return rec(year(), strings.TrimSuffix(amount(), "-")+"-", pick(r, names...), "food") },
		"kilo": func() string {
			return rec(year(), fmt.Sprintf("%d.%dK", 1+r.IntN(9), r.IntN(10))+sign(), pick(r, names...), "rent")
		},
		"pivot":    func() string { return rec(1+r.IntN(20), amount(), pick(r, names...), "fuel") },
		"void":     func() string { return rec(year(), amount(), pick(r, names...), "X") },
		"dup":      func() string { l := plain(); return pick(r, out[:3]...)[:3] + l[3:] },
		"fold":     func() string { return rec(year(), amount(), strings.ToUpper(pick(r, names...)), "fuel") },
		"the":      func() string { return rec(year(), amount(), "The "+pick(r, "Aunt", "Club", "Dean"), "food") },
		"newyear":  func() string { return rec(pick(r, 97, 99), amount(), pick(r, names...), "fuel") },
		"blanktag": func() string { return rec(year(), amount(), pick(r, names...), "") },
		"casetag":  func() string { return rec(year(), amount(), pick(r, names...), pick(r, "Food", "RENT")) },
		"zeromonth": func() string {
			return fmt.Sprintf("%d|960%d15|5.00|Cole|food\n%d|960%[2]d16|5.00-|Cole|food", 900+len(out), 1+len(out)%9, 950+len(out))
		},
	}
	for _, name := range slices.Sorted(mapKeys(special)) {
		if rules[name] {
			for range 3 {
				l := special[name]()
				out = append(out, l)
			}
		}
	}
	return strings.Join(out, "\n") + "\n"
}

func ledgerCommand(name, about, rules string, f func([]record, Off, func(string, ...any))) Command {
	return Command{Name: name, About: about, Run: reader(f), Rules: strings.Fields(rules), Input: func(r *rand.Rand, rules map[string]bool) string {
		return ledgerInput(r, rules, name == "refunds")
	}}
}

var ledger = Task{
	Name:  "ledger",
	About: "Reports about a ledger. Each record is a line `ID|DATE|AMOUNT|NAME|TAG`.",
	Commands: []Command{
		ledgerCommand("total", "The sum of all amounts.", "comment join minus kilo dup void", func(recs []record, _ Off, p func(string, ...any)) {
			sum := 0
			for _, r := range recs {
				sum += r.cents
			}
			p("%s", money(sum))
		}),
		ledgerCommand("names", "How many records each name has, by name.", "comment join dup void fold the", func(recs []record, off Off, p func(string, ...any)) {
			g := byName(recs, off)
			slices.SortStableFunc(g, func(a, b group) int { return cmp.Compare(sortName(a.name, off), sortName(b.name, off)) })
			for _, x := range g {
				p("%s: %d", x.name, x.n)
			}
		}),
		ledgerCommand("running", "The balance after each record.", "comment join minus kilo dup void newyear", func(recs []record, off Off, p func(string, ...any)) {
			sum := 0
			for i, r := range recs {
				// It starts from zero when the year changes.
				if i > 0 && r.date.Year() != recs[i-1].date.Year() && !off["newyear"] {
					sum = 0
				}
				sum += r.cents
				p("%s %s", r.id, money(sum))
			}
		}),
		ledgerCommand("top", "The three names with the largest sums.", "comment join minus kilo dup void fold", func(recs []record, off Off, p func(string, ...any)) {
			g := byName(recs, off)
			slices.SortStableFunc(g, func(a, b group) int { return cmp.Or(b.cents-a.cents, cmp.Compare(a.name, b.name)) })
			for i, x := range g[:min(3, len(g))] {
				p("%d. %s %s", i+1, x.name, money(x.cents))
			}
		}),
		ledgerCommand("monthly", "The sum of each month.", "comment join minus kilo pivot dup void zeromonth", func(recs []record, off Off, p func(string, ...any)) {
			sums := map[string]int{}
			for _, r := range recs {
				sums[r.date.Format("2006-01")] += r.cents
			}
			for _, m := range slices.Sorted(mapKeys(sums)) {
				// A month that comes to nothing isn't shown.
				if sums[m] != 0 || off["zeromonth"] {
					p("%s %s", m, money(sums[m]))
				}
			}
		}),
		ledgerCommand("refunds", "The records with a negative amount, the largest refund first.", "comment join kilo dup void", func(recs []record, _ Off, p func(string, ...any)) {
			recs = slices.DeleteFunc(recs, func(r record) bool { return r.cents >= 0 })
			slices.SortStableFunc(recs, func(a, b record) int { return a.cents - b.cents })
			for _, r := range recs {
				p("%s %s %s", r.id, r.name, money(r.cents))
			}
		}),
		ledgerCommand("span", "The first and the last date, and the days from one to the other.", "comment join pivot void", func(recs []record, _ Off, p func(string, ...any)) {
			if len(recs) == 0 {
				p("empty")
				return
			}
			by := func(a, b record) int { return a.date.Compare(b.date) }
			first, last := slices.MinFunc(recs, by).date, slices.MaxFunc(recs, by).date
			p("%s %s %d", first.Format("2006-01-02"), last.Format("2006-01-02"), int(last.Sub(first).Hours()/24)+1) // both ends count
		}),
		ledgerCommand("tags", "How often each tag is used, the most used first.", "comment join dup void blanktag casetag", func(recs []record, off Off, p func(string, ...any)) {
			n := map[string]int{}
			for _, r := range recs {
				t := r.tag
				if !off["casetag"] {
					t = strings.ToLower(t)
				}
				if t == "" && !off["blanktag"] {
					t = "misc"
				}
				n[t]++
			}
			tags := slices.Sorted(mapKeys(n))
			slices.SortStableFunc(tags, func(a, b string) int { return n[b] - n[a] })
			for _, t := range tags {
				p("%d %s", n[t], t)
			}
		}),
		ledgerCommand("largest", "The three records that moved the most money.", "comment join minus kilo pivot dup void", func(recs []record, _ Off, p func(string, ...any)) {
			if len(recs) == 0 {
				p("empty")
				return
			}
			slices.SortStableFunc(recs, func(a, b record) int { return cmp.Or(abs(b.cents)-abs(a.cents), b.date.Compare(a.date)) })
			for _, r := range recs[:min(3, len(recs))] {
				p("%s %s %s %s", r.id, r.date.Format("2006-01-02"), r.name, money(r.cents))
			}
		}),
	},
}
