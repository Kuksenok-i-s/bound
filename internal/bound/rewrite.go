package bound

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Decision is the outcome of inspecting a shell command before it runs.
type Decision struct {
	Action  string // "allow" | "rewrite" | "deny"
	Command string // replacement command when Action == "rewrite"
	Reason  string // human/agent-readable explanation
}

// Self returns the absolute path of the running bound binary, falling back to
// "bound" on PATH. Hooks must use an absolute path: the agent's shell may not
// share the user's PATH.
func Self() string {
	if p, err := os.Executable(); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		return p
	}
	return "bound"
}

// Only simple argv commands are rewritten. Anything with pipes, redirects,
// substitutions, globs or compound operators is left alone: rewriting those
// is where other tools broke commands and caused retry turns.
var (
	// commands wrapped in `bound run --` (bounded envelope, spill file)
	wrapPrefixes = [][]string{
		{"go", "test"}, {"go", "build"}, {"go", "vet"}, {"go", "generate"}, {"go", "mod"},
		{"golangci-lint"}, {"staticcheck"},
		{"pytest"}, {"python", "-m", "pytest"}, {"python3", "-m", "pytest"}, {"tox"}, {"ruff"}, {"mypy"}, {"pip", "install"},
		{"npm", "test"}, {"npm", "run"}, {"npm", "install"}, {"npm", "ci"},
		{"pnpm", "test"}, {"pnpm", "install"}, {"pnpm", "run"},
		{"yarn", "test"}, {"yarn", "install"},
		{"bun", "test"}, {"node", "--test"}, {"jest"}, {"vitest"}, {"tsc"}, {"eslint"},
		{"cargo", "test"}, {"cargo", "build"}, {"cargo", "check"}, {"cargo", "clippy"},
		{"make"}, {"mvn"}, {"gradle"}, {"./gradlew"}, {"dotnet", "test"}, {"dotnet", "build"},
		{"docker", "build"}, {"docker", "compose"}, {"docker-compose"},
		{"terraform", "plan"},
		{"kubectl", "get"}, {"kubectl", "describe"},
		{"rg"}, {"grep"}, {"ag"}, {"find"}, {"tree"}, {"ls", "-R"}, {"du"},
		{"git", "show"}, {"git", "blame"}, {"git", "grep"}, {"git", "ls-files"}, {"git", "log"},
		{"curl"}, {"wget"}, {"http"},
	}
	longLivedPrefixes = [][]string{
		{"go", "run"}, {"cargo", "run"},
		{"npx"},
		{"python3", "-m", "http.server"}, {"python", "-m", "http.server"},
	}
	longLivedScriptNames = map[string]bool{
		"dev": true, "start": true, "serve": true, "watch": true, "preview": true, "storybook": true,
	}
	longLivedMakeTargets = map[string]bool{
		"serve": true, "dev": true, "watch": true, "run": true, "up": true,
	}
	gitLogFormatFlags = map[string]bool{
		"--oneline": true, "--stat": true, "--graph": true, "--decorate": true,
		"--pretty": true, "--format": true, "--abbrev-commit": true,
	}
	gitDiffFormatFlags = []string{
		"--stat", "--name-only", "--name-status", "--numstat", "--shortstat",
		"--raw", "--quiet", "--exit-code",
	}
	journalSelectors = []string{
		"-n", "--lines", "-S", "--since", "-U", "--until",
		"-b", "--boot", "-k", "-g", "--grep", "-p", "--priority",
		"-c", "--cursor", "--after-cursor",
	}
	followWatchFlags = []string{
		"-f", "--follow", "-w", "--watch",
		"-i", "--interactive", "--tty", "-it", "-ti",
	}
)

// RewriteShell decides what to do with a shell command the agent is about to run.
// The hook never changes what a command does or selects. It may only wrap with
// the argv preserved verbatim, or substitute a read-only viewer for an exactly
// equivalent shape.
func RewriteShell(cmd string, cwd string, l Limits) Decision {
	selfPath := Self()
	self := quoteForHook(selfPath)
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return Decision{Action: "allow"}
	}
	argv, ok := SimpleArgv(cmd)
	if !ok {
		return Decision{Action: "allow", Reason: "compound command; not rewritten"}
	}
	if isBoundExecutable(argv[0], selfPath) {
		return Decision{Action: "allow"}
	}

	// Outer prefixes that stay in front of `bound`: VAR=value and `time`.
	outer, rest := splitOuterPrefixes(argv)
	if len(rest) == 0 {
		return Decision{Action: "allow"}
	}
	if filepath.Base(rest[0]) == "sudo" {
		return Decision{Action: "allow", Reason: "sudo left untouched"}
	}

	// Inner wrappers kept inside the captured argv for classification.
	base := stripInnerWrappers(rest)
	if len(base) == 0 {
		return Decision{Action: "allow"}
	}
	name := filepath.Base(base[0])

	if isFollowOrInteractive(name, base) {
		return Decision{Action: "allow", Reason: "follow/watch/interactive command; not rewritten"}
	}

	// Exact viewer shapes.
	switch name {
	case "cat", "less", "more", "bat":
		if isWindows && (name == "type" || name == "Get-Content" || name == "gc") {
			break
		}
		if f, ok := singleFile(base[1:], cwd); ok {
			return Decision{Action: "rewrite", Command: joinOuter(outer, self+" read "+quoteWord(f)), Reason: "file read routed through bound read"}
		}
		return Decision{Action: "allow"}
	case "type", "Get-Content", "gc":
		if !isWindows {
			return Decision{Action: "allow"}
		}
		if f, ok := singleFile(base[1:], cwd); ok {
			return Decision{Action: "rewrite", Command: joinOuter(outer, self+" read "+quoteWord(f)), Reason: "file read routed through bound read"}
		}
		return Decision{Action: "allow"}
	case "git":
		if len(base) > 1 {
			switch base[1] {
			case "diff":
				if hasAny(base, gitDiffFormatFlags) {
					return wrapRun(outer, self, rest, "git diff with explicit format; wrapped verbatim")
				}
				return Decision{Action: "rewrite", Command: joinOuter(outer, self+" diff "+ShellQuote(base[2:])), Reason: "git diff routed through bound diff"}
			case "log":
				return rewriteGitLog(outer, self, rest, base)
			case "status":
				return Decision{Action: "allow", Reason: "git status left unchanged"}
			}
		}
	case "find":
		if isWindows {
			return Decision{Action: "allow"}
		}
		if isBareFind(base) {
			target := "."
			if len(base) >= 2 {
				target = base[1]
			}
			return Decision{Action: "rewrite", Command: joinOuter(outer, self+" tree "+quoteWord(target)), Reason: "unfiltered find routed through bound tree"}
		}
		return wrapRun(outer, self, rest, "find with predicates; wrapped verbatim")
	}

	// Log sources: may add a disclosed limit when none is present.
	if d, ok := rewriteLogSource(outer, self, rest, base, name, l); ok {
		return d
	}

	// Long-lived commands -> exec (no timeout).
	if isLongLived(base) {
		return wrapExec(outer, self, rest, "long-lived command; captured without timeout")
	}

	for _, p := range wrapPrefixes {
		if hasPrefix(base, p) {
			return wrapRun(outer, self, rest, "wrapped in bound run (bounded envelope, full output spilled to file)")
		}
	}

	if !isWindows && len(base) > 1 {
		switch filepath.Base(base[0]) {
		case "python", "python3":
			if !pythonInteractive(base) {
				return wrapExec(outer, self, rest, "Python output captured without changing argv")
			}
		case "sh", "bash", "dash", "zsh", "ksh":
			// Only when the shell is the first word of the captured argv (no env/timeout wrapper).
			if len(base) == len(rest) && len(rest) >= 3 && (rest[1] == "-c" || rest[1] == "-lc") {
				return wrapExec(outer, self, rest, "explicit shell argv captured without rewriting its script")
			}
		}
	}
	return Decision{Action: "allow"}
}

func looksEnvAssign(s string) bool {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 {
		return false
	}
	for _, r := range s[:eq] {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func splitOuterPrefixes(argv []string) (outer, rest []string) {
	rest = argv
	for len(rest) > 0 {
		if rest[0] == "time" || looksEnvAssign(rest[0]) {
			outer = append(outer, rest[0])
			rest = rest[1:]
			continue
		}
		break
	}
	return outer, rest
}

func stripInnerWrappers(argv []string) []string {
	base := argv
	for len(base) > 0 {
		name := filepath.Base(base[0])
		switch name {
		case "env", "nice", "stdbuf":
			if name == "stdbuf" && len(base) > 1 {
				// stdbuf [-o 0] cmd... — skip flags that take a value
				i := 1
				for i < len(base) && strings.HasPrefix(base[i], "-") {
					if base[i] == "-o" || base[i] == "-i" || base[i] == "-e" {
						i += 2
						continue
					}
					i++
				}
				if i < len(base) {
					base = base[i:]
					continue
				}
			}
			if len(base) > 1 {
				base = base[1:]
				// env may have VAR=value before the command
				for len(base) > 0 && looksEnvAssign(base[0]) {
					base = base[1:]
				}
				continue
			}
		case "timeout":
			// timeout [options] DURATION command
			if len(base) >= 3 {
				i := 1
				for i < len(base) && strings.HasPrefix(base[i], "-") {
					if base[i] == "-s" || base[i] == "--signal" || base[i] == "-k" || base[i] == "--kill-after" {
						i += 2
						continue
					}
					i++
				}
				if i < len(base) {
					i++ // duration
				}
				if i < len(base) {
					base = base[i:]
					continue
				}
			}
		}
		break
	}
	return base
}

func joinOuter(outer []string, cmd string) string {
	if len(outer) == 0 {
		return cmd
	}
	return ShellQuote(outer) + " " + cmd
}

func wrapRun(outer []string, self string, rest []string, reason string) Decision {
	return Decision{Action: "rewrite", Command: joinOuter(outer, self+" run -- "+ShellQuote(rest)), Reason: reason}
}

func wrapRunNote(outer []string, self string, rest []string, note, reason string) Decision {
	return Decision{Action: "rewrite", Command: joinOuter(outer, self+" run --note "+quoteWord(note)+" -- "+ShellQuote(rest)), Reason: reason}
}

func wrapExec(outer []string, self string, rest []string, reason string) Decision {
	return Decision{Action: "rewrite", Command: joinOuter(outer, self+" exec -- "+ShellQuote(rest)), Reason: reason}
}

func isFollowOrInteractive(name string, base []string) bool {
	if hasFollowFlag(base) {
		return true
	}
	switch name {
	case "docker":
		if len(base) >= 2 && base[1] == "compose" {
			if len(base) >= 3 {
				switch base[2] {
				case "up":
					return !hasAny(base, []string{"-d", "--detach"})
				case "exec", "run":
					return true
				}
			}
		}
		if len(base) >= 2 && (base[1] == "exec" || base[1] == "run" || base[1] == "attach") {
			return true
		}
	case "docker-compose":
		if len(base) >= 2 {
			switch base[1] {
			case "up":
				return !hasAny(base, []string{"-d", "--detach"})
			case "exec", "run":
				return true
			}
		}
	case "kubectl":
		if len(base) >= 2 {
			switch base[1] {
			case "exec", "attach", "port-forward", "edit":
				return true
			}
		}
	case "terraform":
		if len(base) >= 2 && (base[1] == "apply" || base[1] == "destroy") {
			return !hasAny(base, []string{"-auto-approve", "--auto-approve"})
		}
	}
	return false
}

func hasFollowFlag(argv []string) bool {
	for _, a := range argv {
		for _, f := range followWatchFlags {
			if a == f {
				return true
			}
		}
		// combined short flags: -fu (journalctl follow), -fit, -it, -ti.
		// Lone -t is NOT follow: docker logs -t means timestamps.
		if len(a) >= 2 && a[0] == '-' && a[1] != '-' && !isNumericFlag(a) {
			if strings.ContainsRune(a[1:], 'f') || strings.ContainsRune(a[1:], 'w') {
				return true
			}
			if a == "-it" || a == "-ti" {
				return true
			}
		}
	}
	return false
}

func isNumericFlag(a string) bool {
	if len(a) < 2 || a[0] != '-' {
		return false
	}
	_, err := strconv.Atoi(a[1:])
	return err == nil
}

func isLongLived(base []string) bool {
	for _, p := range longLivedPrefixes {
		if hasPrefix(base, p) {
			return true
		}
	}
	name := filepath.Base(base[0])
	switch name {
	case "npm", "pnpm", "yarn", "bun":
		script := npmScriptName(base)
		return longLivedScriptNames[script]
	case "make":
		for _, a := range base[1:] {
			if strings.HasPrefix(a, "-") {
				continue
			}
			return longLivedMakeTargets[a]
		}
	}
	return false
}

func npmScriptName(base []string) string {
	name := filepath.Base(base[0])
	if name == "npx" {
		return "npx"
	}
	for i := 1; i < len(base); i++ {
		a := base[i]
		if a == "run" && i+1 < len(base) {
			return base[i+1]
		}
		if !strings.HasPrefix(a, "-") && a != "run" {
			// yarn start / pnpm dev / bun start
			return a
		}
	}
	return ""
}

func isBareFind(base []string) bool {
	if len(base) == 1 {
		return true
	}
	if len(base) == 2 && !strings.HasPrefix(base[1], "-") {
		return true
	}
	return false
}

func rewriteGitLog(outer []string, self string, rest, base []string) Decision {
	if hasAny(base, []string{"-n", "--max-count", "-1", "-2", "-3", "-5", "-10", "-20", "-50"}) || hasNumFlag(base) {
		return wrapRun(outer, self, rest, "git log with count; wrapped verbatim")
	}
	if gitLogHasFilter(base) {
		return wrapRun(outer, self, rest, "git log with filter/path; wrapped verbatim")
	}
	// format-only (or bare): insert -n 50 at index 2 of the git log argv inside rest
	inserted := insertAfterGitLog(rest, "-n", "50")
	return wrapRun(outer, self, inserted, "git log without a count; added -n 50")
}

func gitLogHasFilter(base []string) bool {
	filters := []string{"-S", "-G", "--grep", "--author", "--since", "--until", "--after", "--before", "--all-match"}
	if hasAny(base, filters) {
		return true
	}
	for _, a := range base[2:] {
		if a == "--" {
			return true
		}
		if !strings.HasPrefix(a, "-") {
			// revision range or path
			return true
		}
		key := a
		if i := strings.IndexByte(a, '='); i > 0 {
			key = a[:i]
		}
		if gitLogFormatFlags[key] {
			continue
		}
		// unknown flag — treat as filter-ish and wrap verbatim without inserting
		return true
	}
	return false
}

func insertAfterGitLog(rest []string, flags ...string) []string {
	out := make([]string, 0, len(rest)+len(flags))
	// find "log" in rest (may be after timeout/env)
	inserted := false
	for i, a := range rest {
		out = append(out, a)
		if !inserted && a == "log" {
			out = append(out, flags...)
			inserted = true
			_ = i
		}
	}
	if !inserted {
		out = append(out, flags...)
	}
	return out
}

func rewriteLogSource(outer []string, self string, rest, base []string, name string, l Limits) (Decision, bool) {
	limit := l.LogSourceLines
	if limit <= 0 {
		limit = 5000
	}
	switch name {
	case "journalctl":
		argv := append([]string{}, rest...)
		var added []string
		if !hasAny(base, journalSelectors) && !hasCombinedJournalLimit(base) {
			nflag := []string{"-n", strconv.Itoa(limit)}
			argv = append(argv, nflag...)
			added = append(added, strings.Join(nflag, " "))
		}
		if len(added) == 0 {
			return wrapRun(outer, self, rest, "journalctl wrapped in bound run"), true
		}
		note := "hook added " + strings.Join(added, ", ") + "; spill is not the full journal"
		return wrapRunNote(outer, self, argv, note, "hook added "+strings.Join(added, ", ")), true
	case "kubectl":
		if !isLogRead(name, base) {
			return Decision{}, false
		}
		return rewriteContainerLogs(outer, self, rest, base, limit, "--tail="+strconv.Itoa(limit), "--timestamps")
	case "docker", "docker-compose":
		if !isLogRead(name, base) {
			return Decision{}, false
		}
		return rewriteContainerLogs(outer, self, rest, base, limit, "--tail="+strconv.Itoa(limit), "-t")
	}
	return Decision{}, false
}

func hasCombinedJournalLimit(base []string) bool {
	for _, a := range base {
		if strings.HasPrefix(a, "--lines=") || strings.HasPrefix(a, "-n=") {
			return true
		}
		// -n300 without space
		if len(a) > 2 && strings.HasPrefix(a, "-n") && a[2] >= '0' && a[2] <= '9' {
			return true
		}
	}
	return false
}

func rewriteContainerLogs(outer []string, self string, rest, base []string, limit int, tailFlag, stampFlag string) (Decision, bool) {
	argv := append([]string{}, rest...)
	var added []string
	tailFlags := []string{"--tail", "--since", "--since-time", "-n"}
	if name := filepath.Base(base[0]); name == "kubectl" {
		tailFlags = []string{"--tail", "--since", "--since-time"}
	}
	if !hasAny(base, tailFlags) {
		argv = append(argv, tailFlag)
		added = append(added, tailFlag)
	}
	stampHave := []string{"-t", "--timestamps", "--timestamps=true", "--timestamps=false"}
	if filepath.Base(base[0]) == "kubectl" {
		stampHave = []string{"--timestamps", "--timestamps=true", "--timestamps=false"}
	}
	if !hasAny(base, stampHave) {
		argv = append(argv, stampFlag)
		added = append(added, stampFlag+" (source timestamps)")
	}
	if len(added) == 0 {
		return wrapRun(outer, self, rest, "log read wrapped in bound run"), true
	}
	note := "hook added " + strings.Join(added, ", ") + "; spill may be source-limited"
	return wrapRunNote(outer, self, argv, note, "hook added "+strings.Join(added, ", ")), true
}

func pythonInteractive(argv []string) bool {
	if len(argv) < 2 {
		return true
	}
	if argv[1] == "-" {
		return true
	}
	for _, arg := range argv[1:] {
		if arg == "--inspect" {
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "i") {
			return true
		}
	}
	return false
}

// Idempotence depends on the executable, not mentions of bound in arguments.
func isBoundExecutable(executable, self string) bool {
	if filepath.Clean(executable) == filepath.Clean(self) {
		return true
	}
	name := filepath.Base(executable)
	if isWindows {
		name = strings.ToLower(executable[strings.LastIndexAny(executable, `/\`)+1:])
	}
	// Tests run as bound.test; treat that as the bound binary too.
	return name == "bound" || name == "bound.exe" || name == "bound.test"
}

func isLogRead(name string, argv []string) bool {
	switch name {
	case "journalctl":
		return true
	case "kubectl", "docker", "docker-compose":
		return len(argv) > 1 && argv[1] == "logs" || (len(argv) > 2 && argv[1] == "compose" && argv[2] == "logs")
	}
	return false
}

func hasPrefix(argv, prefix []string) bool {
	if len(argv) < len(prefix) {
		return false
	}
	for i, p := range prefix {
		a := argv[i]
		if i == 0 {
			a = filepath.Base(a)
		}
		if a != p {
			return false
		}
	}
	return true
}

func hasAny(argv []string, flags []string) bool {
	for _, a := range argv {
		for _, f := range flags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return true
			}
		}
	}
	return false
}

func hasNumFlag(argv []string) bool {
	for _, a := range argv {
		if len(a) > 1 && a[0] == '-' && a[1] >= '0' && a[1] <= '9' {
			return true
		}
	}
	return false
}

func singleFile(args []string, cwd string) (string, bool) {
	var files []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return "", false
		}
		files = append(files, a)
	}
	if len(files) != 1 {
		return "", false
	}
	p := files[0]
	if !filepath.IsAbs(p) && cwd != "" {
		p = filepath.Join(cwd, p)
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return "", false
	}
	return files[0], true
}
