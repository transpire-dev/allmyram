// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command components queries deploy/components.toml so scripts and the build
// can read one pin without parsing TOML.
//
//	go run ./deploy/tools/components get <component> {version|url|checksum} --arch A
//	go run ./deploy/tools/components get image <name> <field>
//	go run ./deploy/tools/components payload --arch A --out FILE [--cache DIR]
//	go run ./deploy/tools/components render --image NAME --out DIR
//
// get prints the value and a newline. payload downloads containerd, runc and
// the CNI plugins for A into the cache (dist/cache by default), checks each
// against its pin, and writes the host payload archive that
// internal/hostpayload unpacks. render writes the files VM image NAME carries
// from deploy/linux's templates (internal/hostrender) under DIR, by their
// paths in the image and with their modes, for deploy/vmimage/build.sh to
// stage; it prints the two digests internal/vmimage pins the built image
// with. Exit status 0 on success, 1 when the components file does not load
// or a file can't be written, 2 on a usage error or an unknown component,
// image, arch or field.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"allmyram.org/deploy"
	"allmyram.org/internal/components"
	"allmyram.org/internal/hostrender"
)

const usage = `usage:
  components get <component> {version|url|checksum} --arch {amd64|arm64}
  components get image <name> <field>
  components payload --arch {amd64|arm64} --out FILE [--cache DIR]
  components render --image NAME --out DIR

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
	if len(args) > 0 && args[0] == "render" {
		return runRender(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "get" {
		return fail("expected the get, payload or render subcommand")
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

// runRender writes image's rendered files under the --out directory and prints
// ComponentsDigest and RenderedDigest, one per line, as internal/vmimage
// names them.
func runRender(args []string, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "components: "+format+"\n\n%s", append(a, usage)...)
		return 2
	}
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	image := fs.String("image", "", "")
	out := fs.String("out", "", "")
	if err := fs.Parse(args); err != nil {
		return fail("%v", err)
	}
	if *image == "" || *out == "" || fs.NArg() != 0 {
		return fail("render needs --image and --out")
	}
	f, err := components.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	values, ok := hostrender.Images[*image]
	if _, inFile := f.Images[*image]; !ok || !inFile {
		return fail("unknown image %q", *image)
	}
	files, err := hostrender.MacImage(values)
	if err != nil {
		fmt.Fprintf(stderr, "components: %v\n", err)
		return 1
	}
	for _, file := range files {
		if err := writeRendered(*out, file); err != nil {
			fmt.Fprintf(stderr, "components: %v\n", err)
			return 1
		}
	}
	sum := sha256.Sum256(deploy.Components)
	fmt.Fprintf(stdout, "ComponentsDigest %s\nRenderedDigest %s\n", hex.EncodeToString(sum[:]), hostrender.Digest(files))
	return 0
}

// writeRendered writes file under dir with its mode. A group can't be given
// to a file here, as the build runs as the user, so a file that names one is
// refused.
func writeRendered(dir string, file hostrender.File) error {
	if file.Group != "" {
		return fmt.Errorf("%s: owned by group %s, which render can't set", file.Path, file.Group)
	}
	p := filepath.Join(dir, filepath.FromSlash(file.Path))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, file.Content, file.Mode); err != nil {
		return err
	}
	// WriteFile's mode is cut by the umask and leaves an existing file's.
	return os.Chmod(p, file.Mode)
}
