package bound

import (
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRewriteBoundMentionInArgumentsDoesNotBypass(t *testing.T) {
	for _, command := range []string{
		`go test ./... -args 'bound text'`,
		`git show --format='bound text' HEAD`,
		`python3 -m pytest -k 'bound text'`,
		`grep 'bound ' file.log`,
	} {
		t.Run(command, func(t *testing.T) {
			got := RewriteShell(command, "", DefaultLimits())
			if got.Action != "rewrite" {
				t.Fatalf("argument bypassed rewriting: %#v", got)
			}
			original, ok := SimpleArgv(command)
			if !ok {
				t.Fatal("test command is not simple argv")
			}
			rewritten, ok := SimpleArgv(got.Command)
			if !ok || len(rewritten) < 3 || !reflect.DeepEqual(rewritten[3:], original) {
				t.Fatalf("arguments changed: %s", got.Command)
			}
		})
	}
}

func TestRewriteBoundExecutableRecognitionIsExact(t *testing.T) {
	for _, executable := range []string{"bound", "bound.exe", "/opt/bound", "/path with spaces/bound", Self()} {
		command := quoteWord(executable) + " run -- go test ./..."
		if got := RewriteShell(command, "", DefaultLimits()); got.Action != "allow" {
			t.Fatalf("bound command not idempotent: %s => %#v", command, got)
		}
	}
	// The executable shares the full self path prefix but is a different argv
	// word. It still belongs to the existing make classification.
	command := quoteWord(filepath.Join(Self(), "make"))
	if got := RewriteShell(command, "", DefaultLimits()); got.Action != "rewrite" {
		t.Fatalf("self path prefix bypassed rewriting: %#v", got)
	}
	for _, executable := range []string{"unbound", "bound-extra", "/tmp/notbound", "/tmp/bound/make"} {
		if isBoundExecutable(executable, Self()) {
			t.Errorf("unrelated executable recognized as bound: %s", executable)
		}
	}
}

func TestRewriteNewBoundRecognitionKeepsClassification(t *testing.T) {
	for _, command := range []string{"make | cat", "bound run -- make; make"} {
		if got := RewriteShell(command, "", DefaultLimits()); got.Action != "allow" {
			t.Fatalf("classification changed for %s: %#v", command, got)
		}
	}
	first := RewriteShell("make", "", DefaultLimits())
	if first.Action != "rewrite" || !strings.Contains(first.Command, " run -- make") {
		t.Fatalf("make classification changed: %#v", first)
	}
	if second := RewriteShell(first.Command, "", DefaultLimits()); second.Action != "allow" {
		t.Fatalf("rewritten command was wrapped twice: %#v", second)
	}
}

func TestSimpleArgvPOSIXEscapesMatchShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell unavailable")
	}
	for _, command := range []string{
		`python3 -c "print('a\nb')" "\q"`,
		`python3 script.py "" 'bound | ; $(literal)'`,
		`printf "\$literal\` + "`" + `\"\\"`,
		"printf x\\\ny",
		"printf \"x\\\ny\"",
		"printf \\\nvalue",
		"printf trailing\\ ",
	} {
		t.Run(command, func(t *testing.T) {
			got, ok := simpleArgv(command, false)
			if !ok {
				t.Fatalf("literal argv unexpectedly rejected: %q", command)
			}
			// The fixture contains only quoted literals and escapes. printf
			// exposes the real shell's argv without running the fixture command.
			out, err := exec.Command(sh, "-c", `printf '%s\000' `+command).Output()
			if err != nil {
				t.Fatalf("shell rejected fixture: %v", err)
			}
			want := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("argv differs from POSIX shell: got=%q want=%q", got, want)
			}
		})
	}
}

func TestSimpleArgvPOSIXRejectsTrailingEscape(t *testing.T) {
	for _, command := range []string{"python3 script.py\\", "go test ./... \\"} {
		if argv, ok := simpleArgv(command, false); ok {
			t.Errorf("unfinished escape accepted: %q => %q", command, argv)
		}
		if !isWindows {
			if got := RewriteShell(command, "", DefaultLimits()); got.Action != "allow" {
				t.Errorf("unfinished escape rewritten: %q => %#v", command, got)
			}
		}
	}
}

func TestRewritePythonAndExplicitShellPreserveArgv(t *testing.T) {
	if isWindows {
		t.Skip("new raw-command coverage is POSIX-only")
	}
	heredoc := "printf '%s\\n' \"$1\"; cat <<'EOF'\nbound | literal\nEOF\n"
	tests := []struct {
		command string
		want    []string
		mode    string
	}{
		{`python3 -c "print('a\nb')" "\q"`, []string{"python3", "-c", `print('a\nb')`, `\q`}, "exec"},
		{`python -c 'print("bound | literal")'`, []string{"python", "-c", `print("bound | literal")`}, "exec"},
		{`python3 'script name.py' 'a;b' ''`, []string{"python3", "script name.py", "a;b", ""}, "exec"},
		{`python3 -m json.tool data.json`, []string{"python3", "-m", "json.tool", "data.json"}, "exec"},
		{`python3 -m pytest -k 'bound text'`, []string{"python3", "-m", "pytest", "-k", "bound text"}, "run"},
		{"sh -c " + quoteWord(heredoc) + " label 'a b'", []string{"sh", "-c", heredoc, "label", "a b"}, "exec"},
		{`/bin/bash -lc 'printf "%s\n" "$HOME"; true' label`, []string{"/bin/bash", "-lc", `printf "%s\n" "$HOME"; true`, "label"}, "exec"},
		{`zsh -c 'printf "bound text\n"'`, []string{"zsh", "-c", `printf "bound text\n"`}, "exec"},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			got := RewriteShell(tt.command, "", DefaultLimits())
			if got.Action != "rewrite" {
				t.Fatalf("command not captured: %#v", got)
			}
			argv, ok := SimpleArgv(got.Command)
			if !ok || len(argv) < 3 || argv[1] != tt.mode || argv[2] != "--" || !reflect.DeepEqual(argv[3:], tt.want) {
				t.Fatalf("argv changed: %q; want %s -- %q", argv, tt.mode, tt.want)
			}
			if again := RewriteShell(got.Command, "", DefaultLimits()); again.Action != "allow" {
				t.Fatalf("captured command wrapped twice: %#v", again)
			}
		})
	}
}

func TestRewriteRawCoverageSkipsInteractiveAndAmbiguousCommands(t *testing.T) {
	for _, command := range []string{
		"python", "python3", "python3 -", "python3 -i script.py", "python3 -qi script.py", "python3 --inspect script.py",
		"bash -ic 'echo hi'", "bash -lic 'echo hi'", "sh script.sh", "fish -c 'echo hi'",
		"python3 <<'PY'\nprint('hi')\nPY", "python3 script.py | cat", `python3 -c "$CODE"`,
	} {
		if got := RewriteShell(command, "", DefaultLimits()); got.Action != "allow" {
			t.Errorf("unsupported/interactive command rewritten: %q => %#v", command, got)
		}
	}
	// time stays outside; env stays inside and classifies the inner command.
	if got := RewriteShell("time python3 script.py", "", DefaultLimits()); got.Action != "rewrite" || !strings.Contains(got.Command, "exec -- python3 script.py") {
		t.Errorf("time python3: %#v", got)
	}
	if got := RewriteShell("env python3 script.py", "", DefaultLimits()); got.Action != "rewrite" || !strings.Contains(got.Command, "exec -- env python3 script.py") {
		t.Errorf("env python3: %#v", got)
	}
}
