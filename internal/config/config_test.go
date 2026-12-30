package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// projectAConfig and projectBConfig cover both value shapes and both ways
// of writing a single-extension glob.
const projectAConfig = `
[commands]
"**/*.{js,jsx,ts,tsx}" = ["oxlint --fix", "oxfmt"]
"**/*.{css,html,json,yaml,yml,md}" = "oxfmt"
"**/*.svelte" = ["bunx eslint --fix", "oxfmt"]
`

const projectBConfig = `
[commands]
"**/*.{js,jsx,ts,tsx}" = ["oxlint --fix", "oxfmt"]
"**/*.{css,html,json,yaml,yml,md}" = "oxfmt"
"**/*.{svelte}" = ["oxlint --fix", "oxfmt"]
`

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", path, err)
	}
}

func TestFind_NestedBelowConfig(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, FileName), projectAConfig)

	nested := filepath.Join(root, "src", "components")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	path, ok := Find(nested)
	if !ok {
		t.Fatal("Find() ok = false, want true")
	}
	want := filepath.Join(root, FileName)
	if path != want {
		t.Errorf("Find() path = %q, want %q", path, want)
	}
}

func TestFind_AtStartingDir(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, FileName), projectAConfig)

	path, ok := Find(root)
	if !ok {
		t.Fatal("Find() ok = false, want true")
	}
	want := filepath.Join(root, FileName)
	if path != want {
		t.Errorf("Find() path = %q, want %q", path, want)
	}
}

func TestFind_NoneFound(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	if _, ok := Find(nested); ok {
		t.Error("Find() ok = true, want false")
	}
}

func TestLoad_MixedStringAndArrayValues(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, FileName)
	writeFile(t, path, projectAConfig)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	want := Config{
		"**/*.{js,jsx,ts,tsx}":             {"oxlint --fix", "oxfmt"},
		"**/*.{css,html,json,yaml,yml,md}": {"oxfmt"},
		"**/*.svelte":                      {"bunx eslint --fix", "oxfmt"},
	}
	if !reflect.DeepEqual(config, want) {
		t.Errorf("Load() = %#v, want %#v", config, want)
	}
}

func TestLoad_Invalid(t *testing.T) {
	tests := []struct {
		name     string
		contents string
		want     string
	}{
		{name: "malformed TOML", contents: "[commands\n", want: "toml: line "},
		{name: "number as command", contents: "[commands]\n\"**/*.ts\" = 1\n", want: "**/*.ts: value must be a string or an array of strings"},
		{name: "number in command list", contents: "[commands]\n\"**/*.ts\" = [\"oxfmt\", 1]\n", want: "**/*.ts: value must be a string or an array of strings"},
		{name: "table as command", contents: "[commands.src]\n\"**/*.ts\" = \"oxfmt\"\n", want: "src: value must be a string or an array of strings"},
		{name: "misspelt table", contents: "[command]\n\"**/*.ts\" = \"oxfmt\"\n", want: `unknown key "command`},
		{name: "pattern outside the table", contents: "\"**/*.ts\" = \"oxfmt\"\n", want: "unknown key"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tt.contents))
			if err == nil {
				t.Fatal("Load() error = nil, want an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load() error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoad_EmptyFileHasNoCommands(t *testing.T) {
	config, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(config) != 0 {
		t.Errorf("Load() = %#v, want no commands", config)
	}
}

func TestDiscover_Found(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, FileName), projectAConfig)
	nested := filepath.Join(root, "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	config, path, ok, err := Discover(nested)
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if !ok {
		t.Fatal("Discover() ok = false, want true")
	}
	if want := filepath.Join(root, FileName); path != want {
		t.Errorf("Discover() path = %q, want %q", path, want)
	}
	if len(config) != 3 {
		t.Errorf("Discover() config has %d entries, want 3", len(config))
	}
}

func TestDiscover_NotFound(t *testing.T) {
	root := t.TempDir()

	config, path, ok, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if ok {
		t.Error("Discover() ok = true, want false")
	}
	if config != nil {
		t.Errorf("Discover() config = %#v, want nil", config)
	}
	if path != "" {
		t.Errorf("Discover() path = %q, want empty", path)
	}
}

func patterns(groups []MatchedGroup) []string {
	if len(groups) == 0 {
		return nil
	}
	names := make([]string, len(groups))
	for i, g := range groups {
		names[i] = g.Pattern
	}
	return names
}

func TestConfig_Match_ProjectA(t *testing.T) {
	configPath := writeConfig(t, projectAConfig)
	config, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	configDir := filepath.Dir(configPath)

	tests := []struct {
		name string
		path string
		want []string
	}{
		{name: "nested tsx", path: filepath.Join(configDir, "src", "components", "button.tsx"), want: []string{"**/*.{js,jsx,ts,tsx}"}},
		{name: "root-level ts", path: filepath.Join(configDir, "index.ts"), want: []string{"**/*.{js,jsx,ts,tsx}"}},
		{name: "nested css", path: filepath.Join(configDir, "styles", "main.css"), want: []string{"**/*.{css,html,json,yaml,yml,md}"}},
		{name: "svelte component", path: filepath.Join(configDir, "src", "button.svelte"), want: []string{"**/*.svelte"}},
		{name: "unmatched extension", path: filepath.Join(configDir, "README.txt"), want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groups, err := config.Match(configDir, tt.path)
			if err != nil {
				t.Fatalf("Match() error = %v", err)
			}
			if got := patterns(groups); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Match() patterns = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Match_ProjectB_BraceSvelte(t *testing.T) {
	configPath := writeConfig(t, projectBConfig)
	config, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	configDir := filepath.Dir(configPath)

	path := filepath.Join(configDir, "src", "button.svelte")
	groups, err := config.Match(configDir, path)
	if err != nil {
		t.Fatalf("Match() error = %v", err)
	}
	if want := []string{"**/*.{svelte}"}; !reflect.DeepEqual(patterns(groups), want) {
		t.Errorf("Match() patterns = %#v, want %#v", patterns(groups), want)
	}
}

func TestConfig_Match_OverlappingPatternsBothMatch(t *testing.T) {
	root := t.TempDir()
	config := Config{
		"**/*.ts":     {"oxlint --fix"},
		"src/**/*.ts": {"oxfmt"},
	}

	groups, err := config.Match(root, filepath.Join(root, "src", "a.ts"))
	if err != nil {
		t.Fatalf("Match() error = %v", err)
	}
	want := []string{"**/*.ts", "src/**/*.ts"}
	if got := patterns(groups); !reflect.DeepEqual(got, want) {
		t.Errorf("Match() patterns = %#v, want %#v", got, want)
	}
}

func TestConfig_Match_MultipleFilesAreGroupedPerPattern(t *testing.T) {
	root := t.TempDir()
	config := Config{
		"**/*.ts":  {"oxlint --fix", "oxfmt"},
		"**/*.css": {"oxfmt"},
	}
	a := filepath.Join(root, "a.ts")
	style := filepath.Join(root, "style.css")
	b := filepath.Join(root, "src", "b.ts")
	readme := filepath.Join(root, "README.txt")

	groups, err := config.Match(root, a, style, readme, b)
	if err != nil {
		t.Fatalf("Match() error = %v", err)
	}
	want := []MatchedGroup{
		{Pattern: "**/*.css", Commands: []string{"oxfmt"}, Files: []string{style}},
		{Pattern: "**/*.ts", Commands: []string{"oxlint --fix", "oxfmt"}, Files: []string{a, b}},
	}
	if !reflect.DeepEqual(groups, want) {
		t.Errorf("Match() = %#v, want %#v", groups, want)
	}
}

// writeConfig writes contents to a fresh temp dir's .typos.toml and
// returns the config file's path.
func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), FileName)
	writeFile(t, path, contents)
	return path
}
