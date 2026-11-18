package bound

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// hookInput is the common subset of pre-tool hook payloads across hosts
// (Cursor preToolUse, Claude Code PreToolUse, Codex PreToolUse).
type hookInput struct {
	ToolName  string                 `json:"tool_name"`
	ToolInput map[string]interface{} `json:"tool_input"`
	Cwd       string                 `json:"cwd"`
}

// Hook reads a pre-tool-use payload on stdin and emits the host-specific
// decision on stdout. It never fails the tool call: on any internal error it
// prints nothing (hosts treat empty output as "unchanged").
func Hook(args []string, r io.Reader, w io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: bound hook <cursor|claude|codex>  (reads JSON on stdin)")
		return 2
	}
	host := args[0]
	var in hookInput
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return 0
	}
	l := DefaultLimits()
	action, updated, reason := decide(in, l)
	if action == "allow" && updated == nil {
		if host == "cursor" {
			fmt.Fprintln(w, `{"permission":"allow"}`)
		}
		return 0
	}
	var out map[string]interface{}
	switch host {
	case "cursor":
		if action == "deny" {
			out = map[string]interface{}{"permission": "deny", "agent_message": reason, "user_message": "bound: " + firstLine(reason)}
		} else {
			out = map[string]interface{}{"permission": "allow", "updated_input": updated}
		}
	case "claude", "codex", "gemini":
		hso := map[string]interface{}{"hookEventName": "PreToolUse"}
		if action == "deny" {
			hso["permissionDecision"] = "deny"
			hso["permissionDecisionReason"] = reason
		} else {
			hso["permissionDecision"] = "allow"
			hso["updatedInput"] = updated
		}
		out = map[string]interface{}{"hookSpecificOutput": hso}
	default:
		fmt.Fprintf(os.Stderr, "bound hook: unknown host %q\n", host)
		return 2
	}
	enc := json.NewEncoder(w)
	_ = enc.Encode(out)
	return 0
}

// decide classifies the tool and returns (action, updated tool_input, reason).
func decide(in hookInput, l Limits) (string, map[string]interface{}, string) {
	name := hookToolName(in.ToolName)
	switch {
	case name == "exec_command":
		updated := hookOutputLimit(in.ToolInput, l)
		commandKey := "cmd"
		cmd, ok := in.ToolInput[commandKey].(string)
		if !ok {
			commandKey = "command"
			cmd, _ = in.ToolInput[commandKey].(string)
		}
		cwd := firstString(in.ToolInput, "workdir", "working_directory")
		if cwd == "" {
			cwd = in.Cwd
		}
		d := RewriteShell(cmd, cwd, l)
		if d.Action == "rewrite" {
			if updated == nil {
				updated = clone(in.ToolInput)
			}
			updated[commandKey] = d.Command
		}
		return "allow", updated, d.Reason

	case name == "write_stdin":
		return "allow", hookOutputLimit(in.ToolInput, l), "tool output budget bounded"

	case name == "shell" || name == "bash" || name == "run_terminal_cmd":
		cmd, _ := in.ToolInput["command"].(string)
		cwd := in.Cwd
		if wd, ok := in.ToolInput["working_directory"].(string); ok && wd != "" {
			cwd = wd
		}
		d := RewriteShell(cmd, cwd, l)
		if d.Action != "rewrite" {
			return "allow", nil, ""
		}
		updated := clone(in.ToolInput)
		updated["command"] = d.Command
		return "allow", updated, d.Reason

	case name == "read" || name == "read_file" || name == "readfile":
		path := firstString(in.ToolInput, "path", "file_path", "target_file", "file")
		if path == "" {
			return "allow", nil, ""
		}
		if _, hasOff := in.ToolInput["offset"]; hasOff {
			return "allow", nil, ""
		}
		if _, hasLim := in.ToolInput["limit"]; hasLim {
			return "allow", nil, ""
		}
		if !filepath.IsAbs(path) && in.Cwd != "" {
			path = filepath.Join(in.Cwd, path)
		}
		st, err := os.Stat(path)
		if err != nil {
			return "allow", nil, ""
		}
		if lookBinaryFile(path, st.Size()) {
			return "allow", nil, ""
		}
		if st.Size() > int64(l.ReadBytesHard) {
			msg := fmt.Sprintf("bound: %s is %s. Full reads above %s are blocked. Read a range with offset/limit, or run `bound read %s --bytes A:B`.",
				path, Human(st.Size()), Human(int64(l.ReadBytesHard)), path)
			return "deny", nil, msg
		}
		total, size, err := countLines(path)
		if err != nil {
			return "allow", nil, ""
		}
		if total <= l.ReadHard && size <= int64(l.ReadBytes) {
			return "allow", nil, ""
		}
		ol := outline(path, 80)
		msg := fmt.Sprintf("bound: %s has %d lines (%s, %s). Full reads above %d lines or %s are blocked. Read a range with offset/limit, or run `bound read %s A:B` / `bound read %s --grep RE`.\nOutline:\n%s",
			path, total, Human(size), Tokens(size), l.ReadHard, Human(int64(l.ReadBytes)), path, path, strings.Join(ol, "\n"))
		return "deny", nil, msg

	case name == "grep" || name == "grep_search" || name == "search":
		updated := clone(in.ToolInput)
		if _, ok := updated["pattern"]; !ok {
			return "allow", nil, ""
		}
		mode, _ := updated["output_mode"].(string)
		if mode != "" && mode != "content" {
			return "allow", nil, ""
		}
		n := 0
		switch v := updated["head_limit"].(type) {
		case float64:
			n = int(v)
		case int:
			n = v
		}
		switch {
		case n == 0:
			updated["head_limit"] = l.GrepDefault
		case n > l.GrepHard:
			updated["head_limit"] = l.GrepHard
		default:
			return "allow", nil, ""
		}
		return "allow", updated, "head_limit bounded"
	}
	return "allow", nil, ""
}

var binaryReadExt = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".pdf": true, ".ipynb": true, ".wasm": true, ".so": true, ".dylib": true,
	".dll": true, ".exe": true, ".bin": true, ".o": true, ".a": true,
}

func lookBinaryFile(path string, size int64) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if binaryReadExt[ext] {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	n := 8 << 10
	if size < int64(n) {
		n = int(size)
	}
	buf := make([]byte, n)
	got, _ := f.Read(buf)
	for _, b := range buf[:got] {
		if b == 0 {
			return true
		}
	}
	return false
}

// Only known leaf-tool aliases are normalized. In particular, functions.exec is
// opaque JavaScript: rewriting its source cannot safely bound its nested calls.
func hookToolName(name string) string {
	name = strings.ToLower(name)
	switch name {
	case "functions.exec_command", "tools.exec_command":
		return "exec_command"
	case "functions.write_stdin", "tools.write_stdin":
		return "write_stdin"
	default:
		return name
	}
}

// This is a transport token-budget fallback, not full-output retention or an
// exact byte cap. Apply it even when shell rewriting cannot handle the command.
func hookOutputLimit(input map[string]interface{}, l Limits) map[string]interface{} {
	budget := l.ToolOutputDefault
	valid := false
	switch n := input["max_output_tokens"].(type) {
	case int:
		if n > 0 {
			budget, valid = min(n, l.ToolOutputHard), n <= l.ToolOutputHard
		}
	case float64:
		if n > 0 && !math.IsInf(n, 0) && n == math.Trunc(n) {
			if n <= float64(l.ToolOutputHard) {
				return nil
			}
			budget = l.ToolOutputHard
		}
	}
	if valid {
		return nil
	}
	updated := clone(input)
	updated["max_output_tokens"] = budget
	return updated
}

func clone(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func firstString(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
