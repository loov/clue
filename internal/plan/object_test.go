package plan

import (
	"strings"
	"testing"
)

func TestObjectNamesDisambiguatesDuplicateBasenames(t *testing.T) {
	names := ObjectNames([]string{"src/client/main.cpp", "src/server/main.cpp", "src/util.cpp"})
	if names["src/client/main.cpp"] == names["src/server/main.cpp"] {
		t.Fatal("duplicate source basenames produced the same object name")
	}
	if names["src/util.cpp"] != "util.cpp.o" {
		t.Errorf("unique basename changed: %q", names["src/util.cpp"])
	}
}

func TestObjectNamesAcrossCaseChanges(t *testing.T) {
	a, b := "a/main.c", "b/Main.c"
	for _, other := range []string{ObjectNames([]string{b})[b], ObjectNames([]string{a, b})[b]} {
		if strings.EqualFold(ObjectNames([]string{a})[a], other) {
			t.Fatalf("case-insensitive collision with %q", other)
		}
	}
}
