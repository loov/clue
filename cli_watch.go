package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/loov/clue/internal/build"
	"github.com/loov/clue/internal/deps"
	"github.com/loov/clue/internal/watch"
	"github.com/zeebo/clingy"
)

type watchCommand struct{ options *options }

func (*watchCommand) Setup(clingy.Parameters) {}

func (c *watchCommand) Execute(ctx context.Context) error {
	o := c.options
	return result(runWatch(ctx, o.dir, o.variant, o.target, o.verbosity(), o.jobs, o.keepGoing))
}

func runWatch(ctx context.Context, dir, variant, target string, verbosity build.Verbosity, jobs int, keepGoing bool) int {
	actualJobs := resolvedJobs(jobs)
	var currentCancel context.CancelFunc
	var watcher *watch.Watcher
	var dirs, patterns []string
	var cancelMu, buildMu sync.Mutex

	doBuild := func(trigger string) error {
		buildCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		cancelMu.Lock()
		if currentCancel != nil {
			currentCancel()
		}
		currentCancel = cancel
		cancelMu.Unlock()

		// Let the previous build finish flushing its cache before starting another.
		buildMu.Lock()
		defer buildMu.Unlock()
		if buildCtx.Err() != nil {
			return nil
		}
		fmt.Printf("\033[H\033[2J[%s] Rebuilding after %s...\n", time.Now().Format("15:04:05"), trigger)
		// Loading expands globs and the build mutates the resulting configuration.
		cfg, selectedVariant, targetPlatform, err := loadConfig(dir, variant, target, verbosity)
		if err != nil {
			return err
		}

		dirs, patterns = cfg.GlobDirs, cfg.GlobPatterns
		for _, dep := range cfg.Dependencies {
			if _, ok := dep.(*deps.VendoredDependency); !ok {
				continue
			}
			resolved, err := deps.ResolveBuildConfig(dep, dep.CachePath("."))
			if err != nil {
				return err
			}
			dirs = append(dirs, resolved.GlobDirs...)
			patterns = append(patterns, resolved.GlobPatterns...)
		}
		if watcher != nil {
			if err := watcher.SetGlobs(dirs, patterns); err != nil {
				return err
			}
		}

		// Build options
		opts := build.Options{
			Config:    cfg,
			Variant:   selectedVariant,
			BuildDir:  cfg.BuildDir,
			Verbosity: verbosity,
			Jobs:      actualJobs,
			KeepGoing: keepGoing,
		}

		// Run build
		_, err = build.Build(buildCtx, opts, targetPlatform)
		if errors.Is(buildCtx.Err(), context.Canceled) {
			if ctx.Err() == nil {
				fmt.Println("Build interrupted - new changes detected")
			}
			return nil
		}
		if err != nil {
			printError(err)
		}
		return nil
	}

	// Initial build
	fmt.Println("Starting watch mode...")
	if err := doBuild("startup"); err != nil {
		printError(err)
		return 1
	}
	if ctx.Err() != nil {
		return 1
	}

	// Setup watcher
	watcher, err := watch.NewWatcher(watch.Config{
		SourceDirs:   []string{"."},
		BuildCuePath: filepath.Join(dir, "clue.cue"),
		DebounceDur:  300 * time.Millisecond,
		OnRebuild: func(trigger string) {
			if err := doBuild(trigger); err != nil {
				printError(err)
			}
		},
		OnError: printError,
	})
	if err != nil {
		printError(err)
		return 1
	}
	defer watcher.Stop()
	if err := watcher.SetGlobs(dirs, patterns); err != nil {
		printError(err)
		return 1
	}

	// Start watching
	if err := watcher.Start(); err != nil {
		printError(err)
		return 1
	}

	// Show watching status with directory count
	fmt.Printf("\nWatching %d directories for changes (Ctrl+C to stop)...\n", watcher.WatchCount())

	<-ctx.Done()

	fmt.Println("\nStopping watch mode...")
	return 1
}
