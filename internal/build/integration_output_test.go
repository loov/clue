package build

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/plan"
	"github.com/loov/clue/internal/testclue"
	"github.com/loov/clue/internal/toolchain"
)

// TestSharedLibraryBuildAndLink verifies SC1:
// "User can build shared libraries (.so/.dylib) and link them into executables"
func TestSharedLibraryBuildAndLink(t *testing.T) {
	// Skip if not on Linux or macOS
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Shared library test only runs on Linux and macOS")
	}

	testclue.SkipIfNoClangPP(t)

	tmpDir := t.TempDir()

	// Create library source
	libSrc := `extern "C" int lib_get_value() {
	    return 42;
	}
`
	if err := os.WriteFile(filepath.Join(tmpDir, "lib.cpp"), []byte(libSrc), 0o644); err != nil {
		t.Fatalf("failed to write lib.cpp: %v", err)
	}

	// Create main source that uses library
	mainSrc := `extern "C" int lib_get_value();
int main() {
    return lib_get_value() - 42; // Returns 0 if lib works
}
`
	if err := os.WriteFile(filepath.Join(tmpDir, "main.cpp"), []byte(mainSrc), 0o644); err != nil {
		t.Fatalf("failed to write main.cpp: %v", err)
	}

	// Create CUE config with absolute paths
	libPath := filepath.Join(tmpDir, "lib.cpp")
	mainPath := filepath.Join(tmpDir, "main.cpp")
	cueConfig := fmt.Sprintf(`name: "sharedlib-test"

toolchain: {
    compiler: "clang"
    std: "c++17"
}

targets: {
    mylib: {
        name: "mylib"
        type: "shared_library"
        sources: [%q]
    }
    myapp: {
        name: "myapp"
        type: "executable"
        sources: [%q]
        depends: ["mylib"]
    }
}
`, libPath, mainPath)
	if err := os.WriteFile(filepath.Join(tmpDir, "clue.cue"), []byte(cueConfig), 0o644); err != nil {
		t.Fatalf("failed to write clue.cue: %v", err)
	}

	// Load config
	loader := config.NewLoader()
	cfg, err := loader.Load(tmpDir)
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	// Create builder
	builder, err := NewBuilder("clang", toolchain.HostPlatform(), VerbosityNormal, 1, false)
	if err != nil {
		t.Fatalf("NewBuilder failed: %v", err)
	}

	buildDir := filepath.Join(tmpDir, ".build")
	opts := Options{
		Config:    cfg,
		Variant:   "debug",
		BuildDir:  buildDir,
		Verbosity: VerbosityNormal,
		Jobs:      1,
		Targets:   []string{"myapp"},
	}

	// Build
	result, err := builder.Build(t.Context(), opts)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if !result.Success {
		t.Error("build should succeed")
	}

	// Verify shared library exists with correct extension
	var libExt string
	if runtime.GOOS == "darwin" {
		libExt = ".dylib"
	} else {
		libExt = ".so"
	}
	sharedLibPath := filepath.Join(buildDir, "debug", "lib", "libmylib"+libExt)
	if _, err := os.Stat(sharedLibPath); os.IsNotExist(err) {
		t.Fatalf("Shared library not created: %s", sharedLibPath)
	}

	// Verify executable was built
	exePath := filepath.Join(buildDir, "debug", "bin", plan.ExecutableName("myapp", toolchain.HostPlatform()))
	if _, err := os.Stat(exePath); os.IsNotExist(err) {
		t.Fatalf("Executable not created: %s", exePath)
	}

	// Run executable with appropriate library path
	cmd := exec.Command(exePath)
	libDir := filepath.Join(buildDir, "debug", "lib")
	if runtime.GOOS == "darwin" {
		cmd.Env = append(os.Environ(), "DYLD_LIBRARY_PATH="+libDir)
	} else {
		cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+libDir)
	}

	if err := cmd.Run(); err != nil {
		// Check if it's an exit code error
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("Executable returned non-zero exit code: %d", exitErr.ExitCode())
		}
		t.Fatalf("Failed to run executable: %v", err)
	}

	t.Logf("Shared library test passed: %s linked with %s", exePath, sharedLibPath)
}

func TestCrossTargetModulesAndHeaderUnits(t *testing.T) {
	testclue.SkipIfNoClangPP(t)
	dir := t.TempDir()
	moduleSource := filepath.Join(dir, "math.cppm")
	partitionSource := filepath.Join(dir, "math-detail.cpp")
	headerSource := filepath.Join(dir, "answer.hpp")
	mainSource := filepath.Join(dir, "main.cpp")
	for path, content := range map[string]string{
		partitionSource: "module math:detail;\nint detail() { return 40; }\n",
		moduleSource:    "export module math;\nimport :detail;\nexport int answer() { return detail(); }\n",
		headerSource:    "inline int header_answer() { return 2; }\n",
		mainSource:      "import math;\nimport \"answer.hpp\";\nint main() { return answer() + header_answer() - 42; }\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	warningsAsErrors := false
	cfg := &config.Config{
		Name: "modules", BuildDir: filepath.Join(dir, ".build"),
		Toolchain: config.Toolchain{Compiler: "clang", CXXStd: "c++20"},
		Targets: map[string]config.Target{
			"math": {Name: "math", Type: "static_library", Sources: []string{moduleSource, partitionSource}, WarningsAsErrors: &warningsAsErrors},
			"headers": {
				Name: "headers", Type: "interface_library",
				HeaderUnits: []config.HeaderUnit{{Name: "answer.hpp", Path: headerSource}}, WarningsAsErrors: &warningsAsErrors,
			},
			"app": {
				Name: "app", Type: "executable", Sources: []string{mainSource}, Depends: []string{"math", "headers"},
				WarningsAsErrors: &warningsAsErrors,
			},
		},
		Variants: map[string]config.Variant{"debug": {Name: "debug"}}, ActiveVariant: config.Variant{Name: "debug"},
	}
	builder, err := NewBuilder("clang", toolchain.HostPlatform(), VerbosityQuiet, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Build(t.Context(), Options{
		Config: cfg, Variant: "debug", BuildDir: cfg.BuildDir, Verbosity: VerbosityQuiet, Jobs: 1,
	}); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(cfg.BuildDir, "debug", "bin", plan.ExecutableName("app", toolchain.HostPlatform()))
	if err := exec.Command(executable).Run(); err != nil {
		t.Fatalf("module executable failed: %v", err)
	}
	if err := os.WriteFile(headerSource, []byte("inline int header_answer() { return 3; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Build(t.Context(), Options{
		Config: cfg, Variant: "debug", BuildDir: cfg.BuildDir, Verbosity: VerbosityQuiet, Jobs: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(executable).Run(); err == nil {
		t.Fatal("header-unit change did not rebuild its consumer")
	} else {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("changed module executable returned %v", err)
		}
	}
}

func TestPureCBuildDoesNotRequireCXX(t *testing.T) {
	cc, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not available")
	}
	ar, err := exec.LookPath("ar")
	if err != nil {
		t.Skip("ar not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "main.c")
	if err := os.WriteFile(source, []byte("int main(void) { return 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Name: "pure-c", BuildDir: filepath.Join(dir, "build"),
		Toolchain: config.Toolchain{Compiler: "clang", CC: cc, CXX: "missing-cxx-driver", AR: ar},
		Targets: map[string]config.Target{
			"app": {Name: "app", Type: "executable", Sources: []string{source}},
		},
		ActiveVariant: config.Variant{Name: "debug"},
	}
	builder, err := NewConfiguredBuilder(cfg.Toolchain, toolchain.HostPlatform(), dir, VerbosityQuiet, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := builder.Build(t.Context(), Options{Config: cfg, Variant: "debug", BuildDir: cfg.BuildDir}); err != nil {
		t.Fatal(err)
	}
}

func TestBuildDisambiguatesDuplicateSourceBasenames(t *testing.T) {
	testclue.SkipIfNoClangPP(t)

	tmpDir := t.TempDir()
	firstDir := filepath.Join(tmpDir, "first")
	secondDir := filepath.Join(tmpDir, "second")
	if err := os.MkdirAll(firstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secondDir, 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(firstDir, "same.cpp")
	second := filepath.Join(secondDir, "same.cpp")
	if err := os.WriteFile(first, []byte("int first() { return 1; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("int second() { return 2; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Toolchain: config.Toolchain{Compiler: "clang", Std: "c++17"},
		Targets: map[string]config.Target{
			"library": {
				Name:    "library",
				Type:    "static_library",
				Sources: []string{first, second},
			},
		},
	}
	builder, err := NewBuilder("clang", toolchain.HostPlatform(), VerbosityQuiet, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	buildDir := filepath.Join(tmpDir, ".build")
	if _, err := builder.Build(t.Context(), Options{
		Config: cfg, Variant: "debug", BuildDir: buildDir, Verbosity: VerbosityQuiet, Jobs: 2,
	}); err != nil {
		t.Fatal(err)
	}

	objects, err := filepath.Glob(filepath.Join(buildDir, "debug", "library", "obj", "*.o"))
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 2 || objects[0] == objects[1] {
		t.Fatalf("expected two distinct objects, got %v", objects)
	}
}

func TestBuildLinksTransitiveStaticLibraries(t *testing.T) {
	testclue.SkipIfNoClangPP(t)

	tmpDir := t.TempDir()
	sources := map[string]string{
		"bottom.cpp": `extern "C" int bottom() { return 42; }`,
		"middle.cpp": `extern "C" int bottom(); extern "C" int middle() { return bottom(); }`,
		"main.cpp":   `extern "C" int middle(); int main() { return middle() - 42; }`,
	}
	for name, contents := range sources {
		if err := os.WriteFile(filepath.Join(tmpDir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		Toolchain: config.Toolchain{Compiler: "clang", Std: "c++17"},
		Targets: map[string]config.Target{
			"bottom": {Name: "bottom", Type: "static_library", Sources: []string{filepath.Join(tmpDir, "bottom.cpp")}},
			"middle": {Name: "middle", Type: "static_library", Sources: []string{filepath.Join(tmpDir, "middle.cpp")}, Depends: []string{"bottom"}},
			"app":    {Name: "app", Type: "executable", Sources: []string{filepath.Join(tmpDir, "main.cpp")}, Depends: []string{"middle"}},
		},
	}
	builder, err := NewBuilder("clang", toolchain.HostPlatform(), VerbosityQuiet, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	buildDir := filepath.Join(tmpDir, ".build")
	if _, err := builder.Build(t.Context(), Options{
		Config: cfg, Variant: "debug", BuildDir: buildDir, Verbosity: VerbosityQuiet,
		Targets: []string{"app"}, Jobs: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(filepath.Join(buildDir, "debug", "bin", plan.ExecutableName("app", toolchain.HostPlatform()))).Run(); err != nil {
		t.Fatalf("transitively linked executable failed: %v", err)
	}
}

func TestBuildObjectlessSharedLibraryPreservesLibraryOrder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires GNU ld's left-to-right archive resolution")
	}
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip("gcc not installed")
	}
	t.Chdir(t.TempDir())
	files := map[string]string{
		"clue.cue": `name: "link-order"
toolchain: compiler: "gcc"
targets: {
	entry: {type: "static_library", sources: ["entry.c"], linkWhole: true, pic: true}
	api: {type: "shared_library", sources: ["api.c"]}
	support: {type: "static_library", sources: ["support.c"], pic: true}
	plugin: {type: "shared_library", depends: ["entry", "api", "support"], flags: linker: ["-Wl,--no-allow-shlib-undefined"]}
}
`,
		"entry.c": "int api(void); int entry(void) { return api(); }\n",
		// The shared API expects its consumer to supply this callback.
		"api.c":     "int support(void); int api(void) { return support(); }\n",
		"support.c": "int support(void) { return 42; }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.NewLoader().Load(".")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Build(t.Context(), Options{
		Config: cfg, Variant: "debug", BuildDir: cfg.BuildDir, Targets: []string{"plugin"}, Verbosity: VerbosityQuiet, Jobs: 1,
	}, toolchain.HostPlatform()); err != nil {
		t.Fatalf("linking shared library before its static callback provider: %v", err)
	}
}

func TestRebuildAfterPartialCompileFailure(t *testing.T) {
	testclue.SkipIfNoClang(t)
	t.Chdir(t.TempDir())
	cfg := &config.Config{Targets: map[string]config.Target{
		"app": {Name: "app", Type: "executable", Sources: []string{"main.c", "value.c"}},
	}}
	opts := Options{Config: cfg, Variant: "debug", BuildDir: ".build", Jobs: 2, KeepGoing: true}
	for _, broken := range []bool{false, true, false} {
		main, value := "int value(void); int main(void) { return value(); }", "int value(void) { return 0; }"
		if broken {
			main, value = "#error broken", "int value(void) { return 1; }"
		}
		for name, content := range map[string]string{"main.c": main, "value.c": value} {
			if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		result, err := Build(t.Context(), opts, toolchain.HostPlatform())
		if (err != nil) != broken {
			t.Fatalf("broken=%v, build error = %v", broken, err)
		}
		if !broken {
			if err := exec.Command(result.Targets[0].Output).Run(); err != nil {
				t.Fatalf("wrong object after revert: %v", err)
			}
		}
	}
}

func TestRebuildModuleImportersInOneBuild(t *testing.T) {
	testclue.SkipIfNoClangPP(t)
	t.Chdir(t.TempDir())
	cfg := &config.Config{
		Toolchain: config.Toolchain{Compiler: "clang", CXXStd: "c++20"},
		Targets: map[string]config.Target{
			"app": {Name: "app", Type: "executable", Sources: []string{"main.cpp", "math.cppm", "value.cppm"}, WarningsAsErrors: new(false)},
		},
	}
	opts := Options{Config: cfg, Variant: "debug", BuildDir: ".build", Jobs: 2}
	for file, source := range map[string]string{
		"main.cpp":  "import math;\nint main() { return answer; }\n",
		"math.cppm": "export module math;\nimport value;\nexport constexpr int answer = number;\n",
	} {
		if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int{1, 1, 2} {
		src := fmt.Sprintf("export module value;\nexport constexpr int number = %d;\n", want)
		if err := os.WriteFile("value.cppm", []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		result, err := Build(t.Context(), opts, toolchain.HostPlatform())
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(result.Targets[0].Output)
		var exit *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != want {
			t.Fatalf("importer returned %v, want exit %d", err, want)
		}
	}
}

func TestEditDuringColdCompilation(t *testing.T) {
	testclue.SkipIfNoClang(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell launcher")
	}
	for _, name := range []string{"main.c", "value.h", "first/value.h"} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("first", 0o755); err != nil {
				t.Fatal(err)
			}
			for path, content := range map[string]string{
				"main.c":  "#include <value.h>\nint main(void){return VALUE;}",
				"value.h": "#define VALUE 1",
				"launch.sh": `"$@" || exit 1
if [ -f edit ]; then
	mv edit "$EDIT_FILE"
fi`,
			} {
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("EDIT_FILE", name)
			edit := "#define VALUE 0"
			if name == "main.c" {
				edit = "int main(void){return 0;}"
			}
			if err := os.WriteFile("edit", []byte(edit), 0o644); err != nil {
				t.Fatal(err)
			}
			// Preserve a timestamp from before the compiler started.
			past := time.Now().Add(-time.Hour)
			if err := os.Chtimes("edit", past, past); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Toolchain: config.Toolchain{Compiler: "clang", Launcher: []string{"sh", "launch.sh"}}, Targets: map[string]config.Target{
				"app": {Name: "app", Type: "executable", Sources: []string{"main.c"}, Includes: []string{"first", "."}},
			}}
			opts := Options{Config: cfg, Variant: "debug", BuildDir: ".build", Jobs: 1}
			if _, err := Build(t.Context(), opts, toolchain.HostPlatform()); err != nil {
				t.Fatal(err)
			}
			result, err := Build(t.Context(), opts, toolchain.HostPlatform())
			if err != nil {
				t.Fatal(err)
			}
			if err := exec.Command(result.Targets[0].Output).Run(); err != nil {
				t.Fatalf("cached old object after editing %s: %v", name, err)
			}
		})
	}
}

func TestRebuildWhenCompilerIncludeIsShadowed(t *testing.T) {
	testclue.SkipIfNoClang(t)
	t.Chdir(t.TempDir())
	for _, dir := range []string{"quote", "first", "second"} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join("quote", "value.h"), []byte("/* quoted only */"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("main.c", []byte("#include \"value.h\"\n#include <value.h>\nint main(void){return VALUE;}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Toolchain: config.Toolchain{Compiler: "clang"}, Targets: map[string]config.Target{
		"app": {Name: "app", Type: "executable", Sources: []string{"main.c"}, Flags: config.Flags{Compiler: []string{"-iquote", "quote", "-Ifirst", "-I", "second"}}},
	}}
	opts := Options{Config: cfg, Variant: "debug", BuildDir: ".build", Jobs: 1}
	for i, dir := range []string{"second", "first"} {
		if err := os.WriteFile(filepath.Join(dir, "value.h"), fmt.Appendf(nil, "#define VALUE %d\n", 1-i), 0o644); err != nil {
			t.Fatal(err)
		}
		result, err := Build(t.Context(), opts, toolchain.HostPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if err := exec.Command(result.Targets[0].Output).Run(); err != nil {
				t.Fatalf("new header ignored: %v", err)
			}
		}
	}
}

func TestGeneratedHeaderPreservesTimestamp(t *testing.T) {
	testclue.SkipIfNoClang(t)
	if runtime.GOOS == "windows" {
		t.Skip("uses cp -p")
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("main.c", []byte("#include \"generated.h\"\nint main(void){return VALUE;}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Toolchain: config.Toolchain{Compiler: "clang"}, Targets: map[string]config.Target{
		"app": {Name: "app", Type: "executable", Sources: []string{"main.c"}, Depends: []string{"gen"}},
	}}
	past := time.Now().Add(-time.Hour)
	for i, src := range []string{"a.h", "b.h"} {
		if err := os.WriteFile(src, fmt.Appendf(nil, "#define VALUE %d\n", 1-i), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(src, past, past); err != nil {
			t.Fatal(err)
		}
		cfg.Targets["gen"] = config.Target{Name: "gen", Type: "custom", Inputs: []string{src}, Command: []string{"cp", "-p", src, "generated.h"}, Outputs: []string{"generated.h"}}
		if _, err := Build(t.Context(), Options{Config: cfg, Variant: "debug", BuildDir: ".build", Jobs: 1}, toolchain.HostPlatform()); err != nil {
			t.Fatal(err)
		}
	}
	if err := exec.Command(filepath.Join(".build", "debug", "bin", "app")).Run(); err != nil {
		t.Fatalf("used old header: %v", err)
	}
}
