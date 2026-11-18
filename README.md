# bound

Bounded tool output for coding agents. One static Go binary, no dependencies.
Linux, macOS, Windows.

`bound` sits between an agent (Cursor, Claude Code, Codex, cloud agents, anything with a
shell) and the commands it runs. Command execution retains full merged stdout/stderr
and a separate termination record; file views link to the original source. Bounded
envelopes select evidence without deleting its source. Omitted text and incomplete
scans are explicit. A pre-tool hook rewrites supported simple shell
commands; it is not a universal host output interceptor. Two skills teach the agent the protocol: `bound` (targeted exploration, bounded output,
proportionate verification) and `proto` (token-frugal HTML prototyping).

## Quick start

For prebuilt packages (no Go required), follow **[INSTALL.md](INSTALL.md)**.
To build current `main` from source:

```sh
go install github.com/Kuksenok-i-s/bound@main   # Go 1.22+
bound init --agent codex                      # choose your host
bound doctor
```

`init` bundles the `bound` and `proto` skills. See INSTALL.md for a bound-only
installation, updates at an existing hook path, or another host.
Per repository, when project integration is intended:

```sh
bound init --agent codex --project --agents-md
```

Full walkthrough for humans and a copy-paste block for agents: **[INSTALL.md](INSTALL.md)**.

Prebuilt binaries are available from the **[Build workflow](https://github.com/Kuksenok-i-s/bound/actions/workflows/build.yml)**.
Open a successful run and download its `bound-<commit>` artifact. It contains
Linux, macOS and Windows builds for amd64/arm64 (`.tar.gz` or `.zip`), an archive
of the exact source commit, `BUILDINFO.txt` and `SHA256SUMS`. Extract the archive
for your platform and run `bound version`; Go is only needed to build from source.
The workflow verifies Go 1.22 and the current stable Go version before packaging.
Artifacts are retained for 90 days; the workflow can also be run manually.

Give this to an agent to have it install itself:

```text
Install or update bound following https://raw.githubusercontent.com/Kuksenok-i-s/bound/main/INSTALL.md Part B. Configure the current host, user-level, with the bound skill only.
```

## Why

Large tool results and repeated turns grow context. Smaller outputs help only when
agents retain enough evidence to finish correctly; extra questions, retries, and
workflow artifacts can offset the reduction.

1. Bound noisy outputs and retain full diagnostics on disk.
2. Reuse evidence and transform structured data outside model context.
3. Ask only about consequential ambiguity and continue through verification.

`bound stats` reports bytes, not provider token usage or billing savings. Measure
input, output, and cache tokens across all agents, with task, model, hooks, and
verification held constant; assess result quality as well.

## Commands

```text
bound run    [--timeout 10m] [--lines 60] [-c] [--stamp] -- <cmd...>
bound exec   -- <cmd...>                   # raw argv, no added timeout/environment changes
bound capture [--exit N]                  # raw stdin, producer exit unknown unless supplied
bound grep   [-n 100] [-i] [-w] [-F] [-t ext] [-g glob] <pattern> [paths]
bound read   <file> [A:B] [--outline] [--full] [--grep RE | --query TEXT -k 10] [-C 3] [--bytes A:B]
bound diff   [git-diff args] [-- paths]
bound log    <file> | -- <cmd...>  [--tail 200] [--grep RE] [--since 30m|TS] [-C 0] [--timeout 5m]
             [--profile [--bin 1m] [--gap 100ms]] [--stamp]
bound tree   [dir] [--depth 3] [--max 500]
bound hook   <cursor|claude|codex>          # stdin JSON → stdout JSON
bound init   [--agent all|cursor|claude|codex] [--project] [--no-skills] [--agents-md] [--dry-run]
bound doctor
bound stats  [--clean]
```

Example envelope:

```text
[bound run] go test ./...
exit=1 lines=811 bytes=18.0K (~4601tok; UTF-8 bytes/4 estimate) time=400ms
full: /tmp/bound/20260921-232116-go-390972712.log
--- summary (go test)
packages ok=0 fail=1  tests failed=2
FAIL TestA    @a_test.go:3: expected 2 got 1
FAIL TestBad  @big_test.go:403: expected 2 got 1
--- head (10)
...
--- tail (20)
...
next: bound read /tmp/bound/...log --grep '--- FAIL|panic:|FAIL\s' -C 6
```

Parsers: `go test`, `go build/vet`, `pytest`, `jest`/`vitest`/`npm test`, `cargo`,
generic diagnostic events (errors, warnings, degradation, skipped checks, coverage).
Repeated diagnostic templates show counts, first/last line numbers and original
examples. Timestamps, UUIDs and labelled request/trace IDs are normalised only for grouping;
status codes, versions and other numeric evidence remain distinct. Categories are
heuristic; task-specific completion and coverage checks remain necessary. Small
command output is printed verbatim within the envelope budget and always retained.

`bound run` and execution through `bound log -- <cmd>` retain `<spill>.meta.json`
with exit, timeout reason and duration. A normal exit 124 is distinct from a timeout.

For arbitrary noninteractive output, use `bound exec -- python3 script.py` or
`bound exec -- /bin/bash -c 'first_command; second_command'`. Choose the shell
explicitly. A script file can contain heredocs, pipelines and substitutions without
rewriting their contents. The command runs to completion even after output exceeds
the display budget. Full merged stdout/stderr and a termination record are retained;
the first receipt gives the live artifact path while the process is still running.
The receipt plus final preview share one byte budget across all polling reads.
This mode redirects output and waits for its producers to close it; use native tools
for interactive terminals. It does not add a timeout or change the environment.

`bound capture < results.jsonl` retains any input, including a combined batch of
results, and prints a byte-bounded head/tail preview without scanning the whole
artifact for summaries. `exit=unknown` / JSON `exit: null` is intentional: a pipe
cannot reveal the upstream exit status. Prefer `bound exec` for commands, or supply
an actually recorded status with `--exit N`. Raw spills are private files (0600).
Capture metadata `complete` describes retained bytes, not whether the producer
succeeded; preview errors are reported separately. Capture/persistence failures
return 2, otherwise a known producer status is returned unchanged.
`bound log --profile` replaces the tail with a bounded summary of *when* the selected
lines arrived: counts per bin (auto width or `--bin`), lines collapsed into logical
events (`--gap`, default 100ms), inter-arrival percentiles, bin dispersion (Fano
factor) and an exponential-kernel Hawkes fit gated by a likelihood-ratio test.
Quantised timestamps (e.g. 1s syslog) are detected and cannot invent fake
periodicity below 3×resolution. The verdict is a map, not a finding: periodic →
timer/retry; inconclusive/gap → lower `--gap`; clustered (load vs cascade) → read
the bins; cascade → events *consistent with* a prior one; poisson-like → a per-bin
threshold is enough. Treat parameters on the `hawkes` line as the evidence.

Captured commands (`bound run`, `bound log -- <cmd>`) report `timestamps=N/M`: how many
lines began with a recognised timestamp. With none, a hint names the fix: the tool's own
timestamp flag (`docker logs -t`, `kubectl logs --timestamps`; the hook adds these), or
`--stamp`, which prefixes an RFC3339Nano *receive* time to lines that lack one, leaving
the rest verbatim and recording `stamped_lines` in `.meta.json`. Receive times suit live
streams (test runs, builds, `-f`); block-buffered stdout arrives in bursts and a
replayed log arrives all at once, so prefer source timestamps where they exist.
`bound read --bytes 401:800` retrieves a portion of a long line (1-based inclusive).
Regex search scans the full file while retaining bounded context; long lines do
not end the scan at 16 MiB. Reading still needs memory proportional to the longest
individual line. Source views may omit text even when `scan_complete=true`.

For exploratory retrieval:

```sh
bound read build.log --query 'connection refused' -k 10 -C 3
```

This uses two streaming BM25 passes over lines with words and adjacent word
bigrams (k1=1.2, b=0.75, bigram weight 1.5). Top-k results have source range commands
for context, including neighbouring stacktrace lines. Query/source tokenisation
is identical; identifiers split at underscores, while code/number tokens remain.
Ranking does not establish event severity or prove readiness. A missing ranked
result is not evidence of absence. Detected size/mtime, pathname identity or line-count changes during ranking report
an incomplete result; retry against a stable file.
For captured output, `ranking_scope` distinguishes the primary spill from its retained tail and
`ranking_incomplete=true` means part of the original stream is permanently unavailable. Follow
`next_tail` to run the same query against the tail; `ranking_truncated` only means that top-k
omitted additional matches.
Outlines (`bound read` on big files): ~20 languages via regex, `ctags` when installed,
plus HTML/Pug structure (headings, landmarks, forms, templates, ids).

## Budgets

Soft defaults, hard caps; override soft values with `BOUND_*` env vars.

| Kind | Soft | Hard | Env |
|------|------|------|-----|
| run envelope | 60 lines | 12 KB | `BOUND_RUN_LINES`, `BOUND_RUN_CHARS` |
| all data envelopes | 12,000 UTF-8 bytes, including metadata | 12,000 bytes | `BOUND_RUN_CHARS` (minimum 1024) |
| raw leaf-tool hook fallback | 2000 tokens | 2000 tokens | `BOUND_TOOL_OUTPUT_TOKENS` |
| grep | 100 matches | 500 | `BOUND_GREP_MAX` |
| read | ≤500 lines full | >2000 needs a range | `BOUND_READ_SOFT`, `BOUND_READ_HARD` |
| diff | 800 lines | 5000 | `BOUND_DIFF_SOFT` |
| log | tail 200 | 1000 | `BOUND_LOG_TAIL` |
| tree | depth 3, 500 entries | 2000 | `BOUND_TREE_MAX` |
| BM25 results | 10 | 50 | `BOUND_QUERY_MAX` |
| event templates | 40 | 200 | `BOUND_EVENT_MAX` |
| log profile | 24 bins, fit on last 50k events | 60, 200k | `BOUND_PROFILE_BINS`, `BOUND_PROFILE_FIT` |
| spill dir | `$XDG_STATE_HOME/bound` or `~/.local/state/bound`, else `$TMPDIR/bound-<user>` | | `BOUND_DIR` |
| spill size | 512 MiB / artifact, 2 GiB / dir, 7 day keep | | `BOUND_SPILL_MAX`, `BOUND_DIR_MAX`, `BOUND_KEEP_DAYS` |
| log source limit | 5000 lines | | `BOUND_LOG_SOURCE_LINES` |

When a command exceeds `BOUND_SPILL_MAX`, the primary spill is capped and a lazily created
on-disk ring retains up to 64 GiB of the latest diverted bytes in `<spill>.tail.log`; it does
not preallocate that memory. Envelopes reserve `source_truncated=true`, `source_complete`,
original/primary/retained/missing byte counts, the tail path, and a `next_tail` command.
`source_complete=true` means the primary and tail together retain the entire original stream;
display truncation is reported separately. The independent `BOUND_DIR_MAX` cleanup limit still
applies and must be increased when retaining multi-GiB captures.

The byte cap applies to bound's data envelopes (`exec`, `capture`, `run`, `read`,
`grep`, `diff`, `log`, `tree`), including long single lines. Hook control JSON is
exempt: truncating `updatedInput` would corrupt the command. Native host framing,
installation/status output and unrelated tools are outside this cap. A token
fallback is neither an exact byte cap nor full-output retention.

## What the hook does

Rewrites only **simple** commands (no pipes, redirects, substitutions, globs, `&&`).
Anything else passes through untouched: rewriting compound commands is where other tools
broke commands and caused retry turns. The hook never changes what a command selects;
wrappers keep the original argv after `--`.

- Finite noisy commands (`go test`, `pytest`, `npm test`, `cargo test`, `make`, `rg`, …) → `bound run --`
- Long-lived commands (`npm run dev`, `go run`, `cargo run`, `npx …`, `make serve`) → `bound exec --` (no timeout)
- Follow/watch/interactive (`-f`, `-w`, `docker compose up`, `kubectl exec`, `terraform apply`) → left unchanged
- `FOO=1` / `time` stay in front of `bound`; `timeout` / `env` stay inside the captured argv
- `journalctl` / `kubectl logs` / `docker logs` without a selector may get a disclosed line limit (`-n 5000` / `--tail=5000`) via `bound run --note '…' -- …`; the envelope prints `hook:` and `source_limited:`
- `git diff` (without an explicit format flag) → `bound diff`; bare/format-only `git log` → `-n 50` inserted at index 2; `git status` left unchanged
- `cat <file>` → `bound read <file>`; bare `find` / `find .` → `bound tree`; `find` with predicates → `bound run -- find …`
- host `Grep` tool: `head_limit` only for `output_mode=content` (or absent)
- host `Read` tool: skips binaries/PDF/images; denies oversized text without a range

Host notes:

- Cursor: `~/.cursor/hooks.json` `preToolUse`. Project `.cursor/hooks.json` is loaded by
  cloud agents; user-level is not.
- Claude Code: `~/.claude/settings.json` `PreToolUse`. Keep one dispatcher hook per tool;
  sibling hooks silently drop `updatedInput`.
- Codex: `~/.codex/hooks.json` `PreToolUse` on `Bash` and supported raw leaf aliases.
  `init` migrates only bound's entry, preserving other hooks. Codex 0.153.4 emits
  canonical `Bash/{command}`; raw aliases using `cmd/workdir` are compatibility
  support, not evidence that the native host emits them. Run `/hooks` to inspect
  activation/trust. See [the verified integration boundary](docs/codex-output-boundary.md).
- Others (Gemini CLI, OpenCode, cloud sandboxes): commit the project hooks and the
  `AGENTS.md` section, install the binary in the environment; the agent calls `bound` directly.
- Windows: same files under `%USERPROFILE%`; hook commands carry the quoted `bound.exe`
  path; `-c` uses PowerShell; the rewriter parses backslash paths and skips cmd's `find`.

## Skills

Installed to `~/.cursor/skills/`, `~/.claude/skills/`, `~/.agents/skills/`. They load only
when the agent decides a task needs them.

**`bound`** — skip unnecessary interviews; keep any task card to three lines;
explore narrowly with source verification; bound noisy output; reuse evidence with
justified reruns; verify proportionately and complete the task. Phase boundaries
and compaction do not require stopping. Read once by default and reuse unchanged
evidence, with justified rereads for changes, missing context, or safe edits. Each
call should resolve an open question or unmet Definition of Done check; batch
independent work and stop when required checks pass. Keep this reasoning internal.
Discover repository tools once and reuse their command/scope map. Batch affected
checks after coherent edits, retain full logs, and report compact per-check results.
Filter file-aware checks to changed files; use affected package/project scopes for
compilers, builds, and tests, widening when required. Use scripts for mechanical
transformations. Use provider counters for token comparisons.

**`proto`** — HTML prototypes for pre-production research with an existing design system
and sample data. Mockup pages are output tokens (≈5× input) that then sit in context every
turn, so: interview (≤7) → spec approved by a human → reusable primitives + `INDEX.md`
written once by the strong model → page assembly delegated to a cheap model that gets only
the spec section and the index → human review with one yes/no question; on "no", ≤5
targeted questions, then spec update / primitive fix / re-assemble one section. Hard rules:
no markup before primitives exist, design-system classes only, sample data by reference,
shell written once, search-replace edits only, never read a page back.

## Measuring

`bound stats` reports source and printed **bytes per operation**, not task savings.
Reading one line of an 80,000-byte log still adds 80,000 source bytes; ten rereads
add 800,000. Printed bytes include the envelope and can exceed source bytes on a
small command. They exclude this stats output and host framing/transport effects.

Identified source snapshots deduplicate path/size/mtime identities across operations;
they are not content deduplication, unique underlying bytes or a task baseline.
Old ledger entries can lack identity and are reported as unattributed. Invalid
records and incomplete ledger reads are disclosed rather than treated as complete.

Use a separate `BOUND_DIR` for each task comparison, a fixed baseline and equal
readiness criteria. Count follow-up reads and all agents. UTF-8 bytes/4 is a labelled
heuristic, not chars/4, a tokenizer result or billed usage. Compare provider input,
output and cache counters, quality and applicable rates before claiming token/cost
savings. No provider telemetry is collected by this CLI.

## Non-goals

- Token-count enforcement (the 150k/180k stop). No host exposes per-turn context size to a
  hook; only Cursor's `preCompact` reports it, at compaction time. Keep that as a prompt rule.
- Lossy compression of arbitrary output.
- Claiming a universal 12 KB cap from a skill or PreToolUse hook. Native
  `functions.exec`/`wait`/`notify` need a host output adapter for shared capture
  and a whole-cell budget; manually using `capture` is a cooperative protocol.
- An MCP server (would add a static tool manifest to every turn).

## Development

```sh
make lint test build     # gofmt + vet, tests, bin/bound
make release             # cross-builds into dist/
```

Standard library only. See `AGENTS.md` for the rules agents follow in this repo.

## Behaviour changes

- Hook preserves argv; no longer drops `go test -v` or rewrites `git status --short`.
- Log-source limits are disclosed (`source_limited:`) and larger (5000); follow/watch commands are not wrapped.
- Spills default to the user state directory (0700), not world-readable `/tmp/bound`.
- Envelopes distinguish `view=partial` (requested filter/range) from `truncated=true` (budget cut).
- Profile verdicts require a significance gate and hedge cascade vs changing load.

## License

MIT
