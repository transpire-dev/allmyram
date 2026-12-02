// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"allmyram.org/job"
)

// workspace is where the repo is mounted in the job's container.
const workspace = "/workspace"

// Compose's healthcheck timings when a service's healthcheck leaves them
// unset.
const (
	defaultHealthInterval      = 30 * time.Second
	defaultHealthTimeout       = 30 * time.Second
	defaultHealthRetries       = 3
	defaultHealthStartInterval = 5 * time.Second
)

// selectServices returns the job service and everything it depends on,
// transitively, each after its dependencies. It selects with compose-go's
// own dependency walk, as nerdctl compose run does. That walk visits
// siblings in map order, so the result is then put in a deterministic
// order: by name, except that dependencies come first. A stable order
// keeps the job, and so its content hash, the same from run to run.
func selectServices(project *types.Project, name string) ([]types.ServiceConfig, error) {
	selected := map[string]types.ServiceConfig{}
	err := project.ForEachService([]string{name}, func(n string, svc *types.ServiceConfig) error {
		selected[n] = *svc
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("compose: %w", err)
	}

	var ordered []types.ServiceConfig
	placed := map[string]bool{}
	var place func(n string)
	place = func(n string) {
		svc, ok := selected[n]
		if !ok || placed[n] {
			return
		}
		placed[n] = true
		for _, dep := range sortedKeys(svc.DependsOn) {
			place(dep)
		}
		ordered = append(ordered, svc)
	}
	for _, n := range sortedKeys(selected) {
		place(n)
	}
	return ordered, nil
}

// translate builds the job from the selected services: the one named
// jobName becomes the job's own container, run with command, and the rest
// become its services, in the order given. A non-nil workingDir replaces
// the job service's working_dir, which is then neither used nor checked.
func translate(services []types.ServiceConfig, jobName string, command []string, workingDir *string) (job.Job, []Problem) {
	selected := map[string]bool{}
	for _, svc := range services {
		selected[svc.Name] = true
	}
	var j job.Job
	var problems []Problem
	for _, svc := range services {
		if svc.Name != jobName {
			j.Services = append(j.Services, translateService(svc, selected))
			continue
		}
		j.Image = svc.Image
		j.Entrypoint = argv(svc.Entrypoint)
		j.Command = slices.Clone(command)
		j.Env = environment(svc.Environment)
		j.DependsOn = dependencies(svc.DependsOn, selected)
		// The job's container answers to its Compose service name, as a
		// service's container does.
		j.Aliases = aliases(svc, "")
		if workingDir != nil {
			j.WorkingDir = *workingDir
			continue
		}
		wd, problem := jobWorkingDir(svc)
		if problem != nil {
			problems = append(problems, *problem)
		}
		j.WorkingDir = wd
	}
	return j, problems
}

// translateService turns one dependency into a job.Service. selected names
// every service in the job.
func translateService(svc types.ServiceConfig, selected map[string]bool) job.Service {
	return job.Service{
		Name:        svc.Name,
		Image:       svc.Image,
		Entrypoint:  argv(svc.Entrypoint),
		Command:     argv(svc.Command),
		Env:         environment(svc.Environment),
		WorkingDir:  cleanDir(svc.WorkingDir),
		Healthcheck: healthcheck(svc.HealthCheck),
		DependsOn:   dependencies(svc.DependsOn, selected),
		Aliases:     aliases(svc, svc.Name),
	}
}

// cleanDir cleans a service's working_dir; empty keeps the image's.
func cleanDir(dir string) string {
	if dir == "" {
		return ""
	}
	return path.Clean(dir)
}

// jobWorkingDir maps the job service's working_dir, which must be the
// workspace or under it, to job.Job's path relative to the workspace.
func jobWorkingDir(svc types.ServiceConfig) (string, *Problem) {
	if svc.WorkingDir == "" {
		return "", nil
	}
	wd := path.Clean(svc.WorkingDir)
	if wd == workspace {
		return "", nil
	}
	if rel, ok := strings.CutPrefix(wd, workspace+"/"); ok {
		return rel, nil
	}
	return "", &Problem{Service: svc.Name, Field: "working_dir",
		Reason: fmt.Sprintf("%q is not %s or under it", svc.WorkingDir, workspace)}
}

// argv keeps Compose's difference between an unset command or entrypoint
// (nil: the image's applies) and an explicitly empty one.
func argv(cmd types.ShellCommand) *[]string {
	if cmd == nil {
		return nil
	}
	out := slices.Clone([]string(cmd))
	if out == nil {
		out = []string{}
	}
	return &out
}

// environment returns the variables that have values. A variable listed
// without a value that interpolation couldn't fill stays unset, as in
// Compose.
func environment(env types.MappingWithEquals) map[string]string {
	var out map[string]string
	for k, v := range env {
		if v == nil {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = *v
	}
	return out
}

// dependencies lists depends_on in name order. An optional dependency
// (required: false) on a service that doesn't exist was skipped by the
// selection, and is dropped here too.
func dependencies(deps types.DependsOnConfig, selected map[string]bool) []job.Dependency {
	var out []job.Dependency
	for _, name := range sortedKeys(deps) {
		if !selected[name] {
			continue
		}
		out = append(out, job.Dependency{Service: name, Condition: job.Condition(deps[name].Condition)})
	}
	return out
}

// aliases returns the container's extra hostnames: the service name for the
// job's container (own is empty), then container_name, the aliases on the
// default network and hostname, without repeats or the container's own name.
func aliases(svc types.ServiceConfig, own string) []string {
	names := []string{}
	if own == "" {
		names = append(names, svc.Name)
	}
	names = append(names, svc.ContainerName)
	if n := svc.Networks["default"]; n != nil {
		names = append(names, n.Aliases...)
	}
	names = append(names, svc.Hostname)

	var out []string
	for _, n := range names {
		if n != "" && n != own && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// healthcheck translates a service's healthcheck, filling Compose's
// defaults for timings and retries that are unset or zero, as Docker and
// nerdctl do. A disabled check, or one with no test, is nil: the service has
// no healthcheck allmyram can run.
func healthcheck(hc *types.HealthCheckConfig) *job.Healthcheck {
	if hc == nil || hc.Disable || len(hc.Test) == 0 || hc.Test[0] == "NONE" {
		return nil
	}
	duration := func(d *types.Duration, def time.Duration) time.Duration {
		if d == nil || *d == 0 {
			return def
		}
		return time.Duration(*d)
	}
	retries := defaultHealthRetries
	if hc.Retries != nil && *hc.Retries != 0 {
		retries = int(*hc.Retries)
	}
	return &job.Healthcheck{
		Test:          slices.Clone([]string(hc.Test)),
		Interval:      duration(hc.Interval, defaultHealthInterval),
		Timeout:       duration(hc.Timeout, defaultHealthTimeout),
		StartPeriod:   duration(hc.StartPeriod, 0),
		StartInterval: duration(hc.StartInterval, defaultHealthStartInterval),
		Retries:       retries,
	}
}

// sortedKeys returns m's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
