# typos

> In all things shewing thyself a pattern of good works.

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

Lint/format a single edited file — safe for Claude Code hooks, no git involved.

Reads a repo's `.typos.toml` and runs the matching lint/format commands
against a single file path, the way
[nano-staged](https://github.com/usmanyunusov/nano-staged) would but without
any git staging — safe to call concurrently from a Claude Code `PostToolUse`
hook.

## Install

With Nix, as a flake input of a NixOS or Home Manager config:

```nix
inputs.typos = {
  url = "github:JulianElda/typos";
  inputs.nixpkgs.follows = "nixpkgs";
};

# in home.packages or environment.systemPackages:
inputs.typos.packages.${pkgs.stdenv.hostPlatform.system}.default
```

`nix flake update typos` and a rebuild move it to the latest commit. To try
it without installing:

```sh
nix run github:JulianElda/typos -- doctor
```

Without Nix, with Go:

```sh
go install github.com/JulianElda/typos@latest
```

`typos --version` prints the commit it was built from. The commands in
`.typos.toml` are not included: `oxlint`, `oxfmt` and the like still
come from each repo's `node_modules`.

nixpkgs has an unrelated `typos`, a spell checker whose binary has the same
name, so don't install both. It also reads `.typos.toml`.

## Usage

Wired up as Claude Code hooks, once for every repo in
`~/.claude/settings.json`. A repo without a `.typos.toml` is unaffected.

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{ "type": "command", "command": "typos" }]
      }
    ],
    "PostToolUse": [
      {
        "matcher": "Write|Edit|MultiEdit|Bash",
        "hooks": [{ "type": "command", "command": "typos" }]
      }
    ],
    "PostToolUseFailure": [
      {
        "matcher": "Bash",
        "hooks": [{ "type": "command", "command": "typos" }]
      }
    ],
    "SessionStart": [{ "hooks": [{ "type": "command", "command": "typos" }] }],
    "Stop": [{ "hooks": [{ "type": "command", "command": "typos" }] }],
    "SessionEnd": [{ "hooks": [{ "type": "command", "command": "typos" }] }]
  }
}
```

Claude Code pipes the tool call's JSON payload to the command's stdin.
For `Write`/`Edit`/`MultiEdit`, `typos` reads `tool_input.file_path`,
finds the nearest `.typos.toml` by walking up from that file's
directory, and runs whichever configured commands match it.

`Bash` calls (`sed -i`, `cat > file`, ...) name no file, so `typos` works
it out: the `PreToolUse` hook records when the call started, and the
`PostToolUse` hook asks git (read-only, `git --no-optional-locks status`)
which files are dirty and were modified since, then lints those — each
pattern's matching files batched into one command spawn. Files already
dirty before the call are left alone, and a call that changed more than
20 files is skipped. `PostToolUseFailure` covers commands that edited
files and then exited nonzero. Outside a git work tree, `Bash` calls are
a no-op.

When Claude is about to end its turn, the `Stop` hook sweeps every file
changed during the session (since the `SessionStart` hook ran) — a safety
net for anything the per-edit hooks missed, like a `Bash` call over the
20-file cap. Failures exit 2, which keeps Claude working with the errors
in front of it; if it's already continuing because of a Stop hook, `typos`
lets it stop rather than loop. After a clean sweep, the next one only
looks at files changed since. `SessionEnd` cleans up the session's marker.

No matching glob pattern or no config found at all is a silent no-op
(exit 0).

An example `.typos.toml`:

```toml
[commands]
"**/*.{js,jsx,ts,tsx}" = [
  "oxlint --fix --no-error-on-unmatched-pattern",
  "oxfmt --no-error-on-unmatched-pattern",
]
"**/*.{css,html,json,yaml,yml,md}" = "oxfmt --no-error-on-unmatched-pattern"
```

Each key is a glob, relative to the folder the file is in, and its value is one
command or a list of them, run in order until one fails. Any key outside
`[commands]` is an error, which `typos doctor` reports.

`oxlint` and `oxfmt` exit nonzero when every file they are given is ignored
by their own config, which is common here because `typos` often passes a
single file. Without the flag, editing an ignored file blocks Claude on an
error that isn't one.

Called directly, e.g. to try a config against one file:

```sh
echo '{"tool_name":"Write","tool_input":{"file_path":"src/index.ts"}}' \
  | typos
```

`-c`/`--config` overrides auto-discovery with an explicit config path:

```sh
echo '{"tool_name":"Write","tool_input":{"file_path":"src/index.ts"}}' \
  | typos --config ./.typos.toml
```

`typos doctor` reports what `typos` resolves from the current directory, and
is the only way to see it — the hooks no-op silently rather than fail when
something is missing:

```sh
$ typos doctor
version:  263d957
git:      /run/current-system/sw/bin/git (PATH)
markers:  /home/you/.cache/typos
worktree: /home/you/work/my-repo
config:   /home/you/work/my-repo/.typos.toml
commands: "oxfmt": /home/you/work/my-repo/node_modules/.bin/oxfmt
          "oxlint --fix": /home/you/work/my-repo/node_modules/.bin/oxlint
hooks:    /home/you/work/my-repo/.claude/settings.json: no such file
          /home/you/work/my-repo/.claude/settings.local.json: no such file
          /home/you/.claude/settings.json: SessionStart, PreToolUse, PostToolUse, PostToolUseFailure, Stop, SessionEnd
```

It exits 1 if git isn't found, the config doesn't parse or one of its
commands doesn't resolve. Every other line is informational.

`hooks` lists the events that run `typos` in each settings file Claude Code
reads when started in the current directory. Project settings in a parent
directory don't count, because Claude Code doesn't load them. Hooks from
plugins or managed settings aren't shown, and neither is whether a running
session has loaded the files.

git is looked for in fixed system locations first, then on `PATH`, skipping
any entry that's relative, has a `node_modules` segment or sits inside the
work tree being inspected — so a directory the repo itself controls can't
supply it. Without git, `Bash` and `Stop` do nothing (`Write`/`Edit`/
`MultiEdit` are unaffected).

A failing command's exit code and stderr are surfaced as Claude Code's
"blocking feedback" (exit code 2), so Claude sees the actual lint/format
error and can self-correct.

See `CLAUDE.md` for the full design and current implementation status.
