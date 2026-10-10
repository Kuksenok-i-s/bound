# Codex output integration boundary

Verified against installed CLI 0.153.4 and the matching official source tag
`rust-v0.153.4` (desktop app 26.901.41600), 2026-10-10. Static protocol verification
and synthetic adapter tests do not establish live hook activation/trust.

After installation, review and trust the changed definition in **Settings → Hooks**
(desktop) or `/hooks` (CLI). The matcher is part of its configuration hash, so a
matcher migration needs renewed trust. A configuration file alone is insufficient.
Direct file edits are not proof that an already running session refreshed its
hook snapshot; verify with a small command after trusting. See the
[official trust workflow](https://learn.chatgpt.com/docs/hooks#review-and-trust-hooks).

## Supported today

- `bound exec` captures arbitrary explicit noninteractive argv; `bound capture`
  captures an arbitrary byte stream. Both keep complete raw artifacts and bounded
  previews. Execution status and capture integrity remain distinct.
- All bound data envelopes have a shared hard ceiling of 12,000 bytes, including
  metadata. The initial `exec` receipt counts against the same budget.
- The pre-hook handles canonical `Bash/{command}`, plus raw `exec_command`
  payloads using `cmd/workdir` and their supported namespace aliases. Raw
  `write_stdin` payloads retain session/input fields while limiting output tokens.
  This raw compatibility path is tested synthetically; the installed Codex uses
  the canonical path instead.
- Reinstalling the Codex hook migrates only bound's entry. Hook control JSON
  remains complete, independently of the data-output budget.

## Why hooks cannot enforce every result

1. [Shell hook input](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/handlers/unified_exec/exec_command.rs#L504)
   contains only `command`. It omits shell, login, workdir, tty and output limits.
   Only `updatedInput.command` is applied. Inferring a shell or wrapping every
   script in a subshell can change terminal, `errexit`, builtin and login behavior.
2. [`write_stdin`](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/handlers/unified_exec/write_stdin.rs#L124)
   does not run a fresh pre-hook; completion can run the original command's post-hook.
3. [Outer JS uses a Custom payload](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/code_mode/execute_handler.rs#L186),
   while [default hooks accept Function payloads](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/registry.rs#L95).
   [Outer wait explicitly disables hooks](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/code_mode/wait_handler.rs#L181).
4. [Post-hook feedback still returns the original value to JS](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/registry.rs#L220).
   Blocking instead rejects the Promise, changing execution semantics; it is not
   a transparent output filter. `updatedMCPToolOutput` is unsupported.
5. [Aggregate formatting applies token truncation](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/code_mode/mod.rs#L250),
   without retaining a spill at this boundary; framing follows the limit.
   [`notify()` injects separately](https://github.com/openai/codex/blob/rust-v0.153.4/codex-rs/core/src/tools/code_mode/delegate.rs#L384).

## Host work still required for universal enforcement

Capture raw results before native truncation and before any model-visible
emission. Share one byte counter and artifact across a JS cell's `text`, `notify`,
yield/wait and completion events, with per-tool status preserved. Allocate room
for framing, `truncated=true`, complete source references and exact follow-ups.
Keep typed values intact inside JS; bound the channel into model context instead.
Opaque JavaScript source must not be regex-rewritten, and reaching the display
budget must not cancel the underlying command or discard its remaining bytes.

Acceptance tests must use the actual host, covering raw Python, compound shell,
heredocs, giant JSON, streaming through multiple polls, multiple nested calls,
`notify`, and yield/resume. Bound's unit tests validate capture/adapter primitives;
they are not a substitute for these host integration tests.
