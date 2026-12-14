// Package generate writes Ninja and compilation-database integration files.
package generate

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/Duncaen/go-ninja"

	"github.com/loov/clue/internal/cache"
	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/deps"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/toolchain"
)

// NinjaOptions holds options for generating build.ninja
type NinjaOptions struct {
	Config     *config.Config
	Variants   []string           // Variants to include (e.g., ["debug", "release"])
	BuildDir   string             // e.g., ".build"
	OutputPath string             // Output file path (default: build.ninja)
	Toolchain  string             // "clang" or "gcc"
	Platform   toolchain.Platform // Target platform
	Clue       string             // clue executable the build calls (default: this one)
	// Regenerate are the clue arguments that write OutputPath again; when
	// set, ninja reruns them once a file the configuration uses changes.
	Regenerate  []string
	environment []string
	regenInputs map[string]bool // files and directories affecting include resolution
	generated   map[string]bool // extra outputs of the regeneration rule, shared across variants
}

// Depfiles only name the headers the compiler found. Adding a file in
// an earlier include directory can change that choice.
func (opts NinjaOptions) includeInputs(source string, args []string) []string {
	paths := cache.CompilerIncludePaths(args, opts.environment)
	files, roots := paths.SearchInputs(source)
	if opts.regenInputs != nil {
		for _, file := range files {
			opts.regenInputs[file] = true
		}
	}
	var dirs []string
	for _, root := range slices.Concat(paths.Quote, paths.Common, roots) {
		dir, _, err := cache.IncludeDirectory(root)
		if err != nil || (dir != filepath.Clean(root) && len(opts.Regenerate) == 0) {
			continue
		}
		if opts.regenInputs != nil {
			opts.regenInputs[dir] = true
		}
		if !slices.Contains(dirs, NinjaPath(dir)) {
			dirs = append(dirs, NinjaPath(dir))
		}
	}
	return dirs
}

// Ninja creates a build.ninja file for the project
func Ninja(ctx context.Context, opts NinjaOptions) error {
	if opts.OutputPath == "" {
		opts.OutputPath = "build.ninja"
	}
	var buf bytes.Buffer
	if err := WriteNinjaTo(ctx, &buf, opts); err != nil {
		return err
	}
	return writeIfChanged(opts.OutputPath, buf.Bytes())
}

// generateVariantBuilds generates build statements for a single variant
func generateVariantBuilds(ctx context.Context, file *ninja.File, opts NinjaOptions, variant string, variantConfig config.Variant, targetOrder []string, tc toolchain.Toolchain, emitSharedRules bool) ([]string, error) {
	if err := plan.CheckOutputs(opts.Config, nil, opts.BuildDir, variant, opts.Platform); err != nil {
		return nil, err
	}
	external, err := resolveExternalDependencies(ctx, opts.Config, tc, opts.BuildDir, variant, opts.Platform)
	if err != nil {
		return nil, err
	}
	outputs, err := generateDependencyBuilds(ctx, file, opts, variant, variantConfig, tc, emitSharedRules, external)
	if err != nil {
		return nil, err
	}

	targetModules := make(map[string]map[string]string)
	for _, targetName := range targetOrder {
		target, exists := opts.Config.Targets[targetName]
		if !exists {
			continue
		}

		// Generate build statements for this target
		targetOutputs, err := generateTargetBuilds(file, opts, variant, variantConfig, target, tc, emitSharedRules, targetModules, external)
		if err != nil {
			return nil, err
		}
		// The variant's phony target builds what clue build builds; the
		// edges of optional targets remain for those that need them.
		if !target.Optional {
			outputs = append(outputs, targetOutputs...)
		}
	}

	return outputs, nil
}

// writeIfChanged writes content to file only if it differs from existing content
func writeIfChanged(path string, content []byte) error {
	existing, err := os.ReadFile(path)
	if err == nil && bytes.Equal(existing, content) {
		return nil // No change needed
	}

	return os.WriteFile(path, content, 0o644)
}

// WriteNinjaTo writes Ninja file content to a writer (for testing)
func WriteNinjaTo(ctx context.Context, w io.Writer, opts NinjaOptions) error {
	// Set defaults
	if opts.BuildDir == "" {
		opts.BuildDir = ".build"
	}
	if opts.Toolchain == "" {
		opts.Toolchain = opts.Config.Toolchain.Compiler
	}
	if opts.Platform.OS == "" {
		opts.Platform = toolchain.HostPlatform()
	}
	if len(opts.Variants) == 0 {
		for name := range opts.Config.Variants {
			opts.Variants = append(opts.Variants, name)
		}
		if len(opts.Variants) == 0 {
			opts.Variants = []string{config.UnnamedVariant}
		}
		slices.Sort(opts.Variants)
	}

	if err := config.ExpandTargetGlobs(opts.Config); err != nil {
		return fmt.Errorf("%w (run 'clue deps fetch' before generating)", err)
	}

	// Discover toolchain
	tc, err := configuredToolchain(opts.Config.Toolchain, opts.Toolchain, opts.Platform)
	if err != nil {
		return err
	}
	if err := plan.ResolveStdModules(ctx, tc, opts.Config); err != nil {
		return err
	}

	opts.environment = toolchain.CompilerEnvironment(tc)
	opts.regenInputs = make(map[string]bool)
	file := ninja.File{}

	// Header comment
	file = append(file, ninja.Comment{Lines: []string{"Generated by clue. Regenerate with: clue generate ninja"}})

	// Variables
	file = append(file, ninja.Comment{Lines: []string{"Build configuration"}})
	file = append(file, ninja.Var{Key: "builddir", Val: ninja.Escape(NinjaPath(opts.BuildDir))})
	file = append(file, ninja.Var{Key: "cc", Val: ninjaToolCommand(tc, tc.CC())})
	file = append(file, ninja.Var{Key: "cxx", Val: ninjaToolCommand(tc, tc.CXX())})
	file = append(file, ninja.Var{Key: "ar", Val: ninjaToolCommand(tc, tc.AR())})
	// Compiles run through the launcher, links don't.
	if launcher := opts.Config.Toolchain.Launcher; len(launcher) > 0 {
		file = append(file, ninja.Var{Key: "cc_compile", Val: ninjaToolCommandArgs(tc, launcher[0], append(slices.Clone(launcher[1:]), tc.CC()))})
		file = append(file, ninja.Var{Key: "cxx_compile", Val: ninjaToolCommandArgs(tc, launcher[0], append(slices.Clone(launcher[1:]), tc.CXX()))})
	}
	if opts.Clue == "" {
		opts.Clue = "clue"
		if executable, err := os.Executable(); err == nil {
			opts.Clue = executable
		}
	}
	file = append(file, ninja.Var{Key: "clue", Val: ninjaShellCommand([]string{opts.Clue})})
	if tc.Name() == "msvc" {
		linker := plan.Link(tc, opts.Platform, plan.LinkOptions{}).Tool
		file = append(file, ninja.Var{Key: "link", Val: ninjaToolCommand(tc, linker)})
	}

	// Rules
	file = append(file, ninja.Comment{Lines: []string{"Compilation rules"}})
	addNinjaRules(&file, tc.Name() == "msvc", len(opts.Config.Toolchain.Launcher) > 0)
	file = append(file, ninja.Pool{Name: "fetch", Depth: 1})
	file = append(file, ninja.Build{Rule: "phony", Out: []string{"force_external"}})
	if len(opts.Regenerate) > 0 {
		opts.generated = make(map[string]bool)
	}

	targetOrder, err := config.ComputeBuildOrder(opts.Config)
	if err != nil {
		return err
	}
	variantOutputs := make(map[string][]string)

	for variantIndex, variant := range opts.Variants {
		variantConfig, exists := opts.Config.Variants[variant]
		if !exists && len(opts.Config.Variants) > 0 {
			return fmt.Errorf("variant %q not found", variant)
		}
		file = append(file, ninja.Comment{Lines: []string{"Variant: " + variant}})
		outputs, err := generateVariantBuilds(ctx, &file, opts, variant, variantConfig, targetOrder, tc, variantIndex == 0)
		if err != nil {
			return err
		}
		variantOutputs[variant] = outputs
	}

	if opts.generated != nil {
		addRegeneration(&file, opts)
	}

	// Phony targets
	file = append(file, ninja.Comment{Lines: []string{"Phony targets"}})
	for _, variant := range opts.Variants {
		file = append(file, ninja.Build{
			Rule: "phony",
			In:   variantOutputs[variant],
			Out:  []string{variant},
		})
	}

	if len(opts.Variants) > 0 {
		defaultVariant := opts.Variants[0]
		if slices.Contains(opts.Variants, opts.Config.DefaultVariant) {
			defaultVariant = opts.Config.DefaultVariant
		}
		file = append(file, defaultTarget{targets: []string{defaultVariant}})
	}

	escapeBuildPaths(file)
	_, err = file.WriteTo(w)
	return err
}

// addRegeneration tracks configuration files, patches and directories
// whose membership can change source lists or header resolution.
func addRegeneration(file *ninja.File, opts NinjaOptions) {
	relative := func(path string) string {
		if absolute, err := filepath.Abs(path); err == nil {
			path = absolute
		}
		if rel, err := filepath.Rel(opts.Config.Dir, path); err == nil && filepath.IsLocal(rel) {
			path = rel
		}
		return NinjaPath(path)
	}
	inputs := make([]string, 0, len(opts.Config.Files))
	for _, path := range slices.Concat(opts.Config.Files, opts.Config.GlobDirs) {
		inputs = append(inputs, relative(path))
	}
	for dir := range opts.regenInputs {
		if dir != "" {
			inputs = append(inputs, relative(dir))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(opts.Config.Dependencies)) {
		dependency := opts.Config.Dependencies[name]
		if path := dependency.ConfigFile(); path != "" {
			if !filepath.IsAbs(path) {
				path = filepath.Join(opts.Config.Dir, path)
			}
			inputs = append(inputs, relative(path))
		}
		for _, patch := range deps.Patches(dependency) {
			inputs = append(inputs, relative(patch.Path))
		}
	}
	// Scanned sources and directories can already have a producer.
	// Never give those a second rule or run a build to regenerate itself.
	produced := make(map[string]bool)
	for path := range opts.generated {
		produced[relative(path)] = true
	}
	for _, node := range *file {
		if edge, ok := node.(ninja.Build); ok {
			for _, out := range slices.Concat(edge.Out, edge.OutImplicit) {
				produced[relative(out)] = true
			}
		}
	}
	inputs = slices.DeleteFunc(inputs, func(path string) bool { return produced[path] })
	slices.Sort(inputs)
	inputs = slices.Compact(inputs)
	// A removed configuration file must still allow regeneration of the old
	// graph. Existing files retain their timestamps through these phony edges.
	for _, input := range inputs {
		*file = append(*file, ninja.Build{Rule: "phony", Out: []string{input}})
	}
	*file = append(*file, ninja.Rule{
		Name: "regen", Command: "$clue " + ninjaShellCommand(opts.Regenerate), Description: "REGENERATE $out",
		// Restat: clue leaves an unchanged Ninja file as it is.
		Generator: true, Restat: true,
	}, ninja.Build{Rule: "regen", Out: []string{relative(opts.OutputPath)}, OutImplicit: slices.Sorted(maps.Keys(opts.generated)), In: inputs})
}

// escapeBuildPaths applies ninja's path escaping ("$", ":", space, newline) to
// every path of every build statement, so paths with spaces or drive letters work.
func escapeBuildPaths(file ninja.File) {
	escape := func(paths []string) []string {
		escaped := make([]string, len(paths))
		for index, path := range paths {
			escaped[index] = ninja.Escape(path)
		}
		return escaped
	}
	for index, node := range file {
		if build, ok := node.(ninja.Build); ok {
			build.Out, build.OutImplicit = escape(build.Out), escape(build.OutImplicit)
			build.In, build.InImplicit, build.InOrderOnly = escape(build.In), escape(build.InImplicit), escape(build.InOrderOnly)
			file[index] = build
		}
	}
}
