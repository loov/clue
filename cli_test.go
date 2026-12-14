package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/loov/clue/internal/config"
)

// Helper to run clue with args and capture output
func runClue(t *testing.T, dir string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()

	cmd := exec.Command(clueBinary, args...)
	cmd.Dir = dir

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	exitCode = 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("failed to run clue: %v", err)
	}

	return outBuf.String(), errBuf.String(), exitCode
}

func TestCLI_HelpListsCommandsAndGlobalFlags(t *testing.T) {
	stdout, stderr, exitCode := runClue(t, ".", "--help")
	if exitCode != 0 {
		t.Fatalf("help failed with exit code %d: %s", exitCode, stderr)
	}
	for _, text := range []string{"Available commands:", "build", "format", "deps", "generate", "--variant", "--jobs"} {
		if !strings.Contains(stdout, text) {
			t.Errorf("help output does not contain %q:\n%s", text, stdout)
		}
	}
}

func TestCLI_HelpAndVersionCommands(t *testing.T) {
	stdout, stderr, exitCode := runClue(t, ".", "help", "build")
	if exitCode != 0 || !strings.Contains(stdout, "--variant") {
		t.Fatalf("clue help build = %d %q %q", exitCode, stdout, stderr)
	}
	stdout, stderr, exitCode = runClue(t, ".", "version")
	if exitCode != 0 || !strings.HasPrefix(stdout, "clue version ") {
		t.Fatalf("clue version = %d %q %q", exitCode, stdout, stderr)
	}
}

func TestCLI_QuietMode_NoOutputOnSuccess(t *testing.T) {
	testDir := freshProject(t, "multi-target")

	// Build with --quiet
	stdout, stderr, exitCode := runClue(t, testDir, "--quiet", "build")

	if exitCode != 0 {
		t.Fatalf("build failed with exit code %d: stderr=%s", exitCode, stderr)
	}

	// In quiet mode, stdout should be empty (no progress, no summary)
	if stdout != "" {
		t.Errorf("--quiet mode should produce no stdout, got: %q", stdout)
	}
}

func TestCLI_VerboseMode_ShowsCommands(t *testing.T) {
	testDir := freshProject(t, "multi-target")

	// Build with --verbose (using -v flag)
	stdout, _, exitCode := runClue(t, testDir, "-v", "build")

	if exitCode != 0 {
		t.Fatalf("build failed with exit code %d", exitCode)
	}

	// Verbose mode should show compiler command (contains "clang" or "g++")
	if !strings.Contains(stdout, "clang") && !strings.Contains(stdout, "g++") {
		t.Errorf("--verbose should show compiler commands, got: %s", stdout)
	}
}

func TestCLI_RejectsMutuallyExclusiveFlags(t *testing.T) {
	testDir := filepath.Join("testdata", "multi-target")

	_, stderr, exitCode := runClue(t, testDir, "--quiet", "-v", "build")

	if exitCode == 0 {
		t.Error("should fail when both --quiet and -v are specified")
	}

	if !strings.Contains(stderr, "mutually exclusive") && !strings.Contains(stderr, "cannot") {
		t.Errorf("should show mutual exclusion error, got: %s", stderr)
	}
}

func TestCLI_AcceptsFlagsAfterCommand(t *testing.T) {
	testDir := filepath.Join("testdata", "sample")

	stdout, stderr, exitCode := runClue(t, ".", "validate", "-dir", testDir, "-variant", "release")
	if exitCode != 0 {
		t.Fatalf("validate failed with exit code %d: %s", exitCode, stderr)
	}
	if !strings.Contains(stdout, "Applied variant: release") {
		t.Errorf("post-command variant flag was not applied:\n%s", stdout)
	}
}

func TestCLI_DirBuildsFromProjectDirectory(t *testing.T) {
	if _, err := exec.LookPath("clang++"); err != nil {
		t.Skip("clang++ not available")
	}

	projectDir := t.TempDir()
	config := `name: "dir-test"
version: "1.0.0"
buildDir: "output"
toolchain: {
	compiler: "clang"
	std: "c++17"
}
targets: app: {
	name: "app"
	type: "executable"
	sources: ["main.cpp"]
}
`
	if err := os.WriteFile(filepath.Join(projectDir, "clue.cue"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "main.cpp"), []byte("int main() { return 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, exitCode := runClue(t, t.TempDir(), "-dir", projectDir, "build")
	if exitCode != 0 {
		t.Fatalf("build failed with exit code %d: %s", exitCode, stderr)
	}
	artifact := testExecutablePath(filepath.Join(projectDir, "output", "default", "bin"), "app")
	if _, err := os.Stat(artifact); err != nil {
		t.Errorf("artifact was not written below the project directory: %v", err)
	}

	_, stderr, exitCode = runClue(t, t.TempDir(), "-dir", projectDir, "clean", "-all")
	if exitCode != 0 {
		t.Fatalf("clean failed with exit code %d: %s", exitCode, stderr)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "output")); !os.IsNotExist(err) {
		t.Errorf("configured build directory was not cleaned, stat error: %v", err)
	}
}

func TestCLI_BuildRejectsUnknownTarget(t *testing.T) {
	testDir := filepath.Join("testdata", "sample")

	_, stderr, exitCode := runClue(t, testDir, "build", "missing")
	if exitCode == 0 {
		t.Fatal("build accepted an unknown target")
	}
	if !strings.Contains(stderr, `target "missing" not found`) {
		t.Errorf("unexpected error: %s", stderr)
	}
}

func TestCLI_VerboseModeShowsCompilationTimes(t *testing.T) {
	testDir := freshProject(t, "multi-target")

	// Build with verbose to see timing
	stdout, _, exitCode := runClue(t, testDir, "-v", "build")

	if exitCode != 0 {
		t.Fatalf("build failed with exit code %d", exitCode)
	}

	// Should see timing indicators (ms, s, or time format)
	hasTimingIndicator := strings.Contains(stdout, "ms") ||
		strings.Contains(stdout, "s)") ||
		strings.Contains(stdout, "build time")

	if !hasTimingIndicator {
		t.Errorf("verbose output should include timing, got: %s", stdout)
	}
}

func TestCLI_RunCommand_BuildsAndExecutes(t *testing.T) {
	testDir := freshProject(t, "multi-target")

	// Build first (run command builds but multi-target has dependencies)
	_, stderr, exitCode := runClue(t, testDir, "build")
	if exitCode != 0 {
		t.Fatalf("build failed with exit code %d: stderr=%s", exitCode, stderr)
	}

	// Run the target (should execute already-built binary)
	_, stderr, exitCode = runClue(t, testDir, "run", "calculator")

	// The calculator returns non-zero unless every calculation succeeds.
	if exitCode != 0 {
		t.Fatalf("run failed with exit code %d: stderr=%s", exitCode, stderr)
	}
}

func TestCLI_RunCommand_PassesArguments(t *testing.T) {
	testDir := freshProject(t, "args-test")

	// Run with arguments
	stdout, _, exitCode := runClue(t, testDir, "run", "echoargs", "arg1", "arg2")

	if exitCode != 0 {
		t.Fatalf("run failed with exit code %d", exitCode)
	}

	// Should see the arguments in output
	if !strings.Contains(stdout, "arg1") || !strings.Contains(stdout, "arg2") {
		t.Errorf("run should pass arguments to program, got: %s", stdout)
	}
}

func TestCLI_RunCommand_FailsOnNonExecutable(t *testing.T) {
	// Need a test project with a library target
	testDir := filepath.Join("testdata", "multi-target")
	if _, err := os.Stat(testDir); os.IsNotExist(err) {
		t.Skip("testdata/multi-target not found")
	}

	// Try to run a library target
	_, stderr, exitCode := runClue(t, testDir, "run", "mathlib")

	if exitCode == 0 {
		t.Error("run should fail for non-executable targets")
	}

	if !strings.Contains(stderr, "not an executable") {
		t.Errorf("should show 'not an executable' error, got: %s", stderr)
	}
}

func TestCLI_RunCommand_FailsOnMissingTarget(t *testing.T) {
	testDir := filepath.Join("testdata", "multi-target")

	_, stderr, exitCode := runClue(t, testDir, "run", "nonexistent")

	if exitCode == 0 {
		t.Error("run should fail for missing targets")
	}

	if !strings.Contains(stderr, "not found") {
		t.Errorf("should show 'not found' error, got: %s", stderr)
	}
}

func TestCLI_BuildDetectsModuleInterfaces(t *testing.T) {
	// Test module detection (doesn't require full compilation)
	testDir := filepath.Join("testdata", "module-test")
	if _, err := os.Stat(testDir); os.IsNotExist(err) {
		t.Skip("testdata/module-test not found")
	}

	// Just validate the config - this tests module detection without needing clang-scan-deps
	_, stderr, exitCode := runClue(t, testDir, "validate")

	// Validation should succeed (module detection is separate from compilation)
	if exitCode != 0 {
		t.Errorf("validate should succeed for module project: %s", stderr)
	}
}

func TestCLI_BuildCompilesModuleConsumer(t *testing.T) {
	// Check if clang-scan-deps is available
	if _, err := exec.LookPath("clang-scan-deps"); err != nil {
		t.Skip("clang-scan-deps not available, skipping module build test")
	}

	testDir := freshProject(t, "module-test")

	stdout, stderr, exitCode := runClue(t, testDir, "-v", "run", "moduletest")
	if exitCode != 0 {
		t.Fatalf("module build failed with exit code %d: %s", exitCode, stderr)
	}
	if !strings.Contains(stdout, "Module compilation order:") {
		t.Errorf("module compilation order missing from output: %s", stdout)
	}
	if !strings.Contains(stdout, "Hello from module!") {
		t.Errorf("module executable output missing: %s", stdout)
	}
}

func TestCLI_ShowcaseTestsPass(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the showcase is not verified with clang on Windows")
	}
	testDir := freshProject(t, "showcase")

	stdout, stderr, exitCode := runClue(t, testDir, "test")
	if exitCode != 0 {
		t.Fatalf("clue test = %d\nstdout: %s\nstderr: %s", exitCode, stdout, stderr)
	}
	for _, name := range []string{"rle_test", "base16_test", "rot13_test", "crc32_test", "cli_test"} {
		if !strings.Contains(stdout, "[PASS] "+name) {
			t.Errorf("%s did not pass:\n%s", name, stdout)
		}
	}
}

func TestToolchainSummaryLeavesOutUnsetFields(t *testing.T) {
	for _, test := range []struct {
		toolchain config.Toolchain
		want      string
	}{
		{config.Toolchain{}, ""},
		{config.Toolchain{Compiler: "clang"}, "clang"},
		{config.Toolchain{CXXStd: "c++20"}, "(C++: c++20)"},
		{config.Toolchain{Compiler: "gcc", CStd: "c17", CXXStd: "c++23"}, "gcc (C: c17, C++: c++23)"},
	} {
		if got := toolchainSummary(test.toolchain); got != test.want {
			t.Errorf("toolchainSummary(%+v) = %q, want %q", test.toolchain, got, test.want)
		}
	}
}

func TestCLI_PartialBuildReportsCompiledAndCachedFiles(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"main.c": "int main(void) { return 0; }",
		"lib.c":  "int value(void) { return 1; }",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, code := runClue(t, dir, "build"); code != 0 {
		t.Fatal(stderr)
	}
	if err := os.WriteFile(filepath.Join(dir, "lib.c"), []byte("int value(void) { return 42; }"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runClue(t, dir, "build")
	if code != 0 || !strings.Contains(out, "Built 1 file, 1 cached") {
		t.Fatalf("incremental build = %d\n%s%s", code, out, stderr)
	}
}

func TestCLI_DependencyCompilationInSummary(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"clue.cue": `name:"demo"
dependencies:foo:{type:"vendored",path:"foo",build:{targetType:"static_library",sources:["lib.c"]}}
targets:app:{type:"executable",sources:["main.c"],depends:["foo"]}`,
		"main.c":    "int value(void); int main(void){return value();}",
		"foo/lib.c": "int value(void){return 1;}",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, code := runClue(t, dir, "build"); code != 0 {
		t.Fatal(stderr)
	}
	if err := os.WriteFile(filepath.Join(dir, "foo", "lib.c"), []byte("int value(void){return 22;}"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runClue(t, dir, "build")
	if code != 0 || strings.Contains(out, "Up to date") || !strings.Contains(out, "Built 1 file, 1 cached") {
		t.Fatalf("dependency rebuild = %d\n%s%s", code, out, stderr)
	}
}

func TestCLI_CaseDistinctTargets(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	t.Setenv(config.VariantEnvVar, "")
	for path, content := range map[string]string{
		"clue.cue": `name: "case"
toolchain: compiler: "clang"
targets: {
	app: {type:"executable", fileName:"first.exe", sources:["a/main.c"]}
	App: {type:"executable", fileName:"second.exe", sources:["b/main.c"]}
}`,
		"a/main.c": "int main(void) { return 11; }\n",
		"b/main.c": "int main(void) { return 22; }\n",
	} {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i, target := range []string{"app", "App", "app"} {
		_, stderr, code := runClue(t, dir, "--quiet", "run", target)
		if want := []int{11, 22, 11}[i]; code != want {
			t.Fatalf("run %s returned %d, want %d: %s", target, code, want, stderr)
		}
	}
}
