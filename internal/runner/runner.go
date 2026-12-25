// Package runner tokenizes and executes .nano-staged.json command chains
// against matched files, replicating nano-staged's own execution
// semantics — see CLAUDE.md for the full design.
package runner

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattn/go-shellwords"

	"github.com/JulianElda/typos/internal/nanostaged"
)

// Tokenize shell-word tokenizes a command string, e.g. `"oxlint --fix"` ->
// `["oxlint", "--fix"]`, matching how nano-staged splits config command
// strings before spawning them.
func Tokenize(command string) ([]string, error) {
	return shellwords.Parse(command)
}

// FindNodeModulesBin walks up from dir looking for the nearest
// node_modules/.bin directory, stopping at the filesystem root.
func FindNodeModulesBin(dir string) (path string, ok bool) {
	dir = filepath.Clean(dir)
	for {
		candidate := filepath.Join(dir, "node_modules", ".bin")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, true
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// PrependPath returns a copy of env (in os.Environ's "KEY=value" form)
// with binDir prepended to its PATH entry, matching nano-staged's own
// PATH resolution so today's bare `oxlint`/`oxfmt` commands keep
// resolving. If binDir is empty, env is returned unchanged. The PATH key
// is matched case-insensitively so this also covers Windows' "Path".
func PrependPath(env []string, binDir string) []string {
	if binDir == "" {
		return env
	}

	updated := make([]string, len(env))
	copy(updated, env)

	for i, kv := range updated {
		key, value, found := strings.Cut(kv, "=")
		if found && strings.EqualFold(key, "PATH") {
			updated[i] = key + "=" + binDir + string(os.PathListSeparator) + value
			return updated
		}
	}

	return append(updated, "PATH="+binDir)
}

// CommandFailure describes the first command that failed while running a
// matched group's chain.
type CommandFailure struct {
	Pattern  string // the glob pattern this command's group matched
	Command  string // the original (untokenized) command string
	ExitCode int    // the command's real exit code; -1 if it never ran/completed normally
	Output   string // combined stdout+stderr — many linters (e.g. oxlint) report diagnostics on stdout, not stderr
	Err      error  // non-nil only when ExitCode is -1 (tokenize error, command not found, timeout, ...)
}

// Run executes each matched group's commands against that group's Files,
// appended as each command's trailing arguments. Groups run concurrently; commands
// within a single group run sequentially and stop at that group's first
// failure. repoRoot is used both as the working directory for every
// spawned command and as the starting point for locating the nearest
// node_modules/.bin to prepend to PATH. Each command gets its own timeout.
//
// Run returns one CommandFailure per group whose chain failed, in
// matched-group order (which is deterministic — sorted by pattern — even
// though the groups themselves run concurrently). It is empty if every
// group's chain succeeded.
func Run(ctx context.Context, groups []nanostaged.MatchedGroup, repoRoot string, timeout time.Duration) []*CommandFailure {
	env := commandEnv(repoRoot)

	failures := make([]*CommandFailure, len(groups))
	var wg sync.WaitGroup
	for i, group := range groups {
		wg.Add(1)
		go func(i int, group nanostaged.MatchedGroup) {
			defer wg.Done()
			failures[i] = runGroup(ctx, group, repoRoot, env, timeout)
		}(i, group)
	}
	wg.Wait()

	return slices.DeleteFunc(failures, func(f *CommandFailure) bool { return f == nil })
}

// commandEnv is the environment commands run in: the current one, with the
// nearest node_modules/.bin to repoRoot prepended to PATH.
func commandEnv(repoRoot string) []string {
	binDir, _ := FindNodeModulesBin(repoRoot)
	return PrependPath(os.Environ(), binDir)
}

// Resolve returns the executable Run would spawn for command, without
// running it. Unlike lookPath it also checks a name that contains a path
// separator, relative to repoRoot as Run's spawn would be. An empty command,
// which Run skips, resolves to "".
func Resolve(command, repoRoot string) (string, error) {
	args, err := Tokenize(command)
	if err != nil || len(args) == 0 {
		return "", err
	}

	resolved, err := lookPath(args[0], commandEnv(repoRoot))
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(repoRoot, resolved)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !isExecutable(info) {
		return "", &fs.PathError{Op: "exec", Path: resolved, Err: fs.ErrPermission}
	}
	return resolved, nil
}

// runGroup runs one matched group's commands sequentially, stopping at
// the first failure.
func runGroup(ctx context.Context, group nanostaged.MatchedGroup, repoRoot string, env []string, timeout time.Duration) *CommandFailure {
	for _, command := range group.Commands {
		if failure := runCommand(ctx, group.Pattern, command, group.Files, repoRoot, env, timeout); failure != nil {
			return failure
		}
	}
	return nil
}

func runCommand(ctx context.Context, pattern, command string, files []string, repoRoot string, env []string, timeout time.Duration) *CommandFailure {
	args, err := Tokenize(command)
	if err != nil {
		return &CommandFailure{Pattern: pattern, Command: command, ExitCode: -1, Err: err}
	}
	if len(args) == 0 {
		return nil
	}

	// exec.Command resolves a bare (no path separator) argv[0] via the
	// *current process's* PATH, not cmd.Env — so bare command names must
	// be resolved against our PATH-prepended env ourselves.
	resolved, err := lookPath(args[0], env)
	if err != nil {
		return &CommandFailure{Pattern: pattern, Command: command, ExitCode: -1, Err: err}
	}
	args = append(args, files...)

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, resolved, args[1:]...) //nolint:gosec // G204: running the config's commands is the point
	cmd.Dir = repoRoot
	cmd.Env = env
	// If the context deadline kills this process while it has children
	// still holding its stdout/stderr pipes open (e.g. a backgrounded
	// grandchild), Wait would otherwise block until they exit on their
	// own; WaitDelay bounds that by forcibly closing the pipes instead.
	cmd.WaitDelay = timeout
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.Exited() {
			return &CommandFailure{Pattern: pattern, Command: command, ExitCode: exitErr.ExitCode(), Output: output.String()}
		}
		return &CommandFailure{Pattern: pattern, Command: command, ExitCode: -1, Output: output.String(), Err: err}
	}
	return nil
}

// lookPath resolves name to an executable path using env's PATH entry
// instead of the current process's, mirroring exec.LookPath. Names that
// already contain a path separator are returned unchanged, matching
// exec.LookPath's own behavior on such inputs.
func lookPath(name string, env []string) (string, error) {
	if strings.ContainsRune(name, os.PathSeparator) {
		return name, nil
	}

	var path string
	for _, kv := range env {
		key, value, found := strings.Cut(kv, "=")
		if found && strings.EqualFold(key, "PATH") {
			path = value
			break
		}
	}

	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && isExecutable(info) {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func isExecutable(info fs.FileInfo) bool {
	return !info.IsDir() && info.Mode()&0o111 != 0
}
