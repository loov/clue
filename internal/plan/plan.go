// Package plan resolves generator-independent build inputs.
package plan

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/toolchain"
)

// Source is the canonical source, object, and language-standard mapping.
type Source struct {
	Source, Object, Standard string
	Flags                    []string // extra compiler flags from the target's sourceFlags
	// Std marks a standard library module. Static libraries leave its object
	// out: the targets linking them build their own.
	Std bool
}

// Target contains the generator-independent portion of a target build.
type Target struct {
	Target    config.Target
	Usage     config.Usage
	Flags     toolchain.Flags
	ObjectDir string
	Output    string
	Sources   []Source
}

// ForTarget creates the common plan used by direct and generated builds.
func ForTarget(cfg *config.Config, target config.Target, variant config.Variant, buildDir, variantName string, platform toolchain.Platform) (Target, error) {
	objectDir := objectDir(buildDir, variantName, target.Name)
	usage := config.CompileUsage(cfg, target)
	target.Includes = expandVariantPaths(usage.Includes, buildDir, variantName)
	target.SystemIncludes = expandVariantPaths(usage.SystemIncludes, buildDir, variantName)
	target.Defines = append(append([]string(nil), usage.Defines...), variant.Defines...)
	if target.CStd == "" {
		target.CStd = usage.CStd
		if target.CStd == "" {
			target.CStd = cfg.Toolchain.Standard("source.c")
		}
	}
	if target.CXXStd == "" {
		target.CXXStd = usage.CXXStd
		if target.CXXStd == "" {
			target.CXXStd = cfg.Toolchain.Standard("source.cpp")
		}
	}
	flags := targetConfig(target, variant)
	flags.RawCompiler = append(flags.RawCompiler, usage.CompilerFlags...)
	flags.RawLinker = append(flags.RawLinker, usage.LinkerFlags...)
	// Flags may name files that custom targets generate per variant.
	flags.RawCompiler = expandVariantPaths(flags.RawCompiler, buildDir, variantName)
	flags.RawLinker = expandVariantPaths(flags.RawLinker, buildDir, variantName)
	stdFlags := make(map[string][]string, len(cfg.Toolchain.StdModules))
	if slices.ContainsFunc(target.Sources, isCXXModuleConsumer) && len(cfg.Toolchain.StdModules) > 0 {
		languageFlags, err := stdModuleLanguageFlags(target)
		if err != nil {
			return Target{}, err
		}
		for _, module := range cfg.Toolchain.StdModules {
			target.Sources = append(slices.Clip(target.Sources), module.Source)
			cxxFlags := expandVariantPaths(target.Flags.CXX, buildDir, variantName)
			stdFlags[module.Source] = slices.Concat(cxxFlags, languageFlags, module.Flags)
		}
	}
	objectNames := ObjectNames(target.Sources)
	plan := Target{
		Target: target, Usage: usage, Flags: flags, ObjectDir: objectDir,
		Output:  TargetOutput(target, buildDir, variantName, platform),
		Sources: make([]Source, 0, len(target.Sources)),
	}
	for _, source := range target.Sources {
		sourceFlags, std := stdFlags[source]
		if !std {
			flags := slices.Concat(target.Flags.ForSource(source), target.FlagsForSource(source))
			sourceFlags = expandVariantPaths(flags, buildDir, variantName)
		}
		plan.Sources = append(plan.Sources, Source{
			Source: source, Object: filepath.Join(objectDir, objectNames[source]),
			Standard: config.CompileStandard(cfg.Toolchain, target, usage, source), Flags: sourceFlags, Std: std,
		})
	}
	return plan, nil
}

// InOutput reports whether the output of a target of targetType, such as its
// archive, contains the source's object.
func (source Source) InOutput(targetType string) bool {
	return !source.Std || targetType != "static_library"
}

func objectDir(buildDir, variant, target string) string {
	return filepath.Join(buildDir, variant, WorkName(target), "obj")
}

// ArtifactPath returns the platform-specific final target path.
func ArtifactPath(buildDir, variant, target, targetType string, platform toolchain.Platform) string {
	directory := "lib"
	name := target
	switch targetType {
	case "executable":
		directory, name = "bin", ExecutableName(target, platform)
	case "static_library":
		name = StaticLibraryName(target, platform)
	case "shared_library":
		name = SharedLibraryName(target, platform)
	}
	return filepath.Join(buildDir, variant, directory, name)
}

func targetConfig(target config.Target, variant config.Variant) toolchain.Flags {
	cfg := toolchain.Flags{
		Optimize: variant.Optimization, Warnings: "default", WarningsAsErrors: true,
		Debug: "none", RawCompiler: target.Flags.Compiler, RawLinker: target.Flags.Linker,
		Sanitizers: append([]string(nil), target.Sanitizers...), Visibility: target.Visibility,
	}
	if target.LTO != nil {
		cfg.LTO = *target.LTO
	}
	if target.PIC != nil {
		cfg.PIC = *target.PIC
	}
	if target.Coverage != nil {
		cfg.Coverage = *target.Coverage
	}
	if target.Optimize != "" {
		cfg.Optimize = target.Optimize
	}
	if target.Warnings != "" {
		cfg.Warnings = target.Warnings
	}
	if target.Debug != "" {
		cfg.Debug = target.Debug
	}
	if target.WarningsAsErrors != nil {
		cfg.WarningsAsErrors = *target.WarningsAsErrors
	}
	if variant.DebugInfoSet || variant.DebugInfo {
		if variant.DebugInfo {
			cfg.Debug = "full"
		} else {
			cfg.Debug = "none"
		}
	}
	if variant.Sanitizers != nil {
		cfg.Sanitizers = append([]string(nil), variant.Sanitizers...)
	}
	if variant.LTO != nil {
		cfg.LTO = *variant.LTO
	}
	if variant.PIC != nil {
		cfg.PIC = *variant.PIC
	}
	if variant.Coverage != nil {
		cfg.Coverage = *variant.Coverage
	}
	// An executable's position-independent code needs no symbol
	// interposition, as CMake's POSITION_INDEPENDENT_CODE does it.
	if cfg.PIC && target.Type == "executable" {
		cfg.PIC, cfg.PIE = false, true
	}
	cfg.RawCompiler = append(cfg.RawCompiler, variant.Flags.Compiler...)
	cfg.RawLinker = append(cfg.RawLinker, variant.Flags.Linker...)
	return cfg
}

// WithSourceFlags returns flags with a source's own compiler flags appended.
func WithSourceFlags(flags toolchain.Flags, source Source) toolchain.Flags {
	if len(source.Flags) > 0 {
		flags.RawCompiler = append(append([]string(nil), flags.RawCompiler...), source.Flags...)
	}
	return flags
}

// HostOutput returns the artifact of a host target of a cross build, which
// the host configuration builds for the machine running clue.
func HostOutput(cfg *config.Config, target config.Target, variant string) (string, bool) {
	if !target.Host || cfg.Host == nil {
		return "", false
	}
	return TargetOutput(cfg.Host.Targets[target.Name], cfg.Host.BuildDir, variant, toolchain.HostPlatform()), true
}

// SelectTargets returns the targets to build, those named and the targets
// they depend on, or nil for all of them; without names, every target but
// tasks, which clue run builds for, and optional targets. The host targets of
// a cross build are returned apart, as the host configuration builds them.
func SelectTargets(cfg *config.Config, names []string) (selected map[string]bool, host []string) {
	if len(names) == 0 {
		for name, target := range cfg.Targets {
			if !target.Optional && target.Type != "task" {
				names = append(names, name)
			}
		}
		if len(names) == len(cfg.Targets) && cfg.Host == nil {
			return nil, nil
		}
		slices.Sort(names)
	}
	selected = make(map[string]bool)
	var include func(string)
	include = func(name string) {
		target := cfg.Targets[name]
		if target.Host && cfg.Host != nil {
			if !slices.Contains(host, name) {
				host = append(host, name)
			}
			return
		}
		if selected[name] {
			return
		}
		selected[name] = true
		for _, dependency := range target.Depends {
			if _, internal := cfg.Targets[dependency]; internal {
				include(dependency)
			}
		}
	}
	for _, name := range names {
		include(name)
	}
	return selected, host
}

// CheckOutputs rejects selected targets that would overwrite one another.
// A nil selection includes all targets.
func CheckOutputs(cfg *config.Config, selected map[string]bool, buildDir, variant string, platform toolchain.Platform, hostNames ...string) error {
	var owners OutputOwners
	if cfg.Host != nil {
		for name, target := range cfg.Targets {
			if target.Host && (selected == nil || selected[name]) {
				hostNames = append(hostNames, name)
			}
		}
		if len(hostNames) > 0 {
			host, _ := SelectTargets(cfg.Host, hostNames)
			if err := owners.checkTargets(cfg.Host, host, cfg.Host.BuildDir, variant, toolchain.HostPlatform(), "host "); err != nil {
				return err
			}
		}
	} else if len(hostNames) > 0 {
		return fmt.Errorf("host targets require a host configuration")
	}
	return owners.checkTargets(cfg, selected, buildDir, variant, platform, "")
}

func (owners *OutputOwners) checkTargets(cfg *config.Config, selected map[string]bool, buildDir, variant string, platform toolchain.Platform, prefix string) error {
	for _, name := range slices.Sorted(maps.Keys(cfg.Targets)) {
		if selected != nil && !selected[name] {
			continue
		}
		target := cfg.Targets[name]
		if cfg.Host != nil && target.Host {
			continue
		}
		owner := prefix + name
		var paths []string
		switch target.Type {
		case "custom":
			expanded, err := expandCustomTarget(cfg, target, buildDir, variant, platform, true)
			if err != nil {
				return err
			}
			paths = expanded.Outputs
		case "executable", "shared_library", "static_library", "object_library", "bundle":
			output := TargetOutput(target, buildDir, variant, platform)
			for _, dir := range []string{"obj", "modules", "unity"} {
				path := filepath.Join(buildDir, variant, WorkName(name), dir)
				if prior, err := owners.claimTree(path, owner); err != nil {
					return err
				} else if prior != "" && prior != owner {
					return fmt.Errorf("target %q needs %q containing output of %q", name, path, prior)
				}
			}
			paths = []string{output}
			switch target.Type {
			case "bundle":
				bundle := BundleLayout(target, buildDir, variant, platform)
				if bundle.InfoPlist != "" {
					if prior, err := owners.claimTree(bundle.Dir, owner); err != nil {
						return err
					} else if prior != "" && prior != owner {
						return fmt.Errorf("bundle %q replaces %q containing output of %q", name, bundle.Dir, prior)
					}
				} else {
					paths = append(paths, bundle.Dir)
				}
			case "shared_library":
				paths = SharedLibraryOptions{Output: output}.Outputs(platform)
			}
		}
		for _, path := range paths {
			prior, err := owners.Claim(path, owner)
			if err != nil {
				return err
			}
			if prior != "" && prior != owner {
				return fmt.Errorf("targets %q and %q both produce %q", prior, owner, path)
			}
		}
	}
	return nil
}

// TargetOutput returns the file a target links or archives: ArtifactPath,
// or the module inside a bundle target's layout.
func TargetOutput(target config.Target, buildDir, variant string, platform toolchain.Platform) string {
	if target.Type == "bundle" {
		return BundleLayout(target, buildDir, variant, platform).Module
	}
	path := ArtifactPath(buildDir, variant, target.Name, target.Type, platform)
	if target.FileName != "" {
		return filepath.Join(filepath.Dir(path), target.FileName)
	}
	return path
}
