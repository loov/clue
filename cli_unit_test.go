package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/loov/clue/internal/config"
	"github.com/loov/clue/internal/testclue"
)

func TestRunCLI_CanceledContextReturnsSignalExitCode(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if code := runCLI(ctx, []string{"--version"}, "test"); code != 130 {
		t.Fatalf("runCLI() = %d, want 130", code)
	}
}

func TestSelectConfiguredTestsByNameAndLabel(t *testing.T) {
	cfg := &config.Config{Targets: map[string]config.Target{
		"unit": {Name: "unit", Test: &config.Test{Labels: []string{"fast"}}},
		"slow": {Name: "slow", Test: &config.Test{Labels: []string{"integration"}}},
		"app":  {Name: "app"},
	}}
	got, err := selectConfiguredTests(cfg, []string{"fast", "slow"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"slow", "unit"}) {
		t.Fatalf("selected tests = %v", got)
	}
}

func TestLoadConfigUsesSelectedTarget(t *testing.T) {
	dir := t.TempDir()
	contents := `name: "target-aware"
targets: app: {
	name: "app"
	type: "executable"
	sources: ["main.cpp"]
	defines: [if _target.os == "windows" {"WINDOWS_BUILD"}]
}`
	if err := os.WriteFile(filepath.Join(dir, "clue.cue"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, platform, err := loadConfig(dir, "", "windows-amd64", 0)
	if err != nil {
		t.Fatal(err)
	}
	if platform.String() != "windows-amd64" || !slices.Contains(cfg.Targets["app"].Defines, "WINDOWS_BUILD") {
		t.Fatalf("platform=%s defines=%v", platform, cfg.Targets["app"].Defines)
	}
}

func TestRunConfiguredTestUsesFileName(t *testing.T) {
	testclue.SkipIfNoClang(t)
	t.Chdir(t.TempDir())
	src := `name: "test"
variants: "debug-fast": {defines: ["FAST"]}
targets: check: {type: "executable", fileName: "custom.exe", sources: ["main.c"], test: {}}`
	if err := os.WriteFile("clue.cue", []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("main.c", []byte("int main(void) { return !FAST; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(t.Context(), []string{"-variant", "debug-fast", "test"}, "test"); code != 0 {
		t.Fatalf("test exit code = %d", code)
	}
}

func TestCleanDiscoveredVariant(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(config.VariantEnvVar, "")
	dir := filepath.Join(".build", config.UnnamedVariant)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(t.Context(), []string{"clean"}, "test"); code != 0 {
		t.Fatalf("clean exit code = %d", code)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed, got %v", dir, err)
	}
}

func TestRejectDuplicateTestOutputs(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(config.VariantEnvVar, "")
	const project = `name:"duplicate"
targets:{
a:{type:"executable",fileName:"check",sources:["main.c"],test:{}}
b:{type:"executable",fileName:"check",sources:["main.c"],test:{}}
}`
	if err := os.WriteFile("clue.cue", []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("main.c", []byte("int main(void){return 0;}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"validate", "test"} {
		if runCLI(t.Context(), []string{command}, "test") == 0 {
			t.Errorf("%s accepted duplicate outputs", command)
		}
	}
}
