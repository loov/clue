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
	testclue.SkipIfNoClang(t)
	dir := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const project = `name: "watch"
targets: api: {type: "static_library", sources: ["*.c"], headers:["*.def"]}`
	write("clue.cue", project)
	write("a.c", "int a;")
	write("a.def", "")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, clueBinary, "watch")
	cmd.Dir = dir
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
		t.Fatalf("watch stopped before %q: %v", want, scanner.Err())
	}
	wait("directories for changes")
	write("b.def", "")
	wait("b.def")
	wait("Total build time")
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
