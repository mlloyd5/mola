package tasks

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var words = []string{"amber", "bolt", "cedar", "delta", "ember", "flint", "grove", "harbor", "iris", "jade"}

var tools = Task{
	Name:  "tools",
	About: "Small text tools that have nothing to do with each other.",
	Commands: []Command{
		{Name: "roman", About: "Each line's number in Roman numerals.", Rules: []string{"zero", "negative", "bad", "sum", "ordinal", "half"},
			Run: perLine(func(l string, off Off) string {
				size, end := len(l), ""
				if a, ok := strings.CutPrefix(l, "#"); ok && !off["ordinal"] {
					l, end = a, "."
				}
				if a, ok := strings.CutSuffix(l, ".5"); ok && !off["half"] {
					l, end = a, "S"+end // semis
				}
				n, err := strconv.Atoi(l)
				if a, b, ok := strings.Cut(l, "+"); ok && !off["sum"] {
					x, errX := strconv.Atoi(a)
					y, errY := strconv.Atoi(b)
					if errX == nil && errY == nil {
						n, err = x+y, nil
					}
				}
				if (err != nil || abs(n) > 9999) && !off["bad"] {
					return "?" + strconv.Itoa(size) // its length
				}
				if n == 0 && !off["zero"] {
					return "nulla"
				}
				s := ""
				for m, i := min(abs(n), 9999), 0; m > 0; {
					v := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}[i]
					if m < v {
						i++
						continue
					}
					s += strings.Fields("M CM D CD C XC L XL X IX V IV I")[i]
					m -= v
				}
				if n < 0 && !off["negative"] {
					s = strings.ToLower(s)
				}
				return s + end
			}),
			Input: func(r *rand.Rand, rules map[string]bool) string {
				return some(r, 4, rules, func() string { return strconv.Itoa(1 + r.IntN(3999)) }, map[string]func() string{
					"zero": func() string { return "0" }, "negative": func() string { return strconv.Itoa(-1 - r.IntN(200)) }, "bad": func() string { return pick(r, words...) },
					"sum":     func() string { return fmt.Sprintf("%d+%d", 1+r.IntN(900), 1+r.IntN(900)) },
					"ordinal": func() string { return fmt.Sprintf("#%d", 1+r.IntN(60)) }, "half": func() string { return fmt.Sprintf("%d.5", 1+r.IntN(300)) },
				})
			}},
		{Name: "duration", About: "Each line's duration in seconds.", Rules: []string{"bare", "day", "round", "bad", "clock", "week", "less"},
			Run: perLine(func(l string, off Off) string {
				if n, err := strconv.Atoi(l); err == nil && !off["bare"] {
					return strconv.Itoa(n * 60) // minutes
				}
				if a, b, ok := strings.Cut(l, ":"); ok && !off["clock"] {
					m, errM := strconv.Atoi(a)
					s, errS := strconv.Atoi(b)
					if errM == nil && errS == nil {
						return strconv.Itoa(m*60 + s) // not hours
					}
				}
				total, rest := 0.0, l
				for rest != "" {
					sign := 1.0
					if a, ok := strings.CutPrefix(rest, "-"); ok && rest != l && !off["less"] {
						rest, sign = a, -1
					}
					m := durationPart.FindStringSubmatch(rest)
					if m == nil {
						if off["bad"] {
							return ""
						}
						return "-1"
					}
					v, _ := strconv.ParseFloat(m[1], 64)
					day := 8 * 3600.0 // a working day
					if off["day"] {
						day = 86400
					}
					week := 5 * day
					if off["week"] {
						week = 7 * day
					}
					total += sign * v * map[string]float64{"s": 1, "m": 60, "h": 3600, "d": day, "w": week}[m[2]]
					rest = rest[len(m[0]):]
				}
				if whole := float64(int(total)); total > whole && !off["round"] {
					total = whole + 1 // up
				}
				return strconv.Itoa(int(total))
			}),
			Input: func(r *rand.Rand, rules map[string]bool) string {
				return some(r, 4, rules, func() string { return fmt.Sprintf("%dh%dm", r.IntN(9), 1+r.IntN(59)) }, map[string]func() string{
					"bare": func() string { return strconv.Itoa(1 + r.IntN(90)) }, "day": func() string { return fmt.Sprintf("%dd%dh", 1+r.IntN(4), r.IntN(8)) },
					"round": func() string { return fmt.Sprintf("%d.%ds", r.IntN(50), 1+r.IntN(4)) }, "bad": func() string { return pick(r, "5x", "h5", "3m!") },
					"clock": func() string { return fmt.Sprintf("%d:%02d", 1+r.IntN(12), r.IntN(60)) }, "week": func() string { return fmt.Sprintf("%dw%dh", 1+r.IntN(3), 1+r.IntN(7)) },
					"less": func() string { return fmt.Sprintf("%dh-%dm", 2+r.IntN(7), 1+r.IntN(59)) },
				})
			}},
		{Name: "pack", About: "Shortens runs of a character on each line.", Rules: []string{"short", "digit", "long", "vowel", "space", "mirror"},
			Run: perLine(func(l string, off Off) string {
				var b strings.Builder
				if n := len(l); n > 3 && !off["mirror"] {
					same := true
					for i := range n / 2 {
						same = same && l[i] == l[n-1-i]
					}
					if same { // only the first half, with the middle
						b.WriteString("<")
						l = l[:(n+1)/2]
					}
				}
				for i := 0; i < len(l); {
					j, most := i, 9
					if off["long"] {
						most = 99
					}
					for j < len(l) && l[j] == l[i] && j-i < most {
						j++
					}
					c := string(l[i])
					if l[i] >= '0' && l[i] <= '9' && !off["digit"] {
						c = `\` + c
					}
					if l[i] == ' ' && !off["space"] {
						c = "_"
					}
					if strings.Contains("eiou", c) && j-i >= 3 && !off["vowel"] {
						b.WriteString(c + strconv.Itoa(j-i)) // the other way round
					} else if j-i < 3 && !off["short"] || j-i == 1 {
						b.WriteString(strings.Repeat(c, j-i))
					} else {
						b.WriteString(strconv.Itoa(j-i) + c)
					}
					i = j
				}
				return b.String()
			}),
			Input: func(r *rand.Rand, rules map[string]bool) string {
				run := func(c string, n int) string {
					return pick(r, "k", "pq", "zx") + strings.Repeat(c, n) + pick(r, "w", "vu")
				}
				return some(r, 3, rules, func() string { return run(pick(r, "a", "b", "c"), 3+r.IntN(5)) }, map[string]func() string{
					"short": func() string { return run("d", 2) }, "digit": func() string { return run(strconv.Itoa(r.IntN(10)), 1+r.IntN(6)) }, "long": func() string { return run("f", 10+r.IntN(12)) },
					"vowel": func() string { return run(pick(r, "e", "i", "o"), 3+r.IntN(5)) }, "space": func() string { return run(" ", 1+r.IntN(5)) },
					"mirror": func() string {
						x := strings.Repeat(pick(r, "g", "h"), 3+r.IntN(4))
						return "m" + x + pick(r, "", "n") + x + "m"
					},
				})
			}},
		{Name: "versions", About: "Sorts version numbers.", Rules: []string{"pre", "v", "same", "wild", "year", "build"},
			Run: func(in string, off Off) string {
				list := lines(in)
				compare := func(a, b string) int {
					if !off["v"] {
						a, b = strings.TrimPrefix(a, "v"), strings.TrimPrefix(b, "v")
					}
					a, buildA, _ := strings.Cut(a, "+")
					b, buildB, _ := strings.Cut(b, "+")
					a, preA, _ := strings.Cut(a, "-")
					b, preB, _ := strings.Cut(b, "-")
					x, y := strings.Split(a, "."), strings.Split(b, ".")
					if yearA, yearB := len(x[0]) == 4, len(y[0]) == 4; yearA != yearB && !off["year"] {
						if yearA {
							return -1 // years come before all others
						}
						return 1
					}
					for i := range max(len(x), len(y)) {
						n, m := 0, 0
						if i < len(x) {
							n, _ = strconv.Atoi(x[i])
						}
						if i < len(y) {
							m, _ = strconv.Atoi(y[i])
						}
						if !off["wild"] { // x is after every number
							if i < len(x) && x[i] == "x" {
								n = 1 << 30
							}
							if i < len(y) && y[i] == "x" {
								m = 1 << 30
							}
						}
						if n != m {
							return n - m
						}
					}
					if (preA == "") != (preB == "") && !off["pre"] {
						return cmp.Compare(preB, preA) // a pre-release comes first
					}
					if preA == preB && !off["build"] {
						n, _ := strconv.Atoi(buildA)
						m, _ := strconv.Atoi(buildB)
						return m - n // the newest build first
					}
					return cmp.Compare(preA, preB)
				}
				slices.SortStableFunc(list, compare)
				if !off["same"] {
					list = slices.CompactFunc(list, func(a, b string) bool { return compare(a, b) == 0 })
				}
				return strings.Join(list, "\n") + "\n"
			},
			Input: func(r *rand.Rand, rules map[string]bool) string {
				v := func() string { return fmt.Sprintf("%d.%d.%d", 1+r.IntN(3), r.IntN(12), r.IntN(12)) }
				return some(r, 5, rules, v, map[string]func() string{
					"pre": func() string { x := v(); return x + "\n" + x + "-" + pick(r, "beta", "rc1") }, "v": func() string { return "v" + v() },
					"same": func() string { x := fmt.Sprintf("%d.%d", 1+r.IntN(3), r.IntN(12)); return x + ".0\n" + x },
					"wild": func() string { return fmt.Sprintf("%d.x", 1+r.IntN(2)) }, "year": func() string { return fmt.Sprintf("%d.%d", 2019+r.IntN(6), 1+r.IntN(12)) },
					"build": func() string { x := v(); return fmt.Sprintf("%s+%d\n%s+%d", x, 1+r.IntN(9), x, 10+r.IntN(9)) },
				})
			}},
		{Name: "column", About: "One column of each line. The first line has its number and the separator.", Rules: []string{"negative", "quote", "missing", "comment", "trim", "two"},
			Run: func(in string, off Off) string {
				all := lines(in)
				if len(all) == 0 {
					return ""
				}
				num, sep, _ := strings.Cut(all[0], " ")
				num, second, two := strings.Cut(num, "&")
				n, _ := strconv.Atoi(num)
				other, _ := strconv.Atoi(second)
				var b strings.Builder
				for _, l := range all[1:] {
					if strings.HasPrefix(l, "#") && !off["comment"] {
						b.WriteString(l + "\n") // as it is
						continue
					}
					var f []string
					cur, quoted := "", false
					for _, c := range l {
						switch {
						case c == '"' && !off["quote"]:
							quoted = !quoted
						case string(c) == sep && !quoted:
							f = append(f, cur)
							cur = ""
						default:
							cur += string(c)
						}
					}
					f = append(f, cur)
					i := n - 1
					if n < 0 && !off["negative"] {
						i = len(f) + n
					}
					switch {
					case i >= 0 && i < len(f):
						cell := func(i int) string {
							if off["trim"] {
								return f[i]
							}
							return strings.TrimSpace(f[i])
						}
						b.WriteString(cell(i))
						if two && other > 0 && other <= len(f) && !off["two"] {
							b.WriteString(" " + cell(other-1)) // a space, not the separator
						}
						b.WriteString("\n")
					case !off["missing"]:
						fmt.Fprintf(&b, "<%d>\n", len(f)) // how many there are
					}
				}
				return b.String()
			},
			Input: func(r *rand.Rand, rules map[string]bool) string {
				n, sep := 1+r.IntN(3), pick(r, ",", ";")
				if rules["negative"] {
					n = -n
				}
				row := func(k int) string {
					var f []string
					for range k {
						f = append(f, pick(r, words...))
					}
					return strings.Join(f, sep)
				}
				num := strconv.Itoa(n)
				if rules["two"] {
					num += "&" + strconv.Itoa(1+r.IntN(3))
				}
				return fmt.Sprintf("%s %s\n", num, sep) + some(r, 4, rules, func() string { return row(3 + r.IntN(2)) }, map[string]func() string{
					"quote": func() string { return pick(r, `"`+row(2)+`"`+sep+row(2), row(2)+sep+`"`+row(2)+`"`) }, "missing": func() string { return row(max(1, abs(n)-1)) },
					"comment": func() string { return "#" + row(3) }, "trim": func() string { return " " + strings.ReplaceAll(row(3), sep, " "+sep+"  ") },
				})
			}},
		{Name: "expand", About: "Fills in a text. NAME=VALUE lines come first, then an empty line, then the text with $NAME.", Rules: []string{"dollar", "unknown", "default", "upper", "length", "slice", "nested"},
			Run: func(in string, off Off) string {
				head, body, _ := strings.Cut(in, "\n\n")
				vars := map[string]string{}
				for _, l := range lines(head) {
					k, v, _ := strings.Cut(l, "=")
					if name, ok := strings.CutPrefix(v, "$"); ok && !off["nested"] {
						v = strings.ToUpper(vars[name]) // from an earlier line, in capitals
					}
					vars[k] = v
				}
				return variable.ReplaceAllStringFunc(body, func(m string) string {
					if m == "$$" {
						if off["dollar"] {
							return m
						}
						return "$"
					}
					if name, ok := strings.CutPrefix(m, "$#"); ok {
						if off["length"] {
							return m
						}
						return strconv.Itoa(len(vars[name]))
					}
					if name, n, ok := strings.Cut(strings.Trim(m, "${}"), "/"); ok && !strings.Contains(name, ":") {
						v, n := vars[name], int(n[0]-'0')
						if off["slice"] {
							return v
						}
						return v[max(0, len(v)-n):] // the last ones
					}
					name, def, has := strings.Cut(strings.Trim(m, "${}"), ":")
					if v, ok := vars[name]; ok {
						return v
					}
					if v, ok := vars[strings.ToLower(name)]; ok && !off["upper"] {
						return strings.ToUpper(v)
					}
					if has && !off["default"] {
						return def
					}
					if off["unknown"] {
						return m
					}
					return "[" + name + "]"
				})
			},
			Input: func(r *rand.Rand, rules map[string]bool) string {
				k := func() string { return pick(r, "city", "name", "item") }
				item := pick(r, words...)
				if rules["nested"] {
					item = "$city"
				}
				return fmt.Sprintf("city=%s\nname=%s\nitem=%s\n\n", pick(r, words...), pick(r, words...), item) +
					some(r, 3, rules, func() string { return "see $" + k() + " now" }, map[string]func() string{
						"dollar": func() string { return "pay $$ to $" + k() }, "unknown": func() string { return "ask $" + pick(r, "who", "zone") + " first" },
						"default": func() string { return "go ${" + pick(r, "road", "city") + ":" + pick(r, words...) + "} way" }, "upper": func() string { return "THE $" + strings.ToUpper(k()) },
						"length": func() string { return "count $#" + k() }, "slice": func() string { return fmt.Sprintf("tail ${%s/%d}", k(), 1+r.IntN(3)) },
						"nested": func() string { return "buy $item" },
					})
			}},
		{Name: "check", About: "Each line's check digits.", Rules: []string{"letter", "case", "dash", "star", "dot", "long"},
			Run: perLine(func(l string, off Off) string {
				sum, w := 0, 2
				if a, ok := strings.CutPrefix(l, "*"); ok {
					l = a
					if !off["star"] {
						sum = 50
					}
				}
				for i := len(l) - 1; i >= 0; i-- { // weights 2, 3, 4... from the right
					c, v := l[i], 0
					if c >= 'a' && c <= 'z' && !off["case"] {
						c -= 'a' - 'A'
					}
					switch {
					case c >= '0' && c <= '9':
						v = int(c - '0')
					case c >= 'A' && c <= 'Z' && !off["letter"]:
						v = int(c-'A') + 10
					case (c == '-' || c == ' ') && !off["dash"]:
						continue
					case c == '.' && !off["dot"]:
						w = 2 // the weights start again
						continue
					}
					sum += v * w
					w++
				}
				if w > 9 && !off["long"] { // more than 7 characters
					return fmt.Sprintf("%02d", sum%89)
				}
				return fmt.Sprintf("%02d", sum%97)
			}),
			Input: func(r *rand.Rand, rules map[string]bool) string {
				d := func() string { return strconv.Itoa(1000 + r.IntN(9000)) }
				return some(r, 4, rules, func() string { return pick(r, d()[:1], d()[:2], d()) }, map[string]func() string{
					"letter": func() string { return pick(r, "A", "B7", "KZ") + d() }, "case": func() string { return pick(r, "a", "b7", "kz") + d() }, "dash": func() string { return d()[:3] + "-" + d()[:3] },
					"star": func() string { return "*" + d() }, "dot": func() string { return d()[:3] + "." + d()[:3] }, "long": func() string { return d() + d() + d()[:1] },
				})
			}},
		{Name: "wrap", About: "Breaks a text into lines. The first line has the width.", Rules: []string{"long", "blank", "indent", "bullet", "break", "center"},
			Run: func(in string, off Off) string {
				all := lines(in)
				if len(all) == 0 {
					return ""
				}
				width, _ := strconv.Atoi(all[0])
				width = min(max(width, 2), 200) // with less than a letter and a hyphen it never ends
				var out []string
				cur := ""
				flush := func() {
					if cur != "" {
						out = append(out, cur)
					}
					cur = ""
				}
				for _, l := range all[1:] {
					if l == "" && !off["blank"] {
						flush()
						out = append(out, "")
						continue
					}
					if strings.HasPrefix(l, " ") && !off["indent"] {
						flush()
						out = append(out, l) // as it is
						continue
					}
					if a, ok := strings.CutPrefix(l, "^"); ok && !off["center"] {
						flush()
						out = append(out, strings.Repeat(" ", max(0, width-len(a))/2)+a)
						continue
					}
					if a, ok := strings.CutPrefix(l, "- "); ok && !off["bullet"] {
						flush()
						l = "* " + a // a paragraph of its own
					}
					for _, w := range strings.Fields(l) {
						if w == "//" && !off["break"] {
							flush()
							continue
						}
						for len(w) > width && !off["long"] {
							flush()
							out = append(out, w[:width-1]+"-")
							w = w[width-1:]
						}
						if cur != "" && len(cur)+1+len(w) > width {
							flush()
						}
						cur = strings.TrimSpace(cur + " " + w)
					}
				}
				flush()
				return strings.Join(out, "\n") + "\n"
			},
			Input: func(r *rand.Rand, rules map[string]bool) string {
				width := 12 + r.IntN(8)
				text := func() string {
					var w []string
					for range 5 {
						w = append(w, pick(r, words...))
					}
					return strings.Join(w, " ")
				}
				return strconv.Itoa(width) + "\n" + some(r, 2, rules, text, map[string]func() string{
					"long": func() string { return text() + " " + strings.Repeat("abcdefg", 4) }, "blank": func() string { return text() + "\n\n" + text() }, "indent": func() string { return "  " + text() },
					"bullet": func() string { return "- " + text() }, "break": func() string { return pick(r, words...) + " // " + text() }, "center": func() string { return "^" + pick(r, words...) },
				})
			}},
		{Name: "table", About: "Lines up the columns of comma-separated lines.", Rules: []string{"number", "cut", "uneven", "head", "line", "negative"},
			Run: func(in string, off Off) string {
				var rows [][]string
				var width []int
				for _, l := range lines(in) {
					if l == "-" && !off["line"] {
						rows = append(rows, nil)
						continue
					}
					if a, ok := strings.CutPrefix(l, "!"); ok && !off["head"] {
						l = strings.ToUpper(a)
					}
					f := strings.Split(l, ",")
					for i := range f {
						if n := len(f[i]); n > 2 && f[i][0] == '(' && f[i][n-1] == ')' && !off["negative"] {
							f[i] = "-" + f[i][1:n-1]
						}
						if len(f[i]) > 8 && !off["cut"] {
							f[i] = f[i][:7] + "~"
						}
						if i == len(width) {
							width = append(width, 0)
						}
						width[i] = max(width[i], len(f[i]))
					}
					rows = append(rows, f)
				}
				var b strings.Builder
				for _, f := range rows {
					if f == nil {
						sum := len(width) - 1
						for _, w := range width {
							sum += w
						}
						b.WriteString(strings.Repeat("=", max(0, sum)) + "\n")
						continue
					}
					var cells []string
					for i, w := range width {
						cell := "."
						if i < len(f) {
							cell = f[i]
						} else if off["uneven"] {
							cell = ""
						}
						if _, err := strconv.Atoi(cell); err == nil && !off["number"] {
							w = -w
						}
						cells = append(cells, fmt.Sprintf("%*s", -w, cell))
					}
					b.WriteString(strings.TrimRight(strings.Join(cells, "|"), " ") + "\n")
				}
				return b.String()
			},
			Input: func(r *rand.Rand, rules map[string]bool) string {
				w := func() string { return pick(r, words...) }
				return some(r, 3, rules, func() string { return w() + "," + w() + "," + w() }, map[string]func() string{
					"number": func() string { return w() + "," + strconv.Itoa(r.IntN(500)) + "," + w() }, "cut": func() string { return w() + w() + "," + w() + "," + w() }, "uneven": func() string { return w() + "," + w() },
					"head": func() string { return "!" + w() + "," + w() + "," + w() }, "line": func() string { return "-" }, "negative": func() string { return fmt.Sprintf("%s,(%d),%s", w(), 1+r.IntN(90), w()) },
				})
			}},
	},
}

var (
	durationPart = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([smhdw])`)
	variable     = regexp.MustCompile(`\$\$|\$#[a-z]+|\$\{[a-z]+/[0-9]\}|\$[A-Za-z]+|\$\{[A-Za-z]+(?::[^}]*)?\}`)
)
