// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package job describes a development job and identifies each run of it.
// It is the public description of a job: the JSON form of its types is the
// wire form.
package job

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Limits bounds the resources a job's sandbox may use.
type Limits struct {
	MemoryBytes int64 `json:"memory_bytes"`
	CPUMillis   int64 `json:"cpu_millis"`
	Pids        int64 `json:"pids"`
}

// Service is a sidecar container (a database, say) that runs beside the job.
type Service struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// Entrypoint replaces the image's entrypoint and also drops the image's
	// default command, as in Compose. A nil pointer keeps the image's; a
	// pointer to an empty or nil slice is explicitly empty, runs Command
	// directly, and is written as [] on the wire.
	Entrypoint *[]string `json:"entrypoint,omitempty"`
	// Command replaces the image's default command. A nil pointer keeps the
	// image's; a pointer to an empty or nil slice clears it and is written
	// as [] on the wire. Clearing it needs an Entrypoint: CRI would run the
	// image's default command under the image's entrypoint.
	Command    *[]string         `json:"command,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"` // absolute and clean; empty keeps the image's
	// Healthcheck is how the runner learns the service is ready; nil means
	// the service has none, so nothing may wait for it to be healthy.
	Healthcheck *Healthcheck `json:"healthcheck,omitempty"`
	DependsOn   []Dependency `json:"depends_on,omitempty"`
	// Aliases are extra hostnames for the service in the pod's hosts file.
	Aliases []string `json:"aliases,omitempty"`
}

// Healthcheck is a command run inside a service's container to learn
// whether it is ready, with Compose's timings. Interval, Timeout,
// StartInterval and Retries are required: Validate refuses zero rather than
// fill a default (the Compose loader fills Docker's). A service without a
// check has a nil Healthcheck; there is no disabled form.
type Healthcheck struct {
	// Test is ["CMD", argv...], run directly, or ["CMD-SHELL", script], run
	// under /bin/sh -c. Compose's ["NONE"] is refused.
	Test []string
	// Interval is the time between checks after the start period.
	Interval time.Duration
	// Timeout fails a check that runs longer.
	Timeout time.Duration
	// StartPeriod is the time after the container starts in which failed
	// checks don't count towards Retries. Zero means none.
	StartPeriod time.Duration
	// StartInterval is the time between checks during the start period.
	StartInterval time.Duration
	// Retries is how many failed checks in a row, after the start period,
	// make the service unhealthy.
	Retries int
}

// TargetMacOS requests a command in an offline macOS VM.
const TargetMacOS = "macos"

// Job is everything needed to run one command in a sandbox.
type Job struct {
	// Target is empty for Linux containers.
	Target string `json:"target,omitempty"`
	Image  string `json:"image"`
	// Entrypoint replaces the image's entrypoint, as Service.Entrypoint does:
	// a nil pointer keeps the image's; a pointer to an empty or nil slice
	// runs Command directly and is written as [] on the wire.
	Entrypoint *[]string `json:"entrypoint,omitempty"`
	// Command replaces the image's default command, and is required.
	Command []string          `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
	// WorkingDir is where Command runs, relative to the workspace and
	// clean; empty is the workspace itself.
	WorkingDir string        `json:"working_dir,omitempty"`
	Limits     Limits        `json:"limits"`
	TimeLimit  time.Duration `json:"time_limit,omitempty"` // wire form: see MarshalJSON
	Services   []Service     `json:"services,omitempty"`
	// GPU asks for the runner's GPU (beta); the warden refuses the job if it
	// has none.
	GPU bool `json:"gpu,omitempty"`
	// Pads are the persistent caches cloned into the job's sandbox.
	Pads []Pad `json:"pads,omitempty"`
	// DependsOn is what the job's own container waits for before it starts.
	DependsOn []Dependency `json:"depends_on,omitempty"`
	// Aliases are extra hostnames for the job's container in the pod's hosts
	// file.
	Aliases []string `json:"aliases,omitempty"`
}

// PadScope says who shares a scratch pad: jobs on one repo, or every job.
type PadScope string

const (
	PadRepo   PadScope = "repo"
	PadGlobal PadScope = "global"
)

// MaxPads is the most pads one job may ask for.
const MaxPads = 8

const (
	// PadsStagingSuffix ends the name of a run's staged pads directory,
	// <stagingRoot>/<runID>.pads, which holds one directory per pad.
	PadsStagingSuffix = ".pads"
	// PadEntrySeparator joins a run id to a pad name in the name of the pad's
	// directory in the workspace root: <workspaceRoot>/<runID>.pad-<name>.
	PadEntrySeparator = ".pad-"
)

const (
	// ArtifactsStagingSuffix names a run's artifacts directory:
	// <stagingRoot>/<runID>.artifacts, and <workspaceRoot>/<runID>.artifacts
	// while its sandbox exists.
	ArtifactsStagingSuffix = ".artifacts"
	// ArtifactsArchiveSuffix names the encrypted archive the warden leaves
	// for the runner: <stagingRoot>/<runID>.artifacts.age.
	ArtifactsArchiveSuffix = ".artifacts.age"
	// ArtifactsEnv names the variable that tells the job where to write its
	// artifacts. The runner sets it in the job's own container only.
	ArtifactsEnv = "ALLMYRAM_ARTIFACTS"
	// ArtifactsMount is where the job's container sees its artifacts
	// directory.
	ArtifactsMount = "/.allmyram-artifacts"
)

// Pad is a persistent cache a job asks to have cloned in at Path.
type Pad struct {
	Name         string   `json:"name"`
	Scope        PadScope `json:"scope"`
	Path         string   `json:"path"`
	ReadOnly     bool     `json:"read_only,omitempty"`
	Fresh        bool     `json:"fresh,omitempty"`
	SoftMaxBytes int64    `json:"soft_max_bytes,omitempty"` // 0: no soft maximum
}

// minCPUMillis is the smallest CPU limit the kernel accepts: cpu.max's quota
// must be at least 1000µs, and the period is 100000µs.
const minCPUMillis = 10

// The largest limits a job may ask for. They are far above any real machine,
// so they never refuse an honest job, and they keep every conversion of a
// limit in range: the runner turns CPU millicores into microseconds per
// second (×1000) and systemd scales those to its 100ms period (×100000),
// both well inside int64 and uint64 at these values.
const (
	// MaxMemoryBytes is 1 PiB.
	MaxMemoryBytes = 1 << 50
	// MaxCPUMillis is 100000 CPUs.
	MaxCPUMillis = 100_000_000
	// MaxPids is the kernel's PID_MAX_LIMIT on 64-bit Linux. Asked for more,
	// systemd 257 on Linux 6.12 leaves pids.max at "max", so the job would
	// have no limit at all.
	MaxPids = 4 << 20
)

// Validate reports the first reason the limits cannot be applied.
func (l Limits) Validate() error {
	if l.MemoryBytes <= 0 || l.CPUMillis <= 0 || l.Pids <= 0 {
		return fmt.Errorf("job: memory, cpu and pids limits must all be positive")
	}
	if l.CPUMillis < minCPUMillis {
		return fmt.Errorf("job: cpu limit %d millicores is below the minimum of %d", l.CPUMillis, minCPUMillis)
	}
	if l.MemoryBytes > MaxMemoryBytes {
		return fmt.Errorf("job: memory limit %d bytes is above the maximum of %d (1 PiB)", l.MemoryBytes, int64(MaxMemoryBytes))
	}
	if l.CPUMillis > MaxCPUMillis {
		return fmt.Errorf("job: cpu limit %d millicores is above the maximum of %d (%d CPUs)", l.CPUMillis, MaxCPUMillis, MaxCPUMillis/1000)
	}
	if l.Pids > MaxPids {
		return fmt.Errorf("job: pids limit %d is above the maximum of %d", l.Pids, MaxPids)
	}
	return nil
}

var serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Validate reports the first reason the job cannot be run.
func (j Job) Validate() error {
	if j.Target != "" && j.Target != TargetMacOS {
		return fmt.Errorf("job: unknown target %q", j.Target)
	}
	if j.Target == "" && j.Image == "" {
		return fmt.Errorf("job: image is empty")
	}
	if len(j.Command) == 0 {
		return fmt.Errorf("job: command is empty")
	}
	if err := checkArgv("", j.Entrypoint, &j.Command); err != nil {
		return err
	}
	if j.TimeLimit < 0 {
		return fmt.Errorf("job: time_limit %v is negative", j.TimeLimit)
	}
	if j.Target == TargetMacOS {
		// Keep the image empty so a runner unaware of target refuses this job.
		if j.Image != "" || j.Entrypoint != nil || len(j.Env) != 0 || j.WorkingDir != "" ||
			j.Limits != (Limits{}) || len(j.Services) != 0 || j.GPU || len(j.Pads) != 0 ||
			len(j.DependsOn) != 0 || len(j.Aliases) != 0 {
			return fmt.Errorf("job: macos accepts only command and time_limit")
		}
		for i, arg := range j.Command {
			if strings.IndexByte(arg, 0) >= 0 {
				return fmt.Errorf("job: command[%d] contains NUL", i)
			}
		}
		return nil
	}
	if err := j.Limits.Validate(); err != nil {
		return err
	}
	if j.WorkingDir != "" {
		clean := path.Clean(j.WorkingDir)
		if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("job: working_dir %q must be relative and stay inside the workspace", j.WorkingDir)
		}
		// One directory has one form, so it makes one job and content hash.
		if clean != j.WorkingDir || clean == "." {
			return fmt.Errorf("job: working_dir %q must be clean, and empty for the workspace itself", j.WorkingDir)
		}
	}
	if err := checkEnv("job", j.Env); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, s := range j.Services {
		if !serviceName.MatchString(s.Name) {
			return fmt.Errorf("job: service name %q is not a DNS label", s.Name)
		}
		if s.Name == MainContainer {
			return fmt.Errorf("job: service name %q is reserved for the job's own container", s.Name)
		}
		if s.Name == "localhost" {
			return fmt.Errorf("job: service name %q is reserved: it names each container itself", s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("job: duplicate service %q", s.Name)
		}
		seen[s.Name] = true
		owner := fmt.Sprintf("service %q", s.Name)
		if s.Image == "" {
			return fmt.Errorf("job: %s has no image", owner)
		}
		if s.Entrypoint != nil && len(*s.Entrypoint) == 0 && (s.Command == nil || len(*s.Command) == 0) {
			return fmt.Errorf("job: %s has an empty entrypoint and no command, so nothing would run", owner)
		}
		// CRI has no way to say "the image's entrypoint with no arguments":
		// given no Args, containerd runs the image's default command.
		if s.Entrypoint == nil && s.Command != nil && len(*s.Command) == 0 {
			return fmt.Errorf("job: %s has an empty command and no entrypoint; CRI would run the image's default command", owner)
		}
		if err := checkArgv(owner+" ", s.Entrypoint, s.Command); err != nil {
			return err
		}
		if s.WorkingDir != "" && (!path.IsAbs(s.WorkingDir) || path.Clean(s.WorkingDir) != s.WorkingDir) {
			return fmt.Errorf("job: %s working_dir %q must be absolute and clean", owner, s.WorkingDir)
		}
		if err := checkEnv("service "+s.Name, s.Env); err != nil {
			return err
		}
		if s.Healthcheck != nil {
			if err := s.Healthcheck.validate(owner); err != nil {
				return err
			}
		}
	}
	if err := validateDependsOn(j); err != nil {
		return err
	}
	if err := validateAliases(j); err != nil {
		return err
	}
	return validatePads(j.Pads)
}

// checkArgv reports an empty program name: entrypoint[0] when there is an
// entrypoint, or command[0] when the command could be what runs. owner is
// empty for the job, or `service "name" ` with its trailing space.
func checkArgv(owner string, entrypoint, command *[]string) error {
	if entrypoint != nil && len(*entrypoint) > 0 {
		if (*entrypoint)[0] == "" {
			return fmt.Errorf("job: %sentrypoint[0] is empty", owner)
		}
		return nil // command holds arguments, and an empty one is fine
	}
	if command != nil && len(*command) > 0 && (*command)[0] == "" {
		return fmt.Errorf("job: %scommand[0] is empty", owner)
	}
	return nil
}

// validate reports the first reason the healthcheck cannot be run.
func (h Healthcheck) validate(owner string) error {
	if err := h.Check(); err != nil {
		return fmt.Errorf("job: %s healthcheck %w", owner, err)
	}
	return nil
}

// Check reports the first reason the healthcheck cannot be run, as Validate
// does for a service's, without naming the service.
func (h Healthcheck) Check() error {
	ok := len(h.Test) >= 2 && h.Test[1] != "" &&
		(h.Test[0] == "CMD" || h.Test[0] == "CMD-SHELL" && len(h.Test) == 2)
	if !ok {
		return fmt.Errorf("test %q must be [\"CMD\", program, args...] or [\"CMD-SHELL\", script]", h.Test)
	}
	if h.Interval <= 0 || h.Timeout <= 0 || h.StartInterval <= 0 {
		return errors.New("interval, timeout and start_interval must all be positive")
	}
	if h.StartPeriod < 0 {
		return fmt.Errorf("start_period %v is negative", h.StartPeriod)
	}
	if h.Retries < 1 {
		return fmt.Errorf("retries %d must be at least 1", h.Retries)
	}
	return nil
}

// maxHostnameBytes is the longest hostname RFC 1123 allows.
const maxHostnameBytes = 253

var hostnameLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// ValidHostname reports whether name is an RFC 1123 hostname: dot-separated
// labels of letters, digits and '-', neither starting nor ending with '-',
// at most 63 bytes each and 253 in all. Such a name is safe to write into a
// hosts file and NO_PROXY.
func ValidHostname(name string) bool {
	if name == "" || len(name) > maxHostnameBytes {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !hostnameLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// validateAliases reports the first alias that is not a hostname, is
// localhost, or names a different container than another name does.
// Hostnames are case-insensitive, so names are compared in lower case.
func validateAliases(j Job) error {
	owners := map[string]string{} // lower-cased name -> container it names
	for _, s := range j.Services {
		owners[s.Name] = s.Name
	}
	check := func(container, owner string, aliases []string) error {
		for _, a := range aliases {
			if !ValidHostname(a) {
				return fmt.Errorf("job: %s alias %q is not a valid hostname", owner, a)
			}
			key := strings.ToLower(a)
			if key == "localhost" {
				return fmt.Errorf("job: %s alias %q is reserved", owner, a)
			}
			if other, ok := owners[key]; ok && other != container {
				return fmt.Errorf("job: %s alias %q already names %s", owner, a, describeContainer(other))
			}
			owners[key] = container
		}
		return nil
	}
	for _, s := range j.Services {
		if err := check(s.Name, fmt.Sprintf("service %q", s.Name), s.Aliases); err != nil {
			return err
		}
	}
	return check(MainContainer, "the job", j.Aliases)
}

// describeContainer names a container in an error message.
func describeContainer(name string) string {
	if name == MainContainer {
		return "the job's container"
	}
	return fmt.Sprintf("service %q", name)
}

// padReservedPaths cannot hold a pad, nor can anything beneath them.
// /.allmyram-probe is where the warden mounts its probe, a file (warden.ProbeMount),
// and ArtifactsMount the run's artifacts directory.
var padReservedPaths = []string{"/workspace", "/proc", "/sys", "/dev", "/.allmyram-probe", ArtifactsMount}

// underOrEqual reports whether p is dir or lies beneath it.
func underOrEqual(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// ValidPadName reports whether name is acceptable as a pad's name.
func ValidPadName(name string) bool { return serviceName.MatchString(name) }

// CheckPadPath reports why a pad can't be mounted at p, or nil if it can.
func CheckPadPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return fmt.Errorf("path %q must be absolute and clean", p)
	}
	if p == "/" || p == "/tmp" {
		return fmt.Errorf("path %q is reserved", p)
	}
	for _, r := range padReservedPaths {
		if underOrEqual(p, r) {
			return fmt.Errorf("path %q is reserved", p)
		}
	}
	return nil
}

// validatePads reports the first reason the pad list cannot be mounted.
func validatePads(pads []Pad) error {
	if len(pads) > MaxPads {
		return fmt.Errorf("job: %d pads exceeds the limit of %d", len(pads), MaxPads)
	}
	names := map[string]bool{}
	for i, p := range pads {
		if !ValidPadName(p.Name) {
			return fmt.Errorf("job: pad name %q is not a DNS label", p.Name)
		}
		if names[p.Name] {
			return fmt.Errorf("job: duplicate pad %q", p.Name)
		}
		names[p.Name] = true
		if p.Scope != PadRepo && p.Scope != PadGlobal {
			return fmt.Errorf("job: pad %q has unknown scope %q", p.Name, p.Scope)
		}
		if err := CheckPadPath(p.Path); err != nil {
			return fmt.Errorf("job: pad %q %w", p.Name, err)
		}
		for _, q := range pads[:i] {
			if underOrEqual(p.Path, q.Path) || underOrEqual(q.Path, p.Path) {
				return fmt.Errorf("job: pad %q path %q overlaps pad %q at %q", p.Name, p.Path, q.Name, q.Path)
			}
		}
		if p.Fresh && p.ReadOnly {
			return fmt.Errorf("job: pad %q is fresh and read-only, so nothing would be published", p.Name)
		}
		if p.SoftMaxBytes < 0 {
			return fmt.Errorf("job: pad %q soft_max_bytes %d is negative", p.Name, p.SoftMaxBytes)
		}
	}
	return nil
}

// maxBranchBytes is the longest branch name accepted.
const maxBranchBytes = 255

// ValidBranch reports whether branch can name a checkout. Empty means a
// detached HEAD.
func ValidBranch(branch string) error {
	if len(branch) > maxBranchBytes {
		return fmt.Errorf("job: branch is %d bytes, over the limit of %d", len(branch), maxBranchBytes)
	}
	for _, r := range branch {
		if unicode.IsControl(r) {
			return fmt.Errorf("job: branch %q contains a control character", branch)
		}
	}
	return nil
}

// checkEnv rejects malformed keys and the variables the runner and warden
// set themselves.
func checkEnv(owner string, env map[string]string) error {
	for k := range env {
		if err := CheckEnvKey(k); err != nil {
			return fmt.Errorf("%s: env %w", owner, err)
		}
	}
	return nil
}

// CheckEnvKey reports why a job or service can't set the environment
// variable k: a malformed key, a proxy variable, which the warden sets
// itself, or ArtifactsEnv, which the runner sets.
func CheckEnvKey(k string) error {
	if k == "" || strings.Contains(k, "=") {
		return fmt.Errorf("key %q is empty or contains '='", k)
	}
	switch strings.ToUpper(k) {
	case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY":
		return fmt.Errorf("%q is set by the warden and cannot be overridden", k)
	case ArtifactsEnv:
		return fmt.Errorf("%q is set by the runner and cannot be overridden", k)
	}
	return nil
}

// jobWire is Job's JSON form, with TimeLimit as a Go duration string ("2h0m0s").
type jobWire struct {
	Target     string            `json:"target,omitempty"`
	Image      string            `json:"image"`
	Entrypoint *[]string         `json:"entrypoint,omitempty"`
	Command    []string          `json:"command"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Limits     Limits            `json:"limits"`
	TimeLimit  string            `json:"time_limit,omitempty"`
	Services   []Service         `json:"services,omitempty"`
	GPU        bool              `json:"gpu,omitempty"`
	Pads       []Pad             `json:"pads,omitempty"`
	DependsOn  []Dependency      `json:"depends_on,omitempty"`
	Aliases    []string          `json:"aliases,omitempty"`
}

// MarshalJSON writes TimeLimit as a duration string so it reads well on the wire.
func (j Job) MarshalJSON() ([]byte, error) {
	w := jobWire{Target: j.Target, Image: j.Image, Entrypoint: explicitArgv(j.Entrypoint), Command: j.Command, Env: j.Env,
		WorkingDir: j.WorkingDir, Limits: j.Limits, TimeLimit: durationString(j.TimeLimit),
		Services: j.Services, GPU: j.GPU, Pads: j.Pads, DependsOn: j.DependsOn, Aliases: j.Aliases}
	return json.Marshal(w)
}

// UnmarshalJSON reads TimeLimit from a duration string.
func (j *Job) UnmarshalJSON(b []byte) error {
	var w jobWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	d, err := parseDuration("time_limit", w.TimeLimit)
	if err != nil {
		return err
	}
	*j = Job{Target: w.Target, Image: w.Image, Entrypoint: w.Entrypoint, Command: w.Command, Env: w.Env,
		WorkingDir: w.WorkingDir, Limits: w.Limits, TimeLimit: d, Services: w.Services,
		GPU: w.GPU, Pads: w.Pads, DependsOn: w.DependsOn, Aliases: w.Aliases}
	return nil
}

// MarshalJSON writes an explicitly empty entrypoint or command as [].
func (s Service) MarshalJSON() ([]byte, error) {
	type plain Service // drops this method, so json.Marshal doesn't recurse
	p := plain(s)
	p.Entrypoint = explicitArgv(s.Entrypoint)
	p.Command = explicitArgv(s.Command)
	return json.Marshal(p)
}

// explicitArgv keeps a set but empty argv set on the wire: a pointer to a
// nil slice would be written as null, which reads back as unset.
func explicitArgv(p *[]string) *[]string {
	if p != nil && *p == nil {
		return &[]string{}
	}
	return p
}

// healthcheckWire is Healthcheck's JSON form, with its timings as Go
// duration strings, like Job's time_limit.
type healthcheckWire struct {
	Test          []string `json:"test"`
	Interval      string   `json:"interval,omitempty"`
	Timeout       string   `json:"timeout,omitempty"`
	StartPeriod   string   `json:"start_period,omitempty"`
	StartInterval string   `json:"start_interval,omitempty"`
	Retries       int      `json:"retries,omitempty"`
}

// MarshalJSON writes the timings as duration strings.
func (h Healthcheck) MarshalJSON() ([]byte, error) {
	return json.Marshal(healthcheckWire{Test: h.Test, Interval: durationString(h.Interval),
		Timeout: durationString(h.Timeout), StartPeriod: durationString(h.StartPeriod),
		StartInterval: durationString(h.StartInterval), Retries: h.Retries})
}

// UnmarshalJSON reads the timings from duration strings.
func (h *Healthcheck) UnmarshalJSON(b []byte) error {
	var w healthcheckWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	out := Healthcheck{Test: w.Test, Retries: w.Retries}
	for _, f := range []struct {
		name string
		in   string
		out  *time.Duration
	}{
		{"healthcheck interval", w.Interval, &out.Interval},
		{"healthcheck timeout", w.Timeout, &out.Timeout},
		{"healthcheck start_period", w.StartPeriod, &out.StartPeriod},
		{"healthcheck start_interval", w.StartInterval, &out.StartInterval},
	} {
		d, err := parseDuration(f.name, f.in)
		if err != nil {
			return err
		}
		*f.out = d
	}
	*h = out
	return nil
}

// durationString is d's wire form: empty for zero, so omitempty drops it.
func durationString(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return d.String()
}

// parseDuration reads a wire duration, where empty means zero.
func parseDuration(field, s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("job: %s: %w", field, err)
	}
	return d, nil
}

// ContentHash identifies the job together with the snapshot it runs against.
// encoding/json sorts map keys, so the encoding is canonical.
func (j Job) ContentHash(snapshotSHA string) string {
	b, err := json.Marshal(struct {
		Job      Job    `json:"job"`
		Snapshot string `json:"snapshot"`
	}{j, snapshotSHA})
	if err != nil {
		// Job and its MarshalJSON methods yield only strings, numbers,
		// booleans, slices and string-keyed maps, which always encode.
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// NewRunID returns a fresh run identifier of the form r-<16 hex digits>.
func NewRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms.
	}
	return "r-" + hex.EncodeToString(b[:])
}
