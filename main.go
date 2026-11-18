// Command bound retains captured output and bounds data views for coding agents.
// Hook coverage depends on the host protocol; opaque host output is not intercepted.
package main

import (
	"fmt"
	"os"

	"github.com/Kuksenok-i-s/bound/internal/bound"
)

var version = "dev"

const usage = `bound %s - bounded tool output for coding agents

usage: bound <command> [flags] [args]

  run   [--timeout D] [--lines N] [-c] [--stamp] -- <cmd...>   run a command; envelope + spill file
  exec  -- <cmd...>                                    raw noninteractive argv; no added timeout
  capture [--exit N]                                   retain stdin; bounded byte preview
  grep  [-n N] [-i] [-t ext] [-g glob] <pattern> [paths]   bounded search (rg/grep)
  read  <file> [A:B] [--outline] [--full] [--grep RE | --query TEXT -k N] [-C N] [--bytes A:B]
  diff  [git-diff args] [-- paths]                     --stat first, per-file on request
  log   <file> | -- <cmd...>  [--tail N] [--grep RE] [--since TS] [-C N] [--timeout D]
        [--profile [--bin D] [--gap D]] [--stamp]    arrival profile: rate bins, duplicates, Hawkes;
                                                     --stamp prefixes receive times to unstamped lines
  tree  [dir] [--depth N] [--max N]                    bounded directory listing
  hook  <cursor|claude|codex>                          pre-tool hook adapter (stdin JSON)
  init  [--agent all|cursor|claude|codex] [--project] [--no-skills] [--agents-md] [--dry-run]
  stats [--clean]                                      raw vs delivered bytes, spill files
  doctor                                               verify install: binary, hooks, skills, tools
  version

env: BOUND_DIR (spill dir, default ~/.local/state/bound), BOUND_RUN_LINES, BOUND_RUN_CHARS,
     BOUND_TOOL_OUTPUT_TOKENS, BOUND_GREP_MAX,
     BOUND_READ_SOFT, BOUND_READ_HARD, BOUND_DIFF_SOFT, BOUND_LOG_TAIL, BOUND_TREE_MAX,
     BOUND_QUERY_MAX, BOUND_EVENT_MAX, BOUND_PROFILE_BINS, BOUND_PROFILE_FIT,
     BOUND_LOG_SOURCE_LINES, BOUND_SPILL_MAX, BOUND_DIR_MAX, BOUND_KEEP_DAYS, BOUND_READ_BYTES
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version)
		os.Exit(2)
	}
	args := os.Args[2:]
	bound.SetVersion(version)
	var code int
	switch os.Args[1] {
	case "doctor":
		code = bound.Doctor(args, os.Stdout)
	case "run":
		code = bound.Run(args, os.Stdout)
	case "exec":
		code = bound.Exec(args, os.Stdout)
	case "capture":
		code = bound.Capture(args, os.Stdin, os.Stdout)
	case "grep":
		code = bound.Grep(args, os.Stdout)
	case "read":
		code = bound.Read(args, os.Stdout)
	case "diff":
		code = bound.Diff(args, os.Stdout)
	case "log":
		code = bound.Log(args, os.Stdout)
	case "tree":
		code = bound.Tree(args, os.Stdout)
	case "hook":
		code = bound.Hook(args, os.Stdin, os.Stdout)
	case "init":
		code = bound.Init(args, os.Stdout)
	case "stats":
		code = bound.Stats(args, os.Stdout)
	case "version", "--version", "-v":
		fmt.Println("bound", version)
	case "help", "-h", "--help":
		fmt.Printf(usage, version)
	default:
		fmt.Fprintf(os.Stderr, "bound: unknown command %q\n\n", os.Args[1])
		fmt.Fprintf(os.Stderr, usage, version)
		code = 2
	}
	os.Exit(code)
}
