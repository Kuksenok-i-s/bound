package bound

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Kuksenok-i-s/bound/assets"
)

// Match only tool names understood by the hook. A host must expose these leaf
// calls and support updatedInput; the opaque functions.exec wrapper is excluded.
const codexHookMatcher = "^(Bash|bash|Shell|shell|exec_command|write_stdin|functions[.]exec_command|tools[.]exec_command|functions[.]write_stdin|tools[.]write_stdin)$"

// Init installs pre-tool hooks and the skill for the selected agents.
// User-level by default; --project writes into the current repository so the
// same guardrails travel with the repo (cloud agents load project hooks).
func Init(args []string, w io.Writer) int {
	flags, _, _ := parseFlags(args, "project", "no-skills", "agents-md", "dry-run", "remove")
	agent := flags["agent"]
	if agent == "" {
		agent = "all"
	}
	dry := flags["dry-run"] == "true"
	project := flags["project"] == "true"
	remove := flags["remove"] == "true"
	self := quoteForHook(Self())
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()

	base := func(dot string) string {
		if project {
			return filepath.Join(cwd, dot)
		}
		return filepath.Join(home, dot)
	}
	want := func(a string) bool { return agent == "all" || agent == a }
	report := func(format string, a ...any) { fmt.Fprintf(w, format+"\n", a...) }
	failed := 0

	if remove {
		return initRemove(want, base, dry, report, flags["no-skills"] == "true")
	}

	if want("cursor") {
		path := filepath.Join(base(".cursor"), "hooks.json")
		entry := map[string]interface{}{"command": self + " hook cursor", "matcher": "Shell|Read|Grep"}
		err := mergeJSON(path, dry, func(doc map[string]interface{}) {
			if _, ok := doc["version"]; !ok {
				doc["version"] = 1
			}
			hooks := ensureMap(doc, "hooks")
			hooks["preToolUse"] = upsertMarkerHook(hooks["preToolUse"], entry, "bound hook cursor")
		})
		failed += done(report, "cursor hooks", path, err, dry)
	}
	if want("claude") {
		path := filepath.Join(base(".claude"), "settings.json")
		entry := map[string]interface{}{
			"matcher": "Bash|Read|Grep",
			"hooks":   []interface{}{map[string]interface{}{"type": "command", "command": self + " hook claude", "timeout": 10}},
		}
		err := mergeJSON(path, dry, func(doc map[string]interface{}) {
			hooks := ensureMap(doc, "hooks")
			hooks["PreToolUse"] = upsertMarkerHook(hooks["PreToolUse"], entry, "bound hook claude")
		})
		failed += done(report, "claude hooks", path, err, dry)
	}
	if want("codex") {
		path := filepath.Join(base(".codex"), "hooks.json")
		entry := map[string]interface{}{
			"matcher": codexHookMatcher,
			"hooks":   []interface{}{map[string]interface{}{"type": "command", "command": self + " hook codex", "timeout": 10}},
		}
		err := mergeJSON(path, dry, func(doc map[string]interface{}) {
			hooks := ensureMap(doc, "hooks")
			hooks["PreToolUse"] = upsertCodexHook(hooks["PreToolUse"], entry)
		})
		failed += done(report, "codex hooks", path, err, dry)
		report("  note: requires Codex PreToolUse/updatedInput support for matched leaf tools; functions.exec is not rewritten")
	}

	if flags["no-skills"] != "true" {
		roots := map[string]string{
			"cursor": filepath.Join(base(".cursor"), "skills"),
			"claude": filepath.Join(base(".claude"), "skills"),
			"codex":  filepath.Join(base(".agents"), "skills"),
		}
		for _, a := range []string{"cursor", "claude", "codex"} {
			if !want(a) {
				continue
			}
			for src, name := range assets.Skills {
				body, _ := assets.FS.ReadFile(src)
				p := filepath.Join(roots[a], name, "SKILL.md")
				err := writeFile(p, body, dry)
				failed += done(report, a+" skill "+name, p, err, dry)
			}
		}
	}
	if flags["agents-md"] == "true" {
		snippet, _ := assets.FS.ReadFile("AGENTS.snippet.md")
		p := filepath.Join(cwd, "AGENTS.md")
		existing, _ := os.ReadFile(p)
		if strings.Contains(string(existing), "## Context budget (bound)") {
			report("skip  AGENTS.md already contains the bound section")
		} else {
			content := append(existing, []byte("\n")...)
			content = append(content, snippet...)
			err := writeFile(p, content, dry)
			failed += done(report, "AGENTS.md", p, err, dry)
		}
	}
	report("binary: %s  spill dir: %s", self, SpillDir())
	if failed > 0 {
		return 1
	}
	return 0
}

func done(report func(string, ...any), what, path string, err error, dry bool) int {
	switch {
	case err != nil:
		report("FAIL  %-13s %s: %v", what, path, err)
		return 1
	case dry:
		report("would %-13s %s", what, path)
	default:
		report("ok    %-13s %s", what, path)
	}
	return 0
}

func ensureMap(doc map[string]interface{}, key string) map[string]interface{} {
	if m, ok := doc[key].(map[string]interface{}); ok {
		return m
	}
	m := map[string]interface{}{}
	doc[key] = m
	return m
}

// appendUnique appends entry to a JSON array unless an element already
// mentions marker (so re-running init is idempotent).
func appendUnique(list interface{}, entry map[string]interface{}, marker string) []interface{} {
	arr, _ := list.([]interface{})
	for _, el := range arr {
		b, _ := json.Marshal(el)
		if strings.Contains(string(b), marker) {
			return arr
		}
	}
	return append(arr, entry)
}

// Migrate our existing Codex hook without changing which tools unrelated hooks
// match. Mixed groups keep their original matcher and other command hooks.
func upsertCodexHook(list interface{}, entry map[string]interface{}) []interface{} {
	arr, _ := list.([]interface{})
	desired := entry["hooks"].([]interface{})[0].(map[string]interface{})
	command := desired["command"].(string)
	var ownGroup, ownHook map[string]interface{}
	result := make([]interface{}, 0, len(arr)+1)
	for _, el := range arr {
		group, ok := el.(map[string]interface{})
		if !ok {
			result = append(result, el)
			continue
		}
		hooks, ok := group["hooks"].([]interface{})
		if !ok {
			result = append(result, el)
			continue
		}
		kept := make([]interface{}, 0, len(hooks))
		removed := false
		for _, h := range hooks {
			hook, ok := h.(map[string]interface{})
			if !ok || !isCodexBoundHook(hook, command) {
				kept = append(kept, h)
				continue
			}
			removed = true
			if ownHook == nil {
				ownGroup, ownHook = clone(group), clone(hook)
			}
		}
		if !removed {
			result = append(result, el)
		} else if len(kept) > 0 {
			remaining := clone(group)
			remaining["hooks"] = kept
			result = append(result, remaining)
		}
	}
	if ownGroup == nil {
		return append(result, entry)
	}
	// Retain local hook settings such as timeout while updating our command and
	// matcher. The generated defaults fill settings missing from older entries.
	for k, v := range desired {
		if _, exists := ownHook[k]; !exists {
			ownHook[k] = v
		}
	}
	ownHook["type"] = desired["type"]
	ownHook["command"] = command
	ownGroup["matcher"] = entry["matcher"]
	ownGroup["hooks"] = []interface{}{ownHook}
	return append(result, ownGroup)
}

func isCodexBoundHook(hook map[string]interface{}, currentCommand string) bool {
	command, _ := hook["command"].(string)
	if command == currentCommand {
		return true
	}
	argv, ok := SimpleArgv(command)
	if !ok || len(argv) != 3 || argv[1] != "hook" || argv[2] != "codex" {
		return false
	}
	name := filepath.Base(argv[0])
	return name == "bound" || name == "bound.exe"
}

func mergeJSON(path string, dry bool, mutate func(map[string]interface{})) error {
	doc := map[string]interface{}{}
	mode := os.FileMode(0o644)
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		if info, statErr := os.Stat(path); statErr == nil {
			mode = info.Mode().Perm()
		}
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return fmt.Errorf("existing file is not valid JSON: %w", err)
		}
	}
	mutate(doc)
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return writeFileMode(path, []byte(buf.String()), mode, dry)
}

func writeFile(path string, content []byte, dry bool) error {
	return writeFileMode(path, content, 0o644, dry)
}

func writeFileMode(path string, content []byte, mode os.FileMode, dry bool) error {
	if dry {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		_ = os.Rename(path, path+".bak")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bound-write-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// upsertMarkerHook replaces an existing bound hook entry (matched by marker substring)
// or appends entry. Updates a stale binary path on re-init.
func upsertMarkerHook(list interface{}, entry map[string]interface{}, marker string) []interface{} {
	arr, _ := list.([]interface{})
	out := make([]interface{}, 0, len(arr)+1)
	replaced := false
	for _, el := range arr {
		b, _ := json.Marshal(el)
		if strings.Contains(string(b), marker) {
			if !replaced {
				out = append(out, entry)
				replaced = true
			}
			continue
		}
		out = append(out, el)
	}
	if !replaced {
		out = append(out, entry)
	}
	return out
}

func initRemove(want func(string) bool, base func(string) string, dry bool, report func(string, ...any), noSkills bool) int {
	failed := 0
	if want("cursor") {
		path := filepath.Join(base(".cursor"), "hooks.json")
		err := mergeJSON(path, dry, func(doc map[string]interface{}) {
			hooks := ensureMap(doc, "hooks")
			hooks["preToolUse"] = removeMarkerHooks(hooks["preToolUse"], "bound hook cursor")
		})
		failed += done(report, "cursor hooks remove", path, err, dry)
	}
	if want("claude") {
		path := filepath.Join(base(".claude"), "settings.json")
		err := mergeJSON(path, dry, func(doc map[string]interface{}) {
			hooks := ensureMap(doc, "hooks")
			hooks["PreToolUse"] = removeMarkerHooks(hooks["PreToolUse"], "bound hook claude")
		})
		failed += done(report, "claude hooks remove", path, err, dry)
	}
	if want("codex") {
		path := filepath.Join(base(".codex"), "hooks.json")
		err := mergeJSON(path, dry, func(doc map[string]interface{}) {
			hooks := ensureMap(doc, "hooks")
			hooks["PreToolUse"] = removeMarkerHooks(hooks["PreToolUse"], "bound hook codex")
		})
		failed += done(report, "codex hooks remove", path, err, dry)
	}
	if !noSkills {
		roots := map[string]string{
			"cursor": filepath.Join(base(".cursor"), "skills"),
			"claude": filepath.Join(base(".claude"), "skills"),
			"codex":  filepath.Join(base(".agents"), "skills"),
		}
		for _, a := range []string{"cursor", "claude", "codex"} {
			if !want(a) {
				continue
			}
			for _, name := range []string{"bound", "proto"} {
				p := filepath.Join(roots[a], name)
				if dry {
					report("would remove skill %s", p)
					continue
				}
				if err := os.RemoveAll(p); err != nil && !os.IsNotExist(err) {
					failed += done(report, a+" skill remove", p, err, dry)
				} else {
					report("ok    %-13s %s", a+" skill remove", p)
				}
			}
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func removeMarkerHooks(list interface{}, marker string) []interface{} {
	arr, _ := list.([]interface{})
	out := make([]interface{}, 0, len(arr))
	for _, el := range arr {
		b, _ := json.Marshal(el)
		if strings.Contains(string(b), marker) {
			continue
		}
		out = append(out, el)
	}
	return out
}
