package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/toolchain"
)

// customPlaceholder matches {variant}, {buildDir} and {output:<target>[:<part>]}
// in custom target commands, inputs and outputs.
var customPlaceholder = regexp.MustCompile(`\{(variant|buildDir|output:[a-zA-Z][a-zA-Z0-9_-]*(?::[a-z]+)?)\}`)

// toolPlaceholder matches {tool:<name>}, a program declared under tools.
var toolPlaceholder = regexp.MustCompile(`\{tool:[a-zA-Z][a-zA-Z0-9_-]*\}`)

// expandVariantPaths substitutes {variant} and {buildDir} in include paths and
// flags, so targets can use files that per-variant custom targets generate.
func expandVariantPaths(paths []string, buildDir, variant string) []string {
	result := make([]string, len(paths))
	for index, path := range paths {
		path = strings.ReplaceAll(path, "{buildDir}", filepath.Join(buildDir, variant))
		result[index] = strings.ReplaceAll(path, "{variant}", variant)
	}
	return result
}

// CustomTargetPerVariant reports whether a custom target uses variant placeholders.
func CustomTargetPerVariant(target config.Target) bool {
	for _, list := range [][]string{target.Command, target.Inputs, target.Outputs, {target.WorkDir, target.Stdout}} {
		for _, value := range list {
			if customPlaceholder.MatchString(value) {
				return true
			}
		}
	}
	return false
}

// clueExecutable is the running clue program, for {clue}.
func clueExecutable() string {
	if executable, err := os.Executable(); err == nil {
		return executable
	}
	return "clue"
}

// ExpandCustomTarget substitutes the placeholders of a custom target or a task
// for one variant: {variant} is the variant name, {buildDir} the variant's
// build directory, {output:name} the artifact of target name, which must be
// listed in depends (the configuration adds those named in command and inputs),
// {tool:name} the program that tool name finds, and {clue} clue itself. For a
// bundle target the artifact is the bundle as hosts load it;
// {output:name:module} is its linked module and {output:name:bundle} the bundle.
func ExpandCustomTarget(cfg *config.Config, target config.Target, buildDir, variant string, platform toolchain.Platform) (config.Target, error) {
	return expandCustomTarget(cfg, target, buildDir, variant, platform, false)
}

func expandCustomTarget(cfg *config.Config, target config.Target, buildDir, variant string, platform toolchain.Platform, outputsOnly bool) (config.Target, error) {
	if target.Type != "custom" && target.Type != "task" {
		return target, nil
	}
	var expandErr error
	// A command in another directory gets absolute paths.
	absolute := func(path string) string {
		if target.WorkDir == "" || filepath.IsAbs(path) {
			return path
		}
		if abs, err := filepath.Abs(path); err == nil {
			return abs
		}
		return path
	}
	expand := func(value string) string {
		if strings.Contains(value, "{clue}") {
			value = strings.ReplaceAll(value, "{clue}", clueExecutable())
		}
		value = toolPlaceholder.ReplaceAllStringFunc(value, func(match string) string {
			path, err := cfg.ToolPath(match[len("{tool:") : len(match)-1])
			if err != nil {
				expandErr = fmt.Errorf("%s %q: %w", target.Type, target.Name, err)
				return match
			}
			return path
		})
		return customPlaceholder.ReplaceAllStringFunc(value, func(match string) string {
			key := match[1 : len(match)-1]
			switch key {
			case "variant":
				return variant
			case "buildDir":
				return absolute(filepath.Join(buildDir, variant))
			}
			name, part, _ := strings.Cut(strings.TrimPrefix(key, "output:"), ":")
			dependency, ok := cfg.Targets[name]
			switch {
			case !ok:
				expandErr = fmt.Errorf("custom target %q: %s names an unknown target", target.Name, match)
			case !slices.Contains(target.Depends, name):
				expandErr = fmt.Errorf("custom target %q: %s requires %q in depends", target.Name, match, name)
			case part != "" && dependency.Type != "bundle":
				expandErr = fmt.Errorf("custom target %q: %s: only bundle targets have parts, %q is a %s", target.Name, match, name, strings.ReplaceAll(dependency.Type, "_", " "))
			case dependency.Type == "bundle" && (part == "" || part == "bundle"):
				return absolute(BundleLayout(dependency, buildDir, variant, platform).Dir)
			case dependency.Type == "bundle" && part == "module":
				return absolute(TargetOutput(dependency, buildDir, variant, platform))
			case dependency.Type == "bundle":
				expandErr = fmt.Errorf("custom target %q: %s: a bundle's parts are bundle and module", target.Name, match)
			case dependency.Type == "interface_library" || dependency.Type == "task":
				expandErr = fmt.Errorf("custom target %q: %s names a %s, which has no output", target.Name, match, strings.ReplaceAll(dependency.Type, "_", " "))
			case dependency.Type == "custom":
				expanded, err := expandCustomTarget(cfg, dependency, buildDir, variant, platform, true)
				if err != nil {
					expandErr = err
					return match
				}
				return absolute(expanded.Outputs[0])
			default:
				if output, ok := HostOutput(cfg, dependency, variant); ok {
					return absolute(output)
				}
				return absolute(TargetOutput(dependency, buildDir, variant, platform))
			}
			return match
		})
	}
	expandAll := func(values []string) []string {
		result := make([]string, len(values))
		for index, value := range values {
			result[index] = expand(value)
		}
		return result
	}
	// An argument {git-files:pattern} becomes the files it matches.
	expandFiles := func(values []string) []string {
		var result []string
		for _, value := range values {
			pattern, ok := strings.CutPrefix(value, "{git-files:")
			if !ok || !strings.HasSuffix(pattern, "}") {
				if strings.Contains(value, "{git-files:") {
					expandErr = fmt.Errorf("%s %q: {git-files:...} must be a whole argument, in %q", target.Type, target.Name, value)
				}
				result = append(result, expand(value))
				continue
			}
			files, err := GitFiles(cfg, strings.TrimSuffix(pattern, "}"))
			if err != nil {
				expandErr = fmt.Errorf("%s %q: %w", target.Type, target.Name, err)
				result = append(result, value)
				continue
			}
			for _, file := range files {
				result = append(result, absolute(file))
			}
		}
		return result
	}
	if !outputsOnly {
		target.Command = expandFiles(target.Command)
	}
	// Inputs, outputs and the directories are relative to the project.
	commandDir := target.WorkDir
	target.WorkDir = ""
	// Outputs are files, spelled alike however the placeholders joined them,
	// such as "{buildDir}/lib.a" on Windows.
	target.Outputs = expandAll(target.Outputs)
	for index, output := range target.Outputs {
		target.Outputs[index] = filepath.Clean(output)
	}
	if target.Stdout != "" {
		target.Stdout = filepath.Clean(expand(target.Stdout))
	}
	if outputsOnly {
		return target, expandErr
	}
	target.Inputs = expandFiles(target.Inputs)
	// Bundle directories are command arguments, but build inputs must be
	// files that fingerprinting can hash and Ninja can track as outputs.
	bundleFiles := make(map[string][]string)
	for _, name := range target.Depends {
		dependency := cfg.Targets[name]
		if dependency.Type != "bundle" {
			continue
		}
		bundle := BundleLayout(dependency, buildDir, variant, platform)
		files := []string{bundle.Binary}
		if bundle.InfoPlist != "" {
			files = append(files, bundle.InfoPlist, bundle.PkgInfo)
		}
		bundleFiles[filepath.Clean(bundle.Dir)] = files
	}
	var inputs []string
	for _, input := range target.Inputs {
		if files, ok := bundleFiles[filepath.Clean(input)]; ok {
			inputs = append(inputs, files...)
		} else {
			inputs = append(inputs, input)
		}
	}
	// The dependencies are inputs too: rebuilding one reruns the command.
	for _, name := range target.Depends {
		dependency, ok := cfg.Targets[name]
		var files []string
		switch {
		case !ok || dependency.Type == "interface_library" || dependency.Type == "task":
			// ponytail: no file to hash; external dependencies and interface libraries' own depends aren't tracked.
		case dependency.Type == "bundle":
			files = bundleFiles[filepath.Clean(BundleLayout(dependency, buildDir, variant, platform).Dir)]
		case dependency.Type == "custom":
			expanded, err := expandCustomTarget(cfg, dependency, buildDir, variant, platform, true)
			if err != nil {
				expandErr = err
			}
			files = expanded.Outputs
		default:
			output, ok := HostOutput(cfg, dependency, variant)
			if !ok {
				output = TargetOutput(dependency, buildDir, variant, platform)
			}
			files = []string{output}
		}
		for _, file := range files {
			if !slices.Contains(inputs, file) {
				inputs = append(inputs, file)
			}
		}
	}
	target.Inputs = inputs
	target.WorkDir = expandAll([]string{commandDir})[0]
	return target, expandErr
}

// ExpandArguments substitutes the placeholders of a custom target in program
// arguments, such as a test's, with absolute paths.
func ExpandArguments(cfg *config.Config, owner string, args []string, buildDir, variant string, platform toolchain.Platform) ([]string, error) {
	expanded, err := ExpandCustomTarget(cfg, config.Target{
		Name: owner, Type: "task", Command: args, Depends: config.OutputReferences(args), WorkDir: ".",
	}, buildDir, variant, platform)
	return expanded.Command, err
}
