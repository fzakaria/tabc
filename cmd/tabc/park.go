package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/fzakaria/tabc/internal/cli"
	"github.com/fzakaria/tabc/internal/state"
	"github.com/fzakaria/tabc/internal/supervisor"
)

// park saves a running container's guest:
//
//	tabc park <id or name>
//	tabc park [--stop] <id or name> <file>
//
// With no file, the container moves out of its browser tab. Its page
// saves the guest, the program in it stopped mid-step, and hands the
// snapshot to the supervisor. The tab can then be closed. The next
// browser to open the container's address resumes the guest, and the
// program carries on in the same process with what it had in memory.
// A container in tabc's own headless browser cannot be parked this
// way: no other browser can open its page.
//
// With a file, the guest is saved to the file and the container runs
// on, so a container can be saved as often as wanted. With --stop the
// container ends once the file is written. `tabc restore file` starts
// a new container from the file, as many times as wanted.

// The names of the numbers a page reports for a park (page/guest.js),
// and the units they are printed in.
const (
	statSnapshotBytes = "bytes"
	statStoredBytes   = "storedBytes"
	statSnapshotMs    = "snapshotMs"
	statEncodeMs      = "encodeMs"
	statCompressMs    = "compressMs"
	statStoreMs       = "storeMs"
	bytesPerMiB       = 1 << 20
)

// park saves the guest of the container the invocation names and
// writes what happened, and what can be done next, to out.
func park(inv cli.Invocation, out io.Writer) error {
	reference, err := inv.ID()
	if err != nil {
		return err
	}
	root := state.Root(inv.Root)

	// The file, absolute: the supervisor that writes the file runs in
	// another directory.
	request := supervisor.ParkRequest{Stop: inv.Stop}
	if len(inv.Args) > 1 {
		request.File, err = filepath.Abs(inv.Args[1])
		if err != nil {
			return err
		}
	}
	if request.Stop && request.File == "" {
		return errors.New("--stop needs a file to save the guest to: tabc park --stop <id> <file>")
	}

	// The container by its id, or by the name `tabc run` gave it.
	record, err := state.Find(root, reference)
	if err != nil {
		return err
	}
	if record.Status != state.Running {
		return fmt.Errorf("container %q is %s, not running", record.ID, record.Status)
	}

	result, err := supervisor.Park(filepath.Join(state.Dir(root, record.ID), state.SocketFile), request)
	if err != nil {
		return err
	}

	stats := result.Stats
	fmt.Fprintf(out, "saved %s: a snapshot of %.1f MiB, %.1f MiB as stored (guest saved in %.0f ms, encoded in %.0f ms, compressed in %.0f ms, stored in %.0f ms)\n",
		record.ID, stats[statSnapshotBytes]/bytesPerMiB, stats[statStoredBytes]/bytesPerMiB,
		stats[statSnapshotMs], stats[statEncodeMs], stats[statCompressMs], stats[statStoreMs])

	// What became of the container, and what the snapshot is for.
	switch {
	case request.File == "" && record.URL != "":
		fmt.Fprintf(out, "the container is parked. Open this page to resume it:\n  %s\n", record.URL)
	case request.File == "":
		fmt.Fprintln(out, "the container is parked, and resumes in the next browser to open its page")
	case request.Stop:
		fmt.Fprintf(out, "the container has stopped. Start it again, or a copy of it, with:\n  tabc restore %s\n", request.File)
	default:
		fmt.Fprintf(out, "the container runs on. Start a copy of it as it was just now with:\n  tabc restore %s\n", request.File)
	}
	return nil
}
