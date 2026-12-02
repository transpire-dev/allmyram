// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"allmyram.org/job"
)

// mapVolumes decides what each named volume of the selected services
// becomes. A volume whose top-level definition carries
// x-allmyram: {pad: {scope, max}} is a pad, mounted only into the job
// service (jobName). Any other named volume is per-run storage in its one
// container's filesystem, so it adds nothing to the job and may not be
// shared between containers.
func mapVolumes(volumes types.Volumes, services []types.ServiceConfig, jobName string) ([]job.Pad, []Problem) {
	var pads []job.Pad
	var problems []Problem
	users := map[string][]string{} // per-run volume -> services mounting it
	for _, svc := range services {
		for _, v := range svc.Volumes {
			if v.Type != types.VolumeTypeVolume {
				continue
			}
			refuse := func(reason string) {
				problems = append(problems, Problem{Service: svc.Name, Field: "volumes",
					Reason: fmt.Sprintf("%s at %s: %s", volumeName(v), v.Target, reason)})
			}
			if reason := mountRefusal(v, volumes[v.Source]); reason != "" {
				refuse(reason)
				continue
			}
			if v.Source == "" {
				continue // anonymous: per-run storage of its own
			}
			pad, isPad, err := volumePad(v.Source, volumes[v.Source])
			switch {
			case !isPad && v.ReadOnly:
				refuse(reasonReadOnly)
			case !isPad:
				if names := users[v.Source]; len(names) == 0 || names[len(names)-1] != svc.Name {
					users[v.Source] = append(names, svc.Name)
				}
			case svc.Name != jobName:
				problems = append(problems, Problem{Service: svc.Name, Field: "volumes",
					Reason: v.Source + " is a pad, and pads are mounted only into the job service"})
			case err != nil:
				problems = append(problems, Problem{Service: svc.Name, Field: "volumes", Reason: err.Error()})
			default:
				pad.Path = path.Clean(v.Target)
				pad.ReadOnly = v.ReadOnly
				pads = append(pads, pad)
			}
		}
	}
	for _, name := range sortedKeys(users) {
		if names := users[name]; len(names) > 1 {
			problems = append(problems, Problem{Service: names[0], Field: "volumes",
				Reason: fmt.Sprintf("%s is shared between %s; a volume can't yet be shared between containers",
					name, strings.Join(names, " and "))})
		}
	}
	return pads, problems
}

// reasonReadOnly is why a read-only per-run volume is refused.
const reasonReadOnly = "a read-only mount of per-run storage isn't supported, so writes Compose would deny would succeed"

// mountRefusal says why a volume mount can't be honoured, or "" when it
// can: settings of the mount or of the top-level volume that change what
// the container sees. vol is the zero value for an anonymous volume.
func mountRefusal(v types.ServiceVolumeConfig, vol types.VolumeConfig) string {
	switch {
	case v.Volume != nil && v.Volume.NoCopy:
		return "nocopy is not supported: the path keeps what the image has there"
	case v.Volume != nil && v.Volume.Subpath != "":
		return "subpath is not supported: the volume is per-run storage, with no subdirectories to choose from"
	case v.Source == "" && v.ReadOnly:
		return reasonReadOnly
	case bool(vol.External):
		return "external volumes are not supported: the volume would not be the existing one"
	case vol.Driver != "" && vol.Driver != "local":
		return "volume driver " + strconv.Quote(vol.Driver) + " is not supported"
	case len(vol.DriverOpts) > 0:
		return "driver_opts are not supported: they would change what is mounted"
	}
	return ""
}

// volumePad reads a top-level volume's x-allmyram.pad. isPad says whether
// the volume is a pad at all; err says what is wrong with its settings.
// The pad's Path and ReadOnly come from the mount, not the volume.
func volumePad(name string, vol types.VolumeConfig) (pad job.Pad, isPad bool, err error) {
	ext, ok := vol.Extensions["x-allmyram"]
	if !ok {
		return job.Pad{}, false, nil
	}
	fail := func(format string, args ...any) (job.Pad, bool, error) {
		return job.Pad{}, true, fmt.Errorf("%s: x-allmyram: "+format, append([]any{name}, args...)...)
	}
	settings, ok := ext.(map[string]any)
	if !ok {
		return fail("want a mapping such as {pad: {scope: repo}}")
	}
	for k := range settings {
		if k != "pad" {
			return fail("unknown key %q", k)
		}
	}
	raw, ok := settings["pad"]
	if !ok {
		return fail("want a pad key")
	}
	if !job.ValidPadName(name) {
		return fail("%q is not a valid pad name (a lowercase DNS label)", name)
	}
	pad = job.Pad{Name: name, Scope: job.PadRepo}
	if raw == nil { // pad: with no value
		return pad, true, nil
	}
	opts, ok := raw.(map[string]any)
	if !ok {
		return fail("pad: want a mapping such as {scope: global, max: 10G}")
	}
	for _, k := range sortedKeys(opts) {
		switch v := opts[k]; k {
		case "scope":
			switch s := job.PadScope(fmt.Sprint(v)); s {
			case job.PadRepo, job.PadGlobal:
				pad.Scope = s
			default:
				return fail("pad: scope %q is not repo or global", v)
			}
		case "max":
			n, err := job.ParseBytes(fmt.Sprint(v))
			if err != nil {
				return fail("pad: max: %v", err)
			}
			pad.SoftMaxBytes = n
		default:
			return fail("pad: unknown key %q", k)
		}
	}
	return pad, true, nil
}
