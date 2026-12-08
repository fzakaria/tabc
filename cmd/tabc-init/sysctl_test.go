//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSysctlPath checks where a kernel parameter's file is, for a name
// written with dots, as sysctl(8) and a container's configuration write
// one, and for a name written as a path, which is how a parameter of a
// network interface with a dot in the interface's name is written. A
// name that would leave the kernel's directory is refused. Each name
// is turned into a path under a made-up directory and compared.
func TestSysctlPath(t *testing.T) {
	const dir = "/proc/sys"

	paths := map[string]string{
		"kernel.randomize_va_space":      "/proc/sys/kernel/randomize_va_space",
		"net.ipv4.ip_forward":            "/proc/sys/net/ipv4/ip_forward",
		"net/ipv4/conf/eth0.100/forward": "/proc/sys/net/ipv4/conf/eth0.100/forward",
	}
	for name, want := range paths {
		got, err := sysctlPath(dir, name)
		if err != nil || got != want {
			t.Errorf("%q is at %q, %v; want %q", name, got, err, want)
		}
	}

	for _, name := range []string{"", "kernel..x", "../etc/passwd", "kernel/../../etc/passwd", "/etc/passwd", "kernel."} {
		if got, err := sysctlPath(dir, name); err == nil {
			t.Errorf("%q was taken as %q", name, got)
		}
	}
}

// TestApplySysctls checks that each parameter's value is written to
// the parameter's file, and that a parameter the kernel does not have
// is an error that names the parameter and makes no file. The kernel's
// directory is a temporary one holding two parameters.
func TestApplySysctls(t *testing.T) {
	dir := t.TempDir()
	kernel := filepath.Join(dir, "kernel")
	if err := os.Mkdir(kernel, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"randomize_va_space", "pid_max"} {
		if err := os.WriteFile(filepath.Join(kernel, name), []byte("2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	err := applySysctls(dir, map[string]string{
		"kernel.randomize_va_space": "0",
		"kernel.pid_max":            "4096",
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"randomize_va_space": "0", "pid_max": "4096"} {
		got, err := os.ReadFile(filepath.Join(kernel, name))
		if err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v; want %q", name, got, err, want)
		}
	}

	err = applySysctls(dir, map[string]string{"kernel.no_such_parameter": "1"})
	if err == nil || !strings.Contains(err.Error(), "kernel.no_such_parameter") {
		t.Errorf("a parameter the kernel lacks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(kernel, "no_such_parameter")); !os.IsNotExist(err) {
		t.Errorf("a file was made for a parameter the kernel lacks: %v", err)
	}
}
