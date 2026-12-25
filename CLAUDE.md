# typos — design brief & architecture

This is the design reference for typos. "Current architecture" describes
how the code is organized today. The sections after it record the constraints it
was built to and why; where they and the code differ, the code is current.

## Current architecture

Package layout:

```
main.go                     # entrypoint: wires everything below together
internal/
  hook/hook.go              # PreToolUse/PostToolUse JSON payload parsing
  hook/settings.go          # which hook events a Claude Code settings file wires to typos
  changes/changes.go        # which files a Bash call changed (markers + read-only git status)
  nanostaged/nanostaged.go  # .nano-staged.json discovery, parsing, glob matching
  runner/runner.go          # tokenization, PATH resolution, command execution
flake.nix                   # the Nix package and the dev shell
justfile                    # the development commands; `just ci` is what CI runs
```

**`main.go`'s `run(r io.Reader, stderr io.Writer, configPathOverride string) int`**
is the whole pipeline, in order, no-op'ing (return 0) at the first
inapplicable step:

1. `hook.Parse(r)` — decode the tool hook payload; bail on malformed JSON.
2. Non-tool events are handled up front, by `hook_event_name`:
   - `PreToolUse`: for `Bash`, `changes.Begin` drops a marker file keyed
     by `tool_use_id`; exit 0.
   - `SessionStart`: `changes.BeginOnce` drops a `session-<session_id>`
     marker, keeping an existing one (resume/compact), then
     `changes.RemoveStale` deletes every other marker older than
     `staleMarkerAge` (7 days), left by calls whose Post hook never fired;
     exit 0.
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
6. Every `*runner.CommandFailure` (`Run` returns one per failing pattern, in
   pattern order) gets written to stderr, and any of them maps to exit
   code 2 (`blockingFeedbackExitCode`) — Claude Code's PostToolUse
   "blocking feedback" convention, so Claude sees the real lint/format
   error and can self-correct.

**`main.go`'s `doctor(w io.Writer, dir string) int`** is the other entry
point, reached via `doctorFromCwd` when `flag.Arg(0)` is `doctor`. Hook payloads
arrive on stdin and never carry positional arguments, so it can't collide with
the hook path. `main` keeps nothing but process plumbing — resolving the cwd
lives in `doctorFromCwd` — so everything below it stays testable.
It prints the version, git (and whether that was a fixed location or `PATH`),
the marker directory, the work tree, the config, what each configured command
resolves to, and which hook events run typos, all as they apply when run from
`dir`. It exits 1 if git didn't resolve, the config didn't load or a command
didn't resolve, 0 otherwise. It exists because a hook must never fail over its
own setup, which leaves a missing git or an unparseable config unreportable
from inside the hook path — `doctor` moves the reporting somewhere it can be
read on demand.

- Commands go through `runner.Resolve`, which shares `lookPath` and the
  `node_modules/.bin` lookup with `Run`, so `doctor` can't disagree with the
  hook. It adds one check: `lookPath` passes a name containing a path separator
  through untested, because the spawn itself fails if it's missing.
- `hooks` reads `.claude/settings.json` and `settings.local.json` in `dir`
  itself, without walking up, plus `~/.claude/settings.json`. Not walking up is
  the point: Claude Code doesn't either, so a session started in a subfolder
  gets no project hooks. It never sets the exit code, because hooks can also
  come from places `doctor` doesn't read (plugins, managed settings).

`lookupGit` is a package var only so its failure path is testable: the fixed
candidates exist on every machine the tests run on.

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
  Tests run directly on an ubuntu runner can't catch it (`/usr/bin/git` is
  the first candidate), but `nix build` can: its sandbox has no `/usr/bin`,
  so the package's test run only finds git through `PATH`.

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
seen; a session open for more than 7 days without a clean sweep can lose its
marker when another session starts, which skips one sweep.

Markers live in `~/.cache/typos`, under the per-user cache dir
(`os.UserCacheDir`) and not the shared temp dir, where another local user could
pre-create a predictable `/tmp/typos` (Sonar go:S5445).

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
commands sequentially with bail-on-first-failure, returning every failing
group's failure rather than only the first; each command gets its own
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

**`versionString`** backs `typos --version` and `doctor`'s version line. A Nix
build has no git history to read, so `flake.nix` passes the commit in with
`-ldflags -X main.version=…`: `self.shortRev`, or `self.dirtyShortRev` for a
modified tree. Every other build leaves `version` empty and falls back to the
module version Go records.
`debug.ReadBuildInfo` alone is not enough, because it has no commit in a Nix
build.

**`flake.nix`**: `packages.default` is a `buildGoModule` that runs the test
suite in the sandbox. `vendorHash` has to change whenever `go.mod` or `go.sum`
does; a stale one can go unnoticed on a machine that has the old modules in its
store, but fails the `nix build` in CI, which prints the right hash.

## Why typos doesn't run nano-staged

Repos use [nano-staged](https://github.com/usmanyunusov/nano-staged) as a git
pre-commit hook (via `lefthook`). Never invoke it from a Claude Code hook: it
stashes unstaged changes, applies to the index, runs the commands, then restores.
Claude can fire several Write/Edit calls in parallel, and under concurrent
invocations that sequence can race and **hard-reset the whole repo, silently
discarding all unstaged changes**. typos runs the same `.nano-staged.json`
commands directly against the changed files and never writes to git, so there is
nothing to race.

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
  write, low fixed startup overhead is still worth having.
- **Distribution**: a Nix package, installed once per machine and used by every
  repo from `PATH`; `go install` is the way in without Nix. Repos don't declare
  typos as a dependency, they only keep their `.nano-staged.json`. There are no
  tags or releases: Nix pins a commit in `flake.lock`, and
  `go install ...@latest` takes the latest commit on `master`. Until 1.2.0 typos
  was an npm package in the `arche` monorepo, with a JS launcher and one package
  per platform; starting it through `bunx` cost about 37 ms per hook, against
  under 2 ms for the binary.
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
  word tokenize each command string, append the matched file paths as trailing
  args, `spawn` directly with no shell (avoids injection, matches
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
- **Hook payload handling**: parse the hook JSON from stdin using Go's built-in
  `encoding/json` (no external `jq` dependency). `Write`, `Edit` and `MultiEdit`
  take `tool_input.file_path`; `Bash` and `Stop` infer the changed files (see
  `internal/changes` above). A payload with no resolvable files, no matching
  glob pattern or no config file silently no-ops (exit 0), since the hook must
  degrade gracefully rather than error.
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

## Tests

Tests favor real execution over mocking: `internal/runner`'s tests write
actual executable shell script fixtures to a `t.TempDir()` and run them
through the real `Run`/`exec.Command` path (this is exactly how the two
gotchas above were caught — they wouldn't have surfaced against a mock).
After a change to `main.go`, also try the compiled binary by hand: the tests
call `run` and `doctor` directly and never go through `main`'s flag parsing.

To verify a change:

```sh
just ci   # gofmt, go vet, golangci-lint, go test -race, nix build
```

`nix build` only sees files git knows about, so `git add` a new file first.

## Trying and installing a change

`go run .` and `nix run .` run the working tree without installing it. The
installed binary comes from the NixOS config and only changes there: push the
commit, run `nix flake update typos` in the config, and rebuild. The rebuild
asks for the sudo password, so it is always done by hand.

Don't build into `~/.local/bin`: it comes before the Nix profile on `PATH`, so a
binary left there hides the installed one.

The hooks belong in `~/.claude/settings.json`, once for the whole machine, for
every event typos handles: `SessionStart`, `PreToolUse` (`Bash`), `PostToolUse`
(`Write|Edit|MultiEdit|Bash`), `PostToolUseFailure` (`Bash`), `Stop` and
`SessionEnd`. Claude Code reads a repo's own `.claude/settings.json` only from
the directory it was started in, so hooks wired there are missing from sessions
started in a subfolder.

## Conventions

- Single-line conventional-commit titles, no body apart from the attribution
  trailers Claude Code appends. The branch is `master`.
- A `//nolint` must name its linter and give a reason.
