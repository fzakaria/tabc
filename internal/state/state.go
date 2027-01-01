// Package state keeps what tabc knows about each container between the
// short-lived commands an engine runs: a directory per container under
// the runtime's root, holding the state file, the supervisor's control
// socket and its log.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fzakaria/tabc/internal/proc"
)

// Status is where a container is in its life, in the words of the OCI
// runtime specification.
type Status string

const (
	// Creating: the supervisor is starting the browser and the guest.
	Creating Status = "creating"
	// Created: the guest is up and waits for `start`.
	Created Status = "created"
	// Running: the container's program runs.
	Running Status = "running"
	// Stopped: the program ended, or the supervisor is gone.
	Stopped Status = "stopped"
)

// The files in a container's directory.
const (
	stateFile = "state.json"
	// SocketFile is the supervisor's control socket.
	SocketFile = "ctl.sock"
	// LogFile is the supervisor's log.
	LogFile = "supervisor.log"
)

// rootDirName is the directory state is kept in, under whichever
// directory the system keeps a user's short-lived files in.
const rootDirName = "tabc"

// What a container's id may not hold.
const (
	// idSeparators are the path separators of every system tabc runs on.
	idSeparators = `/\`
	// reservedPrefix starts the names of what the root holds besides
	// containers, such as the network registry (internal/netreg).
	reservedPrefix = "."
)

// The permissions of a container's directory and of its state file.
const (
	dirMode  = 0o711
	fileMode = 0o644
)

// Container is one container's record.
type Container struct {
	ID string `json:"id"`
	// Name is what a person called the container (`tabc run --name`),
	// and may be given wherever a person gives an id. Empty for a
	// container an engine made: an engine keeps its own names.
	Name        string            `json:"name,omitempty"`
	Bundle      string            `json:"bundle"`
	Pid         int               `json:"pid"`
	Status      Status            `json:"status"`
	Created     time.Time         `json:"created"`
	Annotations map[string]string `json:"annotations,omitempty"`

	// Profile is the browser's profile directory, which may be outside
	// the container's directory (internal/supervisor, makeProfile).
	Profile string `json:"profile,omitempty"`

	// URL is the container's page, set when a browser the supervisor
	// did not start is to load it.
	URL string `json:"url,omitempty"`

	// Snapshot is the file the guest is kept in while the container is
	// parked between pages, which is outside the container's directory
	// (internal/supervisor, ownSnapshotPath).
	Snapshot string `json:"snapshot,omitempty"`

	// Registrations are the files that put the container on tabc
	// networks (internal/netreg), removed with the container.
	Registrations []string `json:"registrations,omitempty"`
}

// Root returns the directory state is kept under: the one given, else
// the one the system has for the user (ownRoot).
func Root(given string) string {
	if given != "" {
		return given
	}
	return ownRoot()
}

// Dir returns a container's directory under root.
func Dir(root, id string) string {
	return filepath.Join(root, id)
}

// CheckID returns an error unless id can name a container's directory
// under the root: one path element, and no leading dot, which is kept
// for what the root holds besides containers. Both separators are
// refused on every system, so an id made on one cannot escape the root
// on another. filepath.IsLocal refuses the empty id, and on Windows
// the names that are not a directory under the root at all: a path
// relative to a drive, a stream of another file, a device. Create,
// Load and Remove all check the id, not only Create: an id that was
// never created must not be read or removed either. A caller that
// builds a path with Dir before any of the three has to check the id
// as well.
func CheckID(id string) error {
	if strings.ContainsAny(id, idSeparators) || strings.HasPrefix(id, reservedPrefix) || !filepath.IsLocal(id) {
		return fmt.Errorf("invalid container id %q", id)
	}
	return nil
}

// Create makes a container's directory, and fails if the id is taken.
func Create(root, id string) (string, error) {
	if err := CheckID(id); err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, dirMode); err != nil {
		return "", err
	}

	dir := Dir(root, id)
	if err := os.Mkdir(dir, dirMode); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("container %q already exists", id)
		}
		return "", err
	}
	return dir, nil
}

// Save writes a container's record, replacing the file in one step so a
// reader never sees half of one.
func Save(dir string, c Container) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}

	temporary := filepath.Join(dir, stateFile+".tmp")
	if err := os.WriteFile(temporary, data, fileMode); err != nil {
		return err
	}
	return os.Rename(temporary, filepath.Join(dir, stateFile))
}

// Load reads a container's record. A container whose supervisor is gone
// reads as stopped whatever the file says, since a supervisor that was
// killed could not write its last status.
func Load(root, id string) (Container, error) {
	var c Container

	if err := CheckID(id); err != nil {
		return c, err
	}

	data, err := os.ReadFile(filepath.Join(Dir(root, id), stateFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c, fmt.Errorf("container %q does not exist", id)
		}
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("container %q: %w", id, err)
	}

	if c.Status != Stopped && !proc.Alive(c.Pid) {
		c.Status = Stopped
	}
	return c, nil
}

// Remove deletes a container's directory, and what the record names
// elsewhere: the browser's profile and a parked guest's snapshot.
func Remove(root, id string) error {
	if err := CheckID(id); err != nil {
		return err
	}

	// What the record names outside the container's directory.
	if record, err := Load(root, id); err == nil {
		if record.Profile != "" {
			os.RemoveAll(record.Profile)
		}
		if record.Snapshot != "" {
			os.Remove(record.Snapshot)
		}
		for _, file := range record.Registrations {
			os.Remove(file)
		}
	}
	return os.RemoveAll(Dir(root, id))
}

// Alive reports whether a container's supervisor still exists. A
// container reads as stopped from the moment its program ends, and the
// supervisor is a little longer in going: it stops the browser first.
func Alive(c Container) bool {
	return proc.Alive(c.Pid)
}

// List returns every container under root, oldest first. A root that
// does not exist has none.
func List(root string) ([]Container, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var containers []Container
	for _, entry := range entries {
		// A leading dot is what the root holds besides containers, and
		// a directory with no record yet is a container being made.
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), reservedPrefix) {
			continue
		}
		record, err := Load(root, entry.Name())
		if err != nil {
			continue
		}
		containers = append(containers, record)
	}
	sort.Slice(containers, func(i, j int) bool {
		return containers[i].Created.Before(containers[j].Created)
	})
	return containers, nil
}

// Find returns the container a person means by a reference: the one
// with that id, else the one with that name. A name two containers
// share finds neither, since nothing says which was meant.
func Find(root, reference string) (Container, error) {
	if record, err := Load(root, reference); err == nil {
		return record, nil
	}

	containers, err := List(root)
	if err != nil {
		return Container{}, err
	}
	var named []Container
	for _, record := range containers {
		if record.Name == reference {
			named = append(named, record)
		}
	}
	switch len(named) {
	case 0:
		return Container{}, fmt.Errorf("container %q does not exist", reference)
	case 1:
		return named[0], nil
	default:
		return Container{}, fmt.Errorf("%d containers are named %q; give an id (tabc list)", len(named), reference)
	}
}
