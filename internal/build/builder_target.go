package build

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/loov/clue/internal/cache"
	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/plan"
)

// BuildTarget builds a single target
func (b *Builder) buildTarget(ctx context.Context, opts Options, target config.Target, progress *progress) (*TargetResult, error) {
	// A task runs only with clue run, after its dependencies are built.
	if target.Type == "task" || target.Type == "interface_library" && len(target.HeaderUnits) == 0 {
		return &TargetResult{Name: target.Name, Type: target.Type, Success: true}, nil
	}
	if target.Type == "custom" {
		return b.buildCustomTarget(ctx, opts, target)
	}
	start := time.Now()
	var err error
	target, err = plan.PrepareUnityTarget(target, opts.BuildDir, opts.Variant)
	if err != nil {
		return nil, err
	}

	targetPlan, err := plan.ForTarget(opts.Config, target, opts.Config.ActiveVariant, opts.BuildDir, opts.Variant, b.target)
	if err != nil {
		return nil, err
	}
	target = targetPlan.Target
	objDir, outputPath := targetPlan.ObjectDir, targetPlan.Output
	dependencyPlan, err := b.resolveDependencies(opts, target)
	if err != nil {
		return nil, err
	}

	// Create directories
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create object directory: %w", err)
	}

	// Build configuration from the shared plan.
	buildCfg, usage := targetPlan.Flags, targetPlan.Usage

	includes := target.Includes
	target.SystemIncludes = append(slices.Clone(target.SystemIncludes), dependencyPlan.Usage.SystemIncludes...)
	defines := append(append([]string(nil), target.Defines...), dependencyPlan.Usage.Defines...)
	buildCfg.RawCompiler = append(buildCfg.RawCompiler, dependencyPlan.Usage.CompilerFlags...)

	// Module compilation setup
	b.modulesMu.Lock()
	if b.targetModuleOutputs == nil {
		b.targetModuleOutputs = make(map[string]map[string]string)
	}
	moduleOutputs := maps.Clone(b.targetModuleOutputs)
	b.modulesMu.Unlock()
	dependencyModules, err := plan.DependencyModuleOutputs(opts.Config, target, moduleOutputs)
	if err != nil {
		return nil, err
	}
	bmiDir := filepath.Join(opts.BuildDir, opts.Variant, target.Name, "modules")
	headerOutputs := plan.HeaderUnitOutputs(b.toolchain, target.HeaderUnits, bmiDir)
	availableModules := make(map[string]string, len(dependencyModules)+len(headerOutputs))
	maps.Copy(availableModules, dependencyModules)
	for name, output := range headerOutputs {
		if _, exists := availableModules[name]; exists {
			return nil, fmt.Errorf("header unit %q is also provided by a dependency target", name)
		}
		availableModules[name] = output
	}
	modules, err := plan.ResolveModules(b.toolchain, target.Sources, bmiDir, availableModules)
	if err != nil {
		return nil, fmt.Errorf("module dependency scan failed: %w", err)
	}
	providedModules := modules.ProvidedModules()
	maps.Copy(providedModules, headerOutputs)

	if modules.ModuleSourceCount() > 0 || len(target.HeaderUnits) > 0 {
		if opts.Verbosity == VerbosityVerbose {
			fmt.Printf("Detected %d module source(s)\n", modules.ModuleSourceCount())
		}

		if opts.Verbosity == VerbosityVerbose {
			fmt.Printf("Module compilation order: %v\n", modules.CompilationOrder())
		}

		// Create BMI directory
		if err := os.MkdirAll(bmiDir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create BMI directory: %w", err)
		}
		builtHeaderUnits := make(map[string]string, len(dependencyModules)+len(target.HeaderUnits))
		maps.Copy(builtHeaderUnits, dependencyModules)
		for _, unit := range target.HeaderUnits {
			name := plan.HeaderUnitName(unit.Name, unit.System)
			if opts.Verbosity == VerbosityVerbose {
				fmt.Printf("Compiling header unit: %s\n", name)
			}
			if err := b.compiler.CompileHeaderUnit(ctx, plan.HeaderUnitOptions{
				Source: unit.Path, Name: name, System: unit.System, Output: headerOutputs[name],
				Includes: includes, SystemIncludes: target.SystemIncludes, Defines: defines,
				Flags: buildCfg, Std: config.CompileStandard(opts.Config.Toolchain, target, usage, "module.cppm"),
				ModuleFiles: builtHeaderUnits, ModuleMapper: modules.MapperPath(),
			}); err != nil {
				return nil, err
			}
			builtHeaderUnits[name] = headerOutputs[name]
		}
	}

	var toCompile []plan.CompileOptions
	var objectFiles []string
	var cachedCount int
	type sourceCacheInputs struct {
		flags        []string
		compilerPath string
	}
	cacheInputs := make(map[string]sourceCacheInputs, len(target.Sources))
	includeInputs := append(append([]string(nil), includes...), target.SystemIncludes...)

	sourcePlans := make(map[string]plan.Source, len(targetPlan.Sources))
	for _, source := range targetPlan.Sources {
		sourcePlans[source.Source] = source
	}
	compile := func(batch []plan.CompileOptions) error {
		results, err := b.parallelCompiler.CompileParallel(ctx, batch)
		for _, result := range results {
			if result.Error != nil {
				continue
			}
			progress.built.Add(1)
			inputs := cacheInputs[result.Source]
			cacheErr := b.cacheManager.StoreResult(result.Source, result.Object, result.DepFile, inputs.flags, includeInputs, inputs.compilerPath)
			if cacheErr != nil && opts.Verbosity == VerbosityVerbose {
				fmt.Printf("  Warning: failed to cache result: %v\n", cacheErr)
			}
		}
		return err
	}

	var compileErr error
	for _, source := range modules.CompilationOrder() {
		sourcePlan := sourcePlans[source]
		if sourcePlan.InOutput(target.Type) {
			objectFiles = append(objectFiles, sourcePlan.Object)
		}
		objPath := sourcePlan.Object
		compileOpts := plan.CompileOptions{
			Source:         source,
			Output:         objPath,
			Includes:       includes,
			SystemIncludes: target.SystemIncludes,
			Defines:        defines,
			Flags:          plan.WithSourceFlags(buildCfg, sourcePlan),
			Std:            sourcePlan.Standard,
			TargetType:     target.Type,
			Platform:       b.target,
		}
		compileOpts = modules.ForSource(source, compileOpts)
		invocation, err := plan.Compile(b.toolchain, compileOpts)
		if err != nil {
			return nil, err
		}
		compilerPath := toolIdentityPath(b.toolchain, invocation.Tool)
		inputs := b.compiler.cacheInputs(compileOpts)
		cacheInputs[source] = sourceCacheInputs{flags: inputs, compilerPath: compilerPath}

		needsRebuild, reason, changedFile := b.cacheManager.NeedsRebuild(
			source, objPath, inputs, includeInputs, compilerPath, opts.ForceRebuild,
		)
		if !needsRebuild && compileOpts.ModuleOutput != "" {
			if _, err := os.Stat(compileOpts.ModuleOutput); err != nil {
				needsRebuild = true
				reason = cache.ReasonObjectMissing
			}
		}

		if !needsRebuild {
			progress.Skip(target.Name, source, reason)
			cachedCount++
			continue
		}

		if opts.Verbosity == VerbosityVerbose && changedFile != "" {
			fmt.Printf("  Will compile: %s (reason: %s, changed: %s)\n", source, reason, changedFile)
		}

		b.cacheManager.InvalidateObject(objPath)
		// Build providers before hashing their module files for importers.
		if compileOpts.ModuleOutput != "" {
			if err := compile([]plan.CompileOptions{compileOpts}); err != nil {
				compileErr = errors.Join(compileErr, err)
				if !opts.KeepGoing {
					break
				}
			}
		} else {
			toCompile = append(toCompile, compileOpts)
		}
	}
	if compileErr == nil || opts.KeepGoing {
		compileErr = errors.Join(compileErr, compile(toCompile))
	}
	if compileErr != nil {
		return &TargetResult{
			Name: target.Name, Type: target.Type, Output: outputPath,
			Sources: len(target.Sources), Duration: time.Since(start), Success: false,
		}, compileErr
	}

	switch target.Type {
	case "interface_library":
		// Header units are the only outputs of an interface library.
		outputPath = ""
	case "executable":
		runtimeFlags, err := plan.RuntimeLibraryFlags(outputPath, dependencyPlan.SharedLibraryPaths, b.target)
		if err != nil {
			return nil, err
		}
		buildCfg.RawLinker = append(buildCfg.RawLinker, dependencyPlan.Usage.LinkerFlags...)
		buildCfg.RawLinker = append(buildCfg.RawLinker, runtimeFlags...)
		exportFlags, err := b.exportFlags(target, objDir)
		if err != nil {
			return nil, err
		}
		buildCfg.RawLinker = append(buildCfg.RawLinker, exportFlags...)

		useCXX := dependencyPlan.UsesCXX
		linkOpts := plan.LinkOptions{
			Objects:  linkObjects(b, objectFiles, dependencyPlan),
			Output:   outputPath,
			SysLibs:  append(append(append([]string(nil), target.SysLibs...), usage.SysLibs...), dependencyPlan.SystemLibraries...),
			LibPaths: dependencyPlan.LibraryPaths,
			Libs:     dependencyPlan.Libraries,
			Flags:    buildCfg,
			UseCXX:   useCXX,
		}
		linkInvocation := plan.Link(b.toolchain, b.target, linkOpts)
		fingerprint, err := linkFingerprint(b.cacheManager, b.toolchain, linkInvocation.Tool, linkOpts, append(objectFiles, dependencyArtifactPaths(dependencyPlan)...))
		if err != nil {
			return nil, err
		}
		stamp := outputStamp{b.cacheManager, outputPath + ".clue-link", fingerprint, []string{outputPath}}
		if !opts.ForceRebuild && stamp.current() {
			break
		}
		progress.Linking(target.Name)

		_, err = b.linker.LinkExecutable(ctx, linkOpts)
		if err != nil {
			return &TargetResult{
				Name:     target.Name,
				Type:     target.Type,
				Output:   outputPath,
				Sources:  len(target.Sources),
				Duration: time.Since(start),
				Success:  false,
			}, err
		}
		if err := stamp.save(); err != nil && opts.Verbosity == VerbosityVerbose {
			fmt.Printf("  Warning: failed to cache link result: %v\n", err)
		}

	case "static_library":
		archiveOpts := plan.ArchiveOptions{
			Objects: objectFiles,
			Output:  outputPath,
		}
		archiveInvocation := plan.Archive(b.toolchain, archiveOpts)
		fingerprint, err := linkFingerprint(b.cacheManager, b.toolchain, archiveInvocation.Tool, archiveOpts, objectFiles)
		if err != nil {
			return nil, err
		}
		stamp := outputStamp{b.cacheManager, outputPath + ".clue-link", fingerprint, []string{outputPath}}
		if !opts.ForceRebuild && stamp.current() {
			break
		}
		progress.Archiving(target.Name)

		_, err = b.linker.CreateStaticLibrary(ctx, archiveOpts)
		if err != nil {
			return &TargetResult{
				Name:     target.Name,
				Type:     target.Type,
				Output:   outputPath,
				Sources:  len(target.Sources),
				Duration: time.Since(start),
				Success:  false,
			}, err
		}
		if err := stamp.save(); err != nil && opts.Verbosity == VerbosityVerbose {
			fmt.Printf("  Warning: failed to cache archive result: %v\n", err)
		}

	case "shared_library", "bundle":
		runtimeOutput := outputPath
		if target.Type == "bundle" {
			runtimeOutput = plan.BundleLayout(target, opts.BuildDir, opts.Variant, b.target).Binary
		}
		runtimeFlags, err := plan.RuntimeLibraryFlags(runtimeOutput, dependencyPlan.SharedLibraryPaths, b.target)
		if err != nil {
			return nil, err
		}
		buildCfg.RawLinker = append(buildCfg.RawLinker, dependencyPlan.Usage.LinkerFlags...)
		buildCfg.RawLinker = append(buildCfg.RawLinker, runtimeFlags...)
		exportFlags, err := b.exportFlags(target, objDir)
		if err != nil {
			return nil, err
		}
		buildCfg.RawLinker = append(buildCfg.RawLinker, exportFlags...)

		useCXX := dependencyPlan.UsesCXX
		objects, libraries := linkObjects(b, objectFiles, dependencyPlan), dependencyPlan.Libraries
		if len(objectFiles) == 0 {
			// Zig runs the system linker for a link without input files, which
			// cannot link for other platforms. Pass all libraries as files so
			// static and shared dependencies keep their link order.
			libraries = nil
			for _, artifact := range dependencyPlan.LibraryArtifacts {
				objects = append(objects, plan.LinkInputPath(artifact.Path, artifact.Type, b.target))
			}
		}
		sharedOpts := plan.SharedLibraryOptions{
			Objects:  objects,
			Output:   outputPath,
			SysLibs:  append(append(append([]string(nil), target.SysLibs...), usage.SysLibs...), dependencyPlan.SystemLibraries...),
			LibPaths: dependencyPlan.LibraryPaths,
			Libs:     libraries,
			Flags:    buildCfg,
			UseCXX:   useCXX,
			Bundle:   target.Type == "bundle",
		}
		if target.Type == "bundle" {
			// Nothing links against a plugin: keep its import library out of dist/.
			sharedOpts.ImportLibrary = filepath.Join(objDir, target.Name+".lib")
		}
		linkInvocation := plan.LinkShared(b.toolchain, b.target, sharedOpts)
		fingerprint, err := linkFingerprint(b.cacheManager, b.toolchain, linkInvocation.Tool, sharedOpts, append(objectFiles, dependencyArtifactPaths(dependencyPlan)...))
		if err != nil {
			return nil, err
		}
		linkStamp := outputPath
		if target.Type == "bundle" {
			// Keep the record out of the bundle's directory, such as dist/.
			linkStamp = filepath.Join(objDir, "link")
		}
		stamp := outputStamp{b.cacheManager, linkStamp + ".clue-link", fingerprint, []string{outputPath}}
		if !opts.ForceRebuild && stamp.current() {
			if target.Type == "bundle" {
				if err := b.finishBundle(ctx, opts, target, fingerprint); err != nil {
					return nil, err
				}
			}
			break
		}
		progress.Linking(target.Name)

		_, err = b.linker.LinkSharedLibrary(ctx, sharedOpts)
		if err != nil {
			return &TargetResult{
				Name:     target.Name,
				Type:     target.Type,
				Output:   outputPath,
				Sources:  len(target.Sources),
				Duration: time.Since(start),
				Success:  false,
			}, err
		}
		if err := stamp.save(); err != nil && opts.Verbosity == VerbosityVerbose {
			fmt.Printf("  Warning: failed to cache link result: %v\n", err)
		}
		if target.Type == "bundle" {
			if err := b.finishBundle(ctx, opts, target, fingerprint); err != nil {
				return nil, err
			}
		}

	default:
		return nil, fmt.Errorf("unsupported target type: %s", target.Type)
	}

	duration := time.Since(start)

	b.modulesMu.Lock()
	b.targetModuleOutputs[target.Name] = providedModules
	b.modulesMu.Unlock()
	if outputPath != "" {
		progress.Complete(outputPath, len(target.Sources), cachedCount, duration)
	}

	return &TargetResult{
		Name:     target.Name,
		Type:     target.Type,
		Output:   outputPath,
		Sources:  len(target.Sources),
		Duration: duration,
		Success:  true,
	}, nil
}

// linkObjects returns the object and library arguments of a link: the
// target's objects, completely linked archives and prebuilt libraries.
// Whole archives act as objects, so they go first: GNU ld resolves their
// references only from the libraries that follow them.
func linkObjects(b *Builder, objects []string, dependencies plan.Dependencies) []string {
	result := append(slices.Clone(objects), plan.WholeArchiveArguments(b.toolchain, b.target, dependencies.WholeArchives)...)
	return append(result, dependencies.LinkFiles...)
}

// exportFlags returns the linker flags for the target's exports, writing the
// version script they need on ELF platforms.
func (b *Builder) exportFlags(target config.Target, objDir string) ([]string, error) {
	if len(target.Exports) == 0 {
		return nil, nil
	}
	script := filepath.Join(objDir, "exports.map")
	flags := plan.ExportArguments(b.toolchain, b.target, target.Exports, script)
	if slices.ContainsFunc(flags, func(flag string) bool { return strings.HasPrefix(flag, "-Wl,--version-script=") }) {
		if err := os.WriteFile(script, []byte(plan.VersionScript(target.Exports)), 0o644); err != nil {
			return nil, fmt.Errorf("writing export list: %w", err)
		}
	}
	return flags, nil
}
