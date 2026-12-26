package bound

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Kuksenok-i-s/bound/assets"
)

// Doctor verifies an installation: binary, PATH, spill dir, external tools,
// and which hosts have hooks and skills installed. Exit 1 if nothing is wired
// or if installed hooks/skills are stale relative to this binary.
func Doctor(args []string, w io.Writer) int {
	home, _ := os.UserHomeDir()
	self := Self()
	ok := func(cond bool) string {
		if cond {
			return "ok  "
		}
		return "MISS"
	}
	fmt.Fprintf(w, "[bound doctor] %s\n", version())
	fmt.Fprintf(w, "%s binary      %s\n", ok(true), self)
	_, onPath := exec.LookPath("bound")
	fmt.Fprintf(w, "%s on PATH     %v (hooks use the absolute path, PATH only matters for the agent typing `bound`)\n", ok(onPath == nil), onPath == nil)
	dir := SpillDir()
	probe := filepath.Join(dir, ".probe")
	writable := os.WriteFile(probe, []byte("x"), 0o600) == nil
	_ = os.Remove(probe)
	modeNote := ""
	if info, err := os.Stat(dir); err == nil {
		modeNote = fmt.Sprintf(" mode=%04o", info.Mode().Perm())
		if info.Mode().Perm()&0o077 != 0 {
			modeNote += " WARN:not-0700"
		}
	}
	fsType := spillFSType(dir)
	if fsType == "tmpfs" {
		modeNote += " WARN:tmpfs-volatile"
	}
	fmt.Fprintf(w, "%s spill dir   %s writable=%v%s fstype=%s\n", ok(writable), dir, writable, modeNote, fsType)
	for _, tool := range []string{"rg", "git", "ctags"} {
		_, err := exec.LookPath(tool)
		note := ""
		if err != nil {
			switch tool {
			case "rg":
				note = " (falls back to walk)"
			case "ctags":
				note = " (falls back to regex outlines)"
			}
		}
		fmt.Fprintf(w, "%s tool %-6s %v%s\n", ok(err == nil), tool, err == nil, note)
	}

	wired := 0
	stale := 0
	checkHook := func(host, file, marker string) {
		b, err := os.ReadFile(file)
		has := err == nil && strings.Contains(string(b), marker)
		if has {
			wired++
			if !strings.Contains(string(b), self) && !strings.Contains(string(b), quoteForHook(self)) {
				fmt.Fprintf(w, "STALE %-6s hooks  %s (binary path != %s)\n", host, file, self)
				stale++
			} else {
				fmt.Fprintf(w, "%s %-6s hooks  %s\n", ok(true), host, file)
			}
		} else {
			fmt.Fprintf(w, "%s %-6s hooks  %s\n", ok(false), host, file)
		}
	}
	checkHook("cursor", filepath.Join(home, ".cursor", "hooks.json"), "bound hook cursor")
	checkHook("claude", filepath.Join(home, ".claude", "settings.json"), "bound hook claude")
	checkHook("codex", filepath.Join(home, ".codex", "hooks.json"), "bound hook codex")
	for _, s := range []struct{ host, dir string }{
		{"cursor", filepath.Join(home, ".cursor", "skills")},
		{"claude", filepath.Join(home, ".claude", "skills")},
		{"codex", filepath.Join(home, ".agents", "skills")},
	} {
		for src, name := range assets.Skills {
			p := filepath.Join(s.dir, name, "SKILL.md")
			body, err := os.ReadFile(p)
			if err != nil {
				fmt.Fprintf(w, "%s %-6s skill  %s\n", ok(false), s.host, p)
				continue
			}
			want, _ := assets.FS.ReadFile(src)
			if string(body) != string(want) {
				fmt.Fprintf(w, "STALE %-6s skill  %s (differs from embedded)\n", s.host, p)
				stale++
			} else {
				fmt.Fprintf(w, "%s %-6s skill  %s\n", ok(true), s.host, p)
			}
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		if b, err := os.ReadFile(filepath.Join(cwd, "AGENTS.md")); err == nil {
			has := strings.Contains(string(b), "## Context budget (bound)")
			fmt.Fprintf(w, "%s project AGENTS.md has bound section\n", ok(has))
		}
		if _, err := os.Stat(filepath.Join(cwd, ".cursor", "hooks.json")); err == nil {
			fmt.Fprintf(w, "ok   project .cursor/hooks.json present (cloud agents load this)\n")
		}
	}
	if wired == 0 {
		fmt.Fprintln(w, "no host hooks installed: run `bound init --agent all` (or --agent cursor|claude|codex)")
		return 1
	}
	if stale > 0 {
		fmt.Fprintf(w, "stale items=%d: re-run `bound init --agent all`\n", stale)
		return 1
	}
	return 0
}

func spillFSType(dir string) string {
	// Best-effort: read /proc/mounts on Linux.
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	best := ""
	bestLen := -1
	s := scanner(f)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) < 3 {
			continue
		}
		mount, fstype := fields[1], fields[2]
		if strings.HasPrefix(dir, mount) && len(mount) > bestLen {
			best, bestLen = fstype, len(mount)
		}
	}
	if best == "" {
		return "unknown"
	}
	return best
}

var versionStr = "dev"

func SetVersion(v string) { versionStr = v }

func version() string { return "bound " + versionStr }
