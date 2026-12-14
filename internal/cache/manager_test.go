package cache

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/loov/clue/internal/toolchain"
)

func TestNewManager_CreatesCacheDirectory(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Verify cache directory was created
	expectedCacheDir := filepath.Join(buildDir, "cache")
	if _, err := os.Stat(expectedCacheDir); err != nil {
		t.Errorf("cache directory not created: %v", err)
	}

	// Verify cache manager fields
	if cm.cacheDir != expectedCacheDir {
		t.Errorf("cacheDir = %s, want %s", cm.cacheDir, expectedCacheDir)
	}

	expectedManifestPath := filepath.Join(expectedCacheDir, "manifest.json")
	if cm.manifestPath != expectedManifestPath {
		t.Errorf("manifestPath = %s, want %s", cm.manifestPath, expectedManifestPath)
	}

	if cm.manifest == nil {
		t.Error("manifest is nil")
	}
}

func TestNeedsRebuild_ReturnsTrueForMissingEntry(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create a dummy source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Check if needs rebuild (should return true since not cached)
	needsRebuild, reason, header := cm.NeedsRebuild(
		srcPath,
		filepath.Join(buildDir, "test.o"),
		[]string{},
		IncludePaths{},
		os.Args[0],
		false,
	)

	if !needsRebuild {
		t.Error("expected needsRebuild=true for uncached file")
	}

	if reason != ReasonNotCached {
		t.Errorf("reason = %s, want %s", reason, ReasonNotCached)
	}

	if header != "" {
		t.Errorf("header = %s, want empty string", header)
	}
}

func TestNeedsRebuild_ReturnsTrueWhenForced(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create a dummy source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Check with forceRebuild=true
	needsRebuild, reason, header := cm.NeedsRebuild(
		srcPath,
		filepath.Join(buildDir, "test.o"),
		[]string{},
		IncludePaths{},
		os.Args[0],
		true, // forceRebuild
	)

	if !needsRebuild {
		t.Error("expected needsRebuild=true when forced")
	}

	if reason != ReasonForced {
		t.Errorf("reason = %s, want %s", reason, ReasonForced)
	}

	if header != "" {
		t.Errorf("header = %s, want empty string", header)
	}
}

func TestStoreResult_PersistsCompileInputs(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	srcContent := []byte("int main() { return 0; }")
	if err := os.WriteFile(srcPath, srcContent, 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Create object file
	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	// Create dep file
	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + "\n\n" + srcPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	// Any existing executable provides stable compiler metadata for this test.
	compilerPath := os.Args[0]

	// Generate flags using toolchain
	flags := toolchain.OptimizationFlag("fast")

	// Store the result
	err = cm.StoreResult(
		srcPath,
		objPath,
		depPath,
		[]string{flags},
		IncludePaths{Common: []string{srcDir}},
		compilerPath, cm.Snapshot(srcPath),
	)
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}

	if _, ok := cm.manifest[cm.abs(objPath)]; !ok {
		t.Error("stored result is missing from the manifest")
	}

	// Verify manifest was saved
	if err := cm.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cm.manifestPath); err != nil {
		t.Errorf("manifest file not created: %v", err)
	}
}

func TestCacheSeparatesOutputsForTheSameSource(t *testing.T) {
	tmpDir := t.TempDir()
	cm, err := NewManager(filepath.Join(tmpDir, "build"))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(tmpDir, "same.cpp")
	if err := os.WriteFile(source, []byte("int value() { return 1; }"), 0o644); err != nil {
		t.Fatal(err)
	}
	compiler, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"first", "second"} {
		object := filepath.Join(tmpDir, name+".o")
		depfile := filepath.Join(tmpDir, name+".d")
		if err := os.WriteFile(object, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(depfile, []byte(object+": "+source+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := cm.StoreResult(source, object, depfile, []string{name}, IncludePaths{}, compiler, cm.Snapshot(source)); err != nil {
			t.Fatal(err)
		}
		if rebuild, reason, _ := cm.NeedsRebuild(source, object, []string{name}, IncludePaths{}, compiler, false); rebuild {
			t.Errorf("%s output unexpectedly needs rebuild: %s", name, reason)
		}
	}
	if len(cm.manifest) != 2 {
		t.Fatalf("same source outputs collided in manifest: %#v", cm.manifest)
	}
}

func TestNeedsRebuild_ReturnsTrueWhenSourceChanges(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Create object and dep files
	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + "\n\n" + srcPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	compilerPath := os.Args[0]

	// Store the result
	err = cm.StoreResult(srcPath, objPath, depPath, []string{}, IncludePaths{}, compilerPath, cm.Snapshot(srcPath))
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}

	// Now modify the source file
	time.Sleep(10 * time.Millisecond) // Ensure different content
	if err := os.WriteFile(srcPath, []byte("int main() { return 1; }"), 0o644); err != nil {
		t.Fatalf("failed to write modified source file: %v", err)
	}
	cm.ForgetStats() // the next build

	// Check if needs rebuild
	needsRebuild, reason, _ := cm.NeedsRebuild(
		srcPath,
		objPath,
		[]string{},
		IncludePaths{},
		compilerPath,
		false,
	)

	if !needsRebuild {
		t.Error("expected needsRebuild=true after source changed")
	}

	// Could be ReasonNotCached (different hash) or ReasonSourceChanged
	if reason != ReasonNotCached {
		t.Logf("got reason=%s (acceptable, hash changed means not in cache)", reason)
	}
}

func TestNeedsRebuild_ReturnsTrueWhenHeaderChanges(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create header file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	headerPath := filepath.Join(srcDir, "config.h")
	if err := os.WriteFile(headerPath, []byte("#define VERSION 1"), 0o644); err != nil {
		t.Fatalf("failed to write header file: %v", err)
	}

	// Create source file that includes header
	srcPath := filepath.Join(srcDir, "test.cpp")
	srcContent := "#include \"config.h\"\nint main() { return VERSION; }"
	if err := os.WriteFile(srcPath, []byte(srcContent), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Create object file
	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	// Create dep file listing the header
	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + " " + headerPath + "\n\n" + srcPath + ":\n\n" + headerPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	// Create a fake compiler binary
	compilerPath := filepath.Join(tmpDir, "fake-clang")
	if err := os.WriteFile(compilerPath, []byte("#!/bin/sh\necho fake"), 0o755); err != nil {
		t.Fatalf("failed to write fake compiler: %v", err)
	}

	// Store the result
	err = cm.StoreResult(srcPath, objPath, depPath, []string{}, IncludePaths{}, compilerPath, cm.Snapshot(srcPath))
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}

	// First check - should not need rebuild
	needsRebuild, reason1, header1 := cm.NeedsRebuild(srcPath, objPath, []string{}, IncludePaths{}, compilerPath, false)
	if needsRebuild {
		t.Errorf("expected needsRebuild=false before header change, got reason=%s, header=%s", reason1, header1)
	}

	// Now modify the header
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(headerPath, []byte("#define VERSION 2"), 0o644); err != nil {
		t.Fatalf("failed to write modified header file: %v", err)
	}
	cm.ForgetStats() // the next build

	// Check if needs rebuild
	needsRebuild, reason, changedHeader := cm.NeedsRebuild(
		srcPath,
		objPath,
		[]string{},
		IncludePaths{},
		compilerPath,
		false,
	)

	if !needsRebuild {
		t.Error("expected needsRebuild=true after header changed")
	}

	if reason != ReasonHeaderChanged {
		t.Errorf("reason = %s, want %s", reason, ReasonHeaderChanged)
	}

	if changedHeader != headerPath {
		t.Errorf("changedHeader = %s, want %s", changedHeader, headerPath)
	}
}

func TestNeedsRebuild_TracksConditionalIncludes(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManager(filepath.Join(dir, "build"))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "conditional.cpp")
	object := filepath.Join(dir, "conditional.o")
	depFile := filepath.Join(dir, "conditional.d")
	compiler := filepath.Join(dir, "compiler")
	for path, content := range map[string]string{
		source:   "#if __has_include(\"optional.hpp\")\n#include \"optional.hpp\"\n#endif\n",
		object:   "object",
		depFile:  object + ": " + source + "\n",
		compiler: "compiler",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.StoreResult(source, object, depFile, nil, IncludePaths{}, compiler, manager.Snapshot(source)); err != nil {
		t.Fatal(err)
	}
	rebuild, reason, changed := manager.NeedsRebuild(source, object, nil, IncludePaths{}, compiler, false)
	if rebuild {
		t.Fatalf("unchanged missing conditional include rebuilt: %q, %q", reason, changed)
	}
	optional := filepath.Join(dir, "optional.hpp")
	if err := os.WriteFile(optional, []byte("#pragma once\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manager.ForgetStats() // the next build
	rebuild, reason, changed = manager.NeedsRebuild(source, object, nil, IncludePaths{}, compiler, false)
	if !rebuild || reason != ReasonConditionalInclude || changed != optional {
		t.Fatalf("NeedsRebuild() = %v, %q, %q", rebuild, reason, changed)
	}
}

func TestManifestPersistence_SurvivesManagerRestart(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	// Create first cache manager
	cm1, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create and cache a source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + "\n\n" + srcPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	// Create a fake compiler binary
	compilerPath := filepath.Join(tmpDir, "fake-clang")
	if err := os.WriteFile(compilerPath, []byte("#!/bin/sh\necho fake"), 0o755); err != nil {
		t.Fatalf("failed to write fake compiler: %v", err)
	}

	err = cm1.StoreResult(srcPath, objPath, depPath, []string{}, IncludePaths{}, compilerPath, cm1.Snapshot(srcPath))
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}
	if err := cm1.Flush(); err != nil {
		t.Fatal(err)
	}

	// Create second cache manager (loads existing manifest)
	cm2, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Verify cache still works
	needsRebuild, _, _ := cm2.NeedsRebuild(srcPath, objPath, []string{}, IncludePaths{}, compilerPath, false)
	if needsRebuild {
		t.Error("expected needsRebuild=false after loading persisted manifest")
	}

	// Verify manifest has the entry
	if len(cm2.manifest) != 1 {
		t.Errorf("manifest size = %d, want 1", len(cm2.manifest))
	}
}

func TestManifestSave_ReplacesFileAtomically(t *testing.T) {
	tmpDir := t.TempDir()
	targetPath := filepath.Join(tmpDir, "test.json")

	data := []byte(`{"test": "data"}`)

	// Test normal write
	err := atomicWrite(targetPath, data)
	if err != nil {
		t.Fatalf("atomicWrite failed: %v", err)
	}

	// Verify file exists and has correct content
	readData, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("failed to read file: %v", err)
	}

	if string(readData) != string(data) {
		t.Errorf("file content = %s, want %s", readData, data)
	}

	// Test overwrite
	newData := []byte(`{"test": "new data"}`)
	err = atomicWrite(targetPath, newData)
	if err != nil {
		t.Fatalf("atomicWrite overwrite failed: %v", err)
	}

	readData, err = os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("failed to read file: %v", err)
	}

	if string(readData) != string(newData) {
		t.Errorf("file content = %s, want %s", readData, newData)
	}

	// Verify no temp files left behind
	files, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("failed to read dir: %v", err)
	}

	for _, file := range files {
		if file.Name() != "test.json" {
			t.Errorf("unexpected file found: %s (temp file not cleaned up)", file.Name())
		}
	}
}

func TestNeedsRebuild_ReturnsTrueWhenObjectIsMissing(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Create object and dep files
	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + "\n\n" + srcPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	compilerPath := os.Args[0]

	// Store result
	err = cm.StoreResult(srcPath, objPath, depPath, []string{}, IncludePaths{}, compilerPath, cm.Snapshot(srcPath))
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}

	// Delete the object file
	if err := os.Remove(objPath); err != nil {
		t.Fatal(err)
	}

	// Check if needs rebuild
	needsRebuild, reason, _ := cm.NeedsRebuild(srcPath, objPath, []string{}, IncludePaths{}, compilerPath, false)

	if !needsRebuild {
		t.Error("expected needsRebuild=true when object file missing")
	}

	if reason != ReasonObjectMissing {
		t.Errorf("reason = %s, want %s", reason, ReasonObjectMissing)
	}
}

func TestNeedsRebuild_ReturnsTrueWhenDependencyFileIsMissing(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Create object and dep files
	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + "\n\n" + srcPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	compilerPath := os.Args[0]

	// Store result
	err = cm.StoreResult(srcPath, objPath, depPath, []string{}, IncludePaths{}, compilerPath, cm.Snapshot(srcPath))
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}

	// Delete the dep file
	if err := os.Remove(depPath); err != nil {
		t.Fatal(err)
	}

	// Check if needs rebuild
	needsRebuild, reason, _ := cm.NeedsRebuild(srcPath, objPath, []string{}, IncludePaths{}, compilerPath, false)

	if !needsRebuild {
		t.Error("expected needsRebuild=true when dep file missing")
	}

	if reason != ReasonDepFileMissing {
		t.Errorf("reason = %s, want %s", reason, ReasonDepFileMissing)
	}
}

func TestNeedsRebuild_ReturnsTrueWhenFlagsChange(t *testing.T) {
	tmpDir := t.TempDir()
	buildDir := filepath.Join(tmpDir, "build")

	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	// Create source file
	srcDir := filepath.Join(tmpDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("failed to create src dir: %v", err)
	}
	srcPath := filepath.Join(srcDir, "test.cpp")
	if err := os.WriteFile(srcPath, []byte("int main() { return 0; }"), 0o644); err != nil {
		t.Fatalf("failed to write source file: %v", err)
	}

	// Create object and dep files
	objDir := filepath.Join(tmpDir, "obj")
	if err := os.MkdirAll(objDir, 0o755); err != nil {
		t.Fatalf("failed to create obj dir: %v", err)
	}
	objPath := filepath.Join(objDir, "test.cpp.o")
	if err := os.WriteFile(objPath, []byte("fake object"), 0o644); err != nil {
		t.Fatalf("failed to write object file: %v", err)
	}

	depPath := filepath.Join(objDir, "test.cpp.d")
	depContent := "test.cpp.o: " + srcPath + "\n\n" + srcPath + ":\n"
	if err := os.WriteFile(depPath, []byte(depContent), 0o644); err != nil {
		t.Fatalf("failed to write dep file: %v", err)
	}

	compilerPath := os.Args[0]

	// Store result with one set of flags
	flags1 := []string{"-DFIRST", "-DSECOND"}
	err = cm.StoreResult(srcPath, objPath, depPath, flags1, IncludePaths{}, compilerPath, cm.Snapshot(srcPath))
	if err != nil {
		t.Fatalf("StoreResult failed: %v", err)
	}

	// Check with different flags
	flags2 := []string{"-DSECOND", "-DFIRST"}
	needsRebuild, reason, _ := cm.NeedsRebuild(srcPath, objPath, flags2, IncludePaths{}, compilerPath, false)

	if !needsRebuild {
		t.Error("expected needsRebuild=true when flags changed")
	}

	if reason != ReasonFlagsChanged {
		t.Errorf("reason = %s, want %s", reason, ReasonFlagsChanged)
	}
}

func TestManifest_StoresHeadersOnceAndDetectsChangesAfterRestart(t *testing.T) {
	dir := t.TempDir()
	header := filepath.Join(dir, "shared.h")
	if err := os.WriteFile(header, []byte("int x;"), 0o644); err != nil {
		t.Fatal(err)
	}
	compiler, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	buildDir := filepath.Join(dir, "build")
	cm, err := NewManager(buildDir)
	if err != nil {
		t.Fatal(err)
	}
	sources := []string{"a.cpp", "b.cpp"}
	for _, name := range sources {
		source, object, depfile := filepath.Join(dir, name), filepath.Join(dir, name+".o"), filepath.Join(dir, name+".d")
		for path, content := range map[string]string{source: "#include \"shared.h\"", object: "o", depfile: object + ": " + source + " " + header + "\n"} {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := cm.StoreResult(source, object, depfile, nil, IncludePaths{}, compiler, cm.Snapshot(source)); err != nil {
			t.Fatal(err)
		}
	}
	if err := cm.Flush(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cm.manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	// The manifest is JSON, which escapes the backslashes of Windows paths.
	encoded, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), string(encoded)); count != 1 {
		t.Errorf("header path stored %d times:\n%s", count, data)
	}

	restarted, err := NewManager(buildDir)
	if err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(dir, "a.cpp")
	if rebuild, reason, _ := restarted.NeedsRebuild(a, a+".o", nil, IncludePaths{}, compiler, false); rebuild {
		t.Fatalf("unchanged source needs rebuild: %s", reason)
	}
	later := time.Now().Add(time.Second)
	if err := os.WriteFile(header, []byte("int y;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(header, later, later); err != nil {
		t.Fatal(err)
	}
	restarted.ForgetStats() // the next build
	rebuild, reason, changed := restarted.NeedsRebuild(a, a+".o", nil, IncludePaths{}, compiler, false)
	if !rebuild || reason != ReasonHeaderChanged || changed != header {
		t.Fatalf("after header change: %v %s %q", rebuild, reason, changed)
	}
}

func TestManagerRemembersStatsUntilForgotten(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cm, err := NewManager(filepath.Join(dir, ".build"))
	if err != nil {
		t.Fatal(err)
	}
	header := filepath.Join(dir, "generated.h")
	if _, err := cm.stat(header); err == nil {
		t.Fatal("stat of a missing header succeeded")
	}
	if err := os.WriteFile(header, []byte("int x;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Within a build the remembered state stands, as nothing clue runs
	// wrote the file.
	if _, err := cm.stat(header); err == nil {
		t.Fatal("stat was not remembered")
	}
	// A custom target's command may write headers; after it, they're
	// checked afresh.
	cm.ForgetStats()
	if _, err := cm.stat(header); err != nil {
		t.Fatalf("stat after ForgetStats = %v, want the new header", err)
	}
}

func TestObjectHasOneCurrentSource(t *testing.T) {
	t.Chdir(t.TempDir())
	cm, err := NewManager("build")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"a.c", "b.c"} {
		for path, content := range map[string]string{source: "int x;", "same.o": source, "same.d": "same.o: " + source} {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := cm.StoreResult(source, "same.o", "same.d", nil, IncludePaths{}, os.Args[0], cm.Snapshot(source)); err != nil {
			t.Fatal(err)
		}
	}
	if rebuild, _, _ := cm.NeedsRebuild("a.c", "same.o", nil, IncludePaths{}, os.Args[0], false); !rebuild {
		t.Fatal("reused b.c's object for a.c")
	}
	cm.InvalidateObject("same.o")
	if rebuild, _, _ := cm.NeedsRebuild("b.c", "same.o", nil, IncludePaths{}, os.Args[0], false); !rebuild {
		t.Fatal("reused invalidated object")
	}
}

func TestNewHeaderShadowsCachedInclude(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dir := range []string{"src", "first", "second"} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		"src/main.c":     "#inc\\\nlude /* local */ <api.h>\n",
		"second/api.h":   "#include \"detail.h\"\n",
		"first/detail.h": "int value;",
		"main.o":         "object",
		"main.d":         "main.o: src/main.c second/api.h first/detail.h\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dirs := IncludePaths{Common: []string{"first", "second"}}
	manager, err := NewManager("build")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StoreResult("src/main.c", "main.o", "main.d", nil, dirs, os.Args[0], manager.Snapshot("src/main.c")); err != nil {
		t.Fatal(err)
	}
	if err := manager.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"first/api.h", "second/detail.h"} {
		if err := os.WriteFile(path, []byte("int other;"), 0o644); err != nil {
			t.Fatal(err)
		}
		restarted, err := NewManager("build")
		if err != nil {
			t.Fatal(err)
		}
		rebuild, _, changed := restarted.NeedsRebuild("src/main.c", "main.o", nil, dirs, os.Args[0], false)
		if !rebuild || restarted.abs(changed) != restarted.abs(path) {
			t.Fatalf("new %s: rebuild=%v, changed=%q", path, rebuild, changed)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
