package build

import (
	"os"
	"os/exec"
	"sync"

	"github.com/loov/clue/internal/toolchain"
)

func toolchainCommandWrapper(tc toolchain.Toolchain) func(string, []string, string) (string, []string) {
	return func(name string, args []string, workDir string) (string, []string) {
		return toolchain.CommandIn(tc, name, args, workDir)
	}
}

func toolIdentityPath(tc toolchain.Toolchain, command string) string {
	if provider, ok := tc.(interface{ HostTool() string }); ok {
		return provider.HostTool()
	}
	key := os.Getenv("PATH") + "\x00" + command
	if path, ok := toolPaths.Load(key); ok {
		return path.(string)
	}
	path := command
	if found, err := exec.LookPath(command); err == nil {
		path = found
	}
	toolPaths.Store(key, path)
	return path
}

// toolPaths caches toolIdentityPath by PATH and command: every target looks
// up the same few tools, and each search stats every PATH directory.
var toolPaths sync.Map

func toolchainCacheKey(tc toolchain.Toolchain) string {
	if provider, ok := tc.(interface{ CacheKey() string }); ok {
		return provider.CacheKey()
	}
	return ""
}
