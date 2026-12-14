package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/loov/clue/internal/testclue"
)

func TestWatchReloadsGlobsAndRecoversFromInvalidConfig(t *testing.T) {
	if os.Getenv("CLUE_WATCH_HELPER") == "1" {
		runCLI(t.Context(), []string{"watch"}, "test")
		return
	}
	testclue.SkipIfNoClang(t)
	dir := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const project = `name: "watch"
targets: api: {type: "static_library", sources: ["*.c"]}`
	write("clue.cue", project)
	write("a.c", "int a;")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWatchReloadsGlobsAndRecoversFromInvalidConfig$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CLUE_WATCH_HELPER=1")
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	scanner := bufio.NewScanner(output)
	wait := func(want string) {
		t.Helper()
		for scanner.Scan() {
			t.Log(scanner.Text())
			if strings.Contains(scanner.Text(), want) {
				return
			}
		}
		t.Fatalf("watch stopped before %q", want)
	}
	wait("directories for changes")
	write("b.c", "int b;")
	wait("Compiling: b.c")
	wait("Total build time")
	write("clue.cue", "name: {")
	wait("expected '}'")
	write("a.c", "int changed;")
	wait("expected '}'")
	write("clue.cue", project)
	wait("Compiling: a.c")
	wait("Total build time")
}
