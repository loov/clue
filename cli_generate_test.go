package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/loov/clue/internal/deps"
)

func TestGenerateNinja_MaterializesEditedPatchesBeforeGlobbing(t *testing.T) {
	t.Chdir(t.TempDir())
	checksum := strings.Repeat("a", 64)
	dep := deps.NewTarballDependency("sdk", "https://example.com/sdk.tar.gz", checksum, "", nil)
	pristine := dep.PristinePath(".")
	if err := os.MkdirAll(filepath.Join(pristine, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed an already fetched archive so regeneration is entirely offline.
	files := map[string]string{
		filepath.Join(pristine, ".clue-dep"):    fmt.Sprintf(`{"name":"sdk","type":"tarball","url":%q,"checksum":%q}`, dep.URL, checksum),
		filepath.Join(pristine, "src", "sdk.c"): "int value = 1;\n",
		"main.c":                                "int main(void) { return 0; }\n",
		"clue.cue": fmt.Sprintf(`name: "app"
dependencies: sdk: {type: "tarball", url: %q, checksum: %q, patches: ["sdk.patch"], build: sources: ["src/**/*.c"]}
targets: app: {type: "executable", sources: ["main.c"], depends: ["sdk"]}
`, dep.URL, checksum),
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []int{2, 3} {
		patch := fmt.Sprintf("--- a/src/sdk.c\n+++ b/src/sdk.c\n@@ -1 +1 @@\n-int value = 1;\n+int value = %d;\n", value)
		if err := os.WriteFile("sdk.patch", []byte(patch), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := runGenerate(t.Context(), ".", "", "", "", "ninja"); code != 0 {
			t.Fatalf("generation after patch edit exited %d", code)
		}
		loaded, err := deps.NewPatch("sdk.patch")
		if err != nil {
			t.Fatal(err)
		}
		dep.Patches = []deps.Patch{loaded}
		path := filepath.Join(dep.CachePath("."), "src", "sdk.c")
		got, err := os.ReadFile(path)
		if err != nil || string(got) != fmt.Sprintf("int value = %d;\n", value) {
			t.Fatalf("patched source = %q, %v", got, err)
		}
		graph, err := os.ReadFile("build.ninja")
		if err != nil || !strings.Contains(string(graph), filepath.ToSlash(path)) {
			t.Fatalf("graph does not use patched source %q: %v", path, err)
		}
	}
}

func TestGenerate_WritesIntoOutDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	files := map[string]string{
		"main.c":   "int main(void) { return 0; }\n",
		"clue.cue": "name: \"app\"\ntargets: app: {type: \"executable\", sources: [\"main.c\"]}\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code := runGenerate(t.Context(), ".", filepath.Join("build", "gen"), "", "", "all"); code != 0 {
		t.Fatalf("generate exited %d", code)
	}
	for _, name := range []string{"build.ninja", "compile_commands.json"} {
		if _, err := os.Stat(filepath.Join("build", "gen", name)); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(name); err == nil {
			t.Errorf("%s written into the project directory", name)
		}
	}
	graph, err := os.ReadFile(filepath.Join("build", "gen", "build.ninja"))
	if err != nil || !strings.Contains(string(graph), "-out") {
		t.Errorf("regeneration does not write into the out directory: %v", err)
	}
}

// Each reference variant starts with an empty build directory.
const incrementalProject = `name:"demo"
defaultVariant:"default"
variants:{default:{},added:{},removed:{}}
`

func TestNinjaTracksSourceGlobs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("inspects archive using ar")
	}
	for _, tool := range []string{"ninja", "ar", "clang"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	for _, kind := range []string{"project", "vendored"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			root := "src"
			lib := "lib/libapi.a"
			write := func(path, data string) {
				t.Helper()
				path = filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "vendored" {
				root = "vendor/api/src"
				lib = "deps/api/lib/libapi.a"
				write("clue.cue", incrementalProject+`dependencies:api:{type:"vendored",path:"vendor/api",build:{targetType:"static_library",sources:["src/*.c"]}}
targets:app:{type:"executable",sources:["main.c"],depends:["api"]}`)
				write("main.c", "int a(void); int main(void){return a();}")
			} else {
				write("clue.cue", incrementalProject+`targets: api:{type:"static_library",sources:["src/**/*.c"]}`)
			}
			write(root+"/a.c", "int a(void){return 1;}")
			if _, stderr, code := runClue(t, dir, "generate", "ninja"); code != 0 {
				t.Fatal(stderr)
			}
			run := func(name string, args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), name, args...)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return string(out)
			}
			check := func(reference string, want bool) {
				t.Helper()
				run("ninja")
				run(clueBinary, "--variant", "default", "build")
				var fresh string
				if reference != "" {
					run(clueBinary, "--variant", reference, "build")
					fresh = run("ar", "t", filepath.Join(".build", reference, lib))
				}
				for _, build := range []string{".build/ninja", ".build"} {
					path := filepath.Join(build, "default", lib)
					got := run("ar", "t", path)
					if reference != "" && got != fresh {
						t.Fatalf("%s members %q, clean build %q", path, got, fresh)
					}
					if strings.Contains(got, "b.c.o") != want {
						t.Fatalf("%s: want b.c.o present=%t, got %s", path, want, got)
					}
				}
				if out := run("ninja"); !strings.Contains(out, "no work to do") {
					t.Errorf("unchanged build: %s", out)
				}
			}
			check("", false)
			added := root + "/b.c"
			remove := added
			if kind == "project" {
				remove = root + "/sub"
				added = remove + "/b.c"
			}
			write(added, "int b(void){return 2;}")
			check("added", true)
			if err := os.Rename(filepath.Join(dir, remove), filepath.Join(dir, "away")); err != nil {
				t.Fatal(err)
			}
			check("removed", false)
		})
	}
}

func TestNinjaTracksHeaderShadowing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a native POSIX executable")
	}
	for _, tool := range []string{"ninja", "clang"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	for _, env := range []bool{false, true} {
		t.Run(fmt.Sprintf("CPATH=%t", env), func(t *testing.T) {
			dir := t.TempDir()
			includes := `["first","second"]`
			if env {
				includes = "[]"
				t.Setenv("CPATH", strings.Join([]string{filepath.Join(dir, "first"), filepath.Join(dir, "second")}, string(os.PathListSeparator)))
			}
			for _, name := range []string{"first", "second"} {
				if err := os.MkdirAll(filepath.Join(dir, name, "api"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, body := range map[string]string{
				"clue.cue": incrementalProject + `targets: {
 gen:{type:"custom", outputs:["second"], command:["mkdir","-p","second"]}
 app:{type:"executable",sources:["main.c"],includes:` + includes + `,depends:["gen"]}
}`,
				"main.c":             "#include \"lookup.h\"\nint main(void){return VALUE;}",
				"lookup.h":           "#include <api/value.h>\n",
				"second/api/value.h": "#define VALUE 1\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, stderr, code := runClue(t, dir, "generate", "ninja"); code != 0 {
				t.Fatal(stderr)
			}
			ninja := func() string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "ninja")
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return string(out)
			}
			check := func(reference string, want int) {
				t.Helper()
				out := ninja()
				// Inspect both incremental outputs before another build can repair them.
				if _, stderr, code := runClue(t, dir, "--variant", "default", "build"); code != 0 {
					t.Fatal(stderr)
				}
				run := func(path string) int {
					t.Helper()
					cmd := exec.CommandContext(t.Context(), filepath.Join(dir, ".build", path, "bin", "app"))
					if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
						t.Fatal(err)
					}
					return cmd.ProcessState.ExitCode()
				}
				direct, generated := run("default"), run("ninja/default")
				if reference != "" {
					if _, stderr, code := runClue(t, dir, "--variant", reference, "build"); code != 0 {
						t.Fatal(stderr)
					}
					if clean := run(reference); clean != want {
						t.Fatalf("clean build returned %d, want %d", clean, want)
					}
				}
				if direct != want || generated != want {
					t.Fatalf("direct %d, Ninja %d, want %d: %s", direct, generated, want, out)
				}
				if out := ninja(); !strings.Contains(out, "no work to do") {
					t.Errorf("unchanged build: %s", out)
				}
			}
			check("", 1)
			header := filepath.Join(dir, "first", "api", "value.h")
			if err := os.WriteFile(header, []byte("#define VALUE 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			check("added", 0)
			if err := os.Rename(header, header+".old"); err != nil {
				t.Fatal(err)
			}
			check("removed", 1)
		})
	}
}

func TestNinjaRecreatesGeneratedInputs(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires Darwin bundles or ELF version scripts")
	}
	for _, tool := range []string{"ninja", "clang"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	t.Chdir(t.TempDir())
	extra, generated := `type:"shared_library",exports:["example"]`, "obj/exports.map"
	if runtime.GOOS == "darwin" {
		extra, generated = `type:"bundle",bundle:{extension:"clap",identifier:"local.plugin"}`, "Info.plist"
	}
	for name, body := range map[string]string{
		"clue.cue": `name:"demo"
targets:plugin:{sources:["plugin.c","other.c"],unity:{},` + extra + `}`,
		"plugin.c": "int example(void){return 1;}",
		"other.c":  "int other(void){return 2;}",
	} {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, code := runClue(t, ".", "generate", "ninja"); code != 0 {
		t.Fatal(stderr)
	}
	run := func() string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "ninja").CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	run()
	for _, file := range []string{generated, "unity/unity-c-001.c"} {
		path := filepath.Join(".build/ninja/default/plugin", file)
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		run()
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		if out := run(); !strings.Contains(out, "no work to do") {
			t.Errorf("unchanged build after restoring %s: %s", file, out)
		}
	}
}
