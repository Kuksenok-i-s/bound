package bound

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// rawResult records capture integrity independently of the producer's status.
// A stdin stream cannot tell us the producer's exit status: null means unknown.
type rawResult struct {
	Path         string `json:"output"`
	Bytes        int64  `json:"bytes"`
	Exit         *int   `json:"exit"`
	Complete     bool   `json:"complete"`
	Error        string `json:"error,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
	SpillTrunc   bool   `json:"spill_truncated,omitempty"`
	DroppedBytes int64  `json:"dropped_bytes,omitempty"`
	sourceInfo
}

// Wrapping the file keeps os/exec responsible for draining one merged pipe.
// It also exposes persistence failures even when the child ignores a write error.
type resultSink struct {
	f   *os.File
	err error
}

func writeResultMeta(c rawResult) error {
	f, err := os.CreateTemp(filepath.Dir(c.Path), ".bound-status-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), c.Path+".meta.json")
}

func beginResult(prefix string) (*os.File, error) {
	f, err := NewSpill(prefix)
	if err != nil {
		return nil, err
	}
	// Until finalization the status stays unknown and incomplete, including if
	// bound itself is interrupted. Atomically replacing metadata avoids torn JSON.
	if err := writeResultMeta(rawResult{Path: f.Name()}); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (s *resultSink) Write(p []byte) (int, error) {
	n, err := s.f.Write(p)
	if err != nil && s.err == nil {
		s.err = err
	}
	return n, err
}

// Capture bounds any byte stream, including one aggregate containing many tool
// results. The caller must route the whole stream here before displaying it.
func Capture(args []string, r io.Reader, w io.Writer) int {
	flags, pos, rest := parseFlags(args)
	var status *int
	if len(pos)+len(rest) != 0 || len(flags) > 1 {
		fmt.Fprintln(w, "bound capture: usage: bound capture [--exit 0..255]")
		return 2
	}
	for key, value := range flags {
		n, err := strconv.Atoi(value)
		if key != "exit" || err != nil || n < 0 || n > 255 {
			fmt.Fprintln(w, "bound capture: --exit must be an integer from 0 to 255")
			return 2
		}
		status = &n
	}
	f, err := beginResult("capture")
	if err != nil {
		return resultError(w, err)
	}
	started := time.Now()
	n, copyErr := io.Copy(f, r)
	c := rawResult{Path: f.Name(), Bytes: n, Exit: status, Complete: copyErr == nil}
	c.sourceInfo = sourceInfo{SourceComplete: copyErr == nil, OriginalBytes: n, PrimaryBytes: n, RetainedBytes: n, Scope: "primary_spill"}
	return finishResult(f, c, copyErr, started, 0, w)
}

// Exec captures argv without shell parsing, environment changes, automatic
// summaries, or an added timeout. Redirection makes this noninteractive.
func Exec(args []string, w io.Writer) int {
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprintln(w, "bound exec: usage: bound exec -- <command> [args...]")
		return 2
	}
	return execRaw(args[1:], os.Stdin, w)
}

func execRaw(argv []string, stdin io.Reader, w io.Writer) int {
	f, err := beginResult("exec")
	if err != nil {
		return resultError(w, err)
	}
	started := time.Now()
	// A short receipt identifies the live artifact during native tool polling.
	// Its bytes are deducted from the final envelope's budget.
	receipt := fmt.Sprintf("[bound exec] state=running full: %s\n", f.Name())
	printed := 0
	if len(receipt) <= DefaultLimits().RunChars/4 {
		printed, _ = io.WriteString(w, receipt)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	prepareProcessGroup(cmd)
	guard := newSpillGuard(f, spillLimit())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, guard, guard
	stopSignals := make(chan struct{})
	forwardSignals(cmd, stopSignals)
	runErr := cmd.Run()
	close(stopSignals)
	tailErr := guard.closeTail()
	status := 0
	c := rawResult{Path: f.Name(), Exit: &status, Complete: true}
	c.sourceInfo = guard.sourceInfo(tailErr)
	c.SpillTrunc = guard.truncated
	c.DroppedBytes = guard.dropped
	var captureErr error
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			status = childExitStatus(exitErr)
		} else if cmd.ProcessState != nil {
			status = cmd.ProcessState.ExitCode()
			captureErr = runErr
		} else {
			status = 127
			c.Error = runErr.Error()
		}
	}
	st, statErr := f.Stat()
	if statErr == nil {
		c.Bytes = st.Size()
	}
	if guard.truncated && c.Error == "" {
		c.Error = fmt.Sprintf("spill_truncated=true dropped_bytes=%d", guard.dropped)
	}
	if captureErr == nil {
		captureErr = tailErr
	}
	if captureErr == nil {
		captureErr = statErr
	}
	return finishResult(f, c, captureErr, started, printed, w)
}

func resultError(w io.Writer, err error) int {
	e := newEnvelope(DefaultLimits().RunChars)
	e.linef("[bound] incomplete=true error=%s", err)
	e.flush(w)
	return 2
}

func finishResult(f *os.File, c rawResult, captureErr error, started time.Time, printed int, w io.Writer) int {
	if err := f.Close(); captureErr == nil {
		captureErr = err
	}
	c.DurationMS = time.Since(started).Milliseconds()
	if captureErr != nil {
		c.Complete = false
		c.Error = captureErr.Error()
	}
	if err := writeResultMeta(c); err != nil {
		c.Complete = false
		c.Error = "metadata: " + err.Error()
	}
	e := newEnvelope(DefaultLimits().RunChars - printed)
	setEnvelopeSource(e, c.Path, c.sourceInfo, false)
	setTailFollowup(e, c.sourceInfo, []string{"bound", "read", c.TailPath, "--bytes", "1:1024"})
	e.setNext(ShellQuote([]string{"bound", "read", c.Path, "--bytes", "1:1024"}))
	status := "unknown"
	if c.Exit != nil {
		status = strconv.Itoa(*c.Exit)
	}
	e.linef("[bound result] exit=%s bytes=%d complete=%t time_ms=%d", status, c.Bytes, c.Complete, c.DurationMS)
	if c.Error != "" {
		e.linef("error=%s", c.Error)
	}
	e.line("status: " + c.Path + ".meta.json")
	previewErr := previewResult(c.Path, c.Bytes, e)
	if previewErr != nil {
		e.linef("preview_error=%s", previewErr)
	}
	delivered := e.flush(w)
	ledgerSource("result", c.Bytes, delivered+int64(printed), "raw capture", c.Path)
	if !c.Complete || previewErr != nil {
		return 2
	}
	if c.Exit != nil {
		return *c.Exit
	}
	return 0
}

// Read only enough bytes for a head/tail preview. Memory and analysis work do
// not grow with a giant JSON line or with the size of a multi-gigabyte log.
func previewResult(path string, size int64, e *envelope) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	room := max(0, e.cap-e.b.Len())
	if size <= int64(room) {
		data, err := io.ReadAll(io.LimitReader(f, int64(room)))
		e.raw(string(data))
		return err
	}
	e.truncated = true
	marker := "\n[... omitted bytes; full artifact retained ...]\n"
	room = max(0, room-len(marker))
	headN, tailN := (room+1)/2, room/2
	head := make([]byte, min(int64(headN+3), size))
	if _, err := io.ReadFull(f, head); err != nil {
		return err
	}
	tail := make([]byte, tailN)
	if _, err := f.ReadAt(tail, size-int64(tailN)); err != nil && err != io.EOF {
		return err
	}
	// Drop only partial boundary runes from the display; raw bytes stay intact.
	e.raw(bytePrefix(string(head), headN))
	e.raw(marker)
	for len(tail) > 0 && tail[0]&0xc0 == 0x80 {
		tail = tail[1:]
	}
	e.raw(string(tail))
	return nil
}
