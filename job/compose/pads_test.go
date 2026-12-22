// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"reflect"
	"strings"
	"testing"

	"allmyram.org/job"
)

func TestPads(t *testing.T) {
	t.Parallel()
	t.Run("pad on the job service", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, `services:
  job:
    image: job:1
    volumes: ["uv-cache:/cache/uv:ro"]
volumes:
  uv-cache:
    x-allmyram: {pad: {scope: global, max: 10G}}
`)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := []job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", ReadOnly: true, SoftMaxBytes: 10 << 30}}
		if !reflect.DeepEqual(res.Job.Pads, want) {
			t.Errorf("Pads = %+v, want %+v", res.Job.Pads, want)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("Warnings = %q, want none", res.Warnings)
		}
	})

	t.Run("scope defaults to repo", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, `services:
  job:
    image: job:1
    volumes: ["build:/build/"]
volumes:
  build:
    x-allmyram: {pad: {}}
`)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := []job.Pad{{Name: "build", Scope: job.PadRepo, Path: "/build"}}
		if !reflect.DeepEqual(res.Job.Pads, want) {
			t.Errorf("Pads = %+v, want %+v", res.Job.Pads, want)
		}
	})

	t.Run("pad on another service", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, `services:
  job:
    image: job:1
    depends_on: [db]
  db:
    image: db:1
    volumes: ["uv-cache:/cache"]
volumes:
  uv-cache:
    x-allmyram: {pad: {}}
`)
		problems := refusal(t, err)
		if len(problems) != 1 || problems[0].Service != "db" || problems[0].Field != "volumes" {
			t.Errorf("Problems = %+v, want one for db volumes", problems)
		}
	})

	for _, c := range []struct{ name, pad, field string }{
		{"unknown scope", "{scope: team}", "scope"},
		{"bad max", "{max: lots}", "max"},
		{"unknown key", "{scop: global}", "scop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadCompose(t, `services:
  job:
    image: job:1
    volumes: ["uv-cache:/cache"]
volumes:
  uv-cache:
    x-allmyram: {pad: `+c.pad+`}
`)
			problems := refusal(t, err)
			if len(problems) != 1 || problems[0].Service != "job" || problems[0].Field != "volumes" ||
				!strings.Contains(problems[0].Reason, c.field) {
				t.Errorf("Problems = %+v, want one for job volumes naming %s", problems, c.field)
			}
		})
	}

	t.Run("per-run volume on one service", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, `services:
  job:
    image: job:1
    depends_on: [db]
  db:
    image: db:1
    volumes: ["pgdata:/var/lib/postgresql"]
volumes:
  pgdata:
`)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(res.Job.Pads) != 0 || len(res.Warnings) != 0 {
			t.Errorf("Pads = %+v, Warnings = %q, want neither", res.Job.Pads, res.Warnings)
		}
	})

	t.Run("anonymous volume", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, `services:
  job:
    image: job:1
    volumes: ["/var/cache"]
`)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(res.Job.Pads) != 0 || len(res.Warnings) != 0 {
			t.Errorf("Pads = %+v, Warnings = %q, want neither", res.Job.Pads, res.Warnings)
		}
	})

	t.Run("per-run volume shared", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, `services:
  job:
    image: job:1
    depends_on: [db]
    volumes: ["shared:/data"]
  db:
    image: db:1
    volumes: ["shared:/srv/data"]
volumes:
  shared:
`)
		problems := refusal(t, err)
		if len(problems) != 1 || problems[0].Field != "volumes" ||
			!strings.Contains(problems[0].Reason, "shared between db and job") {
			t.Errorf("Problems = %+v, want one saying the volume is shared between db and job", problems)
		}
	})

	for _, c := range []struct{ name, service, mount, volumes, reason string }{
		{"read-only per-run volume", "db", `"data:/data:ro"`, "data:", "read-only"},
		{"read-only anonymous volume", "db", "{type: volume, target: /data, read_only: true}", "", "read-only"},
		{"external volume", "db", `"data:/data"`, "data: {external: true}", "external"},
		{"external pad", "job", `"data:/data"`, "data: {external: true, x-allmyram: {pad: {}}}", "external"},
		{"other driver", "db", `"data:/data"`, "data: {driver: nfs}", "driver"},
		{"driver_opts", "db", `"data:/data"`, "data: {driver_opts: {type: none, o: bind, device: /etc}}", "driver_opts"},
		{"local driver with driver_opts", "db", `"data:/data"`, "data: {driver: local, driver_opts: {type: tmpfs, device: tmpfs}}", "driver_opts"},
		{"nocopy", "db", "{type: volume, source: data, target: /data, volume: {nocopy: true}}", "data:", "nocopy"},
		{"subpath", "db", "{type: volume, source: data, target: /data, volume: {subpath: sub}}", "data:", "subpath"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			top := ""
			if c.volumes != "" {
				top = "volumes:\n" + indent(c.volumes, 2)
			}
			_, err := loadCompose(t, fieldCase{service: c.service, lines: "volumes: [" + c.mount + "]\n", top: top}.compose())
			problems := refusal(t, err)
			if len(problems) != 1 || problems[0].Service != c.service || problems[0].Field != "volumes" ||
				!strings.Contains(problems[0].Reason, c.reason) {
				t.Errorf("Problems = %+v, want one for %s volumes mentioning %q", problems, c.service, c.reason)
			}
		})
	}

	t.Run("local driver without options", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, fieldCase{lines: "volumes: [\"data:/data\"]\n", top: "volumes: {data: {driver: local}}\n"}.compose())
		if err != nil {
			t.Errorf("Load: %v, want the default driver allowed", err)
		}
	})

	t.Run("transpire", func(t *testing.T) {
		t.Parallel()
		top := testRepo(t, "transpire")
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"just", "check"}})
		want := []job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", SoftMaxBytes: 10 << 30}}
		if !reflect.DeepEqual(res.Job.Pads, want) {
			t.Errorf("Pads = %+v, want %+v", res.Job.Pads, want)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("Warnings = %q, want none for transpire", res.Warnings)
		}
	})
}
