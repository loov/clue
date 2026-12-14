package build

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/loov/clue/internal/cache"
	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/deps"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/toolchain"
)

// DepBuildOptions holds options for building a dependency
type depBuildOptions struct {
	Variant      string             // Build variant (e.g., "debug", "release")
	Platform     toolchain.Platform // Target platform
	BuildDir     string             // Build output root (default: ".build")
	Std          string             // Project language standard
	CStd         string             // C language standard
	CXXStd       string             // C++ language standard
	Optimization string             // Active variant optimization
	Defines      []string           // Active variant defines
	Verbosity    Verbosity          // Verbosity level (quiet/normal/verbose)
	ForceRebuild bool               // Force dependency sources to rebuild
}

// DepBuildResult holds the result of building a dependency
type depBuildResult struct {
	Name    string // Dependency name
	Type    string // Built, header-only, or prebuilt library type
	LibPath string // Path to built library
	// MoreLibPaths are a prebuilt or external dependency's libraries after
	// LibPath.
	MoreLibPaths []string
	IncludePath  string        // Path to include headers
	Depends      []string      // Other external dependencies
	Usage        deps.Usage    // Compile and link metadata for consumers
	SourceCount  int           // Number of source files compiled
	Duration     time.Duration // Time taken to build
	RequiresCXX  bool          // Link consumers with the C++ driver
}

// DepBuilder builds individual dependencies
type depBuilder struct {
	compiler  *compiler
	linker    *linker
	toolchain toolchain.Toolchain
	verbosity Verbosity
	cache     *cache.Manager
	parallel  *parallelCompiler // compiles dependency sources concurrently when set
}

// NewDepBuilder creates a new dependency builder
func newDepBuilder(compiler *compiler, linker *linker, toolchain toolchain.Toolchain, verbosity Verbosity) *depBuilder {
	return &depBuilder{
		compiler:  compiler,
		linker:    linker,
		toolchain: toolchain,
		verbosity: verbosity,
	}
}

// BuildDep builds a single dependency library.
func (db *depBuilder) BuildDep(ctx context.Context, dep deps.Dependency, sourcePath string, opts depBuildOptions, builtDeps map[string]*depBuildResult) (*depBuildResult, error) {
	start := time.Now()

	// Determine sources, includes, and defines
	cfg, err := db.determineConfig(dep, sourcePath, builtDeps)
	if err != nil {
		return nil, err
	}
	includePath, usage := deps.ConsumerUsage(dep, sourcePath, *cfg)
	if cfg.Type == "header_only" {
		return &depBuildResult{
			Name: dep.Name(), Type: cfg.Type, IncludePath: includePath, Usage: usage,
			Depends: cfg.Depends, Duration: time.Since(start),
		}, nil
	}
	if cfg.Type == "prebuilt_static" || cfg.Type == "prebuilt_shared" {
		libraries, err := libraryFiles(sourcePath, cfg.Libraries, "prebuilt library %q")
		if err != nil {
			return nil, err
		}
		return &depBuildResult{
			Name: dep.Name(), Type: cfg.Type, LibPath: libraries[0], MoreLibPaths: libraries[1:],
			IncludePath: includePath, Usage: usage, Depends: cfg.Depends, Duration: time.Since(start),
		}, nil
	}
	if cfg.Type == "external_static" || cfg.Type == "external_shared" {
		executorConfig := executorConfig{StreamOutput: true, WorkDir: sourcePath}
		if db.compiler != nil {
			executorConfig = db.compiler.executor.config
			executorConfig.WorkDir = sourcePath
		}
		executor := newExecutor(executorConfig)
		// The commands may write headers that were checked before they ran.
		defer db.cache.ForgetStats()
		for _, command := range cfg.Commands {
			result, err := executor.RunCommand(ctx, command[0], command[1:]...)
			if err != nil {
				if result != nil && result.Stderr != "" {
					return nil, fmt.Errorf("external build command %q failed: %w: %s", command[0], err, strings.TrimSpace(result.Stderr))
				}
				return nil, fmt.Errorf("external build command %q failed: %w", command[0], err)
			}
		}
		libraries, err := libraryFiles(sourcePath, cfg.Libraries, "external build output %q")
		if err != nil {
			return nil, err
		}
		return &depBuildResult{
			Name: dep.Name(), Type: cfg.Type, LibPath: libraries[0], MoreLibPaths: libraries[1:],
			IncludePath: includePath, Usage: usage, Depends: cfg.Depends, Duration: time.Since(start),
		}, nil
	}

	if len(cfg.Sources) == 0 {
		return nil, fmt.Errorf("dependency %q has no sources to build", dep.Name())
	}

	// Print progress (collapsed output)
	if opts.Verbosity == VerbosityNormal {
		fmt.Printf("  Building %s [%d files]\n", dep.Name(), len(cfg.Sources))
	}

	// Create output directories
	artifactName := deps.ArtifactName(dep.Name())
	objDir := filepath.Join(opts.BuildDir, opts.Variant, "deps", artifactName, "obj")
	libDir := filepath.Join(opts.BuildDir, opts.Variant, "deps", artifactName, "lib")

	if err := os.MkdirAll(objDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create object directory: %w", err)
	}
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create library directory: %w", err)
	}

	// Determine include path for compilation
	compilationIncludes := append(cfg.Includes, deps.IncludePath(dep, sourcePath))
	includeInputs := slices.Concat(compilationIncludes, cfg.SystemIncludes)
	buildFlags := cfg.BuildFlags(opts.Optimization)

	// Compile each source file to object file.
	var objectFiles []string
	requiresCXX := false
	objectNames := plan.ObjectNames(cfg.Sources)
	type pending struct {
		opts   plan.CompileOptions
		inputs []string
		tool   string
	}
	var toCompile []pending
	for _, src := range cfg.Sources {
		requiresCXX = requiresCXX || toolchain.IsCXXSource(src)
		absPath := filepath.Join(sourcePath, src)
		objPath := filepath.Join(objDir, objectNames[src])
		objectFiles = append(objectFiles, objPath)

		compileOpts := plan.CompileOptions{
			Source:         absPath,
			Output:         objPath,
			Includes:       compilationIncludes,
			Defines:        append(slices.Clone(cfg.Defines), opts.Defines...),
			SystemIncludes: cfg.SystemIncludes,
			Flags:          buildFlags,
			Std:            cfg.Standard(absPath, config.Toolchain{Std: opts.Std, CStd: opts.CStd, CXXStd: opts.CXXStd}.Standard(absPath)),
			TargetType:     cfg.Type,
			Platform:       opts.Platform,
		}
		invocation, err := plan.Compile(db.toolchain, compileOpts)
		if err != nil {
			return nil, err
		}
		compilerPath := toolIdentityPath(db.toolchain, invocation.Tool)
		cacheInputs := db.compiler.cacheInputs(compileOpts)
		if db.cache != nil {
			needsRebuild, _, _ := db.cache.NeedsRebuild(
				absPath, objPath, cacheInputs, includeInputs, compilerPath, opts.ForceRebuild,
			)
			if !needsRebuild {
				continue
			}
			db.cache.InvalidateObject(objPath)
		}
		toCompile = append(toCompile, pending{opts: compileOpts, inputs: cacheInputs, tool: compilerPath})
	}
	store := func(p pending, depFile string) {
		if db.cache == nil {
			return
		}
		if err := db.cache.StoreResult(p.opts.Source, p.opts.Output, depFile, p.inputs, includeInputs, p.tool); err != nil && opts.Verbosity == VerbosityVerbose {
			fmt.Printf("    Warning: failed to cache %s: %v\n", p.opts.Source, err)
		}
	}
	if db.parallel != nil && len(toCompile) > 0 {
		batch := make([]plan.CompileOptions, len(toCompile))
		bySource := make(map[string]pending, len(toCompile))
		for index, p := range toCompile {
			batch[index] = p.opts
			bySource[p.opts.Source] = p
		}
		results, err := db.parallel.CompileParallel(ctx, batch)
		for _, result := range results {
			if result.Error == nil {
				store(bySource[result.Source], result.DepFile)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("failed to compile dependency %q: %w", dep.Name(), err)
		}
	} else {
		for _, p := range toCompile {
			if opts.Verbosity == VerbosityVerbose {
				fmt.Printf("    Compiling %s\n", p.opts.Source)
			}
			result, err := db.compiler.CompileSource(ctx, p.opts)
			if err != nil {
				return nil, fmt.Errorf("failed to compile %s: %w", p.opts.Source, err)
			}
			store(p, result.DepFile)
		}
	}

	libName := plan.StaticLibraryName(artifactName, opts.Platform)
	if cfg.Type == "shared_library" {
		libName = plan.SharedLibraryName(artifactName, opts.Platform)
	}
	libPath := filepath.Join(libDir, libName)
	var dependencyArtifacts []string

	if cfg.Type == "shared_library" {
		var libPaths, libs, linkFiles []string
		seen := make(map[string]bool)
		var addLibrary func(string)
		addLibrary = func(name string) {
			if seen[name] {
				return
			}
			seen[name] = true
			if result, ok := builtDeps[name]; ok {
				if result.LibPath == "" {
					for _, child := range result.Depends {
						addLibrary(child)
					}
					return
				}
				dependencyArtifacts = append(dependencyArtifacts, result.LibPath)
				dependencyArtifacts = append(dependencyArtifacts, result.MoreLibPaths...)
				if result.Type == "prebuilt_static" || result.Type == "prebuilt_shared" ||
					result.Type == "external_static" || result.Type == "external_shared" {
					linkFiles = append(linkFiles, result.LibPath)
					linkFiles = append(linkFiles, result.MoreLibPaths...)
				} else {
					libPaths = append(libPaths, filepath.Dir(result.LibPath))
					libs = append(libs, deps.ArtifactName(result.Name))
				}
				for _, child := range result.Depends {
					addLibrary(child)
				}
			}
		}
		for _, name := range cfg.Depends {
			addLibrary(name)
			if dependency := builtDeps[name]; dependency != nil {
				requiresCXX = requiresCXX || dependency.RequiresCXX
			}
		}
		linkOpts := plan.SharedLibraryOptions{
			Objects: append(objectFiles, linkFiles...), Output: libPath, LibPaths: libPaths, Libs: libs,
			Flags: buildFlags, SysLibs: cfg.SysLibs, UseCXX: requiresCXX,
		}
		linkInvocation := plan.LinkShared(db.toolchain, opts.Platform, linkOpts)
		fingerprint, fingerprintErr := linkFingerprint(db.cache, db.toolchain, linkInvocation.Tool, linkOpts, append(objectFiles, dependencyArtifacts...))
		if fingerprintErr != nil {
			return nil, fingerprintErr
		}
		stamp := outputStamp{db.cache, libPath + ".clue-link", fingerprint, []string{libPath}}
		if opts.ForceRebuild || !stamp.current() {
			_, err = db.linker.LinkSharedLibrary(ctx, linkOpts)
			if err == nil {
				if cacheErr := stamp.save(); cacheErr != nil && opts.Verbosity == VerbosityVerbose {
					fmt.Printf("    Warning: failed to cache link result: %v\n", cacheErr)
				}
			}
		}
	} else {
		archiveOpts := plan.ArchiveOptions{Objects: objectFiles, Output: libPath}
		archiveInvocation := plan.Archive(db.toolchain, archiveOpts)
		fingerprint, fingerprintErr := linkFingerprint(db.cache, db.toolchain, archiveInvocation.Tool, archiveOpts, objectFiles)
		if fingerprintErr != nil {
			return nil, fingerprintErr
		}
		stamp := outputStamp{db.cache, libPath + ".clue-link", fingerprint, []string{libPath}}
		if opts.ForceRebuild || !stamp.current() {
			_, err = db.linker.CreateStaticLibrary(ctx, archiveOpts)
			if err == nil {
				if cacheErr := stamp.save(); cacheErr != nil && opts.Verbosity == VerbosityVerbose {
					fmt.Printf("    Warning: failed to cache archive result: %v\n", cacheErr)
				}
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create %s: %w", cfg.Type, err)
	}

	return &depBuildResult{
		Name:        dep.Name(),
		Type:        cfg.Type,
		LibPath:     libPath,
		IncludePath: includePath,
		Usage:       usage,
		Depends:     cfg.Depends,
		SourceCount: len(cfg.Sources),
		Duration:    time.Since(start),
		RequiresCXX: requiresCXX,
	}, nil
}

// determineConfig determines sources, includes, and defines for a dependency
func (db *depBuilder) determineConfig(dep deps.Dependency, sourcePath string, builtDeps map[string]*depBuildResult) (*deps.BuildConfig, error) {
	cfg, err := deps.ResolveBuildConfig(dep, sourcePath)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var addUsage func(string)
	addUsage = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		builtDep := builtDeps[name]
		if builtDep == nil {
			return
		}
		usage := deps.Usage{SystemIncludes: cfg.SystemIncludes, Defines: cfg.Defines, CompilerFlags: cfg.Flags.RawCompiler, LinkerFlags: cfg.Flags.RawLinker, SysLibs: cfg.SysLibs}
		if builtDep.IncludePath != "" {
			usage.Merge(deps.Usage{SystemIncludes: []string{builtDep.IncludePath}})
		}
		usage.Merge(builtDep.Usage)
		cfg.SystemIncludes, cfg.Defines, cfg.SysLibs = usage.SystemIncludes, usage.Defines, usage.SysLibs
		cfg.Flags.RawCompiler, cfg.Flags.RawLinker = usage.CompilerFlags, usage.LinkerFlags
		for _, child := range builtDep.Depends {
			addUsage(child)
		}
	}
	for _, name := range cfg.Depends {
		addUsage(name)
	}
	return &cfg, nil
}

// libraryFiles returns the absolute paths of a dependency's library files,
// failing when one is missing or not a regular file; describe names a file in
// the error, as in "prebuilt library %q".
func libraryFiles(sourcePath string, libraries []string, describe string) ([]string, error) {
	paths := make([]string, len(libraries))
	for i, library := range libraries {
		path := filepath.Join(sourcePath, library)
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf(describe+": %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf(describe+" is not a regular file", path)
		}
		paths[i] = path
	}
	return paths, nil
}
