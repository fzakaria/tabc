package snapshot

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fzakaria/tabc/internal/guest"
	"github.com/fzakaria/tabc/internal/plan"
)

// TestCreateAndOpen checks a snapshot file's round trip: what Create
// writes, Open reads back, the header whole and the guest's bytes
// exactly, from a file in a temporary directory.
func TestCreateAndOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "warm.snap")
	header := Header{
		Name:     "db",
		Encoding: "gzip",
		Plan: plan.Plan{
			Spec:     guest.Spec{Args: []string{"postgres"}},
			Terminal: plan.TerminalNone,
			Image:    "postgres:17",
			Volumes:  []plan.Volume{{Source: "/srv/data", Target: "/var/lib/postgresql"}},
		},
	}
	guestBytes := []byte("the guest's memory, as the page stored it")

	written, err := Create(path, header, bytes.NewReader(guestBytes))
	if err != nil {
		t.Fatal(err)
	}
	if written != int64(len(guestBytes)) {
		t.Errorf("Create said %d bytes of guest, want %d", written, len(guestBytes))
	}

	opened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if opened.Header.Version != Version || opened.Header.Name != "db" || opened.Header.Encoding != "gzip" {
		t.Errorf("header = %+v", opened.Header)
	}
	if got := opened.Header.Plan; got.Image != "postgres:17" || len(got.Volumes) != 1 || got.Volumes[0].Target != "/var/lib/postgresql" {
		t.Errorf("plan = %+v", got)
	}
	read, err := io.ReadAll(opened.Guest())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read, guestBytes) {
		t.Errorf("guest = %q", read)
	}
}

// TestCreateReplacesWhole checks that Create leaves either the old file
// or the new one: a guest that cannot be read to its end leaves the
// file that was there, and no temporary file beside it.
func TestCreateReplacesWhole(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "warm.snap")
	if _, err := Create(path, Header{Name: "first"}, strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}

	broken := io.MultiReader(strings.NewReader("half"), failingReader{})
	if _, err := Create(path, Header{Name: "second"}, broken); err == nil {
		t.Fatal("a guest that failed halfway was written")
	}

	header, err := ReadHeader(path)
	if err != nil || header.Name != "first" {
		t.Errorf("after a failed Create the file is %+v, %v", header, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("the directory holds %d files, want the snapshot alone", len(entries))
	}
}

// failingReader is a guest whose bytes stop coming.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("the page went away") }

// TestOpenRefusesOtherFiles checks that a file which is not a snapshot
// is refused as one, each case a file of other bytes: nothing, bytes
// of something else, a bare guest snapshot from the SDK, and a
// snapshot cut off inside its header.
func TestOpenRefusesOtherFiles(t *testing.T) {
	whole := filepath.Join(t.TempDir(), "whole.snap")
	if _, err := Create(whole, Header{Name: "db"}, strings.NewReader("guest")); err != nil {
		t.Fatal(err)
	}
	wholeBytes, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}

	others := map[string][]byte{
		"empty":       nil,
		"other bytes": []byte("#!/bin/sh\necho not a snapshot\n"),
		"bare guest":  []byte("KWSNAP1\n and then the machine"),
		"cut header":  wholeBytes[:len(magic)+6],
	}
	for name, content := range others {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(path, content, Mode); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path); !errors.Is(err, ErrNotSnapshot) {
				t.Errorf("Open = %v, want ErrNotSnapshot", err)
			}
		})
	}
}
