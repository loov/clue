package build

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/loov/clue/internal/cache"
	"github.com/loov/clue/internal/toolchain"
)

type linkInput struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

func linkFingerprint(hashes *cache.Manager, tc toolchain.Toolchain, tool string, options any, inputs []string) ([]byte, error) {
	toolPath := toolIdentityPath(tc, tool)
	toolID, _ := toolchain.ComputeCompilerIdentity(toolPath)
	files, err := hashFiles(hashes, inputs)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Tool        toolchain.CompilerIdentity `json:"tool"`
		Toolchain   string                     `json:"toolchain,omitzero"`
		Environment []string                   `json:"environment,omitzero"`
		Options     any                        `json:"options"`
		Inputs      []linkInput                `json:"inputs"`
	}{toolID, toolchainCacheKey(tc), toolchain.CompilerEnvironment(tc), options, files})
}

// A stamp belongs to a successful build of these exact files. Another
// variant or a failed command can replace them without changing our inputs.
type outputStamp struct {
	cache   *cache.Manager
	path    string
	inputs  []byte
	outputs []string
}

func (s outputStamp) contents() ([]byte, error) {
	files, err := hashFiles(s.cache, s.outputs)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Inputs  string
		Outputs []linkInput
	}{string(s.inputs), files})
}

func (s outputStamp) current() bool {
	previous, err := os.ReadFile(s.path)
	if err != nil {
		return false
	}
	data, err := s.contents()
	return err == nil && bytes.Equal(previous, data)
}

func (s outputStamp) save() error {
	data, err := s.contents()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o644)
}

func hashFiles(hashes *cache.Manager, inputs []string) ([]linkInput, error) {
	files := make([]linkInput, 0, len(inputs))
	for _, path := range inputs {
		hash, err := hashes.Hash(path)
		if err == nil {
			files = append(files, linkInput{Path: path, Hash: hash})
			continue
		}
		if info, statErr := os.Lstat(path); statErr != nil || !info.IsDir() {
			return nil, err
		}
		// A custom command can produce a directory. Record its tree in
		// lexical order, including empty directories and link destinations.
		err = filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			var digest string
			switch {
			case entry.IsDir():
				digest = "dir"
			case entry.Type()&os.ModeSymlink != 0:
				dest, err := os.Readlink(name)
				if err != nil {
					return err
				}
				digest = "link:" + dest
			case entry.Type().IsRegular():
				digest, err = hashes.Hash(name)
				if err != nil {
					return err
				}
			default:
				return fmt.Errorf("cannot fingerprint special file %q", name)
			}
			files = append(files, linkInput{Path: name, Hash: digest})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}
