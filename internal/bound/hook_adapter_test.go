package bound

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// These are adapter contract tests with synthetic host payloads. They do not
// establish whether a particular Codex host emits leaf hooks or honors updates.
func adapterUpdate(t *testing.T, name string, input interface{}, cwd string) map[string]interface{} {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{
		"tool_name": name, "tool_input": input, "cwd": cwd,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := Hook([]string{"codex"}, bytes.NewReader(payload), &out); code != 0 {
		t.Fatalf("hook exit=%d: %s", code, out.String())
	}
	if out.Len() == 0 {
		return nil
	}
	var response struct {
		Output struct {
			Event    string                 `json:"hookEventName"`
			Decision string                 `json:"permissionDecision"`
			Updated  map[string]interface{} `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Output.Event != "PreToolUse" || response.Output.Decision != "allow" {
		t.Fatalf("unexpected response: %s", out.String())
	}
	return response.Output.Updated
}

func TestHookAdapterExecAliasesPreserveInput(t *testing.T) {
	t.Setenv("BOUND_TOOL_OUTPUT_TOKENS", "2000")
	for _, name := range []string{"exec_command", "functions.exec_command", "tools.exec_command"} {
		for _, commandKey := range []string{"cmd", "command"} {
			t.Run(name+"/"+commandKey, func(t *testing.T) {
				input := map[string]interface{}{
					commandKey: "make", "workdir": "/tmp", "tty": true, "login": false,
					"shell": "/bin/zsh", "yield_time_ms": 1000,
					"sandbox_permissions": "require_escalated", "justification": "Build it",
					"prefix_rule": []string{"make"}, "max_output_tokens": 999999,
				}
				updated := adapterUpdate(t, name, input, "/unused")
				if got, _ := updated[commandKey].(string); !strings.Contains(got, " run -- make") {
					t.Fatalf("command not rewritten in its original key: %#v", updated)
				}
				otherKey := "command"
				if commandKey == otherKey {
					otherKey = "cmd"
				}
				if _, exists := updated[otherKey]; exists {
					t.Fatalf("introduced wrong command key %q", otherKey)
				}
				if updated["max_output_tokens"] != float64(2000) {
					t.Fatalf("output cap not applied: %#v", updated)
				}
				for key, want := range input {
					if key == commandKey || key == "max_output_tokens" {
						continue
					}
					wantJSON, _ := json.Marshal(want)
					gotJSON, _ := json.Marshal(updated[key])
					if !bytes.Equal(wantJSON, gotJSON) {
						t.Fatalf("%s changed: got %s, want %s", key, gotJSON, wantJSON)
					}
				}
				if input[commandKey] != "make" || input["max_output_tokens"] != 999999 {
					t.Fatal("input map mutated")
				}
			})
		}
	}
}

func TestHookAdapterUsesWorkdirAndLegacyDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"workdir", "working_directory"} {
		t.Run(key, func(t *testing.T) {
			input := map[string]interface{}{"cmd": "cat note.txt", key: dir}
			updated := adapterUpdate(t, "exec_command", input, filepath.Join(dir, "missing"))
			if got := updated["cmd"].(string); !strings.HasSuffix(got, " read note.txt") {
				t.Fatalf("relative path resolved against wrong directory: %s", got)
			}
			if updated[key] != dir {
				t.Fatalf("original directory key changed: %#v", updated)
			}
		})
	}
}

func TestHookCanonicalBashRetainsRelativeFileOperand(t *testing.T) {
	sessionDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(sessionDir, "note.txt"), []byte("session file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Native Codex may execute in a different workdir that is not exposed in
	// this canonical hook payload. Never substitute the session's absolute path.
	updated := adapterUpdate(t, "Bash", map[string]interface{}{"command": "cat note.txt"}, sessionDir)
	argv, ok := SimpleArgv(updated["command"].(string))
	if !ok || len(argv) != 3 || argv[1] != "read" || argv[2] != "note.txt" {
		t.Fatalf("relative file redirected to session cwd: %#v", updated)
	}
}

func TestHookAdapterOutputBudgetIndependentOfRewrite(t *testing.T) {
	t.Setenv("BOUND_TOOL_OUTPUT_TOKENS", "1200")
	tests := []struct {
		name  string
		value interface{}
		omit  bool
		want  float64
	}{
		{"missing", nil, true, 1200},
		{"small", 25, false, 25},
		{"at cap", 2000, false, 2000},
		{"over cap", 999999, false, 2000},
		{"zero", 0, false, 1200},
		{"negative", -1, false, 1200},
		{"fraction", 2.5, false, 1200},
		{"string", "100", false, 1200},
		{"null", nil, false, 1200},
	}
	for _, name := range []string{"exec_command", "write_stdin", "functions.write_stdin", "tools.write_stdin"} {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				input := map[string]interface{}{"session_id": 42, "chars": "next\n", "yield_time_ms": 1000}
				if name == "exec_command" {
					input = map[string]interface{}{"cmd": "printf x | cat", "tty": true, "login": false}
				}
				if !tt.omit {
					input["max_output_tokens"] = tt.value
				}
				updated := adapterUpdate(t, name, input, "/tmp")
				if updated == nil {
					updated = input
				}
				got, _ := json.Marshal(updated["max_output_tokens"])
				want, _ := json.Marshal(tt.want)
				if !bytes.Equal(got, want) {
					t.Fatalf("budget got=%s want=%s", got, want)
				}
				for key, value := range input {
					if key == "max_output_tokens" {
						continue
					}
					got, _ := json.Marshal(updated[key])
					want, _ := json.Marshal(value)
					if !bytes.Equal(got, want) {
						t.Fatalf("%s changed: got=%s want=%s", key, got, want)
					}
				}
			})
		}
	}
}

func TestHookAdapterOpaqueWrappersRemainUntouched(t *testing.T) {
	js := `text(await tools.exec_command({cmd: "journalctl", max_output_tokens: 999999}));`
	for _, input := range []interface{}{js, map[string]interface{}{"code": js}} {
		if updated := adapterUpdate(t, "functions.exec", input, "/tmp"); updated != nil {
			t.Fatalf("opaque JS rewritten: %#v", updated)
		}
	}
	if updated := adapterUpdate(t, "unrelated.exec_command", map[string]interface{}{"cmd": "make"}, ""); updated != nil {
		t.Fatalf("unknown namespace recognized: %#v", updated)
	}
}

func TestHookAdapterLegacyShellSchemaUnchanged(t *testing.T) {
	for _, name := range []string{"Bash", "Shell", "run_terminal_cmd"} {
		updated := adapterUpdate(t, name, map[string]interface{}{"command": "make", "working_directory": "/tmp"}, "")
		if !strings.Contains(updated["command"].(string), " run -- make") {
			t.Fatalf("legacy rewrite lost for %s: %#v", name, updated)
		}
		if _, exists := updated["max_output_tokens"]; exists {
			t.Fatalf("unknown input field added to %s", name)
		}
	}
}

func TestCodexHookMatcherOnlyMatchesSupportedLeafNames(t *testing.T) {
	matcher := regexp.MustCompile(codexHookMatcher)
	for _, name := range []string{"Bash", "Shell", "exec_command", "functions.exec_command", "tools.exec_command", "write_stdin", "functions.write_stdin", "tools.write_stdin"} {
		if !matcher.MatchString(name) {
			t.Errorf("supported name did not match: %s", name)
		}
	}
	for _, name := range []string{"functions.exec", "custom.exec_command", "exec_command_extra", "notBash", "Read", "web.run"} {
		if matcher.MatchString(name) {
			t.Errorf("unsupported name matched: %s", name)
		}
	}
}

func TestCodexHookMigrationPreservesOtherHooksAndIsIdempotent(t *testing.T) {
	old := map[string]interface{}{"type": "command", "command": `"/old path/bound" hook codex`, "timeout": 37, "custom": true}
	other := map[string]interface{}{"type": "command", "command": "other-hook", "timeout": 4}
	mixed := map[string]interface{}{"matcher": "Bash", "customGroup": "keep", "hooks": []interface{}{other, old}}
	untouched := map[string]interface{}{"matcher": "Read", "hooks": []interface{}{map[string]interface{}{"type": "command", "command": "read-hook"}}}
	duplicate := map[string]interface{}{"matcher": "Bash", "hooks": []interface{}{map[string]interface{}{"type": "command", "command": "/another/bound hook codex"}}}
	desired := map[string]interface{}{"matcher": codexHookMatcher, "hooks": []interface{}{map[string]interface{}{"type": "command", "command": "/new/bound hook codex", "timeout": 10}}}
	original := []interface{}{mixed, untouched, duplicate}
	before, _ := json.Marshal(original)
	got := upsertCodexHook(original, desired)
	if len(got) != 3 {
		t.Fatalf("wanted two preserved groups and one bound group: %#v", got)
	}
	first := got[0].(map[string]interface{})
	if first["matcher"] != "Bash" || first["customGroup"] != "keep" || !reflect.DeepEqual(first["hooks"], []interface{}{other}) {
		t.Fatalf("unrelated hook changed: %#v", first)
	}
	if !reflect.DeepEqual(got[1], untouched) {
		t.Fatal("unrelated group changed")
	}
	boundGroup := got[2].(map[string]interface{})
	boundHook := boundGroup["hooks"].([]interface{})[0].(map[string]interface{})
	if boundGroup["matcher"] != codexHookMatcher || boundHook["command"] != "/new/bound hook codex" || boundHook["timeout"] != 37 || boundHook["custom"] != true {
		t.Fatalf("bound migration incorrect: %#v", boundGroup)
	}
	after, _ := json.Marshal(original)
	if !bytes.Equal(before, after) {
		t.Fatal("migration mutated original input")
	}
	if twice := upsertCodexHook(got, desired); !reflect.DeepEqual(got, twice) {
		t.Fatalf("migration is not idempotent: %#v", twice)
	}
}

func TestCodexInitMigratesExistingFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("BOUND_DIR", filepath.Join(dir, "spill"))
	path := filepath.Join(dir, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"custom":true,"hooks":{"Stop":[{"command":"keep-stop"}],"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/old/bound hook codex","timeout":11}]}]}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	if code := Init([]string{"--agent", "codex", "--no-skills"}, &report); code != 0 {
		t.Fatalf("init exit=%d: %s", code, report.String())
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if code := Init([]string{"--agent", "codex", "--no-skills"}, &report); code != 0 {
		t.Fatalf("second init exit=%d: %s", code, report.String())
	}
	second, _ := os.ReadFile(path)
	if !bytes.Equal(first, second) {
		t.Fatalf("init not idempotent:\n%s\n%s", first, second)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(first, &doc); err != nil {
		t.Fatal(err)
	}
	hooks := doc["hooks"].(map[string]interface{})
	if doc["custom"] != true || len(hooks["Stop"].([]interface{})) != 1 {
		t.Fatalf("unrelated config changed: %#v", doc)
	}
	groups := hooks["PreToolUse"].([]interface{})
	if len(groups) != 1 || groups[0].(map[string]interface{})["matcher"] != codexHookMatcher {
		t.Fatalf("matcher not migrated: %#v", groups)
	}
}
