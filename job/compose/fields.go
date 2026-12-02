// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"fmt"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"allmyram.org/job"
)

// action is what allmyram does with a service field that is set.
type action int

const (
	used    action = iota // translated into the job
	silent                // ignored without a word: it means nothing in a pod
	warned                // ignored with a warning: something may or may not change
	refused               // refused: ignoring it changes what runs in a known way
)

// fieldRule is the policy for one Compose service field.
type fieldRule struct {
	action action
	reason string // why it is warned or refused
	// check, when set, decides by the field's value and replaces action
	// and reason.
	check func(svc types.ServiceConfig, sc fieldScope) []finding
}

// fieldScope is what a field check knows beyond the service itself.
type fieldScope struct {
	isJob bool      // the service is the job service
	pads  []job.Pad // the service's pads: the job service's, none for another
}

// finding is one warning or refusal about a field.
type finding struct {
	action        action
	field, reason string
}

// The reasons the spec gives ('Translating a service'), shared by the
// fields they cover.
const (
	reasonUnsupported = "not supported"
	reasonHostname    = "the name goes into the hosts file, but the container still reports the pod's hostname"
	reasonRestart     = "a service that exits is not restarted"
	reasonLimits      = "the job's pod-wide limits apply instead"
	reasonTmpfs       = "the path is ordinary per-run storage on disk"
	reasonTmpfsAtTmp  = "the path is in gVisor's own /tmp: in memory when the image's /tmp is empty and the image declares no volume there, else on disk"
	reasonPowers      = "the process expects powers it won't have"
	reasonNamespaces  = "the containers expect namespaces arranged differently"
	reasonUser        = "the process would run as a different user"
	reasonPlatform    = "the image would be another architecture's"
	reasonExtraHosts  = "those names wouldn't resolve"
	reasonFiles       = "the files wouldn't exist"
	reasonGPU         = "Compose's GPU syntax is not supported; use --gpu"
	reasonPullPolicy  = "the runner pulls only images it lacks, so a moved tag would silently run the cached image"
	reasonCompleted   = "the order it promises wouldn't hold"
	reasonWorkspace   = "the workspace mount would hide it"
	reasonBind        = "bind mounts are not supported"
	reasonBuild       = "allmyram does not build images, and there is no image to pull"
	reasonBuildImage  = "the image is pulled, not built"
	reasonGroups      = "the process would run with different groups"
	reasonVolumesFrom = "those volumes wouldn't be mounted"
	reasonRuntime     = "the container would run under a different runtime"
	reasonHooks       = "those hooks wouldn't run"
	reasonModels      = "the models wouldn't be provided"
	reasonProvider    = "a provider service has no container allmyram can run"
	reasonLinkAlias   = "the alias wouldn't resolve"
	reasonScale       = "allmyram runs exactly one container per service"
)

// fieldPolicy maps every service field the spec names, by its Compose name,
// to what allmyram does with it. It is the contract the reference page
// documents. A set field missing from it is warned about as unsupported, as
// nerdctl does with fields it doesn't know.
var fieldPolicy = map[string]fieldRule{
	// Used: translated into the job.
	"name":           {action: used},
	"image":          {action: used},
	"command":        {action: used, check: checkCommand},
	"entrypoint":     {action: used},
	"environment":    {action: used},
	"env_file":       {action: used},
	"working_dir":    {action: used},
	"healthcheck":    {action: used},
	"depends_on":     {action: used, check: checkDependsOn},
	"container_name": {action: used},
	"networks":       {action: used, check: checkNetworks},
	"hostname":       {action: warned, reason: reasonHostname}, // also used, as an alias
	"ports":          {action: used},                           // the published side is ignored
	"expose":         {action: used},
	"volumes":        {action: used, check: checkVolumes},
	"profiles":       {action: used},

	// Ignored without a warning.
	"labels":      {action: silent},
	"restart":     {check: checkRestart},
	"pull_policy": {check: checkPullPolicy},

	// Ignored with a warning.
	"mem_limit":         {action: warned, reason: reasonLimits},
	"cpus":              {action: warned, reason: reasonLimits},
	"deploy":            {check: checkDeploy},
	"tmpfs":             {check: checkTmpfs},
	"init":              {action: warned, reason: reasonUnsupported},
	"stop_signal":       {action: warned, reason: reasonUnsupported},
	"stop_grace_period": {action: warned, reason: reasonUnsupported},
	"logging":           {action: warned, reason: reasonUnsupported},
	"sysctls":           {action: warned, reason: reasonUnsupported},
	"ulimits":           {action: warned, reason: reasonUnsupported},
	"shm_size":          {action: warned, reason: reasonUnsupported},
	"security_opt":      {action: warned, reason: reasonUnsupported},
	"cap_drop":          {action: warned, reason: reasonUnsupported},
	"read_only":         {action: warned, reason: reasonUnsupported},

	// Refused.
	"build":          {check: checkBuild},
	"privileged":     {action: refused, reason: reasonPowers},
	"cap_add":        {action: refused, reason: reasonPowers},
	"devices":        {action: refused, reason: reasonPowers},
	"network_mode":   {action: refused, reason: reasonNamespaces},
	"pid":            {action: refused, reason: reasonNamespaces},
	"ipc":            {action: refused, reason: reasonNamespaces},
	"user":           {action: refused, reason: reasonUser},
	"platform":       {action: refused, reason: reasonPlatform},
	"extra_hosts":    {action: refused, reason: reasonExtraHosts},
	"secrets":        {action: refused, reason: reasonFiles},
	"configs":        {action: refused, reason: reasonFiles},
	"gpus":           {action: refused, reason: reasonGPU},
	"volumes_from":   {action: refused, reason: reasonVolumesFrom},
	"use_api_socket": {action: refused, reason: reasonPowers},
	"group_add":      {action: refused, reason: reasonGroups},
	"userns_mode":    {action: refused, reason: reasonNamespaces},
	"uts":            {action: refused, reason: reasonNamespaces},
	"cgroup":         {action: refused, reason: reasonNamespaces},
	"runtime":        {action: refused, reason: reasonRuntime},
	"pre_start":      {action: refused, reason: reasonHooks},
	"post_start":     {action: refused, reason: reasonHooks},
	"pre_stop":       {action: refused, reason: reasonHooks},
	"models":         {action: refused, reason: reasonModels},
	"provider":       {action: refused, reason: reasonProvider},
	"external_links": {action: refused, reason: reasonExtraHosts},
	"links":          {check: checkLinks},
	"scale":          {check: checkScale},
}

// checkFields applies allmyram's field policy to one selected service:
// fields it ignores yield warnings in nerdctl's shape, and fields whose
// loss would change what runs yield problems. sc says whether svc is the
// job service, and its pads. Every selected service passes through here.
func checkFields(svc types.ServiceConfig, sc fieldScope) (warnings []string, problems []Problem) {
	var findings []finding
	for _, name := range setFields(reflect.ValueOf(svc)) {
		rule, ok := fieldPolicy[name]
		switch {
		case !ok:
			findings = append(findings, finding{warned, name, reasonUnsupported})
		case rule.check != nil:
			findings = append(findings, rule.check(svc, sc)...)
		case rule.action == warned || rule.action == refused:
			findings = append(findings, finding{rule.action, name, rule.reason})
		}
	}
	// Extension fields mean nothing to allmyram on a service, except that
	// x-allmyram here is most likely meant for a top-level volume.
	if _, ok := svc.Extensions["x-allmyram"]; ok {
		findings = append(findings, finding{warned, "x-allmyram", "allmyram reads x-allmyram only on top-level volumes"})
	}
	for _, f := range findings {
		switch f.action {
		case warned:
			warnings = append(warnings, fmt.Sprintf("Ignoring: service %s: %s: %s", svc.Name, f.field, f.reason))
		case refused:
			problems = append(problems, Problem{Service: svc.Name, Field: f.field, Reason: f.reason})
		}
	}
	return warnings, append(problems, checkNames(svc, sc.isJob)...)
}

// setFields returns the Compose names of the fields of struct v that are
// set, in declaration order, looking through inlined structs. Extension
// fields are left out.
func setFields(v reflect.Value) []string {
	var names []string
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if f.Anonymous && strings.Contains(opts, "inline") {
			names = append(names, setFields(v.Field(i))...)
			continue
		}
		if name == "" || name == "-" || strings.HasPrefix(name, "#") || v.Field(i).IsZero() {
			continue
		}
		names = append(names, name)
	}
	return names
}

// checkCommand refuses a service's explicitly empty command when the image's
// entrypoint is kept. CRI can't say "the image's entrypoint with no
// arguments": with Command and Args both empty, containerd runs the image's
// default command instead. The job service's command is the caller's.
func checkCommand(svc types.ServiceConfig, sc fieldScope) []finding {
	if sc.isJob || svc.Command == nil || len(svc.Command) > 0 || svc.Entrypoint != nil {
		return nil
	}
	return []finding{{refused, "command",
		"an empty command clears the image's default command only when entrypoint is also set"}}
}

func checkRestart(svc types.ServiceConfig, _ fieldScope) []finding {
	if svc.Restart == types.RestartPolicyNo {
		return nil
	}
	return []finding{{warned, "restart", reasonRestart}}
}

func checkPullPolicy(svc types.ServiceConfig, _ fieldScope) []finding {
	switch svc.PullPolicy {
	case types.PullPolicyMissing, types.PullPolicyIfNotPresent:
		return nil
	}
	return []finding{{refused, "pull_policy", reasonPullPolicy}}
}

func checkBuild(svc types.ServiceConfig, _ fieldScope) []finding {
	if svc.Image == "" {
		return []finding{{refused, "build", reasonBuild}}
	}
	return []finding{{warned, "build", reasonBuildImage}}
}

// checkDependsOn refuses service_completed_successfully and warns about the
// dependency options allmyram doesn't honour; the dependency itself is kept.
func checkDependsOn(svc types.ServiceConfig, _ fieldScope) []finding {
	var out []finding
	for _, name := range sortedKeys(svc.DependsOn) {
		dep := svc.DependsOn[name]
		if dep.Condition == types.ServiceConditionCompletedSuccessfully {
			out = append(out, finding{refused, "depends_on", fmt.Sprintf("%s: condition %s: %s", name, dep.Condition, reasonCompleted)})
		}
		if !dep.Required {
			out = append(out, finding{warned, "depends_on", name + ": required: false: the dependency is started all the same"})
		}
		// compose-go turns each of links into a dependency with restart:
		// true; links has its own warning.
		if dep.Restart && !linked(svc.Links, name) {
			out = append(out, finding{warned, "depends_on", name + ": restart: true: nothing is restarted during a run"})
		}
	}
	return out
}

// checkLinks refuses a link whose alias differs from its service's name: the
// alias would not be in the hosts file. A link by the service's name only
// is warned about, since the name resolves anyway.
func checkLinks(svc types.ServiceConfig, _ fieldScope) []finding {
	var out []finding
	bare := false
	for _, l := range svc.Links {
		if name, alias, ok := strings.Cut(l, ":"); ok && alias != name {
			out = append(out, finding{refused, "links", fmt.Sprintf("%s: %s", l, reasonLinkAlias)})
		} else {
			bare = true
		}
	}
	if bare {
		out = append(out, finding{warned, "links", reasonUnsupported})
	}
	return out
}

// checkScale refuses any scale but 1, which is what allmyram runs.
func checkScale(svc types.ServiceConfig, _ fieldScope) []finding {
	if *svc.Scale == 1 {
		return nil
	}
	return []finding{{refused, "scale", fmt.Sprintf("%d: %s", *svc.Scale, reasonScale)}}
}

// linked reports whether links names service, as "service" or
// "service:alias".
func linked(links []string, service string) bool {
	return slices.ContainsFunc(links, func(l string) bool {
		name, _, _ := strings.Cut(l, ":")
		return name == service
	})
}

// checkNetworks refuses every network but the default one. On the default
// network only aliases are used.
func checkNetworks(svc types.ServiceConfig, _ fieldScope) []finding {
	var out []finding
	for _, name := range sortedKeys(svc.Networks) {
		n := svc.Networks[name]
		if name != "default" {
			out = append(out, finding{refused, "networks", name + ": " + reasonNamespaces})
			continue
		}
		if n == nil {
			continue
		}
		for _, f := range setFields(reflect.ValueOf(*n)) {
			if f != "aliases" {
				out = append(out, finding{warned, "networks.default." + f, reasonUnsupported})
			}
		}
	}
	return out
}

// checkVolumes allows named and anonymous volumes and tmpfs, and refuses
// every other kind of mount. Which named volumes are pads, and whether one
// is shared, is mapVolumes's to decide.
func checkVolumes(svc types.ServiceConfig, sc fieldScope) []finding {
	var out []finding
	for _, v := range svc.Volumes {
		switch v.Type {
		case types.VolumeTypeVolume:
			if sc.isJob && underOrAt(path.Clean(v.Target), workspace) {
				out = append(out, finding{refused, "volumes", fmt.Sprintf("%s at %s: %s", volumeName(v), v.Target, reasonWorkspace)})
			}
		case types.VolumeTypeTmpfs:
			out = append(out, finding{warned, "volumes", fmt.Sprintf("tmpfs at %s: %s", v.Target, tmpfsReason(v.Target, sc.pads))})
		case types.VolumeTypeBind:
			out = append(out, finding{refused, "volumes", fmt.Sprintf("%s at %s: %s", v.Source, v.Target, reasonBind)})
		default:
			out = append(out, finding{refused, "volumes", fmt.Sprintf("%s mount at %s: only named volumes are supported", v.Type, v.Target)})
		}
	}
	return out
}

// checkTmpfs warns about each tmpfs the field asks for: none is mounted.
func checkTmpfs(svc types.ServiceConfig, sc fieldScope) []finding {
	var out []finding
	for _, entry := range svc.Tmpfs {
		target, _, _ := strings.Cut(entry, ":")
		out = append(out, finding{warned, "tmpfs", fmt.Sprintf("%s: %s", target, tmpfsReason(target, sc.pads))})
	}
	return out
}

// tmpfsReason says what becomes of a tmpfs asked for at target, in a
// service with the given pads. At or under a pad's path the path is in the
// pad, which is mounted from the runner's disk; otherwise, at or under /tmp
// it is within gVisor's own /tmp.
func tmpfsReason(target string, pads []job.Pad) string {
	target = path.Clean(target)
	for _, p := range pads {
		if underOrAt(target, p.Path) {
			return fmt.Sprintf("the path is in pad %s, on disk", p.Name)
		}
	}
	if underOrAt(target, "/tmp") {
		return reasonTmpfsAtTmp
	}
	return reasonTmpfs
}

// volumeName names a volume mount for a message.
func volumeName(v types.ServiceVolumeConfig) string {
	if v.Source == "" {
		return "anonymous volume"
	}
	return v.Source
}

// checkDeploy warns about deploy.resources, since the job's limits apply,
// and refuses device reservations, which is how Compose asks for a GPU.
// restart_policy is left to restart, which compose-go sets from it, and
// replicas other than 1 are refused, as scale is. Every other deploy option
// is warned about as unsupported.
func checkDeploy(svc types.ServiceConfig, _ fieldScope) []finding {
	var out []finding
	for _, name := range setFields(reflect.ValueOf(*svc.Deploy)) {
		if name == "restart_policy" {
			continue
		}
		if name == "replicas" {
			if n := *svc.Deploy.Replicas; n != 1 {
				out = append(out, finding{refused, "deploy.replicas", fmt.Sprintf("%d: %s", n, reasonScale)})
			}
			continue
		}
		if name != "resources" {
			out = append(out, finding{warned, "deploy." + name, reasonUnsupported})
			continue
		}
		res := svc.Deploy.Resources
		if r := res.Reservations; r != nil && len(r.Devices) > 0 {
			reason := reasonPowers
			if slices.ContainsFunc(r.Devices, func(d types.DeviceRequest) bool { return slices.Contains(d.Capabilities, "gpu") }) {
				reason = reasonGPU
			}
			out = append(out, finding{refused, "deploy.resources.reservations.devices", reason})
			rest := *r
			rest.Devices = nil
			res.Reservations = &rest
			if reflect.ValueOf(rest).IsZero() {
				res.Reservations = nil
			}
		}
		if !reflect.ValueOf(res).IsZero() {
			out = append(out, finding{warned, "deploy.resources", reasonLimits})
		}
	}
	return out
}

// serviceName is the rule job.Validate applies to service names: a
// lowercase DNS label.
var serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// checkNames refuses a service name job.Validate would refuse, and extra
// names that are not hostnames, since they are written into the hosts file
// and NO_PROXY.
func checkNames(svc types.ServiceConfig, isJob bool) []Problem {
	var problems []Problem
	switch {
	case !serviceName.MatchString(svc.Name):
		problems = append(problems, Problem{Service: svc.Name, Field: "name",
			Reason: "allmyram needs a lowercase DNS label (letters, digits and '-')"})
	case !isJob && svc.Name == job.MainContainer:
		problems = append(problems, Problem{Service: svc.Name, Field: "name",
			Reason: "reserved for the job's own container"})
	case svc.Name == "localhost":
		problems = append(problems, Problem{Service: svc.Name, Field: "name",
			Reason: "reserved: it names each container itself"})
	}
	check := func(field, name string) {
		if name != "" && !job.ValidHostname(name) {
			problems = append(problems, Problem{Service: svc.Name, Field: field,
				Reason: strconv.Quote(name) + " is not a valid hostname (letters, digits, '-' and '.')"})
		}
	}
	check("container_name", svc.ContainerName)
	if n := svc.Networks["default"]; n != nil {
		for _, a := range n.Aliases {
			check("aliases", a)
		}
	}
	check("hostname", svc.Hostname)
	return problems
}

// declaredPort is a port a service says it listens on, and where it says so.
type declaredPort struct {
	service, field string
}

// checkPorts refuses services whose declared ports (the container side of
// ports, and expose) overlap by protocol: every container in the pod
// shares one localhost, so two can't listen on the same port.
func checkPorts(services []types.ServiceConfig) []Problem {
	var problems []Problem
	owners := map[string]declaredPort{}
	for _, svc := range services {
		mine := map[string]string{} // port/protocol -> field
		for _, p := range svc.Ports {
			key := portKey(p.Target, p.Protocol)
			if _, ok := mine[key]; !ok {
				mine[key] = "ports"
			}
		}
		for _, e := range svc.Expose {
			keys, err := exposed(e)
			if err != nil {
				problems = append(problems, Problem{Service: svc.Name, Field: "expose", Reason: err.Error()})
				continue
			}
			for _, key := range keys {
				if _, ok := mine[key]; !ok {
					mine[key] = "expose"
				}
			}
		}
		for _, key := range sortedKeys(mine) {
			if other, ok := owners[key]; ok {
				problems = append(problems, Problem{Service: svc.Name, Field: mine[key],
					Reason: fmt.Sprintf("%s is also declared by service %s in %s; the containers of a run share one localhost",
						key, other.service, other.field)})
				continue
			}
			owners[key] = declaredPort{svc.Name, mine[key]}
		}
	}
	return problems
}

// portKey is a port and protocol as messages show them, such as 5432/tcp.
func portKey(port uint32, protocol string) string {
	if protocol == "" {
		protocol = "tcp"
	}
	return fmt.Sprintf("%d/%s", port, strings.ToLower(protocol))
}

// exposed parses an expose entry, "PORT", "PORT/PROTO" or a range
// "FIRST-LAST[/PROTO]", into its port keys.
func exposed(entry string) ([]string, error) {
	ports, protocol, _ := strings.Cut(entry, "/")
	first, last, isRange := strings.Cut(ports, "-")
	if !isRange {
		last = first
	}
	lo, err1 := strconv.ParseUint(first, 10, 16)
	hi, err2 := strconv.ParseUint(last, 10, 16)
	if err1 != nil || err2 != nil || lo == 0 || hi < lo {
		return nil, fmt.Errorf("%q is not a port, port/protocol or range", entry)
	}
	var keys []string
	for p := lo; p <= hi; p++ {
		keys = append(keys, portKey(uint32(p), protocol))
	}
	return keys, nil
}

// underOrAt reports whether the clean path p is dir or lies beneath it.
func underOrAt(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}
