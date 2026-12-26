package bound

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Tree lists a directory to a bounded depth and entry count, skipping
// dependency and build directories.
func Tree(args []string, w io.Writer) int {
	l := DefaultLimits()
	flags, pos, _ := parseFlags(args, "all")
	root := "."
	if len(pos) > 0 {
		root = pos[0]
	}
	depth := flagInt(flags, "depth", l.TreeDepth, 8)
	max := flagInt(flags, "max", l.TreeMax, 2000)
	skip := map[string]bool{}
	if flags["all"] != "true" {
		for _, d := range ignoredDirs {
			skip[d] = true
		}
	}
	root = filepath.Clean(root)
	var out []string
	var skippedNames []string
	dirs, files, skipped, shown := 0, 0, 0, 0
	truncated := false
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		level := strings.Count(rel, string(filepath.Separator))
		if level >= depth {
			return nil
		}
		if d.IsDir() {
			if skip[d.Name()] || (strings.HasPrefix(d.Name(), ".") && flags["all"] != "true") {
				skipped++
				if len(skippedNames) < 20 {
					skippedNames = append(skippedNames, d.Name())
				}
				return filepath.SkipDir
			}
			dirs++
			if level == depth-1 {
				n := 0
				if ents, err := os.ReadDir(p); err == nil {
					n = len(ents)
				}
				if shown < max {
					out = append(out, fmt.Sprintf("%s%s/ (%d)", strings.Repeat("  ", level), d.Name(), n))
					shown++
				}
				return filepath.SkipDir
			}
		} else {
			files++
		}
		if shown >= max {
			truncated = true
			return filepath.SkipAll
		}
		name := d.Name()
		if d.IsDir() {
			name += "/"
		}
		out = append(out, fmt.Sprintf("%s%s", strings.Repeat("  ", level), name))
		shown++
		return nil
	})
	if err != nil {
		fmt.Fprintf(w, "[bound tree] %v\n", err)
		return 1
	}
	e := newEnvelope(l.RunChars)
	e.linef("[bound tree] %s depth=%d dirs=%d files=%d shown=%d skipped_dirs=%d truncated=%v", root, depth, dirs, files, shown, skipped, truncated)
	if len(skippedNames) > 0 {
		e.line("skipped: " + strings.Join(skippedNames, ", "))
	}
	e.lines(out)
	if truncated {
		e.line("next: bound tree <subdir> --depth N, or --max N (hard 2000)")
	}
	delivered := e.flush(w)
	ledger("tree", int64(dirs+files), delivered, root)
	return 0
}
