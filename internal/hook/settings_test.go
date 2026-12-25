package hook

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeSettings(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return path
}

func TestWiredEvents(t *testing.T) {
	path := writeSettings(t, `{
		"model": "opus",
		"hooks": {
			"Stop": [{"hooks": [{"type": "command", "command": "typos"}]}],
			"PreToolUse": [
				{"matcher": "Write", "hooks": [{"type": "command", "command": "other"}]},
				{"matcher": "Bash", "hooks": [{"type": "command", "command": "other"}, {"type": "command", "command": "typos"}]}
			],
			"SessionEnd": [{"hooks": [{"type": "command", "command": "other"}]}],
			"Notification": [{"hooks": [{"type": "command", "command": "typos"}]}]
		}
	}`)

	got, err := WiredEvents(path)
	if err != nil {
		t.Fatalf("WiredEvents() error = %v", err)
	}
	if want := []string{PreToolUse, Stop}; !reflect.DeepEqual(got, want) {
		t.Errorf("WiredEvents() = %v, want %v", got, want)
	}
}

func TestWiredEvents_NoHooks(t *testing.T) {
	got, err := WiredEvents(writeSettings(t, `{}`))
	if err != nil || len(got) != 0 {
		t.Errorf("WiredEvents() = %v, %v, want none", got, err)
	}
}

func TestWiredEvents_UnreadableSettings(t *testing.T) {
	if _, err := WiredEvents(filepath.Join(t.TempDir(), "settings.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("WiredEvents() on a missing file: error = %v, want fs.ErrNotExist", err)
	}
	if _, err := WiredEvents(writeSettings(t, `{ bad`)); err == nil {
		t.Error("WiredEvents() on malformed JSON: error = nil, want one")
	}
}

func TestNamesTypos(t *testing.T) {
	for command, want := range map[string]bool{
		"typos":                          true,
		"/usr/bin/typos --config x.json": true,
		`cd x && "$HOME/go/bin/typos"`:   true,
		"typos;true":                     true,
		"typos-report":                   false,
		"cat typos.log":                  false,
		"":                               false,
	} {
		if got := namesTypos(command); got != want {
			t.Errorf("namesTypos(%q) = %t, want %t", command, got, want)
		}
	}
}
