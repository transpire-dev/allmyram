// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"fmt"
	"path"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"allmyram.org/job"
)

// checkJob refuses, in Compose's terms, what job.Validate would refuse in
// the job built from the selected services, so that a Compose file's
// problems all come back together in one RefusalError. What a flag can
// replace (the job service's image, entrypoint and command, and the job's
// limits) is left to Validate. pads are the job's pads from the Compose
// files.
func checkJob(services []types.ServiceConfig, jobName string, pads []job.Pad) []Problem {
	var problems []Problem
	health := map[string]*job.Healthcheck{}
	for _, svc := range services {
		health[svc.Name] = healthcheck(svc.HealthCheck)
	}
	for _, svc := range services {
		problem := func(field, reason string) {
			problems = append(problems, Problem{Service: svc.Name, Field: field, Reason: reason})
		}
		for _, k := range sortedKeys(environment(svc.Environment)) {
			if err := job.CheckEnvKey(k); err != nil {
				problem("environment", err.Error())
			}
		}
		for _, name := range sortedKeys(svc.DependsOn) {
			if svc.DependsOn[name].Condition == types.ServiceConditionHealthy && health[name] == nil {
				problem("depends_on", fmt.Sprintf("%s: condition %s: service %s has no healthcheck",
					name, types.ServiceConditionHealthy, name))
			}
		}
		if svc.Name == jobName {
			continue
		}
		if h := health[svc.Name]; h != nil {
			if err := h.Check(); err != nil {
				problem("healthcheck", err.Error())
			}
		}
		ep, cmd := argv(svc.Entrypoint), argv(svc.Command)
		switch {
		case ep != nil && len(*ep) == 0 && (cmd == nil || len(*cmd) == 0):
			problem("entrypoint", "an empty entrypoint with no command leaves nothing to run")
		case ep != nil && len(*ep) > 0 && (*ep)[0] == "":
			problem("entrypoint", "entrypoint[0] is empty")
		case (ep == nil || len(*ep) == 0) && cmd != nil && len(*cmd) > 0 && (*cmd)[0] == "":
			problem("command", "command[0] is empty")
		}
		if svc.WorkingDir != "" && !path.IsAbs(svc.WorkingDir) {
			problem("working_dir", fmt.Sprintf("%q is not an absolute path", svc.WorkingDir))
		}
	}
	problems = append(problems, checkHostnames(services)...)
	return append(problems, checkPads(pads, jobName)...)
}

// checkHostnames refuses an extra name (container_name, a default-network
// alias or hostname) that is localhost or already names another service:
// each is written into the pod's hosts file. Names that are not hostnames
// at all are checkNames's. Hostnames are case-insensitive.
func checkHostnames(services []types.ServiceConfig) []Problem {
	var problems []Problem
	owners := map[string]string{} // lower-cased name -> the service it names
	for _, svc := range services {
		owners[strings.ToLower(svc.Name)] = svc.Name
	}
	for _, svc := range services {
		fields := []struct {
			field string
			names []string
		}{{"container_name", []string{svc.ContainerName}}, {"aliases", nil}, {"hostname", []string{svc.Hostname}}}
		if n := svc.Networks["default"]; n != nil {
			fields[1].names = n.Aliases
		}
		for _, f := range fields {
			for _, name := range f.names {
				if !job.ValidHostname(name) {
					continue
				}
				key := strings.ToLower(name)
				other, taken := owners[key]
				switch {
				case key == "localhost":
					problems = append(problems, Problem{Service: svc.Name, Field: f.field,
						Reason: fmt.Sprintf("%q is reserved: it names each container itself", name)})
				case taken && other != svc.Name:
					problems = append(problems, Problem{Service: svc.Name, Field: f.field,
						Reason: fmt.Sprintf("%q already names service %s", name, other)})
				default:
					owners[key] = svc.Name
				}
			}
		}
	}
	return problems
}

// checkPads refuses pads the job service's volumes can't mount: too many,
// one volume mounted twice, a reserved path, or pads that overlap. A pad at
// or under the workspace is left to checkVolumes.
func checkPads(pads []job.Pad, jobName string) []Problem {
	var problems []Problem
	problem := func(reason string) {
		problems = append(problems, Problem{Service: jobName, Field: "volumes", Reason: reason})
	}
	if len(pads) > job.MaxPads {
		problem(fmt.Sprintf("%d pads exceeds the limit of %d", len(pads), job.MaxPads))
	}
	for i, p := range pads {
		if underOrAt(p.Path, workspace) {
			continue // checkVolumes refuses it already
		}
		if err := job.CheckPadPath(p.Path); err != nil {
			problem(fmt.Sprintf("%s at %s: pad %v", p.Name, p.Path, err))
			continue
		}
		for _, q := range pads[:i] {
			switch {
			case q.Name == p.Name:
				problem(fmt.Sprintf("%s at %s: the pad is mounted more than once (also at %s)", p.Name, p.Path, q.Path))
			case underOrAt(p.Path, q.Path) || underOrAt(q.Path, p.Path):
				problem(fmt.Sprintf("%s at %s: overlaps pad %s at %s", p.Name, p.Path, q.Name, q.Path))
			}
		}
	}
	return problems
}
