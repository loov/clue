//go:build !linux && !darwin

package cache

import "os"

// FileInfo does not expose a status change time on every platform.
func changeTime(os.FileInfo) int64 { return 0 }
