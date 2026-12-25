package config

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// runner is a program that runs a script, or another command. Its options are
// lists of words. For a long one that is in none, see settings and standsAlone.
type runner struct {
	names    string
	what     int    // what it runs: wordScript, wordCommand, wordCode, or wordData for none
	subs     string // words that come before that, as in uv run
	direct   bool   // it also runs a script without them, as in bun x.ts
	operands int    // how many words come before the command, as in timeout 60
	files    bool   // the command can be a script without a slash: uv run x.py
	xargs    bool   // it adds arguments to the command
	shell    bool   // its code is for a shell
	words    bool   // an option after one dash is a word, not letters
	named    bool   // a bare word is a script of package.json: bun run test

	values   string // options that take the next word
	loads    string // that name code to run first
	script   string // that name the script
	code     string // that take code instead of a script
	commands string // that a command or a module follows
	checks   string // with which it runs nothing
	attached string // letters whose value is the rest of the word
}

const (
	nodeValues = "-C --conditions --input-type --inspect-port --title --watch-path --test-name-pattern --test-reporter-destination --test-concurrency --cpu-prof-dir --cpu-prof-name --heap-prof-dir --diagnostic-dir --disable-warning --allow-fs-read --allow-fs-write --run"
	nodeLoads  = "-r --require --import --loader --experimental-loader --test-reporter"
	nodeCode   = "-e --eval -p --print -pe"
	projectDir = "-C -P -n -p -e --directory --project --cwd --name --prefix --environment --manifest-path --gemfile"
	npmValues  = "-p --package -w --workspace -F --filter -C --dir --prefix --cwd"
)

var runners = []*runner{
	{names: "sh bash zsh dash ksh", what: wordScript, shell: true, values: "-o -O", loads: "--rcfile --init-file", code: "-c", checks: "-n"},
	{names: "fish", what: wordScript, values: "-o -d", code: "-c -C --command --init-command", checks: "-n --no-execute"},
	{names: "source .", what: wordScript},
	{names: "eval trap", what: wordCode, shell: true},
	{names: "python pypy", what: wordScript, values: "-W -X --check-hash-based-pycs", code: "-c", commands: "-m"},
	{names: "node", what: wordScript, values: nodeValues, loads: nodeLoads, code: nodeCode, checks: "-c --check"},
	{names: "tsx", what: wordScript, subs: "watch", direct: true, values: nodeValues, loads: nodeLoads, code: nodeCode},
	{names: "ts-node", what: wordScript, values: "-I --ignore -D --ignoreDiagnostics -O --compilerOptions -P --project", loads: "-r --require", code: nodeCode},
	{names: "ruby", what: wordScript, values: "-I -C -E --encoding --external-encoding --internal-encoding", loads: "-r", code: "-e", checks: "-c", attached: "FKTWix"},
	{names: "perl", what: wordScript, values: "-I", code: "-e -E", checks: "-c", attached: "CDFMVimx"},
	{names: "php", what: wordScript, values: "-d --define -S --server -t --docroot -c --php-ini", loads: "-z --zend-extension", script: "-f --file -F --process-file", code: "-r --run -B -R -E", checks: "-l --syntax-check"},
	{names: "lua luajit", what: wordScript, loads: "-l", code: "-e"},
	{names: "Rscript", what: wordScript, code: "-e"},
	{names: "java", what: wordScript, words: true, values: "-cp -classpath -class-path -p -module-path -add-modules", loads: "-javaagent", script: "-jar -m -module"},
	{names: "coverage", what: wordScript, subs: "run", values: "--source --omit --include --context --concurrency --data-file --rcfile", commands: "-m"},
	{names: "go", what: wordScript, subs: "run", words: true, values: "-C -p -tags -ldflags -gcflags -asmflags -gccgoflags -mod -exec -toolexec -pkgdir -buildmode -compiler -covermode -coverpkg -installsuffix -modfile -overlay -pgo"},
	{names: "deno", what: wordScript, subs: "run", direct: true, values: "--ext -L --log-level --cert --location --seed --lock -c --import-map", loads: "--preload --require"},
	{names: "bun", what: wordScript, subs: "run", direct: true, named: true, values: "--cwd -F --filter --conditions --port --shell -c -d --define", loads: "-r --preload --require --import", code: "-e --eval -p --print"},

	{names: "awk gawk mawk", what: wordData, values: "-v -F --assign --field-separator", loads: "-f --file -i --include -E --exec"},
	{names: "sed gsed", what: wordData, values: "-e --expression -l", loads: "-f --file", attached: "i"},
	{names: "jq", what: wordData, values: "-L --indent", loads: "-f --from-file"},
	{names: "make gmake", what: wordData, values: "-C --directory -I --include-dir -o --old-file -W --what-if --eval", loads: "-f --file --makefile"},
	{names: "find", what: wordData, words: true, commands: "-exec -execdir -ok -okdir"},

	{names: "env", what: wordCommand, shell: true, values: "-u --unset -C --chdir -P", code: "-S --split-string"},
	{names: "sudo", what: wordCommand, values: "-u --user -g --group -h --host -p --prompt -C --close-from -D --chdir -R --chroot -T --command-timeout -U --other-user -r --role -t --type"},
	{names: "doas", what: wordCommand, values: "-u -C -a"},
	{names: "xargs gxargs parallel", what: wordCommand, xargs: true, values: "-n -I -P -L -s -E -d -a -J -R -S -j --jobs --arg-file --delimiter --max-args --max-procs --max-chars --process-slot-var", attached: "eil"},
	{names: "nice", what: wordCommand, values: "-n --adjustment"},
	{names: "ionice", what: wordCommand, values: "-c --class -n --classdata"},
	{names: "time gtime", what: wordCommand, values: "-f --format -o --output"},
	{names: "timeout gtimeout", what: wordCommand, operands: 1, values: "-s --signal -k --kill-after"},
	{names: "stdbuf", what: wordCommand, values: "-i --input -o --output -e --error"},
	{names: "exec", what: wordCommand, values: "-a"},
	{names: "command", what: wordCommand, checks: "-v -V"},
	{names: "caffeinate", what: wordCommand, values: "-t -w"},
	{names: "watch", what: wordCommand, values: "-n --interval"},
	{names: "flock", what: wordCommand, shell: true, operands: 1, values: "-w --wait --timeout -E --conflict-exit-code", code: "-c --command"},
	{names: "direnv", what: wordCommand, subs: "exec", operands: 1},
	{names: "nohup setsid builtin cross-env dotenv", what: wordCommand},
	{names: "npx bunx pnpx", what: wordCommand, shell: true, values: npmValues, code: "-c --call"},
	{names: "npm pnpm yarn", what: wordCommand, shell: true, subs: "exec x dlx", values: npmValues, code: "-c --call"},
	{names: "uvx", what: wordCommand, values: "--from --with --with-editable -p --python --index --index-url --directory --project -c"},
	{names: "uv", what: wordCommand, subs: "run tool", files: true, values: "--with --with-editable -p --python --extra --group --no-group --only-group --package --index --index-url --default-index --extra-index-url -i -f --find-links --directory --project --cache-dir --color",
		script: "-s --script --gui-script", commands: "-m --module"},
	{names: "poetry pipenv pdm hatch rye pixi conda mamba micromamba", what: wordCommand, subs: "run", files: true, values: projectDir},
	{names: "bundle", what: wordCommand, subs: "exec", values: projectDir},
}

var (
	// binDir holds programs. Elsewhere a script can have the name of one.
	binDir = regexp.MustCompile(`(^|/)(s?bin|\.bin|shims)/[^/]+$`)
	// standsAlone is an option that isn't listed and probably takes no value.
	// The second part is for go and java, whose words have one dash.
	standsAlone = regexp.MustCompile(`^--?(no|allow|enable|disable|experimental|trace|expose|harmony|inspect|watch|test|unstable|isolated|locked|frozen|offline|quiet|verbose|preserve|foreground|yes)(-|$)` +
		`|^-(a|n|v|x|race|msan|asan|cover|json|work|trimpath|linkshared|modcacherw|buildvcs|ea|da|server|[XD].*)$`)
	// settings is an option whose value is a file that the program only reads.
	settings = regexp.MustCompile(`^--[a-z-]*(config|rcfile|env-file|tsconfig|requirements|constraints|overrides)(-file|-override|-if-exists)?$`)
)

// runnerFor returns what Mola knows about a program, or nil.
func runnerFor(program string) *runner {
	if strings.Contains(program, "/") && !binDir.MatchString(program) {
		return nil
	}
	name := filepath.Base(program)
	if name != "." {
		name = strings.TrimRight(name, "0123456789.-") // python3.12
	}
	for _, r := range runners {
		if slices.Contains(strings.Fields(r.names), name) {
			return r
		}
	}
	return nil
}

// option returns what the word after an option is. For one with which the
// program runs nothing, that is wordData.
func (r *runner) option(name string) (next int, ok bool) {
	for _, o := range []struct {
		names string
		next  int
	}{{r.values, wordValue}, {r.loads, wordLoad}, {r.script, wordOpen}, {r.code, wordCode}, {r.commands, wordModule}, {r.checks, wordData}} {
		if slices.Contains(strings.Fields(o.names), name) {
			return o.next, true
		}
	}
	if settings.MatchString(name) && !standsAlone.MatchString(name) {
		return wordValue, true
	}
	return 0, false
}
