package build

import (
	"bytes"
	"encoding/json"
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
	}{toolID, toolchainCacheKey(tc), toolchainCacheEnvironment(tc), options, files})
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
		if err != nil {
			return nil, err
		}
		files = append(files, linkInput{Path: path, Hash: hash})
	}
	return files, nil
}
