package bound

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// rewriteCase is a golden expectation for RewriteShell after the semantics-
// preserving rewrite rules. mode is "allow", "run", "exec", "read", "diff", or "tree".
type rewriteCase struct {
	cmd     string
	mode    string
	note    string // substring of Reason when the hook adds a source limit
	contain string // optional substring that must appear in Command
}

func TestRewriteGolden(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "note.txt")
	_ = os.WriteFile(file, []byte("hi\n"), 0o644)

	cases := []rewriteCase{
		// allow: compound / interactive / follow
		{cmd: "go test ./... | tail -5", mode: "allow"},
		{cmd: "journalctl -f", mode: "allow"},
		{cmd: "journalctl -fu rdd-display", mode: "allow"},
		{cmd: "kubectl logs -f mypod", mode: "allow"},
		{cmd: "docker logs -f web", mode: "allow"},
		{cmd: "kubectl get pods -w", mode: "allow"},
		{cmd: "docker compose up", mode: "allow"},
		{cmd: "docker compose exec -it db psql", mode: "allow"},
		{cmd: "terraform apply", mode: "allow"},
		{cmd: "sudo journalctl -u ssh", mode: "allow"},
		{cmd: "ls -la", mode: "allow"},
		{cmd: "echo hi", mode: "allow"},
		{cmd: "git status", mode: "allow"},
		{cmd: "git status -s", mode: "allow"},
		{cmd: "git log --oneline", mode: "run", contain: "-n 50"},
		{cmd: "python3 -i script.py", mode: "allow"},
		{cmd: "bash -ic 'echo hi'", mode: "allow"},

		// env assignment / time prefix stay outside
		{cmd: "FOO=1 go test ./...", mode: "run", contain: "FOO=1"},
		{cmd: "time go test ./...", mode: "run", contain: "time"},

		// timeout stays inside argv
		{cmd: "timeout 60 go test ./...", mode: "run", contain: "timeout 60 go test"},

		// go test keeps -v
		{cmd: "go test -v ./...", mode: "run", contain: "go test -v ./..."},
		{cmd: "go test -v -run TestX ./internal/...", mode: "run", contain: "go test -v -run TestX"},

		// long-lived -> exec
		{cmd: "npm run dev", mode: "exec"},
		{cmd: "pnpm dev", mode: "exec"},
		{cmd: "yarn start", mode: "exec"},
		{cmd: "npx vite", mode: "exec"},
		{cmd: "go run .", mode: "exec"},
		{cmd: "cargo run --release", mode: "exec"},
		{cmd: "make serve", mode: "exec"},
		{cmd: "python3 -m http.server", mode: "exec"},

		// finite noisy -> run
		{cmd: "npm test", mode: "run"},
		{cmd: "pytest tests/unit -q", mode: "run"},
		{cmd: "cargo test", mode: "run"},
		{cmd: "make", mode: "run"},
		{cmd: "curl -s http://localhost:8080/health", mode: "run"},
		{cmd: "du -sh .", mode: "run"},
		{cmd: "ls -R", mode: "run"},

		// find
		{cmd: "find .", mode: "tree"},
		{cmd: "find", mode: "tree"},
		{cmd: "find src -name '*.go'", mode: "run", contain: "find src -name"},
		{cmd: "find . -type f -mtime -1", mode: "run", contain: "find . -type f"},
		{cmd: "find . -type d -empty -delete", mode: "run", contain: "-delete"},

		// git log
		{cmd: "git log", mode: "run", contain: "-n 50"},
		{cmd: "git log --author=ilya --since=2.weeks", mode: "run", contain: "git log --author=ilya --since=2.weeks"},
		{cmd: "git log -S needle -- main.go", mode: "run", contain: "git log -S needle -- main.go"},
		{cmd: "git log -n 5", mode: "run", contain: "git log -n 5"},

		// git diff
		{cmd: "git diff", mode: "diff"},
		{cmd: "git diff --cached src/a.go", mode: "diff"},
		{cmd: "git diff --stat", mode: "run", contain: "git diff --stat"},
		{cmd: "git diff --name-only", mode: "run", contain: "git diff --name-only"},

		// log sources with disclosed limits
		{cmd: "journalctl", mode: "run", note: "hook added", contain: "-n 5000"},
		{cmd: "journalctl -u nginx", mode: "run", note: "hook added", contain: "-n 5000"},
		{cmd: "journalctl -k -b --no-pager", mode: "run", contain: "journalctl -k -b --no-pager"},
		{cmd: "journalctl -u rdd-display -S 20:00 -U 21:00", mode: "run", contain: "journalctl -u rdd-display -S 20:00 -U 21:00"},
		{cmd: "kubectl logs pod-1", mode: "run", note: "hook added", contain: "--tail=5000"},
		{cmd: "kubectl logs pod-1 --tail=50", mode: "run", contain: "kubectl logs pod-1 --tail=50"},
		{cmd: "docker logs web --since 10m", mode: "run", contain: "docker logs web --since 10m"},
		{cmd: "docker logs -t web", mode: "run", note: "hook added"},
		{cmd: "docker compose logs api", mode: "run", note: "hook added"},

		// viewers
		{cmd: "cat " + file, mode: "read", contain: " read " + file},
		{cmd: "cat /nonexistent/file", mode: "allow"},
		{cmd: "less README.md", mode: "allow"}, // relative file may not exist from cwd
	}

	// README.md may exist in repo root; use an absolute known file for less/cat
	cases = append(cases, rewriteCase{cmd: "less " + file, mode: "read"})

	l := DefaultLimits()
	for _, c := range cases {
		t.Run(c.cmd, func(t *testing.T) {
			d := RewriteShell(c.cmd, dir, l)
			gotMode := classifyDecision(d)
			if gotMode != c.mode {
				t.Fatalf("mode=%s want=%s action=%s cmd=%q reason=%q", gotMode, c.mode, d.Action, d.Command, d.Reason)
			}
			if c.contain != "" && d.Action == "rewrite" && !strings.Contains(d.Command, c.contain) {
				t.Fatalf("command %q lacks %q", d.Command, c.contain)
			}
			if c.note != "" && !strings.Contains(d.Reason, c.note) {
				t.Fatalf("reason %q lacks note %q", d.Reason, c.note)
			}
			// Verbatim argv applies when the hook only wraps; skip when it inserts limits.
			if d.Action == "rewrite" && (gotMode == "run" || gotMode == "exec") && c.note == "" && !strings.Contains(d.Command, " --note ") {
				if !strings.Contains(d.Reason, "added -n") {
					assertVerbatimArgv(t, c.cmd, d.Command, gotMode)
				}
			}
		})
	}
}

func classifyDecision(d Decision) string {
	if d.Action == "allow" {
		return "allow"
	}
	argv, ok := SimpleArgv(d.Command)
	if !ok || len(argv) < 2 {
		return "rewrite"
	}
	i := 0
	for i < len(argv) && (argv[i] == "time" || looksEnvAssign(argv[i])) {
		i++
	}
	if i >= len(argv) || !isBoundExecutable(argv[i], Self()) {
		return "rewrite"
	}
	i++
	if i >= len(argv) {
		return "rewrite"
	}
	switch argv[i] {
	case "run", "exec", "read", "diff", "tree":
		return argv[i]
	}
	return "rewrite"
}

func assertVerbatimArgv(t *testing.T, original, rewritten, mode string) {
	t.Helper()
	orig, ok := SimpleArgv(original)
	if !ok {
		t.Fatalf("original not simple: %q", original)
	}
	rew, ok := SimpleArgv(rewritten)
	if !ok {
		t.Fatalf("rewritten not simple: %q", rewritten)
	}
	// peel outer VAR= / time
	outer := []string{}
	inner := orig
	for len(inner) > 0 && (inner[0] == "time" || looksEnvAssign(inner[0])) {
		outer = append(outer, inner[0])
		inner = inner[1:]
	}
	idx := -1
	for i := 0; i < len(rew)-1; i++ {
		if isBoundExecutable(rew[i], Self()) && i+2 < len(rew) && rew[i+1] == mode && rew[i+2] == "--" {
			idx = i + 3
			break
		}
	}
	if idx < 0 {
		t.Fatalf("no bound %s -- in %q", mode, rewritten)
	}
	gotOuter := rew[:idx-3]
	// skip bound path in outer comparison — outer is only time/env before bound
	if !reflect.DeepEqual(gotOuter, outer) {
		t.Fatalf("outer prefix: got %q want %q", gotOuter, outer)
	}
	if !reflect.DeepEqual(rew[idx:], inner) {
		t.Fatalf("argv after -- changed:\n got %q\nwant %q", rew[idx:], inner)
	}
}

func TestRewriteVerbatimArgvInvariant(t *testing.T) {
	cmds := []string{
		"go test -v ./...",
		"FOO=1 BAR=2 go test ./pkg",
		"time go vet ./...",
		"timeout 30 cargo test",
		"find . -name '*.go' -print",
		"git log -S needle -- main.go",
		"npm test",
		"pytest -q",
		"rg pattern src",
	}
	l := DefaultLimits()
	for _, cmd := range cmds {
		d := RewriteShell(cmd, "", l)
		if d.Action != "rewrite" {
			continue
		}
		mode := classifyDecision(d)
		if mode != "run" && mode != "exec" {
			continue
		}
		assertVerbatimArgv(t, cmd, d.Command, mode)
	}
}
