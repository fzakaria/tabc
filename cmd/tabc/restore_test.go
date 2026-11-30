package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fzakaria/tabc/internal/plan"
	"github.com/fzakaria/tabc/internal/snapshot"
)

// parkedHeader is the header of a snapshot of a container named db on
// the network app, with one volume, one published port and no terminal,
// for the tests of what a restore makes of it.
func parkedHeader() snapshot.Header {
	return snapshot.Header{
		Name: "db",
		Plan: plan.Plan{
			Terminal: plan.TerminalNone,
			Image:    "postgres:17",
			ImageID:  "sha256:aaaa",
			Volumes: []plan.Volume{
				{Source: "/srv/one", Target: "/data"},
				{Source: "/srv/conf", Target: "/etc/app", ReadOnly: true},
			},
			Publish:  []plan.Publish{{HostPort: 5432, GuestPort: 5432}},
			Networks: []plan.Network{{Name: "app", Names: []string{"0123456789ab", "db", "postgres"}}},
		},
	}
}

// TestParseRestore checks the words after `restore`: the flags, in
// their short, long and "=" forms, and the snapshot's file, which is
// kept absolute since the supervisor reads the file from another
// directory. It parses one command line, whose volume is a directory
// of the test's own, since a volume's directory has to be there.
func TestParseRestore(t *testing.T) {
	directory := t.TempDir()
	parsed, err := parseRestore([]string{
		"-i", "--link", "--name", "db-2", "--network=copy", "--network-alias", "db",
		"-p", "5433:5432", "-v", directory + ":/data", "warm.snap",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.interactive || !parsed.link || parsed.open {
		t.Errorf("switches: %+v", parsed)
	}
	if !parsed.hasName || parsed.name != "db-2" {
		t.Errorf("name: %+v", parsed)
	}
	if !reflect.DeepEqual(parsed.networks, []string{"copy"}) || !reflect.DeepEqual(parsed.aliases, []string{"db"}) {
		t.Errorf("networks %q, aliases %q", parsed.networks, parsed.aliases)
	}
	if !parsed.hasPublish || len(parsed.publish) != 1 || parsed.publish[0].HostPort != 5433 {
		t.Errorf("publish: %+v", parsed.publish)
	}
	if len(parsed.volumes) != 1 || parsed.volumes[0].Source != directory || parsed.volumes[0].Target != "/data" {
		t.Errorf("volumes: %+v", parsed.volumes)
	}
	if !filepath.IsAbs(parsed.file) || filepath.Base(parsed.file) != "warm.snap" {
		t.Errorf("file: %q", parsed.file)
	}
}

// TestParseRestoreRefused checks the command lines a restore cannot
// serve: no file, two files, and the flags of `run` that say what the
// program is, which the snapshot has already settled. Each case parses
// one command line and expects an error.
func TestParseRestoreRefused(t *testing.T) {
	refused := map[string][]string{
		"no file":         {"--name", "db"},
		"two files":       {"one.snap", "two.snap"},
		"a terminal":      {"-t", "warm.snap"},
		"an environment":  {"-e", "A=1", "warm.snap"},
		"a CPU count":     {"--cpus", "2", "warm.snap"},
		"an unknown flag": {"--frobnicate", "warm.snap"},
	}
	for name, args := range refused {
		t.Run(name, func(t *testing.T) {
			if parsed, err := parseRestore(args); err == nil {
				t.Errorf("parsed %q as %+v", args, parsed)
			}
		})
	}
}

// TestPlanRestoreAsParked checks a restore that is told nothing: the
// new container is the one the snapshot was taken of, with its name,
// volumes and ports, on its networks under the new container's id in
// place of the old one's.
func TestPlanRestoreAsParked(t *testing.T) {
	planned, name, err := planRestore(parkedHeader(), restoreArgs{file: "/tmp/warm.snap"}, "ffffffffffff")
	if err != nil {
		t.Fatal(err)
	}
	if name != "db" || planned.Restore != "/tmp/warm.snap" || planned.Browser != plan.BrowserHeadless {
		t.Errorf("name %q, plan %+v", name, planned)
	}
	if planned.Volumes[0].Source != "/srv/one" || planned.Publish[0].HostPort != 5432 {
		t.Errorf("volumes %+v, publish %+v", planned.Volumes, planned.Publish)
	}
	want := []plan.Network{{Name: "app", Names: []string{"ffffffffffff", "db", "postgres"}}}
	if !reflect.DeepEqual(planned.Networks, want) {
		t.Errorf("networks = %+v, want %+v", planned.Networks, want)
	}
}

// TestPlanRestoreAsCopy checks a restore told to be a second container
// beside the first: another name, another network with an alias,
// another port, the volume in another directory, and a browser someone
// opens. What it is not told, the read-only volume, stays.
func TestPlanRestoreAsCopy(t *testing.T) {
	parsed := restoreArgs{
		file:       "/tmp/warm.snap",
		link:       true,
		name:       "db-2",
		hasName:    true,
		networks:   []string{"copy"},
		aliases:    []string{"db"},
		publish:    []plan.Publish{{HostPort: 5433, GuestPort: 5432}},
		hasPublish: true,
		volumes:    []plan.Volume{{Source: "/srv/two", Target: "/data"}},
	}
	planned, name, err := planRestore(parkedHeader(), parsed, "ffffffffffff")
	if err != nil {
		t.Fatal(err)
	}
	if name != "db-2" || planned.Browser != plan.BrowserLink {
		t.Errorf("name %q, browser %q", name, planned.Browser)
	}
	wantVolumes := []plan.Volume{
		{Source: "/srv/two", Target: "/data"},
		{Source: "/srv/conf", Target: "/etc/app", ReadOnly: true},
	}
	if !reflect.DeepEqual(planned.Volumes, wantVolumes) {
		t.Errorf("volumes = %+v", planned.Volumes)
	}
	if len(planned.Publish) != 1 || planned.Publish[0].HostPort != 5433 {
		t.Errorf("publish = %+v", planned.Publish)
	}
	wantNetworks := []plan.Network{{Name: "copy", Names: []string{"ffffffffffff", "db-2", "db"}}}
	if !reflect.DeepEqual(planned.Networks, wantNetworks) {
		t.Errorf("networks = %+v, want %+v", planned.Networks, wantNetworks)
	}
}

// TestPlanRestoreVolumeRefused checks the volumes a restore cannot
// give: one at a path the guest has no volume at, since the guest's
// mounts are made, and one that changes whether the guest may write.
func TestPlanRestoreVolumeRefused(t *testing.T) {
	refused := map[string]plan.Volume{
		"a new path":    {Source: "/srv/x", Target: "/elsewhere"},
		"now writable":  {Source: "/srv/x", Target: "/etc/app"},
		"now read-only": {Source: "/srv/x", Target: "/data", ReadOnly: true},
	}
	for name, volume := range refused {
		t.Run(name, func(t *testing.T) {
			parsed := restoreArgs{file: "/tmp/warm.snap", volumes: []plan.Volume{volume}}
			_, _, err := planRestore(parkedHeader(), parsed, "ffffffffffff")
			if err == nil || !strings.Contains(err.Error(), volume.Target) {
				t.Errorf("planRestore = %v, want an error naming %s", err, volume.Target)
			}
		})
	}
}
