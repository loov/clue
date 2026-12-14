package main

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/loov/clue/internal/build"
	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/toolchain"
	"github.com/zeebo/clingy"
)

type testCommand struct {
	options   *options
	selectors []string
}

func (c *testCommand) Setup(params clingy.Parameters) {
	c.selectors = params.Arg("selector", "test name or label", clingy.Repeated).([]string)
}

func (c *testCommand) Execute(ctx context.Context) error {
	o := c.options
	return result(runTests(ctx, o.dir, o.variant, o.target, o.verbosity(), o.jobs, c.selectors))
}

func runTests(ctx context.Context, dir, variant, target string, verbosity build.Verbosity, jobs int, selectors []string) int {
	cfg, selectedVariant, platform, err := loadConfig(dir, variant, target, build.VerbosityQuiet)
	if err != nil {
		printError(err)
		return 1
	}
	targets, err := selectConfiguredTests(cfg, selectors)
	if err != nil {
		printError(err)
		return 1
	}
	// Targets that the arguments name with {output:name} are built too.
	for _, group := range []*config.Config{cfg.Host, cfg} {
		var names []string
		for _, name := range targets {
			if testConfig(cfg, name) != group {
				continue
			}
			names = append(names, name)
			names = append(names, config.OutputReferences(group.Targets[name].Test.Args)...)
		}
		if len(names) == 0 {
			continue
		}
		buildTarget := target
		if group == cfg.Host {
			buildTarget = ""
		}
		slices.Sort(names)
		if code := runBuild(ctx, dir, selectedVariant, buildTarget, verbosity, false, jobs, false, false, false, 10, slices.Compact(names)); code != 0 {
			return code
		}
	}

	cases := make([]build.TestCase, 0, len(targets))
	for _, name := range targets {
		project := testConfig(cfg, name)
		testPlatform := platform
		if project == cfg.Host {
			testPlatform = toolchain.HostPlatform()
		}
		configured := project.Targets[name].Test
		executable := plan.TargetOutput(project.Targets[name], project.BuildDir, selectedVariant, testPlatform)
		emulator, err := build.Emulator(project, testPlatform)
		if err != nil {
			printError(err)
			return 1
		}
		executable, err = filepath.Abs(executable)
		if err != nil {
			printError(err)
			return 1
		}
		workingDirectory := "."
		if configured.WorkingDirectory != "" {
			workingDirectory = configured.WorkingDirectory
		}
		workingDirectory, err = filepath.Abs(workingDirectory)
		if err != nil {
			printError(err)
			return 1
		}
		args, err := plan.ExpandArguments(project, name, configured.Args, project.BuildDir, selectedVariant, testPlatform)
		if err != nil {
			printError(err)
			return 1
		}
		cases = append(cases, build.TestCase{
			Name: name, Executable: executable, Args: args,
			Environment: configured.Environment, WorkingDirectory: workingDirectory,
			Emulator: emulator,
		})
	}
	summary := build.RunTests(ctx, cases, resolvedJobs(jobs), verbosity)
	if summary.Failed > 0 {
		return 1
	}
	return 0
}

func testConfig(cfg *config.Config, name string) *config.Config {
	if cfg.Host != nil && cfg.Targets[name].Host {
		return cfg.Host
	}
	return cfg
}

func selectConfiguredTests(cfg *config.Config, selectors []string) ([]string, error) {
	selected := make(map[string]bool)
	for _, selector := range selectors {
		matched := false
		for name := range cfg.Targets {
			target := testConfig(cfg, name).Targets[name]
			if target.Test == nil {
				continue
			}
			if name == selector {
				selected[name], matched = true, true
				continue
			}
			for _, label := range target.Test.Labels {
				if label == selector {
					selected[name], matched = true, true
				}
			}
		}
		if !matched {
			return nil, fmt.Errorf("no test or label matches %q", selector)
		}
	}
	if len(selectors) == 0 {
		for name := range cfg.Targets {
			target := testConfig(cfg, name).Targets[name]
			if target.Test != nil {
				selected[name] = true
			}
		}
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no tests configured")
	}
	return slices.Sorted(maps.Keys(selected)), nil
}
