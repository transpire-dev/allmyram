// Package job describes a development job and identifies each run of it.
// It is the public description of a job: the JSON form of its types is the
// wire form.
package job

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	Name    string            `json:"name"`
	Image   string            `json:"image"`
	Command []string          `json:"command,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	// ReadyTCPPort is reserved for readiness checks, which don't exist yet;
	// Validate refuses a service that sets it.
	ReadyTCPPort int `json:"ready_tcp_port,omitempty"`
}

// Job is everything needed to run one command in a sandbox.
type Job struct {
	Image      string            `json:"image"`
	Command    []string          `json:"command"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Limits     Limits            `json:"limits"`
	TimeLimit  time.Duration     `json:"time_limit,omitempty"` // wire form: see MarshalJSON
	Services   []Service         `json:"services,omitempty"`
	// GPU asks for the runner's GPU (beta); the warden refuses the job if it
	// has none.
	GPU bool `json:"gpu,omitempty"`
	// Pads are the persistent caches cloned into the job's sandbox.
	Pads []Pad `json:"pads,omitempty"`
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

var serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Validate reports the first reason the job cannot be run.
func (j Job) Validate() error {
	if j.Image == "" {
		return fmt.Errorf("job: image is empty")
	}
	if len(j.Command) == 0 {
		return fmt.Errorf("job: command is empty")
	}
	if j.Command[0] == "" {
		return fmt.Errorf("job: command[0] is empty")
	}
	if j.TimeLimit < 0 {
		return fmt.Errorf("job: time_limit %v is negative", j.TimeLimit)
	}
	if j.Limits.MemoryBytes <= 0 || j.Limits.CPUMillis <= 0 || j.Limits.Pids <= 0 {
		return fmt.Errorf("job: memory, cpu and pids limits must all be positive")
	}
	if j.Limits.CPUMillis < minCPUMillis {
		return fmt.Errorf("job: cpu limit %d millicores is below the minimum of %d", j.Limits.CPUMillis, minCPUMillis)
	}
	if j.WorkingDir != "" {
		clean := path.Clean(j.WorkingDir)
		if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("job: working_dir %q must be relative and stay inside the workspace", j.WorkingDir)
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
		if s.Name == "main" {
			return fmt.Errorf("job: service name %q is reserved for the job's own container", s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("job: duplicate service %q", s.Name)
		}
		seen[s.Name] = true
		if s.Image == "" {
			return fmt.Errorf("job: service %q has no image", s.Name)
		}
		if len(s.Command) > 0 && s.Command[0] == "" {
			return fmt.Errorf("job: service %q command[0] is empty", s.Name)
		}
		if s.ReadyTCPPort < 0 || s.ReadyTCPPort > 65535 {
			return fmt.Errorf("job: service %q ready_tcp_port %d is out of range", s.Name, s.ReadyTCPPort)
		}
		// Nothing waits for the port yet: accepting it would start the job
		// against a service it was promised was ready.
		if s.ReadyTCPPort != 0 {
			return fmt.Errorf("job: service %q sets ready_tcp_port, but runners do not wait for service readiness yet; remove it and have the job wait for the service itself", s.Name)
		}
		if err := checkEnv("service "+s.Name, s.Env); err != nil {
			return err
		}
	}
	return validatePads(j.Pads)
}

// padReservedPaths cannot hold a pad, nor can anything beneath them.
var padReservedPaths = []string{"/workspace", "/proc", "/sys", "/dev"}

// underOrEqual reports whether p is dir or lies beneath it.
func underOrEqual(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// ValidPadName reports whether name is acceptable as a pad's name.
func ValidPadName(name string) bool { return serviceName.MatchString(name) }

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
		if !path.IsAbs(p.Path) || path.Clean(p.Path) != p.Path {
			return fmt.Errorf("job: pad %q path %q must be absolute and clean", p.Name, p.Path)
		}
		if p.Path == "/" || p.Path == "/tmp" {
			return fmt.Errorf("job: pad %q path %q is reserved", p.Name, p.Path)
		}
		for _, r := range padReservedPaths {
			if underOrEqual(p.Path, r) {
				return fmt.Errorf("job: pad %q path %q is reserved", p.Name, p.Path)
			}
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

// checkEnv rejects the proxy variables, which the warden sets itself.
func checkEnv(owner string, env map[string]string) error {
	for k := range env {
		if k == "" || strings.Contains(k, "=") {
			return fmt.Errorf("%s: env key %q is empty or contains '='", owner, k)
		}
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY":
			return fmt.Errorf("%s: env %q is set by the warden and cannot be overridden", owner, k)
		}
	}
	return nil
}

// jobWire is Job's JSON form, with TimeLimit as a Go duration string ("2h0m0s").
type jobWire struct {
	Image      string            `json:"image"`
	Command    []string          `json:"command"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Limits     Limits            `json:"limits"`
	TimeLimit  string            `json:"time_limit,omitempty"`
	Services   []Service         `json:"services,omitempty"`
	GPU        bool              `json:"gpu,omitempty"`
	Pads       []Pad             `json:"pads,omitempty"`
}

// MarshalJSON writes TimeLimit as a duration string so it reads well on the wire.
func (j Job) MarshalJSON() ([]byte, error) {
	w := jobWire{Image: j.Image, Command: j.Command, Env: j.Env, WorkingDir: j.WorkingDir,
		Limits: j.Limits, Services: j.Services, GPU: j.GPU, Pads: j.Pads}
	if j.TimeLimit != 0 {
		w.TimeLimit = j.TimeLimit.String()
	}
	return json.Marshal(w)
}

// UnmarshalJSON reads TimeLimit from a duration string.
func (j *Job) UnmarshalJSON(b []byte) error {
	var w jobWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	var d time.Duration
	if w.TimeLimit != "" {
		var err error
		if d, err = time.ParseDuration(w.TimeLimit); err != nil {
			return fmt.Errorf("job: time_limit: %w", err)
		}
	}
	*j = Job{Image: w.Image, Command: w.Command, Env: w.Env, WorkingDir: w.WorkingDir,
		Limits: w.Limits, TimeLimit: d, Services: w.Services, GPU: w.GPU, Pads: w.Pads}
	return nil
}

// ContentHash identifies the job together with the snapshot it runs against.
// encoding/json sorts map keys, so the encoding is canonical.
func (j Job) ContentHash(snapshotSHA string) string {
	b, err := json.Marshal(struct {
		Job      Job    `json:"job"`
		Snapshot string `json:"snapshot"`
	}{j, snapshotSHA})
	if err != nil {
		panic(err) // Job holds only strings, numbers and maps of strings.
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
