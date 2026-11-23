// Package job describes a development job and identifies each run of it.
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
)

// Limits bounds the resources a job's sandbox may use.
type Limits struct {
	MemoryBytes int64 `json:"memory_bytes"`
	CPUMillis   int64 `json:"cpu_millis"`
	Pids        int64 `json:"pids"`
}

// Service is a sidecar container (a database, say) that runs beside the job.
type Service struct {
	Name         string            `json:"name"`
	Image        string            `json:"image"`
	Command      []string          `json:"command,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	ReadyTCPPort int               `json:"ready_tcp_port,omitempty"`
}

// Job is everything needed to run one command in a sandbox.
type Job struct {
	Image      string            `json:"image"`
	Command    []string          `json:"command"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	Limits     Limits            `json:"limits"`
	TimeLimit  time.Duration     `json:"time_limit,omitempty"`
	Services   []Service         `json:"services,omitempty"`
}

var serviceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Validate reports the first reason the job cannot be run.
func (j Job) Validate() error {
	if j.Image == "" {
		return fmt.Errorf("job: image is empty")
	}
	if len(j.Command) == 0 {
		return fmt.Errorf("job: command is empty")
	}
	if j.Limits.MemoryBytes <= 0 || j.Limits.CPUMillis <= 0 || j.Limits.Pids <= 0 {
		return fmt.Errorf("job: memory, cpu and pids limits must all be positive")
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
		if seen[s.Name] {
			return fmt.Errorf("job: duplicate service %q", s.Name)
		}
		seen[s.Name] = true
		if s.Image == "" {
			return fmt.Errorf("job: service %q has no image", s.Name)
		}
		if err := checkEnv("service "+s.Name, s.Env); err != nil {
			return err
		}
	}
	return nil
}

// checkEnv rejects the proxy variables, which the helper sets itself.
func checkEnv(owner string, env map[string]string) error {
	for k := range env {
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY":
			return fmt.Errorf("%s: env %q is set by the helper and cannot be overridden", owner, k)
		}
	}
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
