package watch

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/loov/clue/internal/pathglob"
)

// DefaultDebounceDuration is the default debounce window for file changes.
// Within this window, multiple rapid changes are batched into a single rebuild.
const DefaultDebounceDuration = 300 * time.Millisecond

// Config holds configuration for the file watcher.
type Config struct {
	// SourceDirs are the directories to watch for source file changes.
	SourceDirs []string
	// BuildCuePath is the path to clue.cue for config change detection.
	BuildCuePath string
	// DebounceDur is the debounce window duration.
	// Defaults to DefaultDebounceDuration (300ms) if zero.
	DebounceDur time.Duration
	// OnRebuild is called when a rebuild is needed after the debounce window.
	// trigger is the path of the first file that triggered the rebuild.
	OnRebuild func(trigger string)
	// OnError receives asynchronous filesystem watcher failures.
	OnError func(error)
}

// Watcher monitors source directories for file changes and triggers
// rebuilds with debouncing to batch rapid consecutive changes.
type Watcher struct {
	watcher        *fsnotify.Watcher
	config         Config
	debounceTimer  *time.Timer
	mu             sync.Mutex // protects timer and pending state
	loop           sync.WaitGroup
	done           chan struct{}
	patterns       []string
	pendingTrigger string // first file that triggered current debounce window
	watched        map[string]struct{}
}

// NewWatcher creates a new Watcher that monitors the specified directories.
// It adds watches for all SourceDirs and the parent directory of BuildCuePath
// if specified.
func NewWatcher(cfg Config) (*Watcher, error) {
	// Apply defaults
	if cfg.DebounceDur == 0 {
		cfg.DebounceDur = DefaultDebounceDuration
	}

	// Create fsnotify watcher
	fsWatcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	w := &Watcher{
		watcher: fsWatcher,
		config:  cfg,
		done:    make(chan struct{}),
		watched: make(map[string]struct{}),
	}

	// Add source directories to watch
	for _, dir := range cfg.SourceDirs {
		if _, err := w.addTree(dir); err != nil {
			return nil, errors.Join(err, fsWatcher.Close())
		}
	}

	// Add clue.cue parent directory if specified
	if cfg.BuildCuePath != "" {
		parentDir := filepath.Dir(cfg.BuildCuePath)
		if err := w.addWatch(parentDir); err != nil {
			return nil, errors.Join(err, fsWatcher.Close())
		}
	}

	return w, nil
}

// SetGlobs refreshes the patterns after a reload and watches searched
// directories outside the project tree too.
func (w *Watcher) SetGlobs(dirs, patterns []string) error {
	w.mu.Lock()
	w.patterns = patterns
	w.mu.Unlock()
	root, err := filepath.Abs(".")
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
			dir = rel
		}
		if err := w.addWatch(dir); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (w *Watcher) relevant(path string) bool {
	if IsRelevantFile(path) {
		return true
	}
	if path == "" {
		return false
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, pattern := range w.patterns {
		if pathglob.Match(pattern, absolute) {
			return true
		}
	}
	return false
}

// Start begins the file watching event loop in a goroutine.
// It processes file system events, filters by relevant extensions,
// and calls OnRebuild after the debounce window expires.
func (w *Watcher) Start() error {
	w.loop.Go(w.eventLoop)
	return nil
}

// WatchCount returns the number of watched directories.
func (w *Watcher) WatchCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.watched)
}

// Stop stops the watcher and cleans up resources.
func (w *Watcher) Stop() {
	close(w.done)

	w.mu.Lock()
	if w.debounceTimer != nil {
		w.debounceTimer.Stop()
		w.debounceTimer = nil
	}
	w.mu.Unlock()

	if err := w.watcher.Close(); err != nil && w.config.OnError != nil {
		w.config.OnError(err)
	}
	w.loop.Wait()
}

// eventLoop processes file system events from fsnotify.
func (w *Watcher) eventLoop() {
	for {
		select {
		case <-w.done:
			return

		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}
			w.handleEvent(event)

		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			if w.config.OnError != nil {
				w.config.OnError(err)
			}
		}
	}
}

// handleEvent processes a single file system event.
func (w *Watcher) handleEvent(event fsnotify.Event) {
	// Ignore Chmod events - only care about content changes
	if event.Op == fsnotify.Chmod {
		return
	}
	var removedDir bool
	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
		removedDir = w.removeTree(filepath.Clean(event.Name))
	}
	if event.Op&fsnotify.Create != 0 {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			if ignoredDir(info.Name()) {
				return
			}
			// A moved tree may already contain files with no create events.
			trigger, err := w.addTree(event.Name)
			if err != nil && w.config.OnError != nil {
				w.config.OnError(err)
			}
			event.Name = trigger
		}
	}

	// Only process relevant file types
	if !removedDir && !w.relevant(event.Name) {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	// Track the first file that triggered this debounce window
	if w.pendingTrigger == "" {
		w.pendingTrigger = event.Name
	}

	// Reset/start debounce timer
	if w.debounceTimer != nil {
		w.debounceTimer.Stop()
	}
	w.debounceTimer = time.AfterFunc(w.config.DebounceDur, func() {
		w.fireRebuild()
	})
}

func ignoredDir(name string) bool { return name == ".git" || name == ".deps" || name == ".build" }

// A directory rename need not produce events for any of its files.
func (w *Watcher) removeTree(root string) bool {
	w.mu.Lock()
	if _, ok := w.watched[root]; !ok {
		w.mu.Unlock()
		return false
	}
	var paths []string
	for path := range w.watched {
		if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
			delete(w.watched, path)
			paths = append(paths, path)
		}
	}
	w.mu.Unlock()
	for _, path := range paths {
		if err := w.watcher.Remove(path); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) && w.config.OnError != nil {
			w.config.OnError(err)
		}
	}
	return true
}

func (w *Watcher) addTree(root string) (string, error) {
	var first string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			if first == "" && w.relevant(path) {
				first = path
			}
			return nil
		}
		if path != root && ignoredDir(entry.Name()) {
			return filepath.SkipDir
		}
		return w.addWatch(path)
	})
	return first, err
}

func (w *Watcher) addWatch(dir string) error {
	dir = filepath.Clean(dir)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.watched[dir]; ok {
		return nil
	}
	if err := w.watcher.Add(dir); err != nil {
		return err
	}
	w.watched[dir] = struct{}{}
	return nil
}

// HandleEventPath processes a file change event by path.
// This is exported for testing the debounce logic without real fsnotify events.
// It simulates a Write event (content change) for the given path.
func (w *Watcher) HandleEventPath(path string) {
	w.handleEvent(fsnotify.Event{Name: path, Op: fsnotify.Write})
}

// fireRebuild triggers the OnRebuild callback and resets pending state.
func (w *Watcher) fireRebuild() {
	w.mu.Lock()
	trigger := w.pendingTrigger

	// Reset state for next batch
	w.pendingTrigger = ""
	w.debounceTimer = nil
	w.mu.Unlock()

	// Call the rebuild callback if configured
	if w.config.OnRebuild != nil && trigger != "" {
		w.config.OnRebuild(trigger)
	}
}

// IsRelevantFile returns true if the file should trigger a rebuild.
// Matches supported C/C++ sources, headers, modules, and CUE files.
func IsRelevantFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".c", ".m", ".mm", ".s", ".cpp", ".cc", ".cxx", ".c++", ".cppm", ".ixx", ".mpp",
		".h", ".hpp", ".hh", ".hxx", ".h++", ".inc", ".inl", ".ipp", ".tpp", ".cue":
		return true
	default:
		return false
	}
}
