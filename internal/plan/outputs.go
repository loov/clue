package plan

import (
	"os"
	"path/filepath"
	"strings"
)

// OutputOwners checks destinations before any of the producers run.
type OutputOwners map[string]map[string]string

// Claim returns the previous owner of a destination, if any.
func (owners OutputOwners) Claim(path, owner string) (string, bool) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	folded := strings.ToLower(path)
	matches := owners[folded]
	if matches == nil {
		owners[folded] = map[string]string{path: owner}
		return "", false
	}
	if previous, ok := matches[path]; ok {
		return previous, true
	}
	// Only probe the filesystem when two spellings differ by case.
	if ignoresCase(path) {
		for _, previous := range matches {
			return previous, true
		}
	}
	matches[path] = owner
	return "", false
}

// Probe an existing ancestor without creating files during validation.
func ignoresCase(path string) bool {
	for {
		name := filepath.Base(path)
		other := strings.ToUpper(name)
		if other == name {
			other = strings.ToLower(name)
		}
		dir := filepath.Dir(path)
		if other != name {
			if info, err := os.Stat(path); err == nil {
				alternate, err := os.Stat(filepath.Join(dir, other))
				return err == nil && os.SameFile(info, alternate)
			}
		}
		if path == dir {
			return false
		}
		path = dir
	}
}
