// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command components queries deploy/components.toml so scripts and the build
// can read one pin without parsing TOML.
//
//	go run ./deploy/tools/components get <component> {version|url|checksum} --arch A
//	go run ./deploy/tools/components get image <name> <field>
//	go run ./deploy/tools/components payload --arch A --out FILE [--cache DIR]
//
// get prints the value and a newline. payload downloads containerd, runc and
// the CNI plugins for A into the cache (dist/cache by default), checks each
// against its pin, and writes the host payload archive that
// internal/hostpayload unpacks. Exit status 0 on success, 1 when the
// components file does not load, 2 on a usage error or an unknown component,
// image, arch or field.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"allmyram.org/internal/components"
)

const usage = `usage:
  components get <component> {version|url|checksum} --arch {amd64|arm64}
  components get image <name> <field>
  components payload --arch {amd64|arm64} --out FILE [--cache DIR]

component fields: version, url and checksum (url and checksum need --arch)
image fields: arch, revision, garden_linux_tag, garden_linux_commit, builder,
  build_vm_url, build_vm_sha512, components (space-separated)
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "components: "+format+"\n\n%s", append(a, usage)...)
		return 2
	}
	if len(args) > 0 && args[0] == "payload" {
		return runPayload(args[1:], stderr)
	}
	if len(args) == 0 || args[0] != "get" {
		return fail("expected the get or payload subcommand")
	}
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	arch := fs.String("arch", "", "")
	// Flags may follow the positional arguments, so parse in two passes.
	var pos []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return fail("%v", err)
		}
		rest = fs.Args()
		if len(rest) > 0 {
			pos = append(pos, rest[0])
			rest = rest[1:]
		}
	}
	if len(pos) != 2 && !(len(pos) == 3 && pos[0] == "image") {
		return fail("wrong number of arguments")
	}
	f, err := components.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var val string
	if pos[0] == "image" {
		if len(pos) != 3 {
			return fail("get image needs a name and a field")
		}
		val, err = imageField(f, pos[1], pos[2])
	} else {
		if len(pos) != 2 {
			return fail("get needs a component and a field")
		}
		val, err = componentField(f, pos[0], pos[1], *arch)
	}
	if err != nil {
		return fail("%v", err)
	}
	fmt.Fprintln(stdout, val)
	return 0
}

func componentField(f components.File, name, field, arch string) (string, error) {
	c, ok := f.Components[name]
	if !ok {
		return "", fmt.Errorf("unknown component %q", name)
	}
	if field == "version" {
		return c.Version, nil
	}
	if field != "url" && field != "checksum" {
		return "", fmt.Errorf("unknown field %q", field)
	}
	if arch == "" {
		return "", fmt.Errorf("%s needs --arch", field)
	}
	a, ok := c.Artifacts[arch]
	if !ok {
		return "", fmt.Errorf("component %s has no %s artifact", name, arch)
	}
	if field == "url" {
		return a.URL, nil
	}
	return a.Checksum, nil
}

func imageField(f components.File, name, field string) (string, error) {
	img, ok := f.Images[name]
	if !ok {
		return "", fmt.Errorf("unknown image %q", name)
	}
	switch field {
	case "arch":
		return img.Arch, nil
	case "revision":
		return strconv.Itoa(img.Revision), nil
	case "garden_linux_tag":
		return img.GardenLinuxTag, nil
	case "garden_linux_commit":
		return img.GardenLinuxCommit, nil
	case "builder":
		return img.Builder, nil
	case "build_vm_url":
		return img.BuildVMURL, nil
	case "build_vm_sha512":
		return img.BuildVMSHA512, nil
	case "components":
		return strings.Join(img.Components, " "), nil
	}
	return "", fmt.Errorf("unknown image field %q", field)
}
