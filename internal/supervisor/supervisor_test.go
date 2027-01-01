package supervisor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fzakaria/tabc/internal/state"
)

// TestGuestCPUs checks how many CPUs the guest boots with: the default
// when a container asks for none, and never more than the host has
// threads or the kernel has CPUs.
func TestGuestCPUs(t *testing.T) {
	cases := []struct {
		asked, threads, want int
	}{
		{asked: 0, threads: 1, want: 1},
		{asked: 0, threads: 2, want: 2},
		{asked: 2, threads: 1, want: 1},
		{asked: 0, threads: 64, want: defaultCPUs},
		{asked: 1, threads: 64, want: 1},
		{asked: 8, threads: 64, want: 8},
		{asked: 8, threads: 4, want: 4},
		{asked: 64, threads: 256, want: maxCPUs},
	}
	for _, c := range cases {
		if got := guestCPUs(c.asked, c.threads); got != c.want {
			t.Errorf("guestCPUs(%d, %d) = %d; want %d", c.asked, c.threads, got, c.want)
		}
	}
}

// TestRunRefusesEscapingID checks that a supervisor given an id that
// names a directory outside the root fails before writing anything
// there. The root is a temporary directory with a sibling beside it,
// and the supervisor's log must not appear in the sibling.
func TestRunRefusesEscapingID(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	victim := filepath.Join(base, "victim")
	for _, dir := range []string{root, victim} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if status := Run(Options{Root: root, ID: "../victim"}); status != ExitFailed {
		t.Errorf("Run exited with %d; want %d", status, ExitFailed)
	}

	// The log is the first file a supervisor writes.
	log := filepath.Join(victim, state.LogFile)
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("%s was written outside the root (stat: %v)", log, err)
	}
}
