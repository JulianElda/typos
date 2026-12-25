package runner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JulianElda/typos/internal/nanostaged"
)

func TestTokenize(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    []string
	}{
		{name: "bare command", command: "oxfmt", want: []string{"oxfmt"}},
		{name: "command with flag", command: "oxlint --fix", want: []string{"oxlint", "--fix"}},
		{name: "quoted argument with spaces", command: `echo "hello world"`, want: []string{"echo", "hello world"}},
		{name: "extra whitespace", command: "  oxfmt   --write  ", want: []string{"oxfmt", "--write"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Tokenize(tt.command)
			if err != nil {
				t.Fatalf("Tokenize() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Tokenize() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestTokenize_UnclosedQuoteIsAnError(t *testing.T) {
	if _, err := Tokenize(`echo "unterminated`); err == nil {
		t.Fatal("Tokenize() error = nil, want an error for an unterminated quote")
	}
}

func TestFindNodeModulesBin(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "node_modules", ".bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	nested := filepath.Join(root, "src", "components")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	path, ok := FindNodeModulesBin(nested)
	if !ok {
		t.Fatal("FindNodeModulesBin() ok = false, want true")
	}
	if path != binDir {
		t.Errorf("FindNodeModulesBin() path = %q, want %q", path, binDir)
	}
}

func TestFindNodeModulesBin_NoneFound(t *testing.T) {
	root := t.TempDir()
	if _, ok := FindNodeModulesBin(root); ok {
		t.Error("FindNodeModulesBin() ok = true, want false")
	}
}

func TestPrependPath_ExistingPathEntry(t *testing.T) {
	env := []string{"HOME=/home/user", "PATH=/usr/bin:/bin"}
	got := PrependPath(env, "/repo/node_modules/.bin")

	want := []string{"HOME=/home/user", "PATH=/repo/node_modules/.bin" + string(os.PathListSeparator) + "/usr/bin:/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PrependPath() = %#v, want %#v", got, want)
	}
}

func TestPrependPath_CaseInsensitiveKey(t *testing.T) {
	env := []string{"Path=C:\\Windows"}
	got := PrependPath(env, "/repo/node_modules/.bin")

	want := []string{"Path=/repo/node_modules/.bin" + string(os.PathListSeparator) + "C:\\Windows"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PrependPath() = %#v, want %#v", got, want)
	}
}

func TestPrependPath_NoExistingPathEntry(t *testing.T) {
	env := []string{"HOME=/home/user"}
	got := PrependPath(env, "/repo/node_modules/.bin")

	want := []string{"HOME=/home/user", "PATH=/repo/node_modules/.bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PrependPath() = %#v, want %#v", got, want)
	}
}

func TestPrependPath_EmptyBinDirIsNoOp(t *testing.T) {
	env := []string{"PATH=/usr/bin"}
	got := PrependPath(env, "")

	if !reflect.DeepEqual(got, env) {
		t.Errorf("PrependPath() = %#v, want %#v (unchanged)", got, env)
	}
}

// writeScript writes an executable shell script to dir/name and returns
// its absolute path.
func writeScript(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+contents), 0o755); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", path, err)
	}
	return path
}

// onlyFailure returns the single failure in failures, failing the test if
// there isn't exactly one.
func onlyFailure(t *testing.T, failures []*CommandFailure) *CommandFailure {
	t.Helper()
	if len(failures) != 1 {
		t.Fatalf("Run() returned %d failures, want 1", len(failures))
	}
	return failures[0]
}

func TestRun_AllCommandsSucceed(t *testing.T) {
	repoRoot := t.TempDir()
	ok := writeScript(t, repoRoot, "ok.sh", "exit 0\n")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{ok}, Files: []string{filepath.Join(repoRoot, "a.ts")}}}

	if failures := Run(context.Background(), groups, repoRoot, time.Second); len(failures) != 0 {
		t.Errorf("Run() = %#v, want no failures", failures)
	}
}

func TestRun_CapturesExitCodeAndStderrOutput(t *testing.T) {
	repoRoot := t.TempDir()
	failing := writeScript(t, repoRoot, "fail.sh", "echo boom >&2\nexit 3\n")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{failing}, Files: []string{filepath.Join(repoRoot, "a.ts")}}}

	failure := onlyFailure(t, Run(context.Background(), groups, repoRoot, time.Second))
	if failure.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", failure.ExitCode)
	}
	if !strings.Contains(failure.Output, "boom") {
		t.Errorf("Output = %q, want it to contain %q", failure.Output, "boom")
	}
	if failure.Pattern != "**/*.ts" {
		t.Errorf("Pattern = %q, want %q", failure.Pattern, "**/*.ts")
	}
}

func TestRun_CapturesStdoutOutput(t *testing.T) {
	// Some real linters (oxlint included) report diagnostics on stdout,
	// not stderr — Output must capture both regardless of which stream
	// the failing command actually used.
	repoRoot := t.TempDir()
	failing := writeScript(t, repoRoot, "fail.sh", "echo diagnostic-on-stdout\nexit 1\n")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{failing}, Files: []string{filepath.Join(repoRoot, "a.ts")}}}

	failure := onlyFailure(t, Run(context.Background(), groups, repoRoot, time.Second))
	if !strings.Contains(failure.Output, "diagnostic-on-stdout") {
		t.Errorf("Output = %q, want it to contain %q", failure.Output, "diagnostic-on-stdout")
	}
}

func TestRun_BailsOnFirstFailureWithinGroup(t *testing.T) {
	repoRoot := t.TempDir()
	failing := writeScript(t, repoRoot, "fail.sh", "exit 1\n")
	marker := filepath.Join(repoRoot, "marker")
	second := writeScript(t, repoRoot, "second.sh", "touch "+marker+"\n")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{failing, second}, Files: []string{filepath.Join(repoRoot, "a.ts")}}}

	failure := onlyFailure(t, Run(context.Background(), groups, repoRoot, time.Second))
	if failure.Command != failing {
		t.Errorf("Command = %q, want %q (the first, failing command)", failure.Command, failing)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the second command ran despite the first one failing")
	}
}

func TestRun_ReturnsEveryGroupsFailureInOrder(t *testing.T) {
	repoRoot := t.TempDir()
	ok := writeScript(t, repoRoot, "ok.sh", "exit 0\n")
	// The first group finishes last, so order can't come from completion.
	slowFail := writeScript(t, repoRoot, "slow-fail.sh", "sleep 0.1\nexit 1\n")
	fail := writeScript(t, repoRoot, "fail.sh", "exit 1\n")
	files := []string{filepath.Join(repoRoot, "a.ts")}
	groups := []nanostaged.MatchedGroup{
		{Pattern: "a", Commands: []string{slowFail}, Files: files},
		{Pattern: "b", Commands: []string{ok}, Files: files},
		{Pattern: "c", Commands: []string{fail}, Files: files},
	}

	var got []string
	for _, failure := range Run(context.Background(), groups, repoRoot, time.Second) {
		got = append(got, failure.Pattern)
	}
	if want := []string{"a", "c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("failed patterns = %q, want %q", got, want)
	}
}

func TestRun_GroupsRunConcurrently(t *testing.T) {
	repoRoot := t.TempDir()
	slow := writeScript(t, repoRoot, "slow.sh", "sleep 0.2\n")
	groups := []nanostaged.MatchedGroup{
		{Pattern: "**/*.ts", Commands: []string{slow}, Files: []string{filepath.Join(repoRoot, "a.ts")}},
		{Pattern: "**/*.css", Commands: []string{slow}, Files: []string{filepath.Join(repoRoot, "a.ts")}},
	}

	start := time.Now()
	if failures := Run(context.Background(), groups, repoRoot, time.Second); len(failures) != 0 {
		t.Fatalf("Run() = %#v, want no failures", failures)
	}
	if elapsed := time.Since(start); elapsed > 350*time.Millisecond {
		t.Errorf("Run() took %s, want well under 400ms (two 200ms groups should overlap, not stack)", elapsed)
	}
}

func TestRun_AppendsFilesAsTrailingArgsUnderRepoRootCwd(t *testing.T) {
	repoRoot := t.TempDir()
	echoArgs := writeScript(t, repoRoot, "echo-args.sh", `printf '%s\n' "$@" > out.txt`+"\n")
	a := filepath.Join(repoRoot, "a.ts")
	b := filepath.Join(repoRoot, "b.ts")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{echoArgs + " --fix"}, Files: []string{a, b}}}

	if failures := Run(context.Background(), groups, repoRoot, time.Second); len(failures) != 0 {
		t.Fatalf("Run() = %#v, want no failures", failures)
	}

	got, err := os.ReadFile(filepath.Join(repoRoot, "out.txt"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if want := "--fix\n" + a + "\n" + b + "\n"; string(got) != want {
		t.Errorf("out.txt = %q, want %q", got, want)
	}
}

func TestRun_PrependsNodeModulesBinToPATH(t *testing.T) {
	repoRoot := t.TempDir()
	binDir := filepath.Join(repoRoot, "node_modules", ".bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeScript(t, binDir, "fakelint", "exit 0\n")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{"fakelint"}, Files: []string{filepath.Join(repoRoot, "a.ts")}}}

	if failures := Run(context.Background(), groups, repoRoot, time.Second); len(failures) != 0 {
		t.Errorf("Run() = %#v, want no failures (fakelint should resolve via the prepended PATH)", failures)
	}
}

func TestRun_TimeoutAbortsTheCommand(t *testing.T) {
	repoRoot := t.TempDir()
	slow := writeScript(t, repoRoot, "slow.sh", "sleep 1\n")
	groups := []nanostaged.MatchedGroup{{Pattern: "**/*.ts", Commands: []string{slow}, Files: []string{filepath.Join(repoRoot, "a.ts")}}}

	onlyFailure(t, Run(context.Background(), groups, repoRoot, 50*time.Millisecond))
}

func TestResolve(t *testing.T) {
	repoRoot := t.TempDir()
	binDir := filepath.Join(repoRoot, "node_modules", ".bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	fakelint := writeScript(t, binDir, "fakelint", "exit 0\n")
	script := writeScript(t, repoRoot, "lint.sh", "exit 0\n")
	if err := os.WriteFile(filepath.Join(repoRoot, "plain.txt"), nil, 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	for command, want := range map[string]string{
		"fakelint --fix": fakelint,
		"./lint.sh":      script, // relative to repoRoot, not the test's cwd
		script:           script,
		"":               "",
	} {
		if got, err := Resolve(command, repoRoot); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v, want %q", command, got, err, want)
		}
	}

	for _, command := range []string{"no-such-linter --fix", "./missing.sh", "./plain.txt", "./node_modules", `fakelint "unclosed`} {
		if got, err := Resolve(command, repoRoot); err == nil {
			t.Errorf("Resolve(%q) = %q, want an error", command, got)
		}
	}
}
