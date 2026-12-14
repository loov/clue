package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsWatchIgnoresBuildTree(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "lib", "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 2)
	w, err := NewWatcher(Config{SourceDirs: []string{root}, DebounceDur: 10 * time.Millisecond, OnRebuild: func(path string) { events <- path }})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	if err := w.SetGlobs([]string{nested}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".build", "generated.c"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(nested, "main.c")
	if err := os.WriteFile(source, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitForRebuild(t, events, source)
}
