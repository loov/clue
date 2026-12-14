package build

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/testclue"
	"github.com/loov/clue/internal/toolchain"
)

func TestBuilderCustomTarget_RunsOnlyWhenInputsChange(t *testing.T) {
	input := t.TempDir() + "/input.txt"
	output := t.TempDir() + "/generated/output.cpp"
	if err := os.WriteFile(input, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLUE_CUSTOM_HELPER", "1")
	target := config.Target{
		Name: "generate", Type: "custom", Inputs: []string{input}, Outputs: []string{output},
		Command: []string{os.Args[0], "-test.run=TestBuilderCustomTargetHelper_CreatesDeclaredOutputs", "--", output},
	}
	b := &Builder{executor: newExecutor(executorConfig{})}
	opts := Options{BuildDir: t.TempDir(), Variant: "debug"}
	for range 2 {
		if _, err := b.buildCustomTarget(t.Context(), opts, target); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(output); err != nil || !slices.Equal(got, []byte("generated")) {
		t.Fatalf("output after cached build = %q, %v", got, err)
	}
	if err := os.WriteFile(input, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := b.buildCustomTarget(t.Context(), opts, target); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(output); err != nil || !slices.Equal(got, []byte("rerun")) {
		t.Fatalf("output after changed input = %q, %v", got, err)
	}
}

func TestBuilderCustomTarget_BundleInputsTrackBinaryAndMetadata(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("CLUE_CUSTOM_HELPER", "1")
	platform := toolchain.Platform{OS: "darwin", Arch: "arm64"}
	plugin := config.Target{Name: "plugin", Type: "bundle", Bundle: config.BundleSettings{Extension: "clap"}}
	bundle := plan.BundleLayout(plugin, ".build", "debug", platform)
	for _, path := range []string{bundle.Binary, bundle.InfoPlist, bundle.PkgInfo} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const output = "archive"
	target := config.Target{
		Name: "archive", Type: "custom", Depends: []string{"plugin"},
		Inputs: []string{"{output:plugin}"}, Outputs: []string{output},
		Command: []string{os.Args[0], "-test.run=TestBuilderCustomTargetHelper_CreatesDeclaredOutputs", "--", output},
	}
	cfg := &config.Config{Targets: map[string]config.Target{"plugin": plugin, "archive": target}}
	b := &Builder{executor: newExecutor(executorConfig{}), target: platform}
	opts := Options{Config: cfg, BuildDir: ".build", Variant: "debug"}
	for range 2 {
		if _, err := b.buildCustomTarget(t.Context(), opts, target); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "generated" {
		t.Fatalf("unchanged bundle was not cached: %q, %v", data, err)
	}
	for _, path := range []string{bundle.Binary, bundle.InfoPlist, bundle.PkgInfo} {
		if err := os.WriteFile(output, []byte("cached"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("changed"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := b.buildCustomTarget(t.Context(), opts, target); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(output); err != nil || string(data) != "rerun" {
			t.Fatalf("changed %s did not rebuild archive: %q, %v", path, data, err)
		}
	}
}

func TestBuilderCustomTarget_RerunsWhenDependencyChanges(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("CLUE_CUSTOM_HELPER", "1")
	platform := toolchain.Platform{OS: "linux", Arch: "amd64"}
	objs := config.Target{Name: "objs", Type: "object_library"}
	archive := plan.TargetOutput(objs, ".build", "debug", platform)
	if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	const output = "copy"
	// objs is only in depends, not in inputs.
	target := config.Target{
		Name: "copy", Type: "custom", Depends: []string{"objs"}, Outputs: []string{output},
		Command: []string{os.Args[0], "-test.run=TestBuilderCustomTargetHelper_CreatesDeclaredOutputs", "--", output},
	}
	cfg := &config.Config{Targets: map[string]config.Target{"objs": objs, "copy": target}}
	b := &Builder{executor: newExecutor(executorConfig{}), target: platform}
	opts := Options{Config: cfg, BuildDir: ".build", Variant: "debug"}
	for range 2 {
		if _, err := b.buildCustomTarget(t.Context(), opts, target); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "generated" {
		t.Fatalf("unchanged dependency was not cached: %q, %v", data, err)
	}
	if err := os.WriteFile(archive, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := b.buildCustomTarget(t.Context(), opts, target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "rerun" {
		t.Fatalf("changed dependency did not rerun: %q, %v", data, err)
	}
}

func TestBuilderCustomTargetHelper_CreatesDeclaredOutputs(t *testing.T) {
	if os.Getenv("CLUE_CUSTOM_HELPER") != "1" {
		return
	}
	separator := slices.Index(os.Args, "--")
	output := os.Args[separator+1]
	content := []byte("generated")
	if _, err := os.Stat(output); err == nil {
		content = []byte("rerun")
	}
	if err := os.WriteFile(output, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuilderCustomTarget_WorkingDirectoryAndStdout(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cfg := &config.Config{Targets: map[string]config.Target{
		"gen": {
			Name: "gen", Type: "custom", Command: []string{"sh", "-c", `pwd; printf '%s\n' "$1"`, "gen", "{buildDir}"},
			WorkDir: "work", Stdout: "{buildDir}/gen.txt", Outputs: []string{"{buildDir}/gen.txt"},
		},
	}}
	b := &Builder{executor: newExecutor(executorConfig{})}
	opts := Options{Config: cfg, BuildDir: ".build", Variant: "debug"}
	if _, err := b.buildCustomTarget(t.Context(), opts, cfg.Targets["gen"]); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(".build", "debug", "gen.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	realDir, _ := filepath.EvalSymlinks(dir)
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "/work") || !filepath.IsAbs(lines[1]) ||
		!strings.HasSuffix(lines[1], filepath.Join(".build", "debug")) || !strings.Contains(lines[0], filepath.Base(realDir)) {
		t.Fatalf("output = %q", got)
	}
}

func TestCustomTargetRetriesAfterFailedWrite(t *testing.T) {
	t.Chdir(t.TempDir())
	target := config.Target{
		Name: "gen", Type: "custom", Inputs: []string{"input"}, Outputs: []string{"output"},
		Command: []string{"sh", "-c", "cat input > output && grep -q good input"},
	}
	b := &Builder{executor: newExecutor(executorConfig{})}
	for i, input := range []string{"good", "bad", "good", "bad", "good"} {
		if err := os.WriteFile("input", []byte(input), 0o644); err != nil {
			t.Fatal(err)
		}
		variant := "debug"
		if i == 3 {
			variant = "release"
		}
		_, err := b.buildCustomTarget(t.Context(), Options{BuildDir: ".build", Variant: variant}, target)
		if (err != nil) != (input == "bad") {
			t.Fatalf("input %q: %v", input, err)
		}
		if data, err := os.ReadFile("output"); err != nil || string(data) != input {
			t.Fatalf("input %q left output %q, %v", input, data, err)
		}
	}
}

func TestCustomDirectoryOutput(t *testing.T) {
	testclue.SkipIfNoClang(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell command")
	}
	t.Chdir(t.TempDir())
	target := config.Target{
		Name: "gen", Type: "custom", Outputs: []string{"generated"},
		Command: []string{"sh", "-c", "mkdir -p generated/sub && echo data > generated/sub/file && echo ran >> runs"},
	}
	cfg := &config.Config{Toolchain: config.Toolchain{Compiler: "clang"}, Targets: map[string]config.Target{"gen": target}}
	build := func() {
		t.Helper()
		if _, err := Build(t.Context(), Options{Config: cfg, Variant: "debug", BuildDir: ".build", Jobs: 1}, toolchain.HostPlatform()); err != nil {
			t.Fatal(err)
		}
	}
	build()
	build()
	if err := os.WriteFile(filepath.Join("generated", "sub", "file"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	build()
	if data, err := os.ReadFile("runs"); err != nil || string(data) != "ran\nran\n" {
		t.Fatalf("runs = %q, %v", data, err)
	}
}
