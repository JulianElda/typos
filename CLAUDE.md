# typos — design brief & architecture

This is the authoritative design reference for this package. Implementation
should follow it exactly unless the user says otherwise. Read "Current
architecture" first for how the code is actually organized today; the
"Goal"/"design decisions" sections below it are the original brief and
rationale (still accurate — they describe what got built).

## Current architecture

All core hook logic is implemented and tested (see "Implementation status"
at the bottom for exactly what's landed). Package layout:

```
packages/typos/
  main.go                    # entrypoint: wires everything below together
  internal/
    hook/hook.go              # PreToolUse/PostToolUse JSON payload parsing
    changes/changes.go        # which files a Bash call changed (markers + read-only git status)
    nanostaged/nanostaged.go  # .nano-staged.json discovery, parsing, glob matching
    runner/runner.go          # tokenization, PATH resolution, command execution
  bin/typos.js                # npm dispatcher: resolves + execs the platform binary
  .goreleaser.yaml            # cross-compiles + copies binaries into npm/*/
  npm/<platform>/             # per-platform optionalDependency packages
```

**`main.go`'s `run(r io.Reader, stderr io.Writer, configPathOverride string) int`**
is the whole pipeline, in order, no-op'ing (return 0) at the first
inapplicable step:

1. `hook.Parse(r)` — decode the tool hook payload; bail on malformed JSON.
2. Non-tool events are handled up front, by `hook_event_name`:
   - `PreToolUse`: for `Bash`, `changes.Begin` drops a marker file keyed
     by `tool_use_id`; exit 0.
   - `SessionStart`: `changes.BeginOnce` drops a `session-<session_id>`
     marker, keeping an existing one (resume/compact); exit 0.
   - `SessionEnd`: remove the session's markers; exit 0.
   - `Stop`: `sweep` — see below.
3. Work out the file list:
   - `Bash` (`PostToolUse`/`PostToolUseFailure`): `bashChangedFiles` —
     `changes.End` reads back and removes the marker (no marker → bail),
     then `changes.Since(cwd, start)` lists files git reports dirty whose
     mtime is at/after the marker's. More than `maxBashChangedFiles` (20)
     → bail.
   - otherwise `payload.FilePath()` — bail unless `tool_name` is
     `Write`/`Edit`/`MultiEdit`, `tool_input.file_path` is non-empty, and
     it's a regular file.
4. `lint` — group files by config: `-c`/`--config` if given, else
   `nanostaged.Find(filepath.Dir(file))` per file; files with no config
   are dropped. For each config, `nanostaged.Load` (skip on parse error)
   and `config.Match(repoRoot, files...)`, which returns one group per
   matching pattern with the subset of files it matched.
5. `runner.Run(ctx, groups, repoRoot, commandTimeout)` — actually run
   the matched commands, each with its group's `Files` appended as
   trailing args (one spawn per command, like nano-staged's
   `args.concat(files)`). `repoRoot` (the config file's directory) is used
   as both `cmd.Dir` and the base for `node_modules/.bin` PATH resolution.
6. Any `*runner.CommandFailure` gets written to stderr and maps to exit
   code 2 (`blockingFeedbackExitCode`) — Claude Code's PostToolUse
   "blocking feedback" convention, so Claude sees the real lint/format
   error and can self-correct.

**`main.go`'s `doctor(w io.Writer, dir string) int`** is the other entry
point, reached via `doctorFromCwd` when `flag.Arg(0)` is `doctor`. Hook payloads
arrive on stdin and never carry positional arguments, so it can't collide with
the hook path. `main` keeps nothing but process plumbing — resolving the cwd
lives in `doctorFromCwd` — so everything below it stays testable.
It prints one line each for git (and whether that was a fixed location or
`PATH`), the marker directory, the work tree and the config that apply when
run from `dir`, and exits 1 if git didn't resolve, 0 otherwise. It exists
because a hook must never fail over a missing tool, which leaves the
`Bash`/`Stop` no-op unreportable from inside the hook path — `doctor` moves
the reporting somewhere it can be read on demand. `lookupGit` is a package
var only so its failure path is testable: the fixed candidates exist on every
machine the tests run on.

**`internal/hook`**: `Payload.FilePath()` is the single gate for "is this
payload actionable at all" (supported tool + non-empty path) — everything
else in `main.go` assumes that's already been checked.

**`internal/changes`**: Bash and Stop payloads have no `file_path`, so
changed files are inferred. Two details matter here:

- The start time is the **marker file's own mtime**, not a `time.Now()`
  stored in it. Linux stamps mtimes from a coarse clock that can lag
  `time.Now()` by a tick, so a file written right after `Begin` could
  otherwise look older than the call and be missed.
- git is strictly read: `git --no-optional-locks status --porcelain=v1 -z
  --untracked-files=all --no-renames --ignore-submodules=all` from the work
  tree root (found by walking up for `.git`, no extra git spawn). Without
  `--no-optional-locks`, `status` may take `index.lock` to refresh stat
  info and collide with Claude's own concurrent git commands — the same
  class of git race this package exists to avoid.
- git is looked up by `findGit` in two steps, and never via `exec.LookPath` —
  the path handed to `exec.CommandContext` is always one resolved here (Sonar
  go:S4036).
  1. `gitCandidates`, the fixed, root-owned locations (`/usr/bin/git`,
     `/bin/git`, `/usr/local/bin/git`, Homebrew, Git for Windows). They come
     first precisely because nothing can shadow them, so CI and macOS never
     reach step 2 and their behavior is unchanged.
  2. Failing that, `PATH`, entry by entry. An entry is refused outright if it
     is empty or relative (both mean the cwd), has a `node_modules` segment
     (where bare lint commands resolve through, so a repo's own dependencies
     could drop a git there), or sits at or under the work tree being
     inspected — which is writable by whatever Claude just ran, by
     definition. The same three rules are re-applied to the binary's
     `EvalSymlinks`-resolved path, so a link in an otherwise trusted
     directory can't point back into the repo. Containment compares resolved
     paths on **both** sides: a temp dir is itself a symlink on macOS
     (`/tmp` → `/private/tmp`), and an unresolved work tree would make
     everything under it read as outside.

  Step 2 exists because git is not at a fixed location on every system. On
  NixOS it lives under `/run/current-system/sw/bin`, a per-generation profile
  symlink no candidate names, and until the fallback landed the `Bash` and
  `Stop` paths were permanently inert there — silently, by the design below.
  CI could not catch it (ubuntu runners have `/usr/bin/git`, the first
  candidate); locally it showed up as four failing tests, `TestSince` plus
  the three `TestRun_*` cases that go through `changes.Since`.

- git found in no trusted place at all → `Since` errors → the Bash/Stop path
  no-ops. Both callers swallow the error deliberately: `bashChangedFiles`
  returns no files and `sweep` returns 0, so a missing git never fails a hook.
  `PostToolUse` on `Write`/`Edit`/`MultiEdit` never asks git: it takes
  `tool_input.file_path`. Because that silence is by design, the one place it
  gets reported is `typos doctor` — see `main.go` above.

**`sweep`** (the `Stop` hook): lints files git reports dirty with mtime
at/after the `session-<id>` marker — no file cap, it's the safety net.
Before asking git it `Begin`s a `sweep-<id>` marker; after a sweep with no
failures that's `Rename`d over the session marker (rename keeps the
kernel-stamped mtime, see above), so the next sweep only covers newer
changes. A failing sweep drops it instead, so failing files are rechecked
at the next Stop. Failure → exit 2 (Claude keeps going), except when
`stop_hook_active` is set → exit 0, so an unfixable file can't loop the
session. No session marker (SessionStart not wired up, or typos added
mid-session) → create one and no-op. The sweep can't tell Claude's edits
from yours, so files you edit mid-session get linted too.

Known, accepted gaps: overlapping parallel tool calls can attribute each
other's edits (worst case a file is linted twice); `mv` preserves mtime so
moved files aren't picked up; edits outside the `cwd`'s work tree aren't
seen; markers for calls whose Post hook never fires are left behind in
`~/.cache/typos` (empty files) — the per-user cache dir (`os.UserCacheDir`), not the shared temp dir, where another local user could pre-create a predictable `/tmp/typos` (Sonar go:S5445).

**`internal/nanostaged`**: `Config` is `map[string][]string` (pattern →
commands, both `"cmd"` and `["cmd1","cmd2"]` config shapes normalized to the
latter). `Find`/`Discover` walk up the directory tree exactly like
`internal/runner.FindNodeModulesBin` does (same pattern, different target
file — not shared code, kept separate per package since they're
conceptually unrelated lookups). `Config.Match(configDir, paths...)` returns `[]MatchedGroup` (each with the
subset of `paths` it matched), sorted by pattern string for determinism — actual execution order across
groups doesn't matter since they run concurrently.

**`internal/runner`**: `Tokenize` wraps `go-shellwords`; `Run` executes
matched groups concurrently (one goroutine each) and, within a group,
commands sequentially with bail-on-first-failure; each command gets its own
`context.WithTimeout`. Two non-obvious bugs were caught here during
development and are worth knowing about before touching this file:

- `exec.Command` resolves a bare (no path separator) `argv[0]` using the
  **current process's** `PATH`, not `cmd.Env` — setting `cmd.Env` alone
  does _not_ make bare commands resolve against the PATH-prepended
  environment. The unexported `lookPath(name, env)` works around this by
  resolving manually against `env`'s `PATH` before constructing the
  `exec.Cmd`. Skipping this silently breaks the entire "bare `oxlint`/
  `oxfmt` resolves via `node_modules/.bin`" design goal.
- If a spawned command's child process (e.g. a backgrounded/forked
  grandchild) inherits and keeps the stdout/stderr pipe open after the
  command itself is killed by the context timeout, `cmd.Wait()` blocks
  until that grandchild exits on its own — potentially forever. `cmd.WaitDelay`
  (set to the same per-command `timeout`) bounds this by forcibly closing
  the pipes after that grace period.

**`bin/typos.js`**: maps `` `${process.platform}-${process.arch}` `` to the
matching `@julianelda/typos-<platform>` package (`PLATFORM_PACKAGES`),
resolves its binary via `require.resolve(pkg + "/package.json")`, and
`spawnSync`s it with `stdio: "inherit"` (so the hook's stdin payload and
stderr feedback both pass through unchanged) and propagates its exit code.

**`.goreleaser.yaml`**: one `builds` entry per platform (not a GOOS/GOARCH
matrix) because npm's os/cpu naming (`x64`, `win32`) doesn't map cleanly
from Go's (`amd64`, `windows`) — each build's `hooks.post` does a literal
`cp {{ .Path }} npm/<platform>/typos[.exe]`. `package.json` has three build
scripts: `build` (single-target goreleaser snapshot, fast — used by the
generic CI `bun run build` step), `build:all` (all 5 targets — used only
by the release publish job), and `build:local` (plain
`go build -o ~/.local/bin/typos .` — the binary actually used day to day).

**Publishing** (`.github/workflows/release-please.yml`): `typos` and its 5
platform packages are version-linked in `release-please-config.json`
(always released together) and always land together in
`paths_released` — but GitHub Actions matrix jobs each get an _isolated_
checkout, so a generic per-path matrix can't "build once in one job, publish
the artifact from another." A `paths` job splits `paths_released` into
typos-related vs. everything else (via `jq`); a dedicated `publish-typos`
job does one checkout, runs `bun run build:all`, then publishes all 5
platform packages _before_ the main package (whose `optionalDependencies`
reference them by exact version).

## Goal

Build a reusable, installable-via-npm package that replaces the hand-rolled
`~/.claude/hooks/lint-edited-file.sh` Claude Code hook script. It should do the
same job — lint/format the single file Claude just wrote/edited — but be a
proper versioned package instead of a bespoke bash script living in dotfiles,
so it can be installed the same way across every repo.

## The problem that started this

All repos use [nano-staged](https://github.com/usmanyunusov/nano-staged) as a
git pre-commit hook (via `lefthook`) to lint/format staged files. Inspired by
[this evilmartians article](https://evilmartians.com/chronicles/stop-writing-rules-in-agents-md-use-agent-hooks-and-nano-staged-instead),
the same idea was extended to Claude Code itself: run the linter/formatter
automatically after Claude edits a file, instead of writing style rules into
AGENTS.md/CLAUDE.md and hoping the model follows them.

The naive approach — literally invoking `nano-staged` from a Claude Code
PostToolUse hook — has a critical, previously-hit bug: nano-staged operates by
git-stashing unstaged changes, applying to the index, running commands, then
restoring. Under concurrent invocations (Claude can fire multiple parallel
Write/Edit tool calls), this stash/apply/restore sequence can race and
**hard-reset the whole repo, silently discarding all unstaged changes**. This
already happened once and is the reason a replacement was built rather than
wiring nano-staged directly into the hook.

The current stopgap, `lint-edited-file.sh`, mimics nano-staged's job but
sidesteps the bug entirely by **never touching git** — it takes the single
file path Claude just edited (from the hook's JSON payload) and runs the
formatter/linter directly against that one file. No staging, no stash, no
index manipulation, so there's nothing to race.

## Current implementation (what's being replaced)

`~/.claude/settings.json` hook wiring:

```json
"hooks": {
  "PostToolUse": [
    {
      "matcher": "Write|Edit|MultiEdit|Bash",
      "hooks": [
        {
          "type": "command",
          "command": "~/.claude/hooks/lint-edited-file.sh"
        }
      ]
    }
  ]
}
```

`~/.claude/hooks/lint-edited-file.sh` (full contents):

```bash
#!/usr/bin/env bash
set -uo pipefail

OXLINT_CONFIG=~/nano-staged-hook/oxlintrc.json
OXFMT_CONFIG=~/nano-staged-hook/oxfmtrc.json

payload="$(cat)"
file_path="$(jq -r '.tool_input.file_path // empty' <<<"$payload")"

# Bash tool calls have no single file_path — nothing safe to scope to here.
# Full-repo consistency still gets checked by the Stop hook.
[[ -z "$file_path" || ! -f "$file_path" ]] && exit 0

case "$file_path" in
  *.ts|*.tsx|*.js|*.jsx)
    bunx oxfmt --write -c "$OXFMT_CONFIG" "$file_path" && bunx oxlint --fix -c "$OXLINT_CONFIG" "$file_path" ;;
  *.css|*.html|*.json|*.yaml|*.yml|*.md)
    bunx oxfmt --write -c "$OXFMT_CONFIG" "$file_path" ;;
  *)
    exit 0 ;;
esac
```

Known limitations of this script (motivating the rewrite):

- Extension-to-command dispatch is hardcoded in a bash `case`, not driven by
  repo-specific config — every repo gets the exact same two rules regardless
  of its own `.nano-staged.json`.
- Config file paths (`OXLINT_CONFIG`/`OXFMT_CONFIG`) are hardcoded absolute
  paths specific to this machine/user.
- Depends on external `jq` being installed.

## Existing nano-staged setup (config format to preserve exactly)

Repos keep `nano-staged` installed as a devDependency for git pre-commit
hooks — **that stays as-is**; this new tool is an additional consumer of the
same config file, not a replacement for nano-staged itself.

`lefthook.yml` (project-a), showing how nano-staged is invoked for the git hook path:

```yaml
no_tty: true

pre-commit:
  jobs:
    - name: nano-staged
      run: ./node_modules/.bin/nano-staged --quiet

commit-msg:
  jobs:
    - name: commitlint
      run: ./node_modules/.bin/commitlint --edit {1}
```

`project-a/.nano-staged.json`:

```json
{
  "**/*.{js,jsx,ts,tsx}": ["oxlint --fix", "oxfmt"],
  "**/*.{css,html,json,yaml,yml,md}": "oxfmt",
  "**/*.svelte": ["bunx eslint --fix", "oxfmt"]
}
```

`project-b/.nano-staged.json`:

```json
{
  "**/*.{js,jsx,ts,tsx}": ["oxlint --fix", "oxfmt"],
  "**/*.{css,html,json,yaml,yml,md}": "oxfmt",
  "**/*.{svelte}": ["oxlint --fix", "oxfmt"]
}
```

Note bare commands like `oxlint --fix` and `oxfmt` (no `bunx`/`npx` prefix) —
these resolve today only because nano-staged prepends the nearest
`node_modules/.bin` to `PATH` before spawning. The new tool must replicate
that or these existing configs will break.

### How real nano-staged executes commands (verified from its source, `nano-staged@1.0.2`, in `lib/cmd-runner.js` + `lib/executor.js`)

- Each command string is shell-word tokenized (e.g. `"oxlint --fix"` →
  `["oxlint", "--fix"]`).
- Matched file paths are **appended as trailing args** to the tokenized
  command — `args.concat(files)` — and spawned directly via
  `child_process.spawn`, **never through a shell**. No `{}`/`$FILE`
  placeholder templating exists; config authors rely on "my file(s) land at
  the end of argv."
- Multiple commands under one glob pattern run **sequentially** in array
  order; if one fails, the rest of that pattern's chain is skipped (bail
  within the chain).
- Different top-level glob-pattern groups run **concurrently** relative to
  each other.
- PATH resolution prepends the nearest `node_modules/.bin` (walking up from
  cwd looking for `package.json`/`node_modules`) before spawning, so locally
  installed bins resolve by bare name.
- Glob matching is **not** a standard library — it's a hand-rolled
  character-by-character glob→regex converter (`lib/glob-to-regex.js`)
  supporting `{a,b,c}` brace groups as true regex alternation, `**` globstar
  only when flanked by `/` or string start/end (otherwise degrades to plain
  wildcard), and extglob-style `@()`/`!()`/`+()`/`?()`. This is a source of
  risk for exact compatibility if a generic Go glob library is swapped in —
  see open items below.

## Design decisions already made (v1 scope)

- **Language**: Go, compiled to a native binary. Rationale: the actual
  bottleneck is the linter/formatter subprocess (`oxlint`/`oxfmt`, themselves
  Rust binaries) — the orchestrator's runtime overhead barely matters for
  total wall-clock, but since this hook blocks Claude Code after _every_ file
  write, low fixed startup overhead is still worth having, and Go makes
  cross-compilation for the platform-binary distribution trivial.
- **Distribution**: public npm package, using the same pattern as
  `esbuild`/`oxlint`/`biome` — a thin JS/shell dispatcher published as the
  main package's `bin`, with the actual compiled binaries shipped as
  per-platform `optionalDependencies` (targets: linux-x64, linux-arm64,
  darwin-x64, darwin-arm64, windows-x64; windows-arm64 optional/low
  priority). Must work both as an installed devDependency **and** via ad-hoc
  `bunx <package>` invocation. `GoReleaser` is the intended toolchain for
  cross-compiling + wiring up the platform-package publishing.
- **Config format**: read `.nano-staged.json` verbatim, no new config shape.
  Since it's parsed from JSON (not a `.js`/`.ts` nano-staged config), the
  value per glob key can only be a string or array of strings — nano-staged's
  JS-function config variant is impossible to express in JSON, so the Go tool
  never needs to support it.
- **Config resolution**: auto-discover the nearest `.nano-staged.json` by
  walking up from the edited file's directory toward the repo root. A
  `-c`/`--config` flag is an optional explicit override, not required — the
  global Claude Code hook (one static command across every repo) must work
  without needing a per-repo hardcoded path.
- **Command execution semantics**: replicate nano-staged's exactly — shell-
  word tokenize each command string, append the single edited file path as
  the trailing arg, `spawn` directly with no shell (avoids injection, matches
  existing configs' assumptions). Multiple commands under one matched pattern
  run sequentially with bail-on-first-failure in that chain. If the file
  matches more than one pattern key, those groups run concurrently.
- **PATH resolution**: replicate nano-staged's prepending of the nearest
  `node_modules/.bin` to PATH before spawning, so today's bare `oxlint`/
  `oxfmt` commands keep working unmodified.
- **Exit codes**: propagate the underlying command's real exit code
  faithfully — no special-casing linter-vs-formatter behavior. Nonzero exit
  maps to Claude Code's exit-2 "blocking feedback" convention (stderr gets
  fed back into Claude's context) so Claude actually sees its own lint
  failures and can self-correct, rather than failing silently.
- **Hook payload handling**: parse the full PostToolUse JSON from stdin using
  Go's built-in `encoding/json` (no external `jq` dependency). Extract
  `tool_input.file_path`. Supported tool matchers: `Write`, `Edit`,
  `MultiEdit`. `Bash` calls and any payload without a resolvable file path
  silently no-op (exit 0), matching the current script's behavior — this
  also covers the "no matching glob pattern" and "no config file found"
  cases, since the hook fires globally across every repo and must degrade
  gracefully rather than error.
- **Timeouts**: per-command timeout (each command in a sequential chain gets
  its own timeout window, not one shared budget for the whole chain).
- **cwd for spawned commands**: same as nano-staged's `rootPath` behavior —
  spawn from the repo root (same directory the config file resolves from).

## Explicitly out of scope / deferred for v1

- **Exact glob-matching fidelity**: v1 uses a standard off-the-shelf Go glob
  library rather than porting nano-staged's hand-rolled `glob-to-regex.js`
  line-for-line. Revisit only if real mismatches surface against the actual
  configs in use (the brace-group / globstar-adjacency edge cases noted
  above are the likely divergence points).
- **Windows `.cmd`/`.bat` shim spawn handling**: nano-staged has special-case
  logic for Windows command-file execution (`executor.js`) that a plain Go
  `os/exec` call won't replicate automatically. Deferred — daily driver is
  Linux/WSL2.
- **Same-file concurrent-write locking**: if two near-simultaneous Claude
  edits hit the _identical_ file, two hook invocations could run
  linters/formatters on that file concurrently and race at the filesystem
  level (a different, smaller-blast-radius race than the git-index bug this
  tool exists to prevent). Explicitly decided this is **not** something the
  tool needs to handle in v1.

## Implementation status

All "Design decisions already made" above are implemented and tested — this
was built incrementally, one commit per concern, each left green
(`go build`/`go vet`/`gofmt`/`go test -race`) before moving to the next:

1. Hook payload parsing + gating on supported tools (`internal/hook`).
2. `.nano-staged.json` discovery + parsing (`internal/nanostaged`).
3. Glob matching against the discovered config (`internal/nanostaged`).
4. Command tokenization + `node_modules/.bin` PATH resolution
   (`internal/runner`).
5. The concurrent-groups/sequential-commands execution engine
   (`internal/runner`) — this is where the two gotchas documented under
   "Current architecture" (`lookPath`, `cmd.WaitDelay`) were found and
   fixed, caught by tests that actually spawn real subprocesses rather
   than mocking `os/exec`.
6. End-to-end wiring in `main.go`, mapping failures to exit code 2.
7. The real `bin/typos.js` dispatcher (was a stub before this).
8. `.goreleaser.yaml` → npm platform package wiring, plus restructuring
   `release-please.yml`'s publish job (see "Publishing" above).
9. The `-c`/`--config` override flag.
10. `Bash` support (`internal/changes`): a `PreToolUse` marker plus
    read-only `git status` after the call, files batched per pattern,
    capped at 20 changed files. Added because in auto mode Claude often
    edits via `sed -i`/heredocs, which the Write/Edit-only hook never saw.
    Supersedes the "`Bash` calls silently no-op" v1 decision below (still
    true outside a git work tree or without the PreToolUse hook wired up).
11. `Stop` sweep (`sweep` in `main.go`): lints everything changed during
    the session as a safety net for edits the per-tool hooks missed,
    using `SessionStart`/`SessionEnd` to manage a per-session marker.
12. A guarded `PATH` fallback in `findGit`, so the `Bash`/`Stop` paths
    work where git isn't at a fixed location (NixOS), plus the `doctor`
    subcommand to report what resolved — the hook path can't, since it
    no-ops on purpose.

Tests favor real execution over mocking: `internal/runner`'s tests write
actual executable shell script fixtures to a `t.TempDir()` and run them
through the real `Run`/`exec.Command` path (this is exactly how the two
gotchas above were caught — they wouldn't have surfaced against a mock).
Critical paths (the dispatcher, the `-c` flag) were also manually smoke-
tested against the real compiled binary, not just via Go's test runner —
worth doing again after any change to `main.go` or `bin/typos.js`.

To verify the whole package after a change:

```sh
cd packages/typos
go build ./... && go vet ./... && gofmt -l . && go test ./... -race
golangci-lint run   # .golangci.yml; also run by the root `bun run lint` fan-out
bun run lint     # from the repo root — oxlint is no longer run per-package
bun run --filter='@julianelda/typos' format -- --check
bun run --filter='@julianelda/typos' build:all   # full 5-platform cross-compile
```

**Not yet done** (deliberately, not an oversight):

- Everything under "Explicitly out of scope / deferred for v1" above.

**Local use** (dev setup is Linux-only, so no npm install or goreleaser in
the loop): `build:local` puts the binary at `~/.local/bin/typos`, and each repo that
wants it wires it in its own `.claude/settings.json` (not globally) for every
hook event this tool handles — `SessionStart`, `PreToolUse` (`Bash`),
`PostToolUse` (`Write|Edit|MultiEdit|Bash`), `PostToolUseFailure` (`Bash`),
`Stop`, `SessionEnd` — see this repo's `.claude/settings.json`. Rerun `build:local` after changing the Go code; the npm/goreleaser
distribution is kept but not what's used locally.

## Repo conventions (see repo-root `AGENTS.md` for the full list)

- This monorepo uses `bun` workspaces (`packages/*`) with `release-please`
  for versioning/publishing — no turborepo/nx, no changesets.
- JS/TS packages extend the shared `@julianelda/lexis` oxlint/oxfmt presets;
  this package's `oxlint.config.ts`/`oxfmt.config.ts` do the same for its
  JS bits (the Go source itself isn't covered by these).
- Root `build`/`check`/`test` scripts fan out via
  `bun run --filter='*' <script>`; packages without a matching script are
  silently skipped. `packages/typos`'s `test` script is `go test ./...`.
- Root `lint`/`format` deliberately do **not** fan out for oxlint/oxfmt: both
  run once from the repo root, since oxlint's `options.typeAware` is only
  legal in a root config and both tools pick up each package's nested config
  anyway. Root `lint` still fans out afterwards for `packages/domos`'s
  `eslint .`, the one linter oxlint doesn't cover.
