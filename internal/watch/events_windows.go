package watch

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/windows"
)

// An open handle on a descendant can prevent Windows from renaming its
// parent. Ask ReadDirectoryChangesW to watch the subtree from its root.
type eventSource struct {
	Events  chan fsnotify.Event
	Errors  chan error
	mu      sync.Mutex
	roots   map[string]*subscription
	readers sync.WaitGroup
}

type subscription struct {
	dir     string
	handle  windows.Handle
	done    chan struct{}
	request windows.Overlapped
	data    [64 * 1024]byte
}

func newEventSource() (*eventSource, error) {
	return &eventSource{Events: make(chan fsnotify.Event), Errors: make(chan error), roots: make(map[string]*subscription)}, nil
}

func (s *eventSource) Add(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.roots == nil {
		return os.ErrClosed
	}
	for root := range s.roots {
		if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
			return nil
		}
	}
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(path, windows.FILE_LIST_DIRECTORY, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return &os.PathError{Op: "watch", Path: dir, Err: err}
	}
	r := &subscription{dir: dir, handle: h, done: make(chan struct{})}
	// Arm the first read before the caller can start changing files.
	if err := r.start(); err != nil {
		return errors.Join(err, windows.CloseHandle(h))
	}
	s.roots[dir] = r
	s.readers.Go(func() { s.read(r) })
	return nil
}

func (r *subscription) start() error {
	const mask = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME | windows.FILE_NOTIFY_CHANGE_LAST_WRITE | windows.FILE_NOTIFY_CHANGE_SIZE
	r.request = windows.Overlapped{}
	return windows.ReadDirectoryChanges(r.handle, &r.data[0], uint32(len(r.data)), true, mask, nil, &r.request, 0)
}

func (s *eventSource) read(r *subscription) {
	defer func() {
		s.mu.Lock()
		if s.roots[r.dir] == r {
			delete(s.roots, r.dir)
		}
		s.mu.Unlock()
		if err := windows.CloseHandle(r.handle); err != nil {
			select {
			case s.Errors <- err:
			default:
			}
		}
	}()
	for {
		var n uint32
		err := windows.GetOverlappedResult(r.handle, &r.request, &n, true)
		if err == nil && n == 0 {
			err = fsnotify.ErrEventOverflow
		}
		if err != nil {
			select {
			case <-r.done:
				return
			case s.Errors <- err:
			}
			if !errors.Is(err, fsnotify.ErrEventOverflow) {
				return
			}
		}
		// FILE_NOTIFY_INFORMATION has three DWORDs followed by a UTF-16 filename.
		for data := r.data[:n]; len(data) >= 12; {
			next := binary.LittleEndian.Uint32(data)
			action := binary.LittleEndian.Uint32(data[4:])
			size := binary.LittleEndian.Uint32(data[8:])
			if size > uint32(len(data)-12) {
				break
			}
			name := make([]uint16, size/2)
			for i := range name {
				name[i] = binary.LittleEndian.Uint16(data[12+2*i:])
			}
			relative := windows.UTF16ToString(name)
			if !ignoredPath(relative) {
				op := fsnotify.Write
				switch action {
				case windows.FILE_ACTION_ADDED, windows.FILE_ACTION_RENAMED_NEW_NAME:
					op = fsnotify.Create
				case windows.FILE_ACTION_REMOVED:
					op = fsnotify.Remove
				case windows.FILE_ACTION_RENAMED_OLD_NAME:
					op = fsnotify.Rename
				}
				select {
				case s.Events <- fsnotify.Event{Name: filepath.Join(r.dir, relative), Op: op}:
				case <-r.done:
					return
				}
			}
			if next == 0 || next >= uint32(len(data)) {
				break
			}
			data = data[next:]
		}
		s.mu.Lock()
		if s.roots[r.dir] != r {
			s.mu.Unlock()
			return
		}
		err = r.start()
		s.mu.Unlock()
		if err != nil {
			select {
			case s.Errors <- err:
			case <-r.done:
			}
			return
		}
	}
}

func ignoredPath(path string) bool {
	for part := range strings.SplitSeq(path, `\`) {
		if ignoredDir(part) {
			return true
		}
	}
	return false
}

func (s *eventSource) Remove(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stop(dir)
}

func (s *eventSource) stop(dir string) error {
	r := s.roots[dir]
	if r == nil {
		return nil
	}
	delete(s.roots, dir)
	close(r.done)
	err := windows.CancelIoEx(r.handle, &r.request)
	if errors.Is(err, windows.ERROR_NOT_FOUND) {
		return nil
	}
	return err
}

func (s *eventSource) Close() error {
	s.mu.Lock()
	var err error
	for dir := range s.roots {
		err = errors.Join(err, s.stop(dir))
	}
	s.roots = nil
	s.mu.Unlock()
	s.readers.Wait()
	return err
}
