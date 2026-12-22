// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeFile writes content to path, creating its directory.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// loadCompose writes content as compose.yaml at the top of a new repo and
// loads the repo's job service.
func loadCompose(t *testing.T, content string) (Result, error) {
	t.Helper()
	dir := newGitRepo(t)
	writeFile(t, filepath.Join(dir, "compose.yaml"), content)
	return load(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
}

// indent prefixes every line of s with n spaces.
func indent(s string, n int) string {
	if s == "" {
		return ""
	}
	pad := strings.Repeat(" ", n)
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n") + "\n"
}

// fieldCase is a Compose file with one field under a service: the job
// service depends on db, and cache exists for db to depend on.
type fieldCase struct {
	name    string
	service string // "job" or "db"; "" means "db"
	lines   string // YAML under the service, indented relative to it
	top     string // top-level YAML
	noImage bool   // leave the service's image out
}

func (c fieldCase) compose() string {
	svc := c.service
	if svc == "" {
		svc = "db"
	}
	body := func(name string) string {
		var b strings.Builder
		if name != svc || !c.noImage {
			b.WriteString("image: " + name + ":1\n")
		}
		if name == "job" {
			b.WriteString("depends_on: [db]\n")
		}
		if name == svc {
			b.WriteString(c.lines)
		}
		return indent(b.String(), 4)
	}
	return "services:\n" +
		"  job:\n" + body("job") +
		"  db:\n" + body("db") +
		"  cache:\n" + body("cache") +
		c.top
}

func (c fieldCase) svc() string {
	if c.service == "" {
		return "db"
	}
	return c.service
}

func TestSilentFields(t *testing.T) {
	t.Parallel()
	cases := []fieldCase{
		{name: "published side of ports", lines: "ports: [\"5433:5432\", \"127.0.0.1:9000:9000/udp\"]\n"},
		{name: "labels", lines: "labels: {a: b}\n"},
		{name: "restart no", lines: "restart: \"no\"\n"},
		{name: "pull_policy missing", lines: "pull_policy: missing\n"},
		{name: "pull_policy if_not_present", lines: "pull_policy: if_not_present\n"},
		{name: "x- field", lines: "x-team: {owner: data}\n"},
		{name: "profiles", lines: "profiles: [postgres]\n"},
		{name: "empty command with entrypoint", lines: "entrypoint: [/bin/server]\ncommand: []\n"},
		{name: "scale 1", lines: "scale: 1\n"},
		{name: "deploy.replicas 1", lines: "deploy: {replicas: 1}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res, err := loadCompose(t, c.compose())
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if len(res.Warnings) != 0 {
				t.Errorf("Warnings = %q, want none", res.Warnings)
			}
		})
	}
}

func TestWarnedFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		fieldCase
		field string
	}{
		{fieldCase{name: "hostname", lines: "hostname: dbhost\n"}, "hostname"},
		{fieldCase{name: "restart always", lines: "restart: always\n"}, "restart"},
		{fieldCase{name: "restart on-failure", lines: "restart: on-failure\n"}, "restart"},
		{fieldCase{name: "mem_limit", lines: "mem_limit: 1g\n"}, "mem_limit"},
		{fieldCase{name: "cpus", lines: "cpus: 0.5\n"}, "cpus"},
		{fieldCase{name: "deploy.resources", lines: "deploy: {resources: {limits: {memory: 1g}}}\n"}, "deploy.resources"},
		{fieldCase{name: "tmpfs", lines: "tmpfs: [/run]\n"}, "tmpfs"},
		{fieldCase{name: "tmpfs volume", lines: "volumes: [{type: tmpfs, target: /scratch}]\n"}, "volumes"},
		{fieldCase{name: "init", lines: "init: true\n"}, "init"},
		{fieldCase{name: "stop_signal", lines: "stop_signal: SIGINT\n"}, "stop_signal"},
		{fieldCase{name: "stop_grace_period", lines: "stop_grace_period: 5s\n"}, "stop_grace_period"},
		{fieldCase{name: "logging", lines: "logging: {driver: none}\n"}, "logging"},
		{fieldCase{name: "sysctls", lines: "sysctls: {net.core.somaxconn: 1024}\n"}, "sysctls"},
		{fieldCase{name: "ulimits", lines: "ulimits: {nofile: 1024}\n"}, "ulimits"},
		{fieldCase{name: "shm_size", lines: "shm_size: 64m\n"}, "shm_size"},
		{fieldCase{name: "security_opt", lines: "security_opt: [no-new-privileges]\n"}, "security_opt"},
		{fieldCase{name: "cap_drop", lines: "cap_drop: [ALL]\n"}, "cap_drop"},
		{fieldCase{name: "read_only", lines: "read_only: true\n"}, "read_only"},
		{fieldCase{name: "build with an image", lines: "build: .\n"}, "build"},
		{fieldCase{name: "unlisted field", lines: "oom_score_adj: 100\n"}, "oom_score_adj"},
		{fieldCase{name: "links", lines: "links: [cache]\n"}, "links"},
		{fieldCase{name: "links naming the service as its alias", lines: "links: [\"cache:cache\"]\n"}, "links"},
		// compose-go turns deploy.restart_policy into restart.
		{fieldCase{name: "deploy.restart_policy", lines: "deploy: {restart_policy: {condition: on-failure}}\n"}, "restart"},
		{fieldCase{name: "unlisted deploy field", lines: "deploy: {labels: {a: b}}\n"}, "deploy.labels"},
		{fieldCase{name: "unlisted default network field", lines: "networks: {default: {priority: 5}}\n"}, "networks.default.priority"},
		{fieldCase{name: "x-allmyram on a service", lines: "x-allmyram: {pad: {}}\n"}, "x-allmyram"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res, err := loadCompose(t, c.compose())
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			prefix := "Ignoring: service " + c.svc() + ": " + c.field + ": "
			if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], prefix) ||
				len(res.Warnings[0]) == len(prefix) {
				t.Fatalf("Warnings = %q, want one %q with a reason", res.Warnings, prefix+"…")
			}
			if len(res.Job.Services) == 0 {
				t.Errorf("job has no services; the warned service should still be in it")
			}
		})
	}

	// At /tmp the path is gVisor's own /tmp, not disk, when the image's /tmp
	// is empty and the image declares no volume there; so is any path
	// under it.
	for name, lines := range map[string]string{
		"tmpfs at /tmp":            "tmpfs: [\"/tmp:size=64m\"]\n",
		"tmpfs volume at /tmp":     "volumes: [{type: tmpfs, target: /tmp}]\n",
		"tmpfs under /tmp":         "tmpfs: [\"/tmp/cache:size=64m\"]\n",
		"tmpfs volume under /tmp":  "volumes: [{type: tmpfs, target: /tmp/cache}]\n",
		"tmpfs at /tmp, uncleaned": "tmpfs: [\"/tmp/\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := loadCompose(t, fieldCase{lines: lines}.compose())
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Warnings) != 1 || strings.Contains(res.Warnings[0], "ordinary per-run storage on disk") ||
				!strings.Contains(res.Warnings[0], "in memory when the image's /tmp is empty and the image declares no volume there") {
				t.Errorf("Warnings = %q, want one saying /tmp is in memory when the image's is empty and no volume", res.Warnings)
			}
		})
	}

	// A pad is mounted from the runner's disk, so a tmpfs at or under a pad's
	// path is in the pad, wherever the pad is.
	for name, lines := range map[string]string{
		"tmpfs under a pad under /tmp":        "volumes: [\"cache:/tmp/cache\"]\ntmpfs: [\"/tmp/cache/work:size=64m\"]\n",
		"tmpfs volume under a pad under /tmp": "volumes: [\"cache:/tmp/cache\", {type: tmpfs, target: /tmp/cache/work}]\n",
		"tmpfs at a pad under /tmp":           "volumes: [\"cache:/tmp/cache\"]\ntmpfs: [/tmp/cache/]\n",
		"tmpfs under a pad elsewhere":         "volumes: [\"cache:/cache\"]\ntmpfs: [/cache/work]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := fieldCase{service: "job", lines: lines, top: "volumes: {cache: {x-allmyram: {pad: }}}\n"}
			res, err := loadCompose(t, c.compose())
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Warnings) != 1 || strings.Contains(res.Warnings[0], "in memory") ||
				!strings.Contains(res.Warnings[0], "in pad cache, on disk") {
				t.Errorf("Warnings = %q, want one saying the path is in pad cache, on disk", res.Warnings)
			}
		})
	}
	t.Run("tmpfs under a per-run volume under /tmp is still in memory", func(t *testing.T) {
		t.Parallel()
		c := fieldCase{service: "job", lines: "volumes: [\"cache:/tmp/cache\"]\ntmpfs: [/tmp/cache/work]\n", top: "volumes: {cache: {}}\n"}
		res, err := loadCompose(t, c.compose())
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "in memory when the image's /tmp is empty") {
			t.Errorf("Warnings = %q, want one saying /tmp is in memory when the image's is empty", res.Warnings)
		}
	})

	t.Run("tmpfs beside /tmp is on disk", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, fieldCase{lines: "tmpfs: [/tmpx]\n"}.compose())
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ordinary per-run storage on disk") {
			t.Errorf("Warnings = %q, want one saying /tmpx is on disk", res.Warnings)
		}
	})

	t.Run("hostname becomes an alias", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, fieldCase{lines: "hostname: dbhost\n"}.compose())
		if err != nil {
			t.Fatal(err)
		}
		if db := findService(t, res.Job, "db"); !slices.Contains(db.Aliases, "dbhost") {
			t.Errorf("db Aliases = %v, want dbhost among them", db.Aliases)
		}
	})
}

// refusal returns err's single problem, failing the test unless err is a
// *RefusalError with exactly one.
func refusal(t *testing.T, err error) []Problem {
	t.Helper()
	var r *RefusalError
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want *RefusalError", err)
	}
	return r.Problems
}

func TestRefusedFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		fieldCase
		field string
	}{
		{fieldCase{name: "build without image", lines: "build: .\n", noImage: true}, "build"},
		{fieldCase{name: "empty command without entrypoint", lines: "command: []\n"}, "command"},
		{fieldCase{name: "bind mount", lines: "volumes: [\"./data:/data\"]\n"}, "volumes"},
		{fieldCase{name: "bind mount, long form", lines: "volumes: [{type: bind, source: /etc, target: /host-etc}]\n"}, "volumes"},
		{fieldCase{name: "privileged", lines: "privileged: true\n"}, "privileged"},
		{fieldCase{name: "cap_add", lines: "cap_add: [NET_ADMIN]\n"}, "cap_add"},
		{fieldCase{name: "devices", lines: "devices: [\"/dev/fuse:/dev/fuse\"]\n"}, "devices"},
		{fieldCase{name: "network_mode", lines: "network_mode: host\n"}, "network_mode"},
		{fieldCase{name: "non-default network", lines: "networks: [backend]\n", top: "networks: {backend: {}}\n"}, "networks"},
		{fieldCase{name: "pid", lines: "pid: host\n"}, "pid"},
		{fieldCase{name: "ipc", lines: "ipc: host\n"}, "ipc"},
		{fieldCase{name: "user", lines: "user: \"1000\"\n"}, "user"},
		{fieldCase{name: "platform", lines: "platform: linux/amd64\n"}, "platform"},
		{fieldCase{name: "extra_hosts", lines: "extra_hosts: [\"host.docker.internal:host-gateway\"]\n"}, "extra_hosts"},
		{fieldCase{name: "secrets", lines: "secrets: [token]\n", top: "secrets: {token: {environment: TOKEN}}\n"}, "secrets"},
		{fieldCase{name: "configs", lines: "configs: [conf]\n", top: "configs: {conf: {content: hello}}\n"}, "configs"},
		{fieldCase{name: "service_completed_successfully",
			lines: "depends_on: {cache: {condition: service_completed_successfully}}\n"}, "depends_on"},
		{fieldCase{name: "GPU reservation",
			lines: "deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}\n"},
			"deploy.resources.reservations.devices"},
		{fieldCase{name: "gpus", lines: "gpus: all\n"}, "gpus"},
		{fieldCase{name: "volumes_from", lines: "volumes_from: [cache]\n"}, "volumes_from"},
		{fieldCase{name: "use_api_socket", lines: "use_api_socket: true\n"}, "use_api_socket"},
		{fieldCase{name: "group_add", lines: "group_add: [audio]\n"}, "group_add"},
		{fieldCase{name: "userns_mode", lines: "userns_mode: host\n"}, "userns_mode"},
		{fieldCase{name: "uts", lines: "uts: host\n"}, "uts"},
		{fieldCase{name: "runtime", lines: "runtime: runc\n"}, "runtime"},
		{fieldCase{name: "cgroup", lines: "cgroup: host\n"}, "cgroup"},
		{fieldCase{name: "pre_start", lines: "pre_start: [{command: [echo, setup]}]\n"}, "pre_start"},
		{fieldCase{name: "post_start", lines: "post_start: [{command: [echo, hi]}]\n"}, "post_start"},
		{fieldCase{name: "pre_stop", lines: "pre_stop: [{command: [echo, bye]}]\n"}, "pre_stop"},
		{fieldCase{name: "models", lines: "models: [llm]\n", top: "models: {llm: {model: ai/smollm2}}\n"}, "models"},
		{fieldCase{name: "provider", lines: "provider: {type: model, options: {model: ai/smollm2}}\n", noImage: true}, "provider"},
		{fieldCase{name: "external_links", lines: "external_links: [\"other:db\"]\n"}, "external_links"},
		{fieldCase{name: "pull_policy always", lines: "pull_policy: always\n"}, "pull_policy"},
		{fieldCase{name: "links with an alias", lines: "links: [\"cache:store\"]\n"}, "links"},
		{fieldCase{name: "scale 0", lines: "scale: 0\n"}, "scale"},
		{fieldCase{name: "scale 2", lines: "scale: 2\n"}, "scale"},
		{fieldCase{name: "deploy.replicas 0", lines: "deploy: {replicas: 0}\n"}, "deploy.replicas"},
		{fieldCase{name: "deploy.replicas 3", lines: "deploy: {replicas: 3}\n"}, "deploy.replicas"},
		{fieldCase{name: "pull_policy never", lines: "pull_policy: never\n"}, "pull_policy"},
		{fieldCase{name: "pull_policy build", lines: "pull_policy: build\nbuild: .\n"}, "pull_policy"},
		{fieldCase{name: "pull_policy daily", lines: "pull_policy: daily\n"}, "pull_policy"},
		{fieldCase{name: "named volume at /workspace", service: "job",
			lines: "volumes: [\"cache:/workspace\"]\n", top: "volumes: {cache: {}}\n"}, "volumes"},
		{fieldCase{name: "named volume under /workspace", service: "job",
			lines: "volumes: [\"cache:/workspace/cache\"]\n", top: "volumes: {cache: {}}\n"}, "volumes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadCompose(t, c.compose())
			problems := refusal(t, err)
			if len(problems) != 1 || problems[0].Service != c.svc() || problems[0].Field != c.field ||
				problems[0].Reason == "" {
				t.Errorf("Problems = %+v, want one for service %s field %s with a reason", problems, c.svc(), c.field)
			}
		})
	}

	t.Run("two services, both reported", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, `services:
  job:
    image: job:1
    user: "1000"
    depends_on: [db]
  db:
    image: db:1
    privileged: true
`)
		problems := refusal(t, err)
		var got []string
		for _, p := range problems {
			got = append(got, p.Service+" "+p.Field)
		}
		slices.Sort(got)
		if want := []string{"db privileged", "job user"}; !slices.Equal(got, want) {
			t.Errorf("problems = %v, want %v", got, want)
		}
	})

	t.Run("a bare link beside an aliased one is still warned about", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, `services:
  job:
    image: job:1
    depends_on: [db]
  db:
    image: db:1
    links: [cache, "store:shop"]
    depends_on: [cache, store]
  cache:
    image: cache:1
  store:
    image: store:1
`)
		problems := refusal(t, err)
		if len(problems) != 1 || problems[0].Field != "links" || !strings.HasPrefix(problems[0].Reason, "store:shop: ") {
			t.Errorf("Problems = %+v, want only store:shop refused", problems)
		}
		if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "Ignoring: service db: links: ") {
			t.Errorf("Warnings = %q, want one about the bare link", res.Warnings)
		}
	})

	t.Run("a refusal still returns the warnings", func(t *testing.T) {
		t.Parallel()
		res, err := loadCompose(t, fieldCase{lines: "hostname: dbhost\nprivileged: true\n"}.compose())
		refusal(t, err)
		if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "Ignoring: service db: hostname: ") {
			t.Errorf("Warnings = %q, want the hostname warning alongside the refusal", res.Warnings)
		}
		if len(res.Files) != 1 {
			t.Errorf("Files = %v, want the file read", res.Files)
		}
	})
}

func TestDependsOnExtras(t *testing.T) {
	t.Parallel()
	cases := []fieldCase{
		{name: "required false", lines: "depends_on: {cache: {condition: service_started, required: false}}\n"},
		{name: "restart true", lines: "depends_on: {cache: {condition: service_started, restart: true}}\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res, err := loadCompose(t, c.compose())
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "Ignoring: service db: depends_on: ") {
				t.Errorf("Warnings = %q, want one about depends_on", res.Warnings)
			}
			var deps []string
			for _, d := range findService(t, res.Job, "db").DependsOn {
				deps = append(deps, d.Service)
			}
			if !slices.Contains(deps, "cache") {
				t.Errorf("DependsOn = %v, want cache kept", deps)
			}
		})
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	service := func(name string) string {
		return "services:\n  job:\n    image: job:1\n    depends_on: [" + name + "]\n  " + name + ":\n    image: x:1\n"
	}
	cases := []struct {
		name, compose, service, field string
	}{
		{"underscore", service("db_1"), "db_1", "name"},
		{"capital", service("Main"), "Main", "name"},
		{"reserved", service("main"), "main", "name"},
		{"container_name", fieldCase{lines: "container_name: db_box\n"}.compose(), "db", "container_name"},
		{"alias", fieldCase{lines: "networks: {default: {aliases: [db_alias]}}\n"}.compose(), "db", "aliases"},
		{"hostname", fieldCase{lines: "hostname: db_host\n"}.compose(), "db", "hostname"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadCompose(t, c.compose)
			problems := refusal(t, err)
			if len(problems) != 1 || problems[0].Service != c.service || problems[0].Field != c.field {
				t.Errorf("Problems = %+v, want one for service %s field %s", problems, c.service, c.field)
			}
		})
	}
}

func TestPortClash(t *testing.T) {
	t.Parallel()
	compose := func(aPorts, bPorts string) string {
		return `services:
  job:
    image: job:1
    depends_on: [a, b]
  a:
    image: a:1
` + indent(aPorts, 4) + `  b:
    image: b:1
` + indent(bPorts, 4)
	}
	t.Run("expose and ports clash", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, compose(`expose: ["5432"]`, `ports: ["5433:5432"]`))
		problems := refusal(t, err)
		if len(problems) != 1 {
			t.Fatalf("Problems = %+v, want one", problems)
		}
		msg := problems[0].String()
		for _, want := range []string{"service a", "service b", "5432/tcp"} {
			if !strings.Contains(msg, want) {
				t.Errorf("problem %q does not name %s", msg, want)
			}
		}
	})
	t.Run("tcp and udp", func(t *testing.T) {
		t.Parallel()
		if _, err := loadCompose(t, compose(`expose: ["5432"]`, `ports: ["5432/udp"]`)); err != nil {
			t.Errorf("Load: %v, want 5432/tcp and 5432/udp allowed together", err)
		}
	})
	t.Run("one service declaring a port twice", func(t *testing.T) {
		t.Parallel()
		if _, err := loadCompose(t, compose("expose: [\"5432\"]\nports: [\"5432\"]", "")); err != nil {
			t.Errorf("Load: %v, want a service's own repeats allowed", err)
		}
	})
}
