// Package runner is the network-facing, unprivileged half of an allmyram
// runner. It keeps each run's record on disk, stages workspaces from the
// snapshots clients push, asks the warden to start and stop sandboxes,
// enforces time limits, and stops what it no longer tracks after a restart.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"allmyram/internal/job"
	"allmyram/internal/warden"
)

var (
	runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)
	// shaPattern matches a commit SHA in a SHA-1 or a SHA-256 repo. A repo key
	// is the repo's root commit SHA, so it has the same form.
	shaPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Backend starts, inspects and stops sandboxes. warden.Client is the real one.
type Backend interface {
	Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error)
	Stop(ctx context.Context, runID string) error
	Status(ctx context.Context, runID string) (warden.StatusResponse, error)
}

var _ Backend = warden.Client{}

// Config is the runner's configuration, read by LoadConfig from a JSON file
// (by default /etc/allmyram/runner.json). JSON names are in parentheses.
type Config struct {
	// Name (name) is the runner's name: the principal on its SSH host certificate.
	Name string
	// Backend (backend) is where the sandboxes run: BackendWarden (the
	// default) or BackendLima.
	Backend string
	// StateDir (state_dir) holds the run records, in <StateDir>/runs, and the
	// tailcat identity, in <StateDir>/tailcat-key.json. With BackendLima it
	// also holds the VM's Lima home (LimaHome) and the share (ShareDir), and
	// must be absolute.
	StateDir string
	// RepoDir (repo_dir) holds one bare repo per client repo, <RepoDir>/<repo key>.git.
	RepoDir string
	// StagingRoot (staging_root) is where the runner prepares each run's
	// workspace, <StagingRoot>/<runID>, for the warden to move into place. It
	// must be the warden's staging_root. With BackendLima it is derived,
	// <ShareDir>/staging, and may not be set.
	StagingRoot string
	// WorkspaceRoot (workspace_root) is the warden's workspace_root, where a
	// run's workspace lives while its sandbox exists. With BackendLima it is
	// empty and may not be set: the warden copies a running workspace onto
	// the VM's own disk, where the runner never reaches it.
	WorkspaceRoot string
	// WardenSocket (warden_socket) is the warden's unix socket. With
	// BackendLima it is derived, <LimaHome>/warden.sock (the VM's warden
	// socket, forwarded), and may not be set.
	WardenSocket string
	// DefaultTimeLimit (default_time_limit, a Go duration such as "2h") bounds
	// jobs that set no time limit of their own. Default 2h.
	DefaultTimeLimit time.Duration
	// ProxyListen (proxy_listen) is the egress proxy's address. Default
	// 10.78.0.1:3128. With BackendLima the proxy runs in the VM, so it may
	// not be set and is empty.
	ProxyListen string
	// PodMapDir is derived: <ShareDir>/pods with BackendLima, where the
	// runner keeps a file per pod IP holding its run's ID for the VM's proxy
	// to read; empty otherwise, where the runner's own proxy asks RunIDFor.
	PodMapDir string

	// The VM's settings, for BackendLima only.
	//
	// Limactl (limactl) is the absolute path of limactl. Required.
	Limactl string
	// VMCPUs (vm_cpus) is the VM's CPU count. Default 4.
	VMCPUs int
	// VMMemory (vm_memory) is the VM's memory, a Lima size. Default "8GiB".
	VMMemory string
	// VMIdleStop (vm_idle_stop, a Go duration) is how long the VM stays up
	// once no run has a sandbox. Default 5m.
	VMIdleStop time.Duration

	// EgressCheckTailnetPeer (egress_check_tailnet_peer) is the tailnet address
	// of another machine, such as the laptop. The egress self-check proves a
	// job can reach neither it nor anything else but through the proxy. It
	// should be a machine that is up: a down host drops packets whether or not
	// egress is blocked, which weakens the check. Required.
	EgressCheckTailnetPeer string
	// Allowed (allowed) lists the tailcat node keys ("nodekey:...") of the
	// clients that may connect. It must not be empty.
	Allowed []string
	// CAPublicKey (ca_public_key) is the CA's public key file (ca.pub);
	// clients must hold a certificate it signed.
	CAPublicKey string
	// HostKey (host_key) is the runner's SSH host private key file, and
	// HostCert (host_cert) its certificate from `allmyram ca sign-host`.
	HostKey  string
	HostCert string
	// MaxPushBytes (max_push_bytes) caps one push, as each repo's
	// receive.maxInputSize. Default 2 GiB.
	MaxPushBytes int64
	// MaxWorkspaceBytes (max_workspace_bytes) caps the total size of a
	// snapshot's files. Default 8 GiB.
	MaxWorkspaceBytes int64
	// MaxWorkspaceEntries (max_workspace_entries) caps a snapshot's files,
	// directories and symlinks. Default 500000.
	MaxWorkspaceEntries int
}

// The backends Config.Backend names.
const (
	// BackendWarden is the warden on the runner's own Linux host.
	BackendWarden = "warden"
	// BackendLima is the warden in a Lima VM the runner owns, on a Mac.
	BackendLima = "lima"
)

const (
	defaultVMCPUs     = 4
	defaultVMMemory   = "8GiB"
	defaultVMIdleStop = 5 * time.Minute
)

const (
	defaultTimeLimit           = 2 * time.Hour
	defaultProxyListen         = "10.78.0.1:3128"
	defaultMaxPushBytes        = 2 << 30
	defaultMaxWorkspaceBytes   = 8 << 30
	defaultMaxWorkspaceEntries = 500000
)

// configFile is Config's JSON form.
type configFile struct {
	Name                   string   `json:"name,omitempty"`
	StateDir               string   `json:"state_dir,omitempty"`
	RepoDir                string   `json:"repo_dir,omitempty"`
	StagingRoot            string   `json:"staging_root,omitempty"`
	WorkspaceRoot          string   `json:"workspace_root,omitempty"`
	WardenSocket           string   `json:"warden_socket,omitempty"`
	DefaultTimeLimit       string   `json:"default_time_limit,omitempty"`
	ProxyListen            string   `json:"proxy_listen,omitempty"`
	EgressCheckTailnetPeer string   `json:"egress_check_tailnet_peer,omitempty"`
	Allowed                []string `json:"allowed,omitempty"`
	CAPublicKey            string   `json:"ca_public_key,omitempty"`
	HostKey                string   `json:"host_key,omitempty"`
	HostCert               string   `json:"host_cert,omitempty"`
	MaxPushBytes           int64    `json:"max_push_bytes,omitempty"`
	MaxWorkspaceBytes      int64    `json:"max_workspace_bytes,omitempty"`
	MaxWorkspaceEntries    int      `json:"max_workspace_entries,omitempty"`
	Backend                string   `json:"backend,omitempty"`
	Limactl                string   `json:"limactl,omitempty"`
	// VMBinDir is read only to refuse it: the binary carries the VM's contents.
	VMBinDir   string `json:"vm_bin_dir,omitempty"`
	VMCPUs     int    `json:"vm_cpus,omitempty"`
	VMMemory   string `json:"vm_memory,omitempty"`
	VMIdleStop string `json:"vm_idle_stop,omitempty"`
}

// LoadConfig reads the runner's JSON config, fills in defaults and refuses
// unknown fields and missing required ones.
func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var f configFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	cfg := Config{
		Name: f.Name, Backend: f.Backend, StateDir: f.StateDir, RepoDir: f.RepoDir, StagingRoot: f.StagingRoot, WorkspaceRoot: f.WorkspaceRoot,
		WardenSocket: f.WardenSocket, ProxyListen: f.ProxyListen, Allowed: f.Allowed,
		CAPublicKey: f.CAPublicKey, HostKey: f.HostKey, HostCert: f.HostCert,
		EgressCheckTailnetPeer: f.EgressCheckTailnetPeer,
		DefaultTimeLimit:       defaultTimeLimit,
		MaxPushBytes:           f.MaxPushBytes, MaxWorkspaceBytes: f.MaxWorkspaceBytes, MaxWorkspaceEntries: f.MaxWorkspaceEntries,
	}
	if f.MaxPushBytes < 0 || f.MaxWorkspaceBytes < 0 || f.MaxWorkspaceEntries < 0 {
		return Config{}, fmt.Errorf("%s: max_push_bytes, max_workspace_bytes and max_workspace_entries must be positive", path)
	}
	if f.VMBinDir != "" {
		return Config{}, fmt.Errorf("%s: vm_bin_dir: the runner binary carries the VM's contents, so there is no directory to name; remove it", path)
	}
	cfg.applyLimitDefaults()
	if f.DefaultTimeLimit != "" {
		d, err := time.ParseDuration(f.DefaultTimeLimit)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("%s: default_time_limit %q must be a positive duration such as \"2h\"", path, f.DefaultTimeLimit)
		}
		cfg.DefaultTimeLimit = d
	}
	if cfg.Backend == "" {
		cfg.Backend = BackendWarden
	}
	switch cfg.Backend {
	case BackendWarden:
		if err := refuseLimaFields(f); err != nil {
			return Config{}, fmt.Errorf("%s: %w", path, err)
		}
		if cfg.ProxyListen == "" {
			cfg.ProxyListen = defaultProxyListen
		}
		if _, err := netip.ParseAddrPort(cfg.ProxyListen); err != nil {
			return Config{}, fmt.Errorf("%s: proxy_listen: %w", path, err)
		}
	case BackendLima:
		if err := cfg.applyLima(f); err != nil {
			return Config{}, fmt.Errorf("%s: %w", path, err)
		}
	default:
		return Config{}, fmt.Errorf("%s: backend %q is neither %q nor %q", path, cfg.Backend, BackendWarden, BackendLima)
	}
	if cfg.EgressCheckTailnetPeer == "" {
		return Config{}, fmt.Errorf("%s: egress_check_tailnet_peer is required: the egress self-check needs a tailnet address a job must not reach", path)
	}
	if _, err := netip.ParseAddr(cfg.EgressCheckTailnetPeer); err != nil {
		return Config{}, fmt.Errorf("%s: egress_check_tailnet_peer: %w", path, err)
	}
	for _, req := range []struct{ name, value string }{
		{"name", cfg.Name}, {"state_dir", cfg.StateDir}, {"repo_dir", cfg.RepoDir},
		{"staging_root", cfg.StagingRoot}, {"workspace_root", cfg.WorkspaceRoot}, {"warden_socket", cfg.WardenSocket},
		{"ca_public_key", cfg.CAPublicKey}, {"host_key", cfg.HostKey}, {"host_cert", cfg.HostCert},
	} {
		if req.name == "workspace_root" && cfg.Backend == BackendLima {
			continue
		}
		if req.value == "" {
			return Config{}, fmt.Errorf("%s: %s is required", path, req.name)
		}
	}
	if len(cfg.Allowed) == 0 || slices.Contains(cfg.Allowed, "") {
		return Config{}, fmt.Errorf("%s: allowed must list at least one client node key, and no empty ones", path)
	}
	return cfg, nil
}

// WriteConfig writes c to path (mode 0600, replacing it atomically) as the
// JSON LoadConfig reads. Fields at their zero value are left out, so
// LoadConfig fills in their defaults. With BackendLima the fields LoadConfig
// derives from state_dir, and proxy_listen, are left out too: LoadConfig
// refuses them there, and a config it returned must load again.
func WriteConfig(path string, c Config) error {
	f := configFile{
		Name: c.Name, Backend: c.Backend, StateDir: c.StateDir, RepoDir: c.RepoDir,
		StagingRoot: c.StagingRoot, WorkspaceRoot: c.WorkspaceRoot, WardenSocket: c.WardenSocket,
		ProxyListen: c.ProxyListen, EgressCheckTailnetPeer: c.EgressCheckTailnetPeer, Allowed: c.Allowed,
		CAPublicKey: c.CAPublicKey, HostKey: c.HostKey, HostCert: c.HostCert,
		MaxPushBytes: c.MaxPushBytes, MaxWorkspaceBytes: c.MaxWorkspaceBytes, MaxWorkspaceEntries: c.MaxWorkspaceEntries,
		Limactl: c.Limactl, VMCPUs: c.VMCPUs, VMMemory: c.VMMemory,
	}
	if c.DefaultTimeLimit != 0 {
		f.DefaultTimeLimit = c.DefaultTimeLimit.String()
	}
	if c.VMIdleStop != 0 {
		f.VMIdleStop = c.VMIdleStop.String()
	}
	if c.Backend == BackendLima {
		f.StagingRoot, f.WorkspaceRoot, f.WardenSocket, f.ProxyListen = "", "", "", ""
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".runner-json-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// refuseLimaFields refuses the VM's settings in a warden backend's config,
// where nothing would read them.
func refuseLimaFields(f configFile) error {
	for _, set := range []struct {
		name string
		set  bool
	}{
		{"limactl", f.Limactl != ""}, {"vm_cpus", f.VMCPUs != 0},
		{"vm_memory", f.VMMemory != ""}, {"vm_idle_stop", f.VMIdleStop != ""},
	} {
		if set.set {
			return fmt.Errorf("%s is only for the backend %q", set.name, BackendLima)
		}
	}
	return nil
}

// applyLima checks a lima backend's settings, fills in their defaults and
// derives the paths that must agree with the VM's.
func (c *Config) applyLima(f configFile) error {
	for _, derived := range []struct{ name, value string }{
		{"staging_root", f.StagingRoot}, {"workspace_root", f.WorkspaceRoot}, {"warden_socket", f.WardenSocket},
	} {
		if derived.value != "" {
			return fmt.Errorf("%s is derived from state_dir with the backend %q; remove it", derived.name, BackendLima)
		}
	}
	if f.ProxyListen != "" {
		return fmt.Errorf("proxy_listen: with the backend %q the egress proxy runs in the VM; remove it", BackendLima)
	}
	// limavm refuses relative paths too; saying so here names the field.
	for _, abs := range []struct{ name, value string }{
		{"state_dir", c.StateDir}, {"limactl", f.Limactl},
	} {
		if abs.value == "" {
			return fmt.Errorf("%s is required with the backend %q", abs.name, BackendLima)
		}
		if !filepath.IsAbs(abs.value) {
			return fmt.Errorf("%s %q must be an absolute path with the backend %q", abs.name, abs.value, BackendLima)
		}
	}
	c.Limactl, c.VMMemory = f.Limactl, f.VMMemory
	if f.VMCPUs < 0 {
		return fmt.Errorf("vm_cpus %d must be positive", f.VMCPUs)
	}
	c.VMCPUs = f.VMCPUs
	if c.VMCPUs == 0 {
		c.VMCPUs = defaultVMCPUs
	}
	if c.VMMemory == "" {
		c.VMMemory = defaultVMMemory
	}
	c.VMIdleStop = defaultVMIdleStop
	if f.VMIdleStop != "" {
		d, err := time.ParseDuration(f.VMIdleStop)
		if err != nil || d <= 0 {
			return fmt.Errorf("vm_idle_stop %q must be a positive duration such as \"5m\"", f.VMIdleStop)
		}
		c.VMIdleStop = d
	}
	c.StagingRoot = filepath.Join(c.ShareDir(), "staging")
	c.PodMapDir = filepath.Join(c.ShareDir(), "pods")
	c.WardenSocket = filepath.Join(c.LimaHome(), "warden.sock")
	return nil
}

// LimaHome is the VM's LIMA_HOME, <StateDir>/lima.
func (c Config) LimaHome() string { return filepath.Join(c.StateDir, "lima") }

// ShareDir is the Mac side of the directory shared with the VM,
// <StateDir>/vm-share.
func (c Config) ShareDir() string { return filepath.Join(c.StateDir, "vm-share") }

// VMBinDir is where the runner assembles the binaries and warden config it
// hands the VM through the share, <StateDir>/vm-bin. It assembles it at each
// start from what its binary carries (package vmpayload).
func (c Config) VMBinDir() string { return filepath.Join(c.StateDir, "vm-bin") }

// applyLimitDefaults fills in the size limits left at zero.
func (c *Config) applyLimitDefaults() {
	if c.MaxPushBytes == 0 {
		c.MaxPushBytes = defaultMaxPushBytes
	}
	if c.MaxWorkspaceBytes == 0 {
		c.MaxWorkspaceBytes = defaultMaxWorkspaceBytes
	}
	if c.MaxWorkspaceEntries == 0 {
		c.MaxWorkspaceEntries = defaultMaxWorkspaceEntries
	}
}

// TailcatKeyFile is where the runner's tailcat identity lives.
func (c Config) TailcatKeyFile() string { return filepath.Join(c.StateDir, "tailcat-key.json") }

// SubmitRequest asks for one run of Job against a snapshot already pushed to
// the runner. Submits that share a non-empty IdempotencyKey are one run.
type SubmitRequest struct {
	Job            job.Job `json:"job"`
	Repo           string  `json:"repo"`     // the repo key: the repo's root commit SHA
	Snapshot       string  `json:"snapshot"` // the snapshot commit's SHA
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
}

// runGit runs git and returns its stdout; the error carries its stderr.
func runGit(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
