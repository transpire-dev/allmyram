// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"allmyram.org/deploy"
	"allmyram.org/internal/components"
	"allmyram.org/internal/hostrender"
)

func runTool(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// The calls deploy/vmimage/build.sh makes print the components file's values.
func TestGetForBuildScript(t *testing.T) {
	f, err := components.Load()
	if err != nil {
		t.Fatal(err)
	}
	img := f.Images["mac"]
	gv := f.Components["gvisor"].Artifacts["arm64"]
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"get", "image", "mac", "arch"}, img.Arch},
		{[]string{"get", "image", "mac", "revision"}, strconv.Itoa(img.Revision)},
		{[]string{"get", "image", "mac", "garden_linux_tag"}, img.GardenLinuxTag},
		{[]string{"get", "image", "mac", "garden_linux_commit"}, img.GardenLinuxCommit},
		{[]string{"get", "image", "mac", "builder"}, img.Builder},
		{[]string{"get", "image", "mac", "build_vm_url"}, img.BuildVMURL},
		{[]string{"get", "image", "mac", "build_vm_sha512"}, img.BuildVMSHA512},
		{[]string{"get", "image", "mac", "components"}, "containerd runc cni-plugins gvisor"},
		{[]string{"get", "gvisor", "url", "--arch", "arm64"}, gv.URL},
		{[]string{"get", "gvisor", "checksum", "--arch", "arm64"}, gv.Checksum},
		{[]string{"get", "containerd", "version", "--arch", "arm64"}, f.Components["containerd"].Version},
		{[]string{"get", "runc", "version"}, f.Components["runc"].Version},
	} {
		code, out, errOut := runTool(tc.args...)
		if code != 0 || out != tc.want+"\n" || errOut != "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 0 and %q", strings.Join(tc.args, " "), code, out, errOut, tc.want)
		}
	}
}

// A wrong call exits 2 and says what is wrong.
func TestGetUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"get", "image", "mac"}, "get image needs a name and a field"},
		{[]string{"get", "image"}, "wrong number of arguments"},
		{[]string{"get", "image", "linux", "revision"}, `unknown image "linux"`},
		{[]string{"get", "image", "mac", "nope"}, `unknown image field "nope"`},
		{[]string{"get", "mac", "revision"}, `unknown component "mac"`},
		{[]string{"get", "gvisor", "url"}, "url needs --arch"},
	} {
		code, out, errOut := runTool(tc.args...)
		if code != 2 || out != "" || !strings.HasPrefix(errOut, "components: "+tc.want+"\n") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 2 and %q", strings.Join(tc.args, " "), code, out, errOut, tc.want)
		}
	}
}

// render writes hostrender.MacImage's files under --out with their modes and
// prints the two digests internal/vmimage pins.
func TestRenderMacImage(t *testing.T) {
	out := t.TempDir()
	code, stdout, stderr := runTool("render", "--image", "mac", "--out", out)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	files, err := hostrender.MacImage(hostrender.Images["mac"])
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(out, filepath.FromSlash(f.Path))
		b, err := os.ReadFile(p)
		if err != nil {
			t.Error(err)
			continue
		}
		if !bytes.Equal(b, f.Content) {
			t.Errorf("%s differs from what hostrender.MacImage renders", f.Path)
		}
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != f.Mode {
			t.Errorf("%s: mode %v (%v), want %v", f.Path, info.Mode().Perm(), err, f.Mode)
		}
	}
	sum := sha256.Sum256(deploy.Components)
	want := "ComponentsDigest " + hex.EncodeToString(sum[:]) + "\nRenderedDigest " + hostrender.Digest(files) + "\n"
	if stdout != want {
		t.Errorf("stdout %q, want %q", stdout, want)
	}
}

func TestRenderUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"render", "--image", "mac"}, "render needs --image and --out"},
		{[]string{"render", "--out", "x"}, "render needs --image and --out"},
		{[]string{"render", "--image", "linux", "--out", "x"}, `unknown image "linux"`},
	} {
		code, out, errOut := runTool(tc.args...)
		if code != 2 || out != "" || !strings.HasPrefix(errOut, "components: "+tc.want+"\n") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit 2 and %q", strings.Join(tc.args, " "), code, out, errOut, tc.want)
		}
	}
}
