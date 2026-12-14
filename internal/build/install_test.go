package build

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/toolchain"
)

func TestInstallStagesArtifactsAndPublicHeaders(t *testing.T) {
	dir := t.TempDir()
	buildDir := filepath.Join(dir, "build")
	header := filepath.Join(dir, "include", "clue", "library.h")
	artifact := filepath.Join(buildDir, "release", "lib", "liblibrary.a")
	for path, contents := range map[string]string{header: "header", artifact: "archive"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{BuildDir: buildDir, Targets: map[string]config.Target{
		"library": {Name: "library", Type: "static_library", Headers: []string{header}, Public: config.Usage{Includes: []string{filepath.Join(dir, "include")}}},
	}}
	stage := filepath.Join(dir, "stage")
	result, err := Install(InstallOptions{Config: cfg, Variant: "release", Platform: toolchain.Platform{OS: "linux", Arch: "amd64"}, Prefix: "/usr", DestDir: stage})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(stage, "usr", "lib", "liblibrary.a"), filepath.Join(stage, "usr", "include", "clue", "library.h")}
	if !slices.Equal(result.Files, want) {
		t.Fatalf("installed files = %v, want %v", result.Files, want)
	}
	for _, path := range want {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("installed file %q: %v", path, err)
		}
	}
}

func TestInstallTargets_DoesNotReorderCallerSelection(t *testing.T) {
	cfg := &config.Config{Targets: map[string]config.Target{
		"alpha": {Name: "alpha", Type: "static_library"},
		"zeta":  {Name: "zeta", Type: "static_library"},
	}}
	requested := []string{"zeta", "alpha"}
	selected, err := InstallTargets(cfg, requested)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(selected, []string{"alpha", "zeta"}) {
		t.Fatalf("selected = %v", selected)
	}
	if !slices.Equal(requested, []string{"zeta", "alpha"}) {
		t.Fatalf("requested mutated to %v", requested)
	}
}

func TestInstallPreservesSourceFile(t *testing.T) {
	header := filepath.Join(t.TempDir(), "api.h")
	if err := os.WriteFile(header, []byte("int api(void);"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{header, header + ".alias"} {
		if dst != header {
			if err := os.Link(header, dst); err != nil {
				t.Skipf("hard links unavailable: %v", err)
			}
		}
		if err := copyInstallFile(header, dst); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(header); err != nil || string(data) != "int api(void);" {
			t.Fatalf("source header = %q, %v", data, err)
		}
	}
}

func TestInstallConflictingHeaders(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg := &config.Config{Targets: map[string]config.Target{}}
	for _, name := range []string{"a", "b"} {
		if err := os.Mkdir(name, 0o755); err != nil {
			t.Fatal(err)
		}
		header := filepath.Join(name, "api.h")
		if err := os.WriteFile(header, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.Targets[name] = config.Target{Name: name, Type: "interface_library", Headers: []string{header}, Public: config.Usage{Includes: []string{name}}}
	}
	opts := InstallOptions{Config: cfg, Prefix: "stage"}
	if _, err := Install(opts); err == nil {
		t.Fatal("accepted conflicting headers")
	}
	if _, err := os.Stat(opts.Prefix); !os.IsNotExist(err) {
		t.Fatal("copied files before checking for collisions")
	}
	if _, err := os.Stat(filepath.Join("b", "API.h")); err == nil {
		cfg.Targets["b"].Headers[0] = filepath.Join("b", "API.h")
		if _, err := Install(opts); err == nil {
			t.Fatal("accepted conflicting case variants")
		}
		if _, err := os.Stat(opts.Prefix); !os.IsNotExist(err) {
			t.Fatal("wrote conflicting headers")
		}
	}
	cfg.Targets["b"] = cfg.Targets["a"]
	if result, err := Install(opts); err != nil || len(result.Files) != 1 {
		t.Fatalf("shared header: %v, %v", result, err)
	}
}

func TestInstallAliasedDestinations(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("stage/include/b", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b", "stage/include/a"); err != nil {
		t.Skip(err)
	}
	for _, dir := range []string{"a", "b"} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "api.h"), []byte(dir), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Targets: map[string]config.Target{"api": {Name: "api", Type: "interface_library", Headers: []string{"a/api.h", "b/api.h"}, Public: config.Usage{Includes: []string{"."}}}}}
	if _, err := Install(InstallOptions{Config: cfg, Prefix: "stage"}); err == nil {
		t.Error("allowed conflicting destinations")
	}
	if _, err := os.Stat("stage/include/b/api.h"); !os.IsNotExist(err) {
		t.Fatal("installed before checking all paths")
	}
}
