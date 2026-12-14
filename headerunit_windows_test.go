package main

import (
	"os"
	"testing"
)

func TestMSVCHeaderUnitBuild(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"clue.cue": `name:"headers"
toolchain:{compiler:"msvc",cxxStd:"c++20"}
targets:app:{type:"executable",sources:["main.cpp"],includes:["."],headerUnits:[{name:"answer.hpp"}]}`,
		"answer.hpp": "inline int answer() { return 42; }\n",
		"main.cpp":   "import \"answer.hpp\";\nint main() { return answer() - 42; }\n",
	} {
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, code := runClue(t, dir, "run", "app")
	if code != 0 {
		t.Fatalf("MSVC header unit build and run exited %d: %s%s", code, stdout, stderr)
	}
}
