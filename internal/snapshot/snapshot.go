// Package snapshot is a parked guest as a file: what `tabc park <id>
// FILE` writes and `tabc restore FILE` starts a container from.
//
// The file is a magic line, the length of a header, the header as JSON,
// and then the guest as the container's page saved it: the unkernel
// SDK's snapshot, under gzip if the header says so. The header is what
// the guest's bytes do not say about the container: the plan the
// container was run from, so a restore needs to be told only what is to
// be different.
package snapshot

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/fzakaria/tabc/internal/plan"
)

// magic starts every snapshot file, and Version is the format the
// header's fields are in.
const (
	magic   = "TABCSNAP1\n"
	Version = 1
)

// Mode is a snapshot file's mode: the file holds the program's memory
// and the container's environment, with whatever secrets are in them.
const Mode = 0o600

// headerLengthSize is the size of the header's length in the file, and
// maxHeaderBytes the longest header read: a plan is a few kilobytes,
// and a length far past that is not a header's.
const (
	headerLengthSize = 4
	maxHeaderBytes   = 16 << 20
)

// temporarySuffix names the file a snapshot is written to before it
// takes the snapshot's own name.
const temporarySuffix = ".part"

// ErrNotSnapshot is the error for a file that is not a snapshot file.
var ErrNotSnapshot = errors.New("not a tabc snapshot")

// Header is what a snapshot file says about the guest it holds.
type Header struct {
	// Version is the format of the header, and Created when the guest
	// was saved.
	Version int       `json:"version"`
	Created time.Time `json:"created"`

	// Name is the name the container had, empty for none.
	Name string `json:"name,omitempty"`

	// Plan is the container the guest ran in: its image, terminal,
	// volumes, ports and networks. The guest carries on as that
	// container, wherever a restore does not say otherwise.
	Plan plan.Plan `json:"plan"`

	// Encoding is the content encoding the guest's bytes are under, as
	// the page stored them: empty for none, or "gzip".
	Encoding string `json:"encoding,omitempty"`
}

// Create writes a snapshot file at path with the guest's bytes read
// from guest, and returns how many bytes of guest were written. The
// file takes its name only once it is whole, so a snapshot that could
// not be written leaves whatever was at path.
func Create(path string, header Header, guest io.Reader) (int64, error) {
	header.Version = Version
	if header.Created.IsZero() {
		header.Created = time.Now().UTC()
	}
	encoded, err := json.Marshal(header)
	if err != nil {
		return 0, err
	}

	temporary := path + temporarySuffix
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, Mode)
	if err != nil {
		return 0, err
	}

	// The magic, the header's length, the header, the guest.
	written, err := writeAll(file, encoded, guest)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(temporary)
		return 0, err
	}
	if err := os.Rename(temporary, path); err != nil {
		os.Remove(temporary)
		return 0, err
	}
	return written, nil
}

// writeAll writes a snapshot file's parts to file and returns how many
// bytes of guest were written.
func writeAll(file *os.File, header []byte, guest io.Reader) (int64, error) {
	length := make([]byte, headerLengthSize)
	binary.LittleEndian.PutUint32(length, uint32(len(header)))
	for _, part := range [][]byte{[]byte(magic), length, header} {
		if _, err := file.Write(part); err != nil {
			return 0, err
		}
	}
	return io.Copy(file, guest)
}

// File is an open snapshot file.
type File struct {
	Header Header

	file *os.File
	// guestAt is where the guest's bytes start in the file, and
	// guestSize how many there are.
	guestAt   int64
	guestSize int64
}

// Open opens the snapshot file at path and reads its header. A file
// that is not a snapshot file is ErrNotSnapshot.
func Open(path string) (*File, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	opened, err := read(file)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return opened, nil
}

// read reads a snapshot file's header from an open file.
func read(file *os.File) (*File, error) {
	// The magic and the header's length.
	start := make([]byte, len(magic)+headerLengthSize)
	if _, err := io.ReadFull(file, start); err != nil || string(start[:len(magic)]) != magic {
		return nil, ErrNotSnapshot
	}
	length := int64(binary.LittleEndian.Uint32(start[len(magic):]))
	if length > maxHeaderBytes {
		return nil, ErrNotSnapshot
	}

	// The header.
	encoded := make([]byte, length)
	if _, err := io.ReadFull(file, encoded); err != nil {
		return nil, ErrNotSnapshot
	}
	var header Header
	if err := json.Unmarshal(encoded, &header); err != nil {
		return nil, ErrNotSnapshot
	}
	if header.Version != Version {
		return nil, fmt.Errorf("a snapshot of version %d, and this tabc reads version %d", header.Version, Version)
	}

	// The guest is the rest of the file.
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	guestAt := int64(len(start)) + length
	return &File{Header: header, file: file, guestAt: guestAt, guestSize: info.Size() - guestAt}, nil
}

// ReadHeader returns the header of the snapshot file at path.
func ReadHeader(path string) (Header, error) {
	opened, err := Open(path)
	if err != nil {
		return Header{}, err
	}
	defer opened.Close()
	return opened.Header, nil
}

// Guest returns the guest's bytes, as the page stored them. Each call
// returns a reader of its own, from the first byte.
func (f *File) Guest() *io.SectionReader {
	return io.NewSectionReader(f.file, f.guestAt, f.guestSize)
}

// Close closes the file.
func (f *File) Close() error {
	return f.file.Close()
}
