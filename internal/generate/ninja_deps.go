package generate

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/Duncaen/go-ninja"
	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/deps"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/toolchain"
)

func generateDependencyBuilds(ctx context.Context, file *ninja.File, opts NinjaOptions, variant string, variantConfig config.Variant, tc toolchain.Toolchain, emitFetchRules bool, external map[string]plan.ExternalDependency) ([]string, error) {
	names := slices.Sorted(maps.Keys(opts.Config.Dependencies))

	var outputs []string
	fetchOutputs := make(map[string]bool)
	for _, name := range names {
		dep := opts.Config.Dependencies[name]
		if _, ok := dep.(*deps.PkgConfigDependency); ok {
			continue
		}
		depPath := dep.CachePath(".")
		resolved, err := deps.ResolveBuildConfig(dep, depPath)
		if err != nil {
			return nil, fmt.Errorf("dependency %q: %w", name, err)
		}
		for _, dir := range resolved.GlobDirs {
			opts.regenInputs[dir] = true
		}
		sources := resolved.Sources
		if resolved.Type == "external_static" || resolved.Type == "external_shared" {
			dependency := external[name]
			libraries := ninjaPaths(append([]string{dependency.Output}, dependency.MoreOutputs...))
			if emitFetchRules {
				*file = append(*file, ninja.Build{
					Rule: "external_dep", Out: libraries, InImplicit: []string{"force_external"},
					Vars: ninja.Vars{{Key: "dep", Val: name}, {Key: "variant", Val: variant}, {Key: "platform", Val: opts.Platform.String()}},
				})
			}
			outputs = append(outputs, libraries...)
			continue
		}
		if resolved.Type == "header_only" || resolved.Type == "prebuilt_static" || resolved.Type == "prebuilt_shared" {
			continue
		}
		if len(sources) == 0 {
			return nil, fmt.Errorf("dependency %q has no source files; run 'clue deps fetch' before generating Ninja", name)
		}
		dependencyUsage, err := dependencyCompileUsage(ctx, dep, opts.Config, tc)
		if err != nil {
			return nil, fmt.Errorf("dependency %q: %w", name, err)
		}
		includes := append(slices.Clone(resolved.Includes), deps.IncludePath(dep, dep.CachePath(".")))
		resolved.SystemIncludes = append(slices.Clone(resolved.SystemIncludes), dependencyUsage.SystemIncludes...)
		defines := append(append(resolved.Defines, dependencyUsage.Defines...), variantConfig.Defines...)
		depTarget := config.Target{Name: name, Defines: defines}
		buildCfg := resolved.BuildFlags(variantConfig.Optimization)
		buildCfg.RawCompiler = append(slices.Clone(buildCfg.RawCompiler), dependencyUsage.CompilerFlags...)
		objectNames := plan.ObjectNames(sources)
		objects := make([]string, 0, len(sources))
		dependencyOutputs := externalDependencyOutputs(opts.Config, resolved.Depends, opts.BuildDir, variant, opts.Platform)
		sourcePaths := make([]string, 0, len(sources))
		for _, source := range sources {
			path := ninjaPathLocal(filepath.Join(depPath, source))
			if !fetchOutputs[path] {
				fetchOutputs[path] = true
				sourcePaths = append(sourcePaths, path)
			}
		}
		if emitFetchRules && len(sourcePaths) > 0 {
			*file = append(*file, ninja.Build{
				// One fetch at a time: targets of a dependency share its
				// checkout, and every fetch updates clue.lock.
				Rule: "fetch_dep", Out: sourcePaths, InImplicit: []string{"clue.cue"}, Pool: "fetch",
				// The target's configuration, which can have other dependencies than the host's.
				Vars: ninja.Vars{{Key: "dep", Val: name}, {Key: "platform", Val: opts.Platform.String()}},
			})
		}
		for _, source := range sources {
			srcPath := filepath.Join(depPath, source)
			objPath := depObjectPath(opts.BuildDir, variant, name, objectNames[source])
			compileIncludes := slices.Clone(includes)
			if tc.Name() == "msvc" {
				compileIncludes = append(compileIncludes, toolchainEnvironmentPaths(tc, "INCLUDE")...)
			}
			compileOpts := ninjaCompileOptions(plan.CompileOptions{
				Source: srcPath, Output: objPath, Includes: compileIncludes, Defines: depTarget.Defines,
				Flags: buildCfg, Std: resolved.Standard(source, opts.Config.Toolchain.Standard(source)), TargetType: resolved.Type,
				SystemIncludes: resolved.SystemIncludes,
				Platform:       opts.Platform, DependencyMode: plan.DependencyModeAll,
			})
			invocation, err := plan.Compile(tc, compileOpts)
			if err != nil {
				return nil, err
			}
			rule := "cc"
			if toolchain.IsCXXSource(source) {
				rule = "cxx"
			}
			statement := ninja.Build{
				Rule: rule, In: []string{ninjaPathLocal(srcPath)}, InImplicit: opts.includeInputs(srcPath, invocation.Arguments), InOrderOnly: dependencyOutputs, Out: []string{compileOpts.Output},
				Vars: ninja.Vars{{Key: "object", Val: compileOpts.Output}, {Key: "args", Val: ninjaResponseArguments(tc, invocation.Arguments)}},
			}
			if invocation.DependencyFile != "" {
				statement.Vars = append(statement.Vars, ninja.Var{Key: "depfile", Val: invocation.DependencyFile})
			}
			*file = append(*file, statement)
			objects = append(objects, compileOpts.Output)
		}

		rawOutput := dependencyOutputPath(opts.BuildDir, variant, dep, opts.Platform)
		output := ninjaPathLocal(rawOutput)
		if resolved.Type == "shared_library" {
			dependencyPlan, err := plan.ResolveDependencies(opts.Config, config.Target{Depends: resolved.Depends}, opts.BuildDir, variant, opts.Platform, external)
			if err != nil {
				return nil, err
			}
			dependencyInputs := ninjaArtifactPaths(dependencyPlan.Artifacts, opts.Platform)
			inputs := append(objects, dependencyInputs...)
			flags := buildCfg
			flags.RawLinker = append(slices.Clone(flags.RawLinker), dependencyUsage.LinkerFlags...)
			runtimeFlags, err := runtimeLibraryFlags(NinjaPath(rawOutput), dependencyPlan.SharedLibraryPaths, opts.Platform)
			if err != nil {
				return nil, err
			}
			flags.RawLinker = append(flags.RawLinker, runtimeFlags...)
			invocation := plan.LinkShared(tc, opts.Platform, plan.SharedLibraryOptions{
				Objects: ninjaArgumentPaths(inputs), Output: NinjaPath(rawOutput),
				LibPaths: ninjaMSVCLibraryPaths(tc), Flags: flags, SysLibs: append(slices.Clone(resolved.SysLibs), dependencyUsage.SysLibs...),
				UseCXX: sourcesUseCXX(sources),
			})
			rule := "link_shared_c"
			if sourcesUseCXX(sources) {
				rule = "link_shared"
			}
			statement := ninja.Build{
				Rule: rule, In: inputs, Out: []string{output},
				Vars: ninja.Vars{{Key: "args", Val: ninjaResponseArguments(tc, invocation.Arguments)}},
			}
			addImportLibraryOutput(&statement, invocation.ImportLibrary)
			*file = append(*file, statement)
		} else {
			invocation := plan.Archive(tc, plan.ArchiveOptions{
				Objects: ninjaArgumentPaths(objects), Output: NinjaPath(rawOutput),
			})
			*file = append(*file, ninja.Build{
				Rule: "ar", In: objects, Out: []string{output},
				Vars: ninja.Vars{{Key: "args", Val: ninjaResponseArguments(tc, invocation.Arguments)}},
			})
		}
		outputs = append(outputs, output)
	}
	return outputs, nil
}

func dependencyTargetType(dep deps.Dependency) string {
	if _, ok := dep.(*deps.PkgConfigDependency); ok {
		return "header_only"
	}
	if buildConfig := dep.InlineBuild(); buildConfig != nil && buildConfig.Type != "" {
		switch buildConfig.Type {
		case "prebuilt_static":
			return "static_library"
		case "prebuilt_shared":
			return "shared_library"
		case "external_static":
			return "static_library"
		case "external_shared":
			return "shared_library"
		default:
			return buildConfig.Type
		}
	}
	if resolved, err := deps.ResolveBuildConfig(dep, dep.CachePath(".")); err == nil && resolved.Type != "" {
		return resolved.Type
	}
	return "static_library"
}

func dependencyDepends(dep deps.Dependency) []string {
	if buildConfig := dep.InlineBuild(); buildConfig != nil {
		return buildConfig.Depends
	}
	resolved, _ := deps.ResolveBuildConfig(dep, dep.CachePath("."))
	return resolved.Depends
}

// dependencyLibraries returns the library files of a prebuilt or external
// dependency.
func dependencyLibraries(dep deps.Dependency) []string {
	buildConfig := dep.InlineBuild()
	if buildConfig == nil {
		return nil
	}
	libraries := make([]string, len(buildConfig.Libraries))
	for i, library := range buildConfig.Libraries {
		libraries[i] = filepath.Join(dep.CachePath("."), library)
	}
	return libraries
}

func dependencyOutputPath(buildDir, variant string, dep deps.Dependency, platform toolchain.Platform) string {
	if libraries := dependencyLibraries(dep); len(libraries) > 0 {
		return libraries[0]
	}
	if dependencyTargetType(dep) == "header_only" {
		return ""
	}
	name := deps.ArtifactName(dep.Name())
	return filepath.Join(buildDir, variant, "deps", plan.WorkName(name), "lib",
		outputNameForTarget(name, dependencyTargetType(dep), platform))
}

func dependencyCompileUsage(ctx context.Context, dep deps.Dependency, cfg *config.Config, tc toolchain.Toolchain) (deps.Usage, error) {
	var usage deps.Usage
	seen := make(map[string]bool)
	var visit func(deps.Dependency) error
	visit = func(current deps.Dependency) error {
		if seen[current.Name()] {
			return nil
		}
		seen[current.Name()] = true
		if pkg, ok := current.(*deps.PkgConfigDependency); ok {
			resolved, err := plan.ResolvePkgConfig(ctx, cfg, tc, pkg)
			if err != nil {
				return err
			}
			usage.Merge(resolved)
			return nil
		}
		resolved, _ := deps.ResolveBuildConfig(current, current.CachePath("."))
		// The dependency's own include root is added by the caller as -I.
		if current != dep {
			include, public := deps.ConsumerUsage(current, current.CachePath("."), resolved)
			if include != "" {
				usage.Merge(deps.Usage{SystemIncludes: []string{include}})
			}
			usage.Merge(public)
		}
		for _, name := range dependencyDepends(current) {
			if child, ok := cfg.Dependencies[name]; ok {
				if err := visit(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(dep); err != nil {
		return deps.Usage{}, err
	}
	return usage, nil
}

func resolveExternalDependencies(ctx context.Context, cfg *config.Config, tc toolchain.Toolchain, buildDir, variant string, platform toolchain.Platform) (map[string]plan.ExternalDependency, error) {
	resolved := make(map[string]plan.ExternalDependency, len(cfg.Dependencies))
	var roots []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Dependencies)) {
		dependency := cfg.Dependencies[name]
		if _, ok := dependency.(*deps.PkgConfigDependency); ok {
			continue
		}
		build, err := deps.ResolveBuildConfig(dependency, dependency.CachePath("."))
		if err != nil {
			return nil, fmt.Errorf("dependency %q: %w", name, err)
		}
		include, usage := deps.ConsumerUsage(dependency, dependency.CachePath("."), build)
		resolved[name] = plan.ExternalDependency{
			Name: name, Type: build.Type, Output: dependencyOutputPath(buildDir, variant, dependency, platform),
			MoreOutputs: moreLibraries(dependencyLibraries(dependency)),
			Include:     include, Usage: usage, Depends: build.Depends,
			RequiresCXX: sourcesUseCXX(build.Sources),
		}
		roots = append(roots, name)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Targets)) {
		target := cfg.Targets[name]
		roots = append(roots, target.Depends...)
	}
	seen := make(map[string]bool)
	var visit func(string) error
	visit = func(name string) error {
		if seen[name] {
			return nil
		}
		seen[name] = true
		if dependency, ok := resolved[name]; ok {
			for _, child := range dependency.Depends {
				if err := visit(child); err != nil {
					return err
				}
			}
			return nil
		}
		if target, ok := cfg.Targets[name]; ok {
			for _, child := range target.Depends {
				if err := visit(child); err != nil {
					return err
				}
			}
			return nil
		}
		dependency, ok := cfg.Dependencies[name]
		if !ok {
			return nil
		}
		pkg, ok := dependency.(*deps.PkgConfigDependency)
		if !ok {
			return nil
		}
		usage, err := plan.ResolvePkgConfig(ctx, cfg, tc, pkg)
		if err != nil {
			return fmt.Errorf("dependency %q: %w", name, err)
		}
		resolved[name] = plan.ExternalDependency{Name: name, Type: "pkg_config", Usage: usage}
		return nil
	}
	for _, name := range roots {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

// targetCustomOutputs returns the outputs of the custom targets that target
// depends on, directly or through other targets: a header generated for a
// library is included by its consumers' sources too.
func targetCustomOutputs(cfg *config.Config, target config.Target, buildDir, variant string, platform toolchain.Platform) []string {
	var outputs []string
	seen := make(map[string]bool)
	var visit func(config.Target)
	visit = func(current config.Target) {
		for _, name := range current.Depends {
			dependency, ok := cfg.Targets[name]
			if !ok || dependency.Host || seen[name] {
				continue
			}
			seen[name] = true
			if dependency.Type == "custom" {
				outputs = append(outputs, customOutputs(cfg, dependency, buildDir, variant, platform)...)
			}
			visit(dependency)
		}
	}
	visit(target)
	return outputs
}

// customOutputs returns a custom target's outputs for one variant. Placeholder
// errors are reported where the target itself is generated.
func customOutputs(cfg *config.Config, target config.Target, buildDir, variant string, platform toolchain.Platform) []string {
	expanded, err := plan.ExpandCustomTarget(cfg, target, buildDir, variant, platform)
	if err != nil {
		return target.Outputs
	}
	return expanded.Outputs
}

func targetDependencyOutputs(cfg *config.Config, target config.Target, buildDir, variant string, platform toolchain.Platform) []string {
	var outputs []string
	for _, name := range target.Depends {
		if dependency, ok := cfg.Targets[name]; ok {
			switch dependency.Type {
			case "custom":
				outputs = append(outputs, customOutputs(cfg, dependency, buildDir, variant, platform)...)
			case "interface_library":
				outputs = append(outputs, targetDependencyOutputs(cfg, dependency, buildDir, variant, platform)...)
			case "bundle":
				outputs = append(outputs, bundleOutputs(dependency, buildDir, variant, platform)...)
			default:
				if output, ok := plan.HostOutput(cfg, dependency, variant); ok {
					outputs = append(outputs, output)
					continue
				}
				outputs = append(outputs, plan.TargetOutput(dependency, buildDir, variant, platform))
			}
			continue
		}
		if dependency, ok := cfg.Dependencies[name]; ok {
			if output := dependencyOutputPath(buildDir, variant, dependency, platform); output != "" {
				outputs = append(outputs, output)
			}
		}
	}
	return outputs
}

func externalDependencyOutputs(cfg *config.Config, names []string, buildDir, variant string, platform toolchain.Platform) []string {
	var outputs []string
	for _, name := range names {
		if dep, ok := cfg.Dependencies[name]; ok {
			if output := dependencyOutputPath(buildDir, variant, dep, platform); output != "" {
				outputs = append(outputs, ninjaPathLocal(output))
			}
			for _, library := range moreLibraries(dependencyLibraries(dep)) {
				outputs = append(outputs, ninjaPathLocal(library))
			}
		}
	}
	return outputs
}

// moreLibraries returns the libraries after the first.
func moreLibraries(libraries []string) []string {
	if len(libraries) < 2 {
		return nil
	}
	return libraries[1:]
}
