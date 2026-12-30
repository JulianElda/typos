// Package config discovers and parses a repo's .typos.toml, which maps glob
// patterns to the commands to run on the files they match.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/BurntSushi/toml"
	"github.com/bmatcuk/doublestar/v4"
)

// FileName is the config file this package looks for.
const FileName = ".typos.toml"

// Config maps a glob pattern to the ordered list of commands to run
// against a file it matches.
type Config map[string][]string

// Find walks up from dir looking for the nearest .typos.toml,
// stopping at the filesystem root. ok is false if none was found.
func Find(dir string) (path string, ok bool) {
	dir = filepath.Clean(dir)
	for {
		candidate := filepath.Join(dir, FileName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// Load reads and parses the .typos.toml file at path. Each pattern in its
// [commands] table may have a single command string or an array of command
// strings; both shapes are normalized to []string. An unknown key is an
// error, so that a misspelt table doesn't read as having no commands.
func Load(path string) (Config, error) {
	var raw struct {
		Commands map[string]any `toml:"commands"`
	}
	md, err := toml.DecodeFile(path, &raw)
	if err != nil {
		return nil, err
	}

	config := make(Config, len(raw.Commands))
	for pattern, value := range raw.Commands {
		commands, err := normalizeCommands(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pattern, err)
		}
		config[pattern] = commands
	}

	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("unknown key %q (known: commands)", undecoded[0].String())
	}
	return config, nil
}

func normalizeCommands(value any) ([]string, error) {
	errType := errors.New("value must be a string or an array of strings")

	switch value := value.(type) {
	case string:
		return []string{value}, nil
	case []any:
		commands := make([]string, len(value))
		for i, item := range value {
			command, ok := item.(string)
			if !ok {
				return nil, errType
			}
			commands[i] = command
		}
		return commands, nil
	default:
		return nil, errType
	}
}

// Discover finds and loads the nearest .typos.toml to dir. ok is
// false if none was found; err is non-nil only when a config file was
// found but failed to parse.
func Discover(dir string) (config Config, path string, ok bool, err error) {
	path, found := Find(dir)
	if !found {
		return nil, "", false, nil
	}

	config, err = Load(path)
	if err != nil {
		return nil, path, true, err
	}
	return config, path, true, nil
}

// MatchedGroup pairs a glob pattern with the command chain to run and the
// files it matched, which get appended to each command as trailing args.
type MatchedGroup struct {
	Pattern  string
	Commands []string
	Files    []string
}

// Match returns the pattern groups whose glob matches at least one of
// paths, relative to configDir (the directory the config file was loaded
// from). Each group's Files keeps paths' order. Group order is
// deterministic (sorted by pattern) but otherwise not meaningful — matched
// groups are run concurrently, not in this order.
func (c Config) Match(configDir string, paths ...string) ([]MatchedGroup, error) {
	rels := make([]string, len(paths))
	for i, path := range paths {
		rel, err := filepath.Rel(configDir, path)
		if err != nil {
			return nil, err
		}
		rels[i] = filepath.ToSlash(rel)
	}

	patterns := make([]string, 0, len(c))
	for pattern := range c {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)

	var matched []MatchedGroup
	for _, pattern := range patterns {
		var files []string
		for i, rel := range rels {
			ok, err := doublestar.Match(pattern, rel)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", pattern, err)
			}
			if ok {
				files = append(files, paths[i]) //nolint:gosec // G602: rels was made with len(paths)
			}
		}
		if len(files) > 0 {
			matched = append(matched, MatchedGroup{Pattern: pattern, Commands: c[pattern], Files: files})
		}
	}
	return matched, nil
}
