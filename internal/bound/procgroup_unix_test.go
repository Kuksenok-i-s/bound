//go:build unix

package bound

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// assertNoProcessGroupLeftovers fails if any process still belongs to pgid.
// Used by Phase 2 timeout/orphan tests; Phase 0 only defines the helper.
func assertNoProcessGroupLeftovers(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		left := processesInGroup(pgid)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process group %d still has processes: %v", pgid, left)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func processesInGroup(pgid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// After ") " fields: state ppid pgrp ...
		i := strings.LastIndex(string(stat), ") ")
		if i < 0 {
			continue
		}
		fields := strings.Fields(string(stat)[i+2:])
		if len(fields) < 3 {
			continue
		}
		g, err := strconv.Atoi(fields[2])
		if err != nil {
			continue
		}
		if g == pgid {
			out = append(out, pid)
		}
	}
	return out
}

// ensure helper is referenced so the file always compiles even before Phase 2
// uses it from another test file.
var _ = fmt.Sprintf
