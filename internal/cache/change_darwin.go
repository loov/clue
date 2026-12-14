package cache

import (
	"os"
	"syscall"
)

func changeTime(info os.FileInfo) int64 {
	return info.Sys().(*syscall.Stat_t).Ctimespec.Nano()
}
