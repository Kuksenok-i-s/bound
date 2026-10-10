package bound

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDataViewsShareByteBudgetAndRetainSource(t *testing.T) {
	for _, budget := range []int{1024, MaxOutputBytes} {
		for _, view := range []string{"read", "read-bytes", "log"} {
			for _, shape := range []string{"giant-json", "many-lines"} {
				t.Run(fmt.Sprintf("%s/%s/%d", view, shape, budget), func(t *testing.T) {
					isolatedAudit(t)
					t.Setenv("BOUND_RUN_CHARS", strconv.Itoa(budget))
					input := `{"message":"` + strings.Repeat("世界🙂", 20000) + `","last":"TAIL_EVIDENCE"}` + "\n"
					if shape == "many-lines" {
						input = strings.Repeat("record "+strings.Repeat("я", 80)+"\n", 450) + "TAIL_EVIDENCE\n"
					}
					path := filepath.Join(t.TempDir(), "source with spaces.json")
					if err := os.WriteFile(path, []byte(input), 0600); err != nil {
						t.Fatal(err)
					}
					var out bytes.Buffer
					var code int
					switch view {
					case "read":
						code = Read([]string{path}, &out)
					case "read-bytes":
						code = Read([]string{path, "--bytes", "1:" + strconv.Itoa(len(input))}, &out)
					default:
						code = Log([]string{path, "--tail", "1000"}, &out)
					}
					if code != 0 || out.Len() > budget || !utf8.Valid(out.Bytes()) {
						t.Fatalf("code=%d bytes=%d budget=%d valid_utf8=%v", code, out.Len(), budget, utf8.Valid(out.Bytes()))
					}
					for _, want := range []string{"full: " + path + "\n", "truncated=true", "next: " + ShellQuote([]string{"bound", "read", path, "--bytes", "1:1024"}) + "\n"} {
						if !strings.Contains(out.String(), want) {
							t.Fatalf("missing %q in %s", want, out.String())
						}
					}
					retained, err := os.ReadFile(path)
					if err != nil || string(retained) != input {
						t.Fatalf("source changed or unavailable: %v", err)
					}
				})
			}
		}
	}
}

func TestEnvelopeUTF8BoundaryAndTinyBudgets(t *testing.T) {
	for _, budget := range []int{0, 1, 13, 14, 65, 66, 67, 100, 500, 1024, 12000, 24000} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("budget%d/raw%v", budget, raw), func(t *testing.T) {
				e := newEnvelope(budget)
				input := strings.Repeat("🙂世я", 5000)
				if raw {
					e.raw(input)
				} else {
					e.lines([]string{input, input, input})
				}
				var out bytes.Buffer
				n := e.flush(&out)
				if out.Len() > min(budget, MaxOutputBytes) || n != int64(out.Len()) || !utf8.Valid(out.Bytes()) {
					t.Fatalf("bytes=%d reported=%d budget=%d valid_utf8=%v", out.Len(), n, budget, utf8.Valid(out.Bytes()))
				}
				if budget >= len("truncated=true") && !strings.Contains(out.String(), "truncated=true") {
					t.Fatalf("missing truncation marker: %q", out.String())
				}
			})
		}
	}
}

func TestEnvelopeLateMetadataSurvivesFullPayload(t *testing.T) {
	e := newEnvelope(1024)
	e.raw(strings.Repeat("世", 1000))
	path := "/tmp/" + strings.Repeat("я", 180) + ".log"
	e.setSource(path)
	command := ShellQuote([]string{"bound", "read", path, "--bytes", "1:128"})
	e.setNext(command)
	// Replacing a follow-up must reclaim its reservation, not consume it again.
	e.setNext(command)
	var out bytes.Buffer
	e.flush(&out)
	for _, want := range []string{"full: " + path + "\n", "next: " + command + "\n", "truncated=true"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("lost metadata %q: %s", want, out.String())
		}
	}
	if out.Len() > 1024 || !utf8.Valid(out.Bytes()) {
		t.Fatalf("bytes=%d valid_utf8=%v", out.Len(), utf8.Valid(out.Bytes()))
	}
}

func TestGiantDiffLineRetainsFullArtifact(t *testing.T) {
	isolatedAudit(t)
	input := "diff --git a/data.json b/data.json\n+" + strings.Repeat("x", 50000) + "TAIL_EVIDENCE\n"
	e := newEnvelope(MaxOutputBytes)
	if !retainDiff(input, e) {
		t.Fatal("retain failed")
	}
	e.lines(strings.Split(input, "\n"))
	var out bytes.Buffer
	e.flush(&out)
	path := strings.TrimSuffix(strings.TrimPrefix(e.source, "full: "), "\n")
	retained, err := os.ReadFile(path)
	if err != nil || string(retained) != input || out.Len() > MaxOutputBytes || !strings.Contains(out.String(), "truncated=true") || !strings.Contains(out.String(), "next: bound read ") {
		t.Fatalf("bytes=%d source=%q read_error=%v retained_bytes=%d", out.Len(), path, err, len(retained))
	}
}

func TestHostOutputTokenBudgetOverrides(t *testing.T) {
	for _, value := range []string{"100", "99999"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("BOUND_TOOL_OUTPUT_TOKENS", value)
			limits := DefaultLimits()
			want := 2000
			if value == "100" {
				want = 100
			}
			if limits.ToolOutputDefault != want || limits.ToolOutputHard != 2000 {
				t.Fatalf("default=%d hard=%d", limits.ToolOutputDefault, limits.ToolOutputHard)
			}
		})
	}
}
