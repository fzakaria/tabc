package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fzakaria/tabc/internal/image"
	"github.com/fzakaria/tabc/internal/netreg"
	"github.com/fzakaria/tabc/internal/plan"
	"github.com/fzakaria/tabc/internal/snapshot"
)

// restore starts a new container from a snapshot file `tabc park` wrote:
//
//	tabc restore [flags] <file>
//
// The program goes on from where the snapshot was taken, in the same
// process and with what it had in memory. What the program is was
// settled when the container the snapshot is of was run: the image, the
// command, the environment, the terminal, the memory and the CPUs come
// from the file, and a restore takes no flag for any of them.
//
// What a restore can say is where the new container stands: its name,
// its networks, its ports, and the directories of the host behind its
// volumes. Told nothing, the new container stands where the old one
// did, which is how a container put to sleep with `tabc park --stop`
// wakes. Told otherwise, the new container is a copy beside the first.

// restoreUsage is what a restore is called with.
const restoreUsage = "usage: tabc restore [-i] [--open | --link] [--name name] [--network network] [--network-alias name] [-p [address:]host:container] [-v directory:/path] <snapshot file>"

// restoreArgs is what the words after `restore` say.
type restoreArgs struct {
	// interactive keeps this command's input open for the program, and
	// open and link choose a browser someone brings, as for `run`.
	interactive bool
	open        bool
	link        bool

	// name is the new container's name when hasName is set, the empty
	// name included. Without the flag the new container has the old
	// one's name.
	name    string
	hasName bool

	// networks, when there are any, are the networks the new container
	// is on in place of the old one's, and aliases, when there are any,
	// the names beside its own it answers to on its networks in place
	// of the old one's.
	networks []string
	aliases  []string

	// publish are the published ports in place of the old container's
	// when hasPublish is set.
	publish    []plan.Publish
	hasPublish bool

	// volumes are directories of the host for volumes the guest has,
	// each named by the volume's path in the container.
	volumes []plan.Volume

	// file is the snapshot file.
	file string
}

// parseRestore reads the words after `restore`.
func parseRestore(args []string) (restoreArgs, error) {
	var parsed restoreArgs
	usage := errors.New(restoreUsage)

	index := 0
	value := func(flag, inline string, hasInline bool) (string, error) {
		if hasInline {
			return inline, nil
		}
		if index+1 >= len(args) {
			return "", fmt.Errorf("flag %s needs a value", flag)
		}
		index++
		return args[index], nil
	}

	for ; index < len(args); index++ {
		arg := args[index]

		// The one word that is not a flag is the file.
		if !strings.HasPrefix(arg, "-") {
			if parsed.file != "" {
				return parsed, usage
			}
			file, err := filepath.Abs(arg)
			if err != nil {
				return parsed, err
			}
			parsed.file = file
			continue
		}

		name, inline, hasInline := strings.Cut(arg, "=")
		var err error
		switch name {
		case "-i", "--interactive":
			parsed.interactive = true
		case "--open":
			parsed.open = true
		case "--link":
			parsed.link = true
		case "--name":
			parsed.name, err = value(name, inline, hasInline)
			parsed.hasName = true
		case "--network":
			var network string
			network, err = value(name, inline, hasInline)
			parsed.networks = append(parsed.networks, network)
		case "--network-alias":
			var alias string
			alias, err = value(name, inline, hasInline)
			if err == nil && !netreg.ValidName(alias) {
				err = fmt.Errorf("invalid network alias %q: a name has no path separator and no leading dot", alias)
			}
			parsed.aliases = append(parsed.aliases, alias)
		case "-p", "--publish":
			var text string
			text, err = value(name, inline, hasInline)
			if err == nil {
				var published plan.Publish
				published, err = parsePublish(text)
				parsed.publish = append(parsed.publish, published)
				parsed.hasPublish = true
			}
		case "-v", "--volume":
			var text string
			text, err = value(name, inline, hasInline)
			if err == nil {
				var volume plan.Volume
				volume, err = parseVolume(text)
				parsed.volumes = append(parsed.volumes, volume)
			}
		default:
			return parsed, fmt.Errorf("restore takes no flag %s: what the program is comes from the snapshot\n%s", name, restoreUsage)
		}
		if err != nil {
			return parsed, err
		}
	}

	if parsed.file == "" {
		return parsed, usage
	}
	return parsed, nil
}

// planRestore returns the plan of the new container with the id given,
// and the container's name: the plan in the snapshot's header, changed
// where the command line says the new container stands elsewhere.
func planRestore(header snapshot.Header, parsed restoreArgs, id string) (plan.Plan, string, error) {
	planned := header.Plan
	planned.Restore = parsed.file

	// The browser is this run's to choose, tabc's own unless told.
	planned.Browser = plan.BrowserHeadless
	if parsed.open {
		planned.Browser = plan.BrowserOpen
	}
	if parsed.link {
		planned.Browser = plan.BrowserLink
	}

	name := header.Name
	if parsed.hasName {
		name = parsed.name
	}

	// A volume is moved to another directory by its path in the
	// container. The guest's mounts are made: none can be added, and
	// none can change whether the guest may write.
	planned.Volumes = append([]plan.Volume{}, header.Plan.Volumes...)
	for _, moved := range parsed.volumes {
		at := volumeAt(planned.Volumes, moved.Target)
		if at < 0 {
			return planned, name, fmt.Errorf("the snapshot's container has no volume at %s: a restore can move a volume to another directory, not add one", moved.Target)
		}
		if planned.Volumes[at].ReadOnly != moved.ReadOnly {
			return planned, name, fmt.Errorf("the volume at %s cannot change whether it is read-only: the guest has it mounted", moved.Target)
		}
		planned.Volumes[at].Source = moved.Source
	}

	if parsed.hasPublish {
		planned.Publish = parsed.publish
	}

	planned.Networks = restoredNetworks(header, parsed, id, name)
	return planned, name, nil
}

// volumeAt returns the index of the volume at a path in the container,
// or -1.
func volumeAt(volumes []plan.Volume, target string) int {
	for index, volume := range volumes {
		if volume.Target == target {
			return index
		}
	}
	return -1
}

// restoredNetworks returns the networks the new container is on, and
// its names on each: its id, its name if it has one, and its aliases.
// The networks and the aliases are the old container's unless the
// command line gives others.
func restoredNetworks(header snapshot.Header, parsed restoreArgs, id, name string) []plan.Network {
	old := header.Plan.Networks

	networks := parsed.networks
	if len(networks) == 0 {
		for _, network := range old {
			networks = append(networks, network.Name)
		}
	}

	// The old container's aliases are its names on a network that are
	// neither its id, which `run` puts first, nor its name.
	aliases := parsed.aliases
	if len(aliases) == 0 && len(old) > 0 && len(old[0].Names) > 0 {
		for _, was := range old[0].Names[1:] {
			if was != header.Name {
				aliases = append(aliases, was)
			}
		}
	}

	names := []string{id}
	if name != "" {
		names = append(names, name)
	}
	names = append(names, aliases...)

	var restored []plan.Network
	for _, network := range networks {
		restored = append(restored, plan.Network{Name: network, Names: names})
	}
	return restored
}

// findRoot points the plan at the root file system the guest was
// running on: the layers of the image the snapshot's container was run
// from, from the cache or the registry. An image that is no longer the
// one the guest has open is refused, since the guest would read another
// image's files as its own.
func findRoot(planned *plan.Plan) error {
	// A container run from a bundle has its root where it was.
	if planned.Image == "" {
		return nil
	}

	cache, err := image.CacheDir()
	if err != nil {
		return err
	}
	pulled, err := image.Get(context.Background(), planned.Image, cache, image.UseCached, os.Stderr)
	if err != nil {
		return err
	}
	if pulled.ID != planned.ImageID {
		return fmt.Errorf("the snapshot is of a container run from %s as it was (%s), and that name is now another image (%s)", planned.Image, planned.ImageID, pulled.ID)
	}
	planned.Layers = pulled.Layers
	return nil
}

// restoreSnapshot starts a new container from a snapshot file and
// returns the program's status. givenRoot is the directory state is
// kept under, empty for the default.
func restoreSnapshot(givenRoot string, args []string) (int, error) {
	parsed, err := parseRestore(args)
	if err != nil {
		return 0, err
	}
	header, err := snapshot.ReadHeader(parsed.file)
	if err != nil {
		return 0, err
	}

	id, err := newID()
	if err != nil {
		return 0, err
	}
	planned, name, err := planRestore(header, parsed, id)
	if err != nil {
		return 0, err
	}
	if err := findRoot(&planned); err != nil {
		return 0, err
	}

	// The program has a terminal if it had one when the snapshot was
	// taken, whoever held the terminal's other end then.
	terminal := planned.Terminal != plan.TerminalNone
	return launch(givenRoot, id, name, planned, terminal, parsed.interactive)
}
