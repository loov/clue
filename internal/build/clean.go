package build

import (
	"fmt"
	"os"
	"path/filepath"
)

// CleanOptions configures what to clean during a clean operation
type CleanOptions struct {
	BuildDir string // Build root directory (default: ".build")
	Variant  string // Variant to clean (e.g., "debug", "release")
	All      bool   // If true, remove entire BuildDir
}

// CleanResult contains information about what was cleaned
type CleanResult struct {
	Path    string // Path that was cleaned
	Existed bool   // Whether it existed before cleaning
}

// String returns a human-readable description of the clean result
func (r *CleanResult) String() string {
	if r.Existed {
		return fmt.Sprintf("Cleaned: %s", r.Path)
	}
	return fmt.Sprintf("Already clean: %s (not found)", r.Path)
}

// Clean removes build artifacts based on the provided options
func Clean(opts CleanOptions) (*CleanResult, error) {
	// Determine target path
	var targetPath string
	if opts.All {
		targetPath = opts.BuildDir
	} else {
		// If no variant specified, return error
		if opts.Variant == "" {
			return nil, fmt.Errorf("variant must be specified when not using --all")
		}
		if opts.Variant == "." || !filepath.IsLocal(opts.Variant) || filepath.Base(opts.Variant) != opts.Variant {
			return nil, fmt.Errorf("invalid variant %q", opts.Variant)
		}
		targetPath = filepath.Join(opts.BuildDir, opts.Variant)
	}

	// Check if path exists
	info, err := os.Lstat(targetPath)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to inspect %s: %w", targetPath, err)
	}

	// Remove if it exists
	if existed {
		if info.IsDir() {
			if err := checkCleanDir(targetPath, info); err != nil {
				return nil, err
			}
		}
		if err := os.RemoveAll(targetPath); err != nil {
			return nil, fmt.Errorf("failed to remove %s: %w", targetPath, err)
		}
	}

	return &CleanResult{
		Path:    targetPath,
		Existed: existed,
	}, nil
}

// Compare directory identities so aliases of the project and its parents
// cannot turn a clean into removal of the source tree.
func checkCleanDir(path string, target os.FileInfo) error {
	project, err := os.Getwd()
	if err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(project)
	if err != nil {
		return err
	}
	for {
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if os.SameFile(target, info) {
			return fmt.Errorf("refusing to clean %q containing project %q", path, project)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if filepath.Dir(absolute) == absolute {
		return fmt.Errorf("refusing to clean filesystem root %q", path)
	}
	return nil
}
