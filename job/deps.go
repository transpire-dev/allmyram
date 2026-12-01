// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package job

import (
	"fmt"
	"slices"
	"strings"
)

// MainContainer names the job's own container wherever a container name is
// expected, such as in the result of Startable. No service may take it.
const MainContainer = "main"

// Condition says what a dependency must reach before its dependent starts.
type Condition string

const (
	// ServiceStarted waits only for the dependency's container to start.
	ServiceStarted Condition = "service_started"
	// ServiceHealthy waits for the dependency to pass its healthcheck.
	ServiceHealthy Condition = "service_healthy"
)

// Dependency is one entry of a container's depends_on.
type Dependency struct {
	Service string `json:"service"`
	// Condition is required: ServiceStarted or ServiceHealthy. Validate
	// refuses an empty one rather than choosing for the caller.
	Condition Condition `json:"condition"`
}

// met reports whether d is satisfied given which containers have started
// and which have passed their healthchecks.
func (d Dependency) met(started, healthy map[string]bool) bool {
	if d.Condition == ServiceHealthy {
		return healthy[d.Service]
	}
	return started[d.Service]
}

// Startable lists the containers that have not started and whose
// dependencies are all met: services in the job's order, then
// MainContainer. The job's own container also waits for every service to
// start, so services always start before it.
func (j Job) Startable(started, healthy map[string]bool) []string {
	var out []string
	allMet := func(deps []Dependency) bool {
		for _, d := range deps {
			if !d.met(started, healthy) {
				return false
			}
		}
		return true
	}
	allServicesStarted := true
	for _, s := range j.Services {
		if started[s.Name] {
			continue
		}
		allServicesStarted = false
		if allMet(s.DependsOn) {
			out = append(out, s.Name)
		}
	}
	if !started[MainContainer] && allServicesStarted && allMet(j.DependsOn) {
		out = append(out, MainContainer)
	}
	return out
}

// InitialStarts lists, in start order, the containers that can start
// without waiting for any healthcheck: what Startable yields over and over
// as each container it names starts and none is yet healthy.
func (j Job) InitialStarts() []string {
	started := map[string]bool{}
	var order []string
	for {
		next := j.Startable(started, nil)
		if len(next) == 0 {
			return order
		}
		for _, name := range next {
			started[name] = true
		}
		order = append(order, next...)
	}
}

// validateDependsOn reports the first dependency that names an unknown
// service, repeats a service, has an unknown condition, waits for a
// healthcheck that doesn't exist, or closes a cycle.
func validateDependsOn(j Job) error {
	byName := make(map[string]Service, len(j.Services))
	for _, s := range j.Services {
		byName[s.Name] = s
	}
	check := func(owner string, deps []Dependency) error {
		seen := map[string]bool{}
		for _, d := range deps {
			target, ok := byName[d.Service]
			if !ok {
				return fmt.Errorf("job: %s depends on unknown service %q", owner, d.Service)
			}
			if seen[d.Service] {
				return fmt.Errorf("job: %s depends on %q more than once", owner, d.Service)
			}
			seen[d.Service] = true
			switch d.Condition {
			case ServiceStarted:
			case ServiceHealthy:
				if target.Healthcheck == nil {
					return fmt.Errorf("job: %s waits for service %q to be healthy, but it has no healthcheck", owner, d.Service)
				}
			default:
				return fmt.Errorf("job: %s depends on %q with unknown condition %q (want %q or %q)",
					owner, d.Service, d.Condition, ServiceStarted, ServiceHealthy)
			}
		}
		return nil
	}
	for _, s := range j.Services {
		if err := check(fmt.Sprintf("service %q", s.Name), s.DependsOn); err != nil {
			return err
		}
	}
	if err := check("the job", j.DependsOn); err != nil {
		return err
	}
	// The job's own container depends only on services and nothing depends
	// on it, so only the services can form a cycle.
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		switch state[name] {
		case visiting:
			// path is the search from its start; the cycle begins where it
			// first reached name.
			cycle := slices.Concat(path[slices.Index(path, name):], []string{name})
			return fmt.Errorf("job: dependency cycle: %s", strings.Join(cycle, " -> "))
		case done:
			return nil
		}
		state[name] = visiting
		for _, d := range byName[name].DependsOn {
			if err := visit(d.Service, append(path, name)); err != nil {
				return err
			}
		}
		state[name] = done
		return nil
	}
	for _, s := range j.Services {
		if err := visit(s.Name, nil); err != nil {
			return err
		}
	}
	return nil
}
