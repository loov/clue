package cache

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// IncludeDirectory finds the directory whose membership would change if
// a missing include path appeared. A missing root can have missing parents.
func IncludeDirectory(dir string) (string, os.FileInfo, error) {
	dir = filepath.Clean(dir)
	for {
		info, err := os.Stat(dir)
		if err == nil && info.IsDir() {
			return dir, info, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir || (err != nil && !os.IsNotExist(err)) {
			return "", nil, err
		}
		dir = parent
	}
}

// CompilerIncludePaths reads the actual arguments so per-source flags and dependency flags
// contribute to header shadow checks too. User paths precede system paths.
func CompilerIncludePaths(args, environment []string) IncludePaths {
	var quote, user, system, after []string
	for i := 0; i < len(args); i++ {
		for _, flag := range []string{"-I", "-isystem", "-iquote", "-idirafter", "/I", "/external:I"} {
			path, ok := strings.CutPrefix(args[i], flag)
			if !ok {
				continue
			}
			if path == "" && i+1 < len(args) {
				i++
				path = args[i]
			}
			if path == "" {
				break
			}
			switch flag {
			case "-iquote":
				quote = append(quote, path)
			case "-I", "/I":
				user = append(user, path)
			case "-idirafter":
				after = append(after, path)
			default:
				system = append(system, path)
			}
			break
		}
	}
	for _, entry := range environment {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "CPATH":
			user = append(user, filepath.SplitList(value)...)
		case "INCLUDE", "C_INCLUDE_PATH", "CPLUS_INCLUDE_PATH", "OBJC_INCLUDE_PATH":
			system = append(system, filepath.SplitList(value)...)
		}
	}
	return IncludePaths{Quote: quote, Common: slices.Concat(user, system, after)}
}
