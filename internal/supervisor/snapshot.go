package supervisor

// Snapshot spike: `snapshot FILE` on the control socket asks the page
// for a snapshot of the running guest and writes it to FILE; a
// supervisor started with TABC_RESTORE=FILE serves that file to a page
// that boots from it. TABC_SNAP=1 makes a container snapshottable.

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	envSnap         = "TABC_SNAP"
	envRestore      = "TABC_RESTORE"
	requestSnapshot = "snapshot"
	toPageSnapshot  = "snapshot"
)

type snapper struct {
	session *session
	restore string
	logf    func(string, ...any)

	mu   sync.Mutex
	path string
	done chan error
}

// take asks the page for a snapshot and waits until it is written.
// ponytail: one snapshot at a time, no cancel; fine for a spike.
func (s *snapper) take(path string) error {
	s.mu.Lock()
	if s.done != nil {
		s.mu.Unlock()
		return errors.New("a snapshot is in progress")
	}
	s.path, s.done = path, make(chan error, 1)
	done := s.done
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.done = nil; s.mu.Unlock() }()

	start := time.Now()
	if err := s.session.send(pageMessage{Type: toPageSnapshot}); err != nil {
		return err
	}
	select {
	case err := <-done:
		s.logf("snapshot to %s took %s: %v", path, time.Since(start), err)
		return err
	case <-time.After(controlTimeout - time.Second):
		return errors.New("no snapshot from the page")
	}
}

// serve hands the page the snapshot to restore (GET), or takes the one
// it was asked for (POST; a text body is the page's error).
func (s *snapper) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if s.restore == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, s.restore)
		return
	}
	s.mu.Lock()
	path, done := s.path, s.done
	s.mu.Unlock()
	if done == nil {
		http.Error(w, "no snapshot asked for", http.StatusConflict)
		return
	}
	err := func() error {
		if failure := r.URL.Query().Get("error"); failure != "" {
			return fmt.Errorf("the page: %s", failure)
		}
		file, err := os.Create(path)
		if err != nil {
			return err
		}
		if _, err := io.Copy(file, r.Body); err != nil {
			file.Close()
			return err
		}
		return file.Close()
	}()
	done <- err
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
