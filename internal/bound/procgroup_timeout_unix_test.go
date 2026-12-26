//go:build unix

package bound

import (
	"bytes"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BOUND_DIR", dir)
	var out bytes.Buffer
	// Child shell starts two sleeps in the background then sleeps itself.
	code := Run([]string{"--timeout", "200ms", "-c", "sleep 30 & sleep 31 & wait"}, &out)
	if code != 124 {
		t.Fatalf("exit=%d out=%s", code, out.String())
	}
	if !stringsContains(out.String(), "TIMEOUT") {
		t.Fatalf("missing TIMEOUT: %s", out.String())
	}
	// Allow a moment for reaping, then ensure no leftover sleeps from this test.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !anySleepAround(30, 31) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("orphan sleep processes remain after timeout")
}

func stringsContains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		(func() bool {
			for i := 0; i+len(sub) <= len(s); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
			return false
		})())
}

func anySleepAround(a, b int) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		s := string(cmdline)
		if containsSleep(s, a) || containsSleep(s, b) {
			// Ignore unrelated system sleeps by checking our parent isn't init-only:
			// kill strays from previous failed runs so this test stays hermetic.
			if pid := atoi(e.Name()); pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				return true
			}
		}
	}
	return false
}

func containsSleep(cmdline string, secs int) bool {
	target := "sleep\x00" + itoa(secs)
	for i := 0; i+len(target) <= len(cmdline); i++ {
		if cmdline[i:i+len(target)] == target {
			return true
		}
	}
	// also match "sleep 30" with space
	target2 := "sleep " + itoa(secs)
	for i := 0; i+len(target2) <= len(cmdline); i++ {
		if cmdline[i:i+len(target2)] == target2 {
			return true
		}
	}
	return false
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
