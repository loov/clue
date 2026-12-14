//go:build !windows

package watch

import "github.com/fsnotify/fsnotify"

type eventSource = fsnotify.Watcher

func newEventSource() (*eventSource, error) {
	return fsnotify.NewWatcher()
}
