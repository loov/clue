package plan

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
)

// WorkName keeps intermediates distinct on case-insensitive filesystems.
// Public artifact names and lowercase work directories stay unchanged.
func WorkName(name string) string {
	if name == strings.ToLower(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s~%x", name, sum[:6])
}

// ObjectNames keeps the short name for unique lowercase basenames. Hash
// mixed-case names even when used alone: a later build may use main.c
// instead of Main.c on a case-insensitive filesystem.
func ObjectNames(sources []string) map[string]string {
	counts := make(map[string]int, len(sources))
	for _, source := range sources {
		counts[filepath.Base(source)]++
	}

	names := make(map[string]string, len(sources))
	for _, source := range sources {
		base := filepath.Base(source)
		if counts[base] == 1 && base == strings.ToLower(base) {
			names[source] = base + ".o"
			continue
		}
		hash := sha256.Sum256([]byte(filepath.Clean(source)))
		names[source] = fmt.Sprintf("%s-%x.o", base, hash[:6])
	}
	return names
}
