package bound

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultSpillMax = 512 << 20 // 512 MiB
	defaultDirMax   = 2 << 30   // 2 GiB
	defaultKeepDays = 7
	ledgerRotateAt  = 5 << 20  // 5 MiB
	tailRingSize    = 64 << 30 // 64 GiB
)

func spillLimit() int64 {
	if v := os.Getenv("BOUND_SPILL_MAX"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultSpillMax
}

func keepDays() int {
	if v := os.Getenv("BOUND_KEEP_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultKeepDays
}

func dirMaxBytes() int64 {
	if v := os.Getenv("BOUND_DIR_MAX"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultDirMax
}

// spillGuard writes to the head spill up to limit bytes, then drains into an
// on-disk ring that becomes <spill>.tail.log on close. The producer is never killed.
type spillGuard struct {
	head      *os.File
	limit     int64
	written   int64
	dropped   int64
	truncated bool
	tailLimit int64
	ringFile  *os.File
	ringPath  string
	ringPos   int64
	ringLen   int64
	tailPath  string
}

type sourceInfo struct {
	SourceTruncated bool   `json:"source_truncated,omitempty"`
	SourceComplete  bool   `json:"source_complete"`
	OriginalBytes   int64  `json:"original_bytes"`
	PrimaryBytes    int64  `json:"primary_bytes"`
	RetainedBytes   int64  `json:"retained_bytes"`
	MissingBytes    int64  `json:"missing_bytes"`
	TailPath        string `json:"tail_output,omitempty"`
	Scope           string `json:"-"`
}

func newSpillGuard(head *os.File, limit int64) *spillGuard {
	if limit <= 0 {
		limit = defaultSpillMax
	}
	return &spillGuard{
		head:      head,
		limit:     limit,
		tailLimit: tailRingSize,
		tailPath:  head.Name() + ".tail.log",
	}
}

func (g *spillGuard) Write(p []byte) (int, error) {
	n := len(p)
	if g.written < g.limit {
		room := g.limit - g.written
		chunk := p
		if int64(len(chunk)) > room {
			chunk = p[:room]
		}
		wn, err := g.head.Write(chunk)
		g.written += int64(wn)
		if err != nil {
			return n, err
		}
		if len(chunk) < len(p) {
			g.truncated = true
			if err := g.pushRing(p[len(chunk):]); err != nil {
				return n, err
			}
		}
		return n, nil
	}
	g.truncated = true
	if err := g.pushRing(p); err != nil {
		return n, err
	}
	return n, nil
}

func (g *spillGuard) pushRing(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	g.dropped += int64(len(p))
	if g.ringFile == nil {
		f, err := os.CreateTemp(filepath.Dir(g.tailPath), ".bound-tail-ring-*")
		if err != nil {
			return err
		}
		_ = f.Chmod(0o600)
		g.ringFile = f
		g.ringPath = f.Name()
	}
	n, err := g.ringFile.WriteAt(p, g.ringPos)
	g.ringPos = (g.ringPos + int64(n)) % g.tailLimit
	g.ringLen = min(g.tailLimit, g.ringLen+int64(n))
	if err != nil {
		return err
	}
	if n != len(p) {
		return io.ErrShortWrite
	}
	return nil
}

func (g *spillGuard) closeTail() error {
	if g.ringFile == nil {
		return nil
	}
	ring := g.ringFile
	g.ringFile = nil
	if g.ringLen < g.tailLimit || g.ringPos == 0 {
		if err := ring.Close(); err != nil {
			return err
		}
		return os.Rename(g.ringPath, g.tailPath)
	}

	out, err := os.CreateTemp(filepath.Dir(g.tailPath), ".bound-tail-linear-*")
	if err != nil {
		_ = ring.Close()
		return err
	}
	outPath := out.Name()
	defer os.Remove(outPath)
	_, firstErr := io.CopyN(out, io.NewSectionReader(ring, g.ringPos, g.tailLimit-g.ringPos), g.tailLimit-g.ringPos)
	_, secondErr := io.CopyN(out, io.NewSectionReader(ring, 0, g.ringPos), g.ringPos)
	outErr := out.Close()
	ringErr := ring.Close()
	if firstErr != nil {
		return firstErr
	}
	if secondErr != nil {
		return secondErr
	}
	if outErr != nil {
		return outErr
	}
	if ringErr != nil {
		return ringErr
	}
	if err := os.Rename(outPath, g.tailPath); err != nil {
		return err
	}
	_ = os.Remove(g.ringPath)
	return nil
}

func (g *spillGuard) sourceInfo(tailErr error) sourceInfo {
	info := sourceInfo{
		SourceComplete: true,
		OriginalBytes:  g.written + g.dropped,
		PrimaryBytes:   g.written,
		RetainedBytes:  g.written,
		Scope:          "primary_spill",
	}
	if !g.truncated {
		return info
	}
	info.SourceTruncated = true
	var tailBytes int64
	if st, err := os.Stat(g.tailPath); err == nil {
		tailBytes = st.Size()
		info.TailPath = g.tailPath
	}
	info.RetainedBytes += tailBytes
	info.MissingBytes = max(0, g.dropped-tailBytes)
	info.SourceComplete = tailErr == nil && info.TailPath != "" && info.MissingBytes == 0
	return info
}

func samePath(a, b string) bool {
	aa, aerr := filepath.Abs(a)
	bb, berr := filepath.Abs(b)
	return aerr == nil && berr == nil && aa == bb
}

func loadSourceInfo(path string) sourceInfo {
	unknown := sourceInfo{SourceComplete: true, Scope: "file"}
	data, err := os.ReadFile(path + ".meta.json")
	if err != nil && strings.HasSuffix(path, ".tail.log") {
		data, err = os.ReadFile(strings.TrimSuffix(path, ".tail.log") + ".meta.json")
	}
	if err != nil {
		return unknown
	}
	var doc struct {
		Path         string `json:"output"`
		Bytes        int64  `json:"bytes"`
		Complete     bool   `json:"complete"`
		SpillTrunc   bool   `json:"spill_truncated"`
		DroppedBytes int64  `json:"dropped_bytes"`
		Error        string `json:"error"`
		sourceInfo
	}
	if json.Unmarshal(data, &doc) != nil || doc.Path == "" {
		return unknown
	}
	info := doc.sourceInfo
	info.SourceTruncated = info.SourceTruncated || doc.SpillTrunc || strings.Contains(doc.Error, "spill_truncated=true")
	primary := samePath(path, doc.Path)
	tail := info.TailPath != "" && samePath(path, info.TailPath)
	if !tail && strings.HasSuffix(path, ".tail.log") {
		tail = samePath(strings.TrimSuffix(path, ".tail.log"), doc.Path)
	}
	if !primary && !tail {
		return unknown
	}
	info.Scope = "primary_spill"
	if tail {
		info.Scope = "retained_tail"
	}
	if !info.SourceTruncated {
		info.SourceComplete = doc.Complete
		info.OriginalBytes = doc.Bytes
		info.PrimaryBytes = doc.Bytes
		info.RetainedBytes = doc.Bytes
		info.MissingBytes = 0
		return info
	}
	newAccounting := doc.OriginalBytes > 0 || doc.PrimaryBytes > 0 || doc.RetainedBytes > 0
	complete := doc.SourceComplete
	if info.TailPath == "" {
		info.TailPath = doc.Path + ".tail.log"
	}
	var tailBytes int64
	if st, statErr := os.Stat(info.TailPath); statErr == nil {
		tailBytes = st.Size()
	} else {
		info.TailPath = ""
	}
	info.OriginalBytes = doc.Bytes + doc.DroppedBytes
	info.PrimaryBytes = doc.Bytes
	info.RetainedBytes = doc.Bytes + tailBytes
	info.MissingBytes = max(0, doc.DroppedBytes-tailBytes)
	if !newAccounting {
		complete = info.TailPath != "" && info.MissingBytes == 0
	}
	info.SourceComplete = complete && info.TailPath != "" && info.MissingBytes == 0
	return info
}

func setEnvelopeSource(e *envelope, path string, info sourceInfo, limited bool) {
	label := "full"
	if limited {
		label = "source_limited"
	}
	metadata := label + ": " + path + "\n"
	if info.SourceTruncated {
		metadata += fmt.Sprintf("source_truncated=true source_complete=%t original_bytes=%d primary_bytes=%d retained_bytes=%d missing_bytes=%d\n",
			info.SourceComplete, info.OriginalBytes, info.PrimaryBytes, info.RetainedBytes, info.MissingBytes)
		if info.TailPath != "" {
			metadata += "tail: " + info.TailPath + "\n"
		}
	}
	if !e.reserveMetadata(metadata, e.next) {
		e.line("source reference exceeds output budget")
	}
}

func setTailFollowup(e *envelope, info sourceInfo, argv []string) {
	if !info.SourceTruncated || info.Scope == "retained_tail" || info.TailPath == "" {
		return
	}
	e.setNextTail(ShellQuote(argv))
}

// maybeMaintainSpillDir prunes old artifacts and enforces size/ledger limits.
// It runs at most once per process start (cheap stamp file check).
func maybeMaintainSpillDir(dir string) {
	stamp := filepath.Join(dir, ".maintained")
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < 24*time.Hour {
		return
	}
	_ = os.WriteFile(stamp, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o600)
	age := time.Duration(keepDays()) * 24 * time.Hour
	_ = cleanSpill(dir, age)
	enforceDirMax(dir, dirMaxBytes())
	rotateLedger(dir)
}

func enforceDirMax(dir string, max int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type file struct {
		name string
		size int64
		mod  time.Time
	}
	var files []file
	var total int64
	for _, e := range entries {
		if e.IsDir() || e.Name() == "ledger.jsonl" || e.Name() == ".maintained" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, file{e.Name(), info.Size(), info.ModTime()})
		total += info.Size()
	}
	if total <= max {
		return
	}
	// oldest first
	for i := 0; i < len(files); i++ {
		for j := i + 1; j < len(files); j++ {
			if files[j].mod.Before(files[i].mod) {
				files[i], files[j] = files[j], files[i]
			}
		}
	}
	for _, f := range files {
		if total <= max {
			break
		}
		if os.Remove(filepath.Join(dir, f.name)) == nil {
			total -= f.size
		}
	}
}

func rotateLedger(dir string) {
	path := filepath.Join(dir, "ledger.jsonl")
	info, err := os.Stat(path)
	if err != nil || info.Size() < ledgerRotateAt {
		return
	}
	bak := filepath.Join(dir, "ledger-"+time.Now().Format("20060102-150405")+".jsonl")
	_ = os.Rename(path, bak)
}

// ensureSpillDir creates and validates the spill directory (mode 0700, owned by user).
func ensureSpillDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", errSpill("spill dir is a symlink")
	}
	_ = os.Chmod(dir, 0o700)
	maybeMaintainSpillDir(dir)
	return dir, nil
}

type spillError string

func (e spillError) Error() string { return string(e) }
func errSpill(s string) error      { return spillError(s) }

var _ io.Writer = (*spillGuard)(nil)
