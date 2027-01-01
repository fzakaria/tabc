package state

import (
	"os"
	"testing"
)

// TestWindowsOnlyIDsAreRefused checks the ids that only Windows reads
// as something other than a directory under the root: a path relative
// to a drive, a stream of another container's directory, and the names
// Windows keeps for devices. Each is tried against Create, Load and
// Remove under a temporary root that holds one container, which has to
// be there afterwards.
func TestWindowsOnlyIDsAreRefused(t *testing.T) {
	root := t.TempDir()
	dir, err := Create(root, "c1")
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"C:victim", "c1:stream", "NUL", "COM1"} {
		if _, err := Create(root, id); err == nil {
			t.Errorf("Create(%q) was accepted", id)
		}
		if _, err := Load(root, id); err == nil {
			t.Errorf("Load(%q) was accepted", id)
		}
		if err := Remove(root, id); err == nil {
			t.Errorf("Remove(%q) was accepted", id)
		}
	}

	// The one container is untouched.
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("%s is gone: %v", dir, err)
	}
}
