package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// OutputOwners records destinations on the filesystem that will receive them.
// The zero value is ready to use.
type OutputOwners struct {
	paths    map[string]string
	trees    map[string]string
	existing map[int64][]existingOutput
}

type existingOutput struct {
	info  os.FileInfo
	owner string
}

// Claim returns the previous owner, or the empty string for a new output.
func (o *OutputOwners) Claim(path, owner string) (string, error) {
	return o.claim(path, owner, false)
}

// claimTree reserves every path a command can remove when replacing a tree.
func (o *OutputOwners) claimTree(path, owner string) (string, error) {
	return o.claim(path, owner, true)
}

func (o *OutputOwners) claim(path, owner string, tree bool) (string, error) {
	if o.paths == nil {
		o.paths = make(map[string]string)
		o.trees = make(map[string]string)
		o.existing = make(map[int64][]existingOutput)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	key, err := outputPath(absolute, 0)
	if err != nil {
		return "", fmt.Errorf("resolve output %q: %w", path, err)
	}
	if prior := o.paths[key]; prior != "" {
		return prior, nil
	}
	for parent := filepath.Dir(key); ; parent = filepath.Dir(parent) {
		if prior := o.trees[parent]; prior != "" {
			return prior, nil
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	if tree {
		for candidate, prior := range o.paths {
			if strings.HasPrefix(candidate, key+string(filepath.Separator)) {
				return prior, nil
			}
		}
		o.trees[key] = owner
	}
	// Existing hard links can have completely different canonical paths.
	if info, err := os.Stat(absolute); err == nil && info.Mode().IsRegular() {
		for _, other := range o.existing[info.Size()] {
			if os.SameFile(info, other.info) {
				return other.owner, nil
			}
		}
		o.existing[info.Size()] = append(o.existing[info.Size()], existingOutput{info, owner})
	}
	o.paths[key] = owner
	return "", nil
}

// Resolve symlinks even when their destination will only exist after the
// build. Apply the case rules of the nearest existing ancestor.
func outputPath(path string, links int) (string, error) {
	if links > 40 {
		return "", fmt.Errorf("too many symbolic links in %q", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		if ignoresCase(resolved) {
			resolved = strings.ToLower(resolved)
		}
		return resolved, nil
	}
	if !os.IsNotExist(err) || filepath.Dir(path) == path {
		return "", err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		return outputPath(target, links+1)
	}
	parent, err := outputPath(filepath.Dir(path), links)
	if err != nil {
		return "", err
	}
	base := filepath.Base(path)
	if ignoresCase(parent) {
		base = strings.ToLower(base)
	}
	return filepath.Join(parent, base), nil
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
