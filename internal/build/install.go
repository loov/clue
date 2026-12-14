package build

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/toolchain"
)

// InstallOptions configures artifact and header installation.
type InstallOptions struct {
	Config          *config.Config
	Variant         string
	Platform        toolchain.Platform
	Prefix, DestDir string
	Targets         []string
}

// InstallResult records the installed files and effective root.
type InstallResult struct {
	Root  string
	Files []string
}

// Install copies built artifacts and declared public headers to a prefix.
func Install(opts InstallOptions) (*InstallResult, error) {
	if opts.Prefix == "" {
		opts.Prefix = "/usr/local"
	}
	root := opts.Prefix
	if opts.DestDir != "" {
		volume := filepath.VolumeName(opts.Prefix)
		root = filepath.Join(opts.DestDir, strings.TrimLeft(strings.TrimPrefix(opts.Prefix, volume), `/\`))
	}
	targets, err := InstallTargets(opts.Config, opts.Targets)
	if err != nil {
		return nil, err
	}
	result := &InstallResult{Root: root}
	// Check the whole installation before overwriting any existing files.
	var owners plan.OutputOwners
	var sources []string
	for _, name := range targets {
		target := opts.Config.Targets[name]
		files := installArtifacts(opts, target, root)
		for _, header := range target.Headers {
			destination := filepath.Join(root, "include", installedHeaderPath(header, target.Public.Includes))
			files = append(files, [2]string{header, destination})
		}
		for _, file := range files {
			source, destination := filepath.Clean(file[0]), file[1]
			previous, err := owners.Claim(destination, source)
			if err != nil {
				return nil, err
			}
			if previous != "" {
				if previous != source {
					return nil, fmt.Errorf("cannot install both %q and %q to %q", previous, source, destination)
				}
				continue
			}
			sources = append(sources, source)
			result.Files = append(result.Files, destination)
		}
	}
	for i, destination := range result.Files {
		if err := copyInstallFile(sources[i], destination); err != nil {
			return nil, fmt.Errorf("install %q: %w", destination, err)
		}
	}
	return result, nil
}

// InstallTargets resolves and validates the targets selected for installation.
func InstallTargets(cfg *config.Config, requested []string) ([]string, error) {
	if cfg == nil {
		return nil, fmt.Errorf("missing configuration")
	}
	requested = slices.Clone(requested)
	if len(requested) == 0 {
		for name, target := range cfg.Targets {
			hostTarget := target.Host && cfg.Host != nil
			if target.Type != "custom" && target.Type != "task" && target.Test == nil && !hostTarget && !target.Optional && !target.ObjectLibrary {
				requested = append(requested, name)
			}
		}
		if len(requested) == 0 {
			return nil, fmt.Errorf("no installable targets")
		}
	}
	for _, name := range requested {
		target, ok := cfg.Targets[name]
		if !ok {
			return nil, fmt.Errorf("target %q not found in configuration", name)
		}
		if target.Type == "custom" || target.Type == "task" {
			return nil, fmt.Errorf("%s target %q has no installable artifact", target.Type, name)
		}
		if target.ObjectLibrary {
			return nil, fmt.Errorf("object library %q has no installable artifact; it is part of the targets that depend on it", name)
		}
		if target.Host && cfg.Host != nil {
			return nil, fmt.Errorf("host target %q is built for the machine running clue, not the installation", name)
		}
	}
	slices.Sort(requested)
	return requested, nil
}

func installArtifacts(opts InstallOptions, target config.Target, root string) [][2]string {
	buildRoot := filepath.Join(opts.Config.BuildDir, opts.Variant)
	name := filepath.Base(plan.TargetOutput(target, opts.Config.BuildDir, opts.Variant, opts.Platform))
	switch target.Type {
	case "executable":
		return [][2]string{{filepath.Join(buildRoot, "bin", name), filepath.Join(root, "bin", name)}}
	case "static_library":
		return [][2]string{{filepath.Join(buildRoot, "lib", name), filepath.Join(root, "lib", name)}}
	case "shared_library":
		if opts.Platform.OS == "windows" {
			importLibrary := plan.LinkInputPath(name, target.Type, opts.Platform)
			return [][2]string{
				{filepath.Join(buildRoot, "lib", name), filepath.Join(root, "bin", name)},
				{filepath.Join(buildRoot, "lib", importLibrary), filepath.Join(root, "lib", importLibrary)},
			}
		}
		return [][2]string{{filepath.Join(buildRoot, "lib", name), filepath.Join(root, "lib", name)}}
	default:
		return nil
	}
}

func installedHeaderPath(header string, roots []string) string {
	header = filepath.Clean(header)
	for _, root := range roots {
		relative, err := filepath.Rel(filepath.Clean(root), header)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return relative
		}
	}
	return filepath.Base(header)
}

func copyInstallFile(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if existing, err := os.Stat(destination); err == nil {
		if os.SameFile(info, existing) {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
