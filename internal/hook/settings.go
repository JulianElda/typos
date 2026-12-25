package hook

import (
	"encoding/json"
	"os"
	"path"
	"strings"
	"unicode"
)

// Events are the hook events typos should be wired up for, in the order
// they fire over a session.
var Events = []string{SessionStart, PreToolUse, PostToolUse, PostToolUseFailure, Stop, SessionEnd}

// matcherGroup is one entry of an event's list in a settings file.
type matcherGroup struct {
	Hooks []struct {
		Command string `json:"command"`
	} `json:"hooks"`
}

// WiredEvents returns which of Events run a typos command according to the
// Claude Code settings file at settingsPath. It ignores matchers, and can't
// tell whether Claude Code loaded that file.
func WiredEvents(settingsPath string) ([]string, error) {
	data, err := os.ReadFile(settingsPath) //nolint:gosec // G304: reading the named settings file is the point
	if err != nil {
		return nil, err
	}

	var settings struct {
		Hooks map[string][]matcherGroup `json:"hooks"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, err
	}

	var wired []string
	for _, event := range Events {
		if runsTypos(settings.Hooks[event]) {
			wired = append(wired, event)
		}
	}
	return wired, nil
}

func runsTypos(groups []matcherGroup) bool {
	for _, group := range groups {
		for _, h := range group.Hooks {
			if namesTypos(h.Command) {
				return true
			}
		}
	}
	return false
}

// namesTypos reports whether any word of a hook's shell command is typos,
// bare or at the end of a path, so `cd x && "$HOME/go/bin/typos" -c y`
// counts and `typos-report` doesn't.
func namesTypos(command string) bool {
	words := strings.FieldsFunc(command, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`"';&|()`, r)
	})
	for _, word := range words {
		if path.Base(word) == "typos" {
			return true
		}
	}
	return false
}
