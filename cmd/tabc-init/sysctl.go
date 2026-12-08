//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Kernel parameters: the `linux.sysctl` of a container's configuration
// and the `--sysctl` of a run. A container engine on a shared kernel
// sets only the parameters a namespace holds apart. The guest's kernel
// is the container's alone, so init sets whichever the container asks
// for, kernel.randomize_va_space among them.

// sysctlDir is where the kernel keeps a file for each parameter. The
// two separators are the dot a parameter's name is written with and
// the slash of the parameter's path.
const (
	sysctlDir     = "/proc/sys"
	nameSeparator = "."
	pathSeparator = "/"
)

// The parts of a path that name the directory itself and the one
// above, neither of which is a parameter.
const (
	partHere  = "."
	partAbove = ".."
)

// sysctlPath returns the file under dir that holds the parameter name.
// A name with a slash is a path already, and the dots in that name
// stay: "net/ipv4/conf/eth0.100/forwarding" names an interface with a
// dot. Any other name has its dots turned into slashes. A name with an
// empty part, or one that climbs out of dir, is refused.
func sysctlPath(dir, name string) (string, error) {
	relative := name
	if !strings.Contains(name, pathSeparator) {
		relative = strings.ReplaceAll(name, nameSeparator, pathSeparator)
	}

	for _, part := range strings.Split(relative, pathSeparator) {
		if part == "" || part == partHere || part == partAbove {
			return "", fmt.Errorf("%q is not a kernel parameter's name", name)
		}
	}
	return filepath.Join(dir, relative), nil
}

// applySysctls writes each parameter's value to the parameter's file
// under dir, in the order of the names so that two runs fail on the
// same parameter. A parameter the kernel does not have is an error: the
// file is opened, never made.
func applySysctls(dir string, sysctls map[string]string) error {
	names := make([]string, 0, len(sysctls))
	for name := range sysctls {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		path, err := sysctlPath(dir, name)
		if err != nil {
			return err
		}
		if err := writeSysctl(path, sysctls[name]); err != nil {
			return fmt.Errorf("setting the kernel parameter %s: %w", name, err)
		}
	}
	return nil
}

// writeSysctl writes value to a parameter's file, which must exist.
func writeSysctl(path, value string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteString(value)
	return errors.Join(err, file.Close())
}
