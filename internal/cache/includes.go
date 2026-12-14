package cache

import (
	"os"
	"path/filepath"
	"regexp"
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

// Preprocessing joins continued lines before treating comments as whitespace.
const directiveSpace = `(?:[ \t\f\v]|/\*(?s:.*?)\*/)*`

var includePattern = regexp.MustCompile(`(?m)(^` + directiveSpace + `#` + directiveSpace + `include|__has_include` + directiveSpace + `\()` + directiveSpace + `([<"])([^>"\r\n]+)[>"]`)

type includeDirective struct {
	probe  bool
	quoted bool
	name   string
}

func literalIncludes(file string) []includeDirective {
	var found []includeDirective
	content, err := os.ReadFile(file)
	if err == nil {
		text := strings.ReplaceAll(string(content), "\\\r\n", "")
		text = strings.ReplaceAll(text, "\\\n", "")
		for _, match := range includePattern.FindAllStringSubmatch(text, -1) {
			found = append(found, includeDirective{
				probe:  strings.HasPrefix(match[1], "__has_include"),
				quoted: match[2] == `"`,
				name:   match[3],
			})
		}
	}
	return found
}

func (use includeDirective) candidates(file string, paths IncludePaths, probeDirs []string) []string {
	dirs := paths.Common
	if use.probe {
		dirs = probeDirs
	}
	if use.quoted {
		dirs = slices.Concat([]string{filepath.Dir(file)}, paths.Quote, dirs)
	}
	if filepath.IsAbs(use.name) {
		return []string{use.name}
	}
	candidates := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		candidates = append(candidates, filepath.Join(dir, use.name))
	}
	return candidates
}

// SearchInputs follows literal includes and returns the files scanned and
// directories where a new header could change the search result.
func (paths IncludePaths) SearchInputs(source string) (files, dirs []string) {
	seen := make(map[string]bool)
	var visit func(string)
	visit = func(file string) {
		key, err := filepath.EvalSymlinks(file)
		if err != nil || seen[key] {
			return
		}
		seen[key] = true
		files = append(files, file)
		for _, use := range literalIncludes(file) {
			for _, candidate := range use.candidates(file, paths, paths.Common) {
				dirs = append(dirs, filepath.Dir(candidate))
				if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
					if !use.probe {
						visit(candidate)
					}
					break
				}
			}
		}
	}
	visit(source)
	return files, uniqueStrings(dirs)
}
