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

const buildMarker = ".clue-build"

// PrepareBuildTree marks the root before a cross build populates it.
func PrepareBuildTree(root, dir string) error {
	if root != "" && root != dir {
		if err := PrepareBuildDir(root); err != nil {
			return err
		}
	}
	return PrepareBuildDir(dir)
}

// PrepareBuildDir records ownership only when starting with an empty directory.
// An existing source tree must never become removable just by building in it.
func PrepareBuildDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return err
	}
	project, err := os.Getwd()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, buildMarker), []byte(project), 0o644)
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
			entries, err := os.ReadDir(targetPath)
			if err != nil {
				return nil, err
			}
			if len(entries) > 0 {
				owner, err := os.ReadFile(filepath.Join(opts.BuildDir, buildMarker))
				if err != nil || !sameProject(string(owner)) {
					return nil, fmt.Errorf("refusing to clean %q without a build marker for this project", targetPath)
				}
			}
		} else if info.Mode()&os.ModeSymlink == 0 {
			return nil, fmt.Errorf("refusing to clean non-directory %q", targetPath)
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

func sameProject(path string) bool {
	project, err := os.Stat(".")
	if err != nil {
		return false
	}
	owner, err := os.Stat(path)
	return err == nil && os.SameFile(project, owner)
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
