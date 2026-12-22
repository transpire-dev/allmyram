// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// Load refuses what job.Validate would refuse in the job it builds, naming
// the Compose field, so a Compose file's problems all come back together.
// What flags can replace (the job's image, entrypoint and command, and its
// limits) is left to Validate.
func TestLoadRefusesWhatValidateWould(t *testing.T) {
	t.Parallel()
	// dependsOn makes the job service depend on each of names.
	dependsOn := func(names ...string) string {
		return "    depends_on: [" + strings.Join(names, ", ") + "]\n"
	}
	cases := []struct {
		name, compose, service, field, reason string
	}{
		{"service named localhost", "services:\n  job:\n    image: a:1\n" + dependsOn("localhost") +
			"  localhost:\n    image: l:1\n", "localhost", "name", "reserved"},
		{"proxy variable", "services:\n  job:\n    image: a:1\n    environment: {https_proxy: http://x}\n",
			"job", "environment", `"https_proxy" is set by the warden`},
		{"proxy variable in a dependency", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    environment: [NO_PROXY=x]\n", "db", "environment", `"NO_PROXY"`},
		{"healthy without a healthcheck", "services:\n  job:\n    image: a:1\n    depends_on: {db: {condition: service_healthy}}\n" +
			"  db:\n    image: d:1\n", "job", "depends_on", "db has no healthcheck"},
		{"healthy with a disabled healthcheck", "services:\n  job:\n    image: a:1\n    depends_on: {db: {condition: service_healthy}}\n" +
			"  db:\n    image: d:1\n    healthcheck: {disable: true}\n", "job", "depends_on", "db has no healthcheck"},
		{"empty entrypoint and no command", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    entrypoint: []\n", "db", "entrypoint", "nothing"},
		{"empty entrypoint[0]", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    entrypoint: ['', x]\n", "db", "entrypoint", "entrypoint[0] is empty"},
		{"empty command[0]", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    command: ['', x]\n", "db", "command", "command[0] is empty"},
		{"relative working_dir", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    working_dir: data\n", "db", "working_dir", `"data"`},
		{"healthcheck CMD alone", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    healthcheck: {test: [CMD]}\n", "db", "healthcheck", "test"},
		{"healthcheck CMD-SHELL with two scripts", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    healthcheck: {test: [CMD-SHELL, a, b]}\n", "db", "healthcheck", "test"},
		{"negative start_period", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    healthcheck: {test: [CMD, x], start_period: -1s}\n", "db", "healthcheck", "start_period"},
		{"container_name localhost", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    container_name: LocalHost\n", "db", "container_name", "reserved"},
		{"hostname names another service", "services:\n  job:\n    image: a:1\n" + dependsOn("db", "web") +
			"  db:\n    image: d:1\n  web:\n    image: w:1\n    hostname: db\n", "web", "hostname", "service db"},
		{"alias names the job service", "services:\n  job:\n    image: a:1\n" + dependsOn("db") +
			"  db:\n    image: d:1\n    networks: {default: {aliases: [job]}}\n", "db", "aliases", "service job"},
		{"hostname names a mixed-case service", "services:\n  job:\n    image: a:1\n    hostname: mydb\n" + dependsOn("MyDB") +
			"  MyDB:\n    image: d:1\n", "job", "hostname", "service MyDB"},
		{"two services share an alias", "services:\n  job:\n    image: a:1\n" + dependsOn("db", "web") +
			"  db:\n    image: d:1\n    networks: {default: {aliases: [store]}}\n  web:\n    image: w:1\n    container_name: Store\n",
			"web", "container_name", "service db"},
		{"pad at /tmp", "services:\n  job:\n    image: a:1\n    volumes: [cache:/tmp]\nvolumes: {cache: {x-allmyram: {pad: }}}\n",
			"job", "volumes", "reserved"},
		{"pad under /proc", "services:\n  job:\n    image: a:1\n    volumes: [cache:/proc/x]\nvolumes: {cache: {x-allmyram: {pad: }}}\n",
			"job", "volumes", "reserved"},
		{"pad mounted twice", "services:\n  job:\n    image: a:1\n    volumes: [cache:/a, cache:/b]\nvolumes: {cache: {x-allmyram: {pad: }}}\n",
			"job", "volumes", "more than once"},
		{"pads overlap", "services:\n  job:\n    image: a:1\n    volumes: [one:/a, two:/a/b]\nvolumes: {one: {x-allmyram: {pad: }}, two: {x-allmyram: {pad: }}}\n",
			"job", "volumes", "overlaps"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadCompose(t, c.compose)
			problems := refusal(t, err)
			if !slices.ContainsFunc(problems, func(p Problem) bool {
				return p.Service == c.service && p.Field == c.field && strings.Contains(p.Reason, c.reason)
			}) {
				t.Errorf("Problems = %+v, want one for service %s field %s mentioning %q", problems, c.service, c.field, c.reason)
			}
		})
	}

	t.Run("nine pads", func(t *testing.T) {
		t.Parallel()
		var mounts, vols []string
		for i := range 9 {
			name := "p" + string(rune('a'+i))
			mounts = append(mounts, name+":/pads/"+name)
			vols = append(vols, name+": {x-allmyram: {pad: }}")
		}
		_, err := loadCompose(t, "services:\n  job:\n    image: a:1\n    volumes: ["+strings.Join(mounts, ", ")+
			"]\nvolumes: {"+strings.Join(vols, ", ")+"}\n")
		problems := refusal(t, err)
		if len(problems) != 1 || problems[0].Field != "volumes" || !strings.Contains(problems[0].Reason, "9 pads") {
			t.Errorf("Problems = %+v, want one naming 9 pads", problems)
		}
	})

	t.Run("pad under the workspace refused once", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, "services:\n  job:\n    image: a:1\n    volumes: [cache:/workspace/x]\nvolumes: {cache: {x-allmyram: {pad: }}}\n")
		problems := refusal(t, err)
		if len(problems) != 1 || !strings.Contains(problems[0].Reason, "workspace mount would hide it") {
			t.Errorf("Problems = %+v, want only the workspace one", problems)
		}
	})

	// compose-go refuses a dependency on a service that isn't defined, even
	// an optional one: with every profile enabled, no service is merely
	// disabled. So checkJob never sees one to ask a healthcheck of.
	t.Run("absent optional healthy dependency", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, "services:\n  job:\n    image: a:1\n"+
			"    depends_on: {db: {condition: service_healthy, required: false}}\n")
		var re *RefusalError
		if err == nil || errors.As(err, &re) || !strings.Contains(err.Error(), `depends on undefined service "db"`) {
			t.Errorf("err = %v, want compose-go's undefined service error", err)
		}
	})

	// A service that names itself in a mixed-case hostname is no collision.
	t.Run("mixed-case service with its own hostname", func(t *testing.T) {
		t.Parallel()
		if _, err := loadCompose(t, "services:\n  job:\n    image: a:1\n"+dependsOn("MyDB")+
			"  MyDB:\n    image: d:1\n    hostname: mydb\n"); err != nil {
			var re *RefusalError
			if errors.As(err, &re) && slices.ContainsFunc(re.Problems, func(p Problem) bool { return p.Field == "hostname" }) {
				t.Errorf("Problems = %+v, want no hostname collision", re.Problems)
			}
		}
	})

	t.Run("all together", func(t *testing.T) {
		t.Parallel()
		_, err := loadCompose(t, `services:
  job:
    image: a:1
    environment: {HTTP_PROXY: x}
    depends_on: {db: {condition: service_healthy}}
  db:
    image: d:1
    entrypoint: []
    user: postgres
`)
		got := map[string]bool{}
		for _, p := range refusal(t, err) {
			got[p.Service+" "+p.Field] = true
		}
		for _, want := range []string{"job environment", "job depends_on", "db entrypoint", "db user"} {
			if !got[want] {
				t.Errorf("problems %v lack %s", got, want)
			}
		}
	})
}

// A job service may run with the job's flags replacing what Load can't
// check: no Compose job is refused for its own image or entrypoint.
func TestLoadLeavesFlagFieldsToValidate(t *testing.T) {
	t.Parallel()
	res, err := loadCompose(t, "services:\n  job:\n    image: a:1\n    entrypoint: ['']\n")
	if err != nil {
		t.Fatalf("Load: %v, want the job's entrypoint left to Validate, since --entrypoint can replace it", err)
	}
	if res.Job.Entrypoint == nil || len(*res.Job.Entrypoint) != 1 {
		t.Errorf("Entrypoint = %v, want the Compose one kept", res.Job.Entrypoint)
	}
}
