package bound

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func readRawResult(t *testing.T, dir string) ([]byte, rawResult) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one artifact: %v %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile(files[0] + ".meta.json")
	if err != nil {
		t.Fatal(err)
	}
	var result rawResult
	if err := json.Unmarshal(meta, &result); err != nil {
		t.Fatal(err)
	}
	if result.Path != files[0] || result.Bytes != int64(len(raw)) {
		t.Fatalf("metadata does not match retained artifact: %+v bytes=%d", result, len(raw))
	}
	return raw, result
}

func checkRawResultView(t *testing.T, view []byte, result rawResult, budget int) {
	t.Helper()
	if len(view) > budget || !utf8.Valid(view) {
		t.Fatalf("view bytes=%d budget=%d valid_utf8=%v", len(view), budget, utf8.Valid(view))
	}
	for _, want := range []string{"full: " + result.Path + "\n", "status: " + result.Path + ".meta.json\n", "next: " + ShellQuote([]string{"bound", "read", result.Path, "--bytes", "1:1024"}) + "\n"} {
		if !bytes.Contains(view, []byte(want)) {
			t.Fatalf("missing %q in view: %s", want, view)
		}
	}
	if result.Bytes > int64(budget) && !bytes.Contains(view, []byte("truncated=true")) {
		t.Fatalf("large artifact not marked truncated: %s", view)
	}
}

type resultChunkReader struct {
	source string
	chunk  int
}

func (r *resultChunkReader) Read(p []byte) (int, error) {
	if r.source == "" {
		return 0, io.EOF
	}
	n := copy(p, r.source[:min(len(r.source), r.chunk)])
	r.source = r.source[n:]
	return n, nil
}

func TestCaptureRetainsLargeAndStreamingResults(t *testing.T) {
	for _, shape := range []string{"giant-json", "multiline-log", "streaming-chunks", "concatenated-aggregate"} {
		t.Run(shape, func(t *testing.T) {
			dir := isolatedAudit(t)
			t.Setenv("BOUND_RUN_CHARS", "12000")
			input := `{"payload":"` + strings.Repeat("世🙂", 300000) + `","final":"JSON_TAIL"}` + "\n"
			var reader io.Reader = strings.NewReader(input)
			if shape == "multiline-log" {
				input = strings.Repeat("2026-10-10T14:00:00Z INFO request complete\n", 50000) + "LOG_TAIL\n"
				reader = strings.NewReader(input)
			} else if shape == "streaming-chunks" {
				// Short reads split UTF-8 runes and do not implement WriterTo.
				reader = &resultChunkReader{source: input, chunk: 17}
			} else if shape == "concatenated-aggregate" {
				parts := []string{strings.Repeat("tool one\n", 15000), strings.Repeat("tool two 世界\n", 15000), strings.Repeat("tool three\n", 15000) + "AGGREGATE_TAIL\n"}
				input = strings.Join(parts, "")
				reader = io.MultiReader(strings.NewReader(parts[0]), &resultChunkReader{source: parts[1], chunk: 1021}, strings.NewReader(parts[2]))
			}
			var out bytes.Buffer
			if code := Capture(nil, reader, &out); code != 0 {
				t.Fatalf("capture exit=%d: %s", code, out.String())
			}
			raw, result := readRawResult(t, dir)
			if string(raw) != input || result.Exit != nil || !result.Complete || result.Error != "" {
				t.Fatalf("capture lost bytes or status integrity: %+v raw_bytes=%d want=%d", result, len(raw), len(input))
			}
			if !strings.Contains(out.String(), "exit=unknown") {
				t.Fatalf("producer status was invented: %s", out.String())
			}
			checkRawResultView(t, out.Bytes(), result, MaxOutputBytes)
		})
	}
}

func TestCaptureProvidedExitAndSmallOutput(t *testing.T) {
	dir := isolatedAudit(t)
	t.Setenv("BOUND_RUN_CHARS", "1024")
	input := "stdout\n\x1b[31mstderr\x1b[0m\rtrailing without newline"
	var out bytes.Buffer
	if code := Capture([]string{"--exit", "23"}, strings.NewReader(input), &out); code != 23 {
		t.Fatalf("exit=%d", code)
	}
	raw, result := readRawResult(t, dir)
	if string(raw) != input || !bytes.Contains(out.Bytes(), raw) || result.Exit == nil || *result.Exit != 23 || !result.Complete {
		t.Fatalf("small result changed: %+v output=%q", result, out.String())
	}
	checkRawResultView(t, out.Bytes(), result, 1024)
}

type resultFailReader struct{}

func (resultFailReader) Read(p []byte) (int, error) {
	return copy(p, "retained before read error"), errors.New("synthetic producer read failure")
}

func TestCaptureReadFailureRetainsPartialArtifact(t *testing.T) {
	dir := isolatedAudit(t)
	var out bytes.Buffer
	if code := Capture([]string{"--exit", "17"}, resultFailReader{}, &out); code != 2 {
		t.Fatalf("capture failure exit=%d", code)
	}
	raw, result := readRawResult(t, dir)
	if string(raw) != "retained before read error" || result.Complete || result.Exit == nil || *result.Exit != 17 || !strings.Contains(result.Error, "synthetic producer read failure") {
		t.Fatalf("incorrect capture failure metadata: %+v raw=%q", result, raw)
	}
	if !strings.Contains(out.String(), "complete=false") {
		t.Fatal(out.String())
	}
}

func TestExecRawPreservesExplicitShellAndContext(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell unavailable")
	}
	dir := isolatedAudit(t)
	t.Setenv("BOUND_RESULT_SENTINEL", "unchanged env value")
	t.Setenv("NO_COLOR", "parent-value")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	script := "printf 'PREFIX\\n'; cat <<'BOUND_LITERAL'\nliteral $HOME $(not-a-command) `also-not-a-command`\nBOUND_LITERAL\nprintf '%s\\n' \"$BOUND_RESULT_SENTINEL\" \"$NO_COLOR\"; pwd; cat; printf 'STDERR\\n' >&2; exit 19"
	var out bytes.Buffer
	if code := execRaw([]string{sh, "-c", script}, strings.NewReader("STDIN unchanged\n"), &out); code != 19 {
		t.Fatalf("shell exit=%d output=%s", code, out.String())
	}
	want := "PREFIX\nliteral $HOME $(not-a-command) `also-not-a-command`\nunchanged env value\nparent-value\n" + cwd + "\nSTDIN unchanged\nSTDERR\n"
	raw, result := readRawResult(t, dir)
	if string(raw) != want || result.Exit == nil || *result.Exit != 19 || !result.Complete {
		t.Fatalf("shell/context changed: %+v raw=%q want=%q", result, raw, want)
	}
	checkRawResultView(t, out.Bytes(), result, MaxOutputBytes)
}

func TestExecRawLargePythonContinuesAfterDisplayLimit(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	dir := isolatedAudit(t)
	t.Setenv("BOUND_RUN_CHARS", "1024")
	t.Setenv("BOUND_RESULT_SENTINEL", "python-inherited")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	sideEffect := filepath.Join(t.TempDir(), "after-output")
	code := "import os,sys\nsys.stdout.buffer.write(b'X' * (2 * 1024 * 1024))\nsys.stdout.buffer.flush()\nopen(sys.argv[1], 'w').write('completed after limit')\nsys.stdout.write('\\n' + os.getcwd() + '\\n' + os.environ['BOUND_RESULT_SENTINEL'] + '\\n' + sys.stdin.read())\nsys.stdout.flush()\nsys.stderr.write('PYTHON_TAIL\\n')\nsys.exit(29)\n"
	var out bytes.Buffer
	if exit := execRaw([]string{python, "-c", code, sideEffect}, strings.NewReader("python stdin\n"), &out); exit != 29 {
		t.Fatalf("python exit=%d: %s", exit, out.String())
	}
	raw, result := readRawResult(t, dir)
	want := strings.Repeat("X", 2*1024*1024) + "\n" + cwd + "\npython-inherited\npython stdin\nPYTHON_TAIL\n"
	if string(raw) != want || result.Exit == nil || *result.Exit != 29 || !result.Complete {
		t.Fatalf("execution changed: %+v raw_bytes=%d want=%d", result, len(raw), len(want))
	}
	if effect, err := os.ReadFile(sideEffect); err != nil || string(effect) != "completed after limit" {
		t.Fatalf("child stopped after output budget: effect=%q error=%v", effect, err)
	}
	checkRawResultView(t, out.Bytes(), result, 1024)
}

func TestExecRawDrainsBackgroundWriterAfterShellExit(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell unavailable")
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep unavailable")
	}
	dir := isolatedAudit(t)
	var out bytes.Buffer
	script := "printf 'foreground\\n'; (sleep 0.05; printf 'background stdout\\n'; printf 'background stderr\\n' >&2) & exit 37"
	if exit := execRaw([]string{sh, "-c", script}, strings.NewReader(""), &out); exit != 37 {
		t.Fatalf("parent shell exit changed: %d", exit)
	}
	raw, result := readRawResult(t, dir)
	if string(raw) != "foreground\nbackground stdout\nbackground stderr\n" || result.Exit == nil || *result.Exit != 37 || !result.Complete {
		t.Fatalf("background writer was not drained: %+v raw=%q", result, raw)
	}
	checkRawResultView(t, out.Bytes(), result, MaxOutputBytes)
}

type resultReceiptWriter struct {
	mu      sync.Mutex
	b       bytes.Buffer
	receipt chan string
}

func (w *resultReceiptWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.b.Len() == 0 {
		w.receipt <- string(p)
	}
	return w.b.Write(p)
}

func (w *resultReceiptWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.b.Bytes()...)
}

func TestRawExecPollingHelper(t *testing.T) {
	if os.Getenv("BOUND_RESULT_POLL_HELPER") != "1" {
		return
	}
	ready, release := os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	io.WriteString(os.Stdout, strings.Repeat("live output\n", 3000)+"PHASE_ONE\n")
	if err := os.WriteFile(ready, []byte("ready"), 0600); err != nil {
		os.Exit(91)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(release); err == nil {
			break
		}
		if time.Now().After(deadline) {
			os.Exit(92)
		}
		time.Sleep(5 * time.Millisecond)
	}
	io.WriteString(os.Stdout, "PHASE_TWO\n")
	io.WriteString(os.Stderr, "FINAL_STDERR\n")
	os.Exit(31)
}

func TestExecRawReceiptAllowsPollingWithoutLosingContinuation(t *testing.T) {
	dir := isolatedAudit(t)
	t.Setenv("BOUND_RESULT_POLL_HELPER", "1")
	t.Setenv("BOUND_RUN_CHARS", "12000")
	control := t.TempDir()
	ready, release := filepath.Join(control, "ready"), filepath.Join(control, "release")
	w := &resultReceiptWriter{receipt: make(chan string, 1)}
	done := make(chan int, 1)
	go func() {
		done <- execRaw([]string{os.Args[0], "-test.run=^TestRawExecPollingHelper$", "--", ready, release}, strings.NewReader(""), w)
	}()
	completed := false
	defer func() {
		_ = os.WriteFile(release, []byte("release"), 0600)
		if !completed {
			select {
			case <-done:
			case <-time.After(6 * time.Second):
				t.Error("helper did not terminate during cleanup")
			}
		}
	}()
	var receipt string
	select {
	case receipt = <-w.receipt:
	case <-time.After(3 * time.Second):
		t.Fatal("missing live receipt")
	}
	path := strings.TrimSuffix(strings.TrimPrefix(receipt, "[bound exec] state=running full: "), "\n")
	meta, err := os.ReadFile(path + ".meta.json")
	if err != nil {
		t.Fatalf("live receipt lacks pending metadata: %v", err)
	}
	var pending rawResult
	if err := json.Unmarshal(meta, &pending); err != nil || pending.Path != path || pending.Complete || pending.Exit != nil {
		t.Fatalf("live result must remain unknown and incomplete: %+v error=%v", pending, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not produce initial output")
		}
		time.Sleep(5 * time.Millisecond)
	}
	phaseOne := strings.Repeat("live output\n", 3000) + "PHASE_ONE\n"
	for {
		live, err := os.ReadFile(path)
		if err == nil && string(live) == phaseOne {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live artifact incomplete: bytes=%d error=%v", len(live), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case exit := <-done:
		completed = true
		t.Fatalf("child finished before continuation release: exit=%d", exit)
	default:
	}
	if err := os.WriteFile(release, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case exit := <-done:
		completed = true
		if exit != 31 {
			t.Fatalf("exit=%d", exit)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child failed to complete after continuation")
	}
	raw, result := readRawResult(t, dir)
	if string(raw) != phaseOne+"PHASE_TWO\nFINAL_STDERR\n" || result.Exit == nil || *result.Exit != 31 || !result.Complete {
		t.Fatalf("continuation lost: %+v bytes=%d", result, len(raw))
	}
	view := w.Bytes()
	if !bytes.Contains(view, []byte("FINAL_STDERR")) {
		t.Fatal("final preview lost the tail")
	}
	checkRawResultView(t, view, result, MaxOutputBytes)
}

type resultReadCounter struct{ reads int }

func (r *resultReadCounter) Read([]byte) (int, error) {
	r.reads++
	return 0, io.EOF
}

func TestCaptureRejectsInvalidExitWithoutReadingInput(t *testing.T) {
	for _, args := range [][]string{{"--exit", "256"}, {"--exit", "-1"}, {"--exit", "unknown"}, {"--other", "1"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			var out bytes.Buffer
			reader := &resultReadCounter{}
			if code := Capture(args, reader, &out); code != 2 {
				t.Fatalf("invalid exit accepted: code=%d", code)
			}
			if reader.reads != 0 {
				t.Fatal("invalid invocation consumed stdin")
			}
		})
	}
}
