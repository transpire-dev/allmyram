// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package runner is the network-facing, unprivileged half of an allmyram
// runner. It keeps each run's record on disk, stages workspaces from the
// snapshots clients push, asks the warden to start and stop sandboxes,
// enforces time limits, and stops what it no longer tracks after a restart.
package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/warden"
	"allmyram.org/job"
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
	Stop(ctx context.Context, runID string) (warden.StopResponse, error)
	Status(ctx context.Context, runID string) (warden.StatusResponse, error)
	// Start starts one more container in a run's pod. A refusal the warden
	// explains to the client is a *warden.Error with Detail set.
	Start(ctx context.Context, r warden.StartRequest) error
	// Healthcheck runs a service's healthcheck once. A refusal, or a check
	// that could not run, is a *warden.Error beside the response.
	Healthcheck(ctx context.Context, r warden.HealthcheckRequest) (warden.HealthcheckResponse, error)
	// Probe measures what the run's job holds in /tmp and has written to its
	// root filesystem. A refusal, or a probe that could not measure, is a
	// *warden.Error: usage is a report, so callers treat it as a missing
	// sample.
	Probe(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error)
	// Artifacts archives a stopped run's artifacts directory, encrypted to
	// r.Recipient, into the staging root, or with r.Discard drops it
	// unread. A refusal is a *warden.Error beside the response.
	Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error)
	// Dial connects to a TCP port of a run's pod, which is at pod. ctx must
	// last as long as the stream. The error is ECONNREFUSED if nothing listens
	// on the port. If the pod is gone it is EHOSTUNREACH on Linux; on a Mac it
	// is a *warden.Error with SandboxGoneDetail if the VM is down, and
	// ECONNREFUSED otherwise.
	Dial(ctx context.Context, runID string, pod netip.AddrPort) (PodConn, error)
}

// PodConn is a stream to a run's pod.
type PodConn = interface {
	io.ReadWriteCloser
	// CloseWrite ends the stream to the pod; the pod's reply still flows.
	CloseWrite() error
}

var _ Backend = LinuxBackend{}
var _ LogRemover = LinuxBackend{}

// podDialTimeout bounds connecting to a pod.
const podDialTimeout = 5 * time.Second

// LinuxBackend is this machine's warden, and its pods, which any user of the
// machine can connect to.
type LinuxBackend struct{ warden.Client }

// Dial connects to a TCP port of a run's pod.
func (LinuxBackend) Dial(ctx context.Context, _ string, pod netip.AddrPort) (PodConn, error) {
	d := net.Dialer{Timeout: podDialTimeout}
	conn, err := d.DialContext(ctx, "tcp", pod.String())
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

// Config is the runner's configuration, read by LoadConfig from a JSON file
// (by default /etc/allmyram/runner.json). JSON names are in parentheses.
type Config struct {
	// Name (name) is the runner's name: the principal on its SSH host certificate.
	Name string
	// Backend (backend) is where the sandboxes run: BackendWarden (the
	// default), BackendLima, or BackendMacOS.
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
	// <ShareDir>/staging, and may not be set. BackendMacOS uses
	// <StateDir>/macos-staging and has no warden socket or workspace root.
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

	// Limactl (limactl) is the absolute path of limactl for BackendLima.
	Limactl string
	// Tart (tart) is the absolute executable path. Required for BackendMacOS,
	// optional for BackendLima to enable native jobs alongside Linux jobs.
	Tart string
	// VMCPUs (vm_cpus) is the VM's CPU count. Default 4.
	VMCPUs int
	// VMMemory (vm_memory) is the VM's memory, a Lima size. Default "8GiB".
	VMMemory string
	// VMIdleStop (vm_idle_stop, a Go duration) is how long the VM stays up
	// once no run has a sandbox. Default 5m.
	VMIdleStop time.Duration

	// TrustFile (trust_file) is the trust.json holding the owner key and the
	// allowed client node keys. Required.
	// On Linux it is root-owned, out of the runner's reach; a Mac runner runs
	// as the Mac's owner, who owns it.
	TrustFile string
	// Owner is the owner's public key, from the trust file.
	Owner ssh.PublicKey
	// Allowed lists the tailcat node keys ("nodekey:...") of the clients that
	// may connect. From the trust file.
	Allowed []string
	// HostKey (host_key) is the runner's SSH host private key file. Its
	// certificate is <StateDir>/host-cert.pub.
	HostKey string
	// MaxPushBytes (max_push_bytes) caps one push, as each repo's
	// receive.maxInputSize. Default 2 GiB.
	MaxPushBytes int64
	// MaxWorkspaceBytes (max_workspace_bytes) caps the total size of a
	// snapshot's files. Default 8 GiB.
	MaxWorkspaceBytes int64
	// MaxWorkspaceEntries (max_workspace_entries) caps a snapshot's files,
	// directories and symlinks. Default 500000.
	MaxWorkspaceEntries int
	// NTPServer (ntp_server) is the NTP server the runner asks about its own
	// clock when the kernel does not keep it in sync, or a client's
	// certificate is refused in a way that looks like clock trouble: "" for
	// skew.DefaultNTPServer (pool.ntp.org, from the NTP Pool project), "off"
	// to never ask.
	NTPServer string
	// PadsRoot (pads_root) holds the scratch pads. It must be on the same
	// filesystem as StagingRoot: a run's pads are moved, not copied, from
	// staging into it. Empty: the runner refuses jobs that ask for pads.
	PadsRoot string
	// ArtifactsRoot (artifacts_root) holds the runs' encrypted archives,
	// <ArtifactsRoot>/<runID>.age. Empty: <StateDir>/artifacts, which Mac
	// backends always use. Install puts it on the staging root's
	// filesystem, so storing an archive is a rename and it counts against
	// the free-space floor.
	ArtifactsRoot string
	// PadsFreeFloorBytes (pads_free_floor_bytes) is the free space pads
	// must leave on their filesystem. Zero: the smaller of 10% of the
	// filesystem and 40 GiB.
	PadsFreeFloorBytes int64
	// DataFreeFloorBytes (data_free_floor_bytes) is the free space the
	// filesystem holding StagingRoot must keep: below it Submit refuses and a
	// running job is stopped. Zero: the smaller of 10% of the filesystem and
	// 40 GiB.
	DataFreeFloorBytes int64
	// OwnerReserve (owner_reserve, bytes) is memory left for the owner and
	// never counted as hoardable. Default 4 GiB; 0 reserves nothing.
	OwnerReserve int64
	// ZFSCacheShare (zfs_cache_share) is the share, from 0 to 1, of the ZFS
	// cache above its floor counted as hoardable. Default 0.5.
	ZFSCacheShare float64
	// JobsCgroup (jobs_cgroup) is the cgroup directory holding every job,
	// read for the memory and CPU the jobs use. "" leaves those readings 0.
	JobsCgroup string
	// WardenCgroup (warden_cgroup) is the warden service's cgroup directory,
	// read for the warden's memory. "" leaves it 0.
	WardenCgroup string
	// HeartbeatInterval (heartbeat_interval, a Go duration such as "30s") is
	// how often the runner sends a heartbeat. Default 30s.
	HeartbeatInterval time.Duration
	// TelemetrySpillCap (telemetry_spill_cap, bytes) caps the telemetry
	// spilled to disk while the sink is unreachable. Default 64 MiB, least
	// 2 MiB.
	TelemetrySpillCap int64
}

// The backends Config.Backend names.
const (
	// BackendWarden is the warden on the runner's own Linux host.
	BackendWarden = "warden"
	// BackendLima is the warden in a Lima VM the runner owns, on a Mac.
	BackendLima = "lima"
	// BackendMacOS runs only native jobs in disposable Tart guests.
	BackendMacOS = "macos"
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
	defaultOwnerReserve        = 4 << 30
	defaultZFSCacheShare       = 0.5
	// DefaultHeartbeatInterval is how often a runner heartbeats unless its
	// config says otherwise; hoard.QuietAfter depends on it.
	DefaultHeartbeatInterval = 30 * time.Second
	defaultTelemetrySpillCap = 64 << 20
	// minTelemetrySpillCap is the least spill cap the shipper accepts: twice
	// its 1 MiB RAM buffer.
	minTelemetrySpillCap = 2 << 20
)

// configFile is Config's JSON form.
type configFile struct {
	Name                string `json:"name,omitempty"`
	StateDir            string `json:"state_dir,omitempty"`
	RepoDir             string `json:"repo_dir,omitempty"`
	StagingRoot         string `json:"staging_root,omitempty"`
	WorkspaceRoot       string `json:"workspace_root,omitempty"`
	WardenSocket        string `json:"warden_socket,omitempty"`
	DefaultTimeLimit    string `json:"default_time_limit,omitempty"`
	ProxyListen         string `json:"proxy_listen,omitempty"`
	TrustFile           string `json:"trust_file,omitempty"`
	HostKey             string `json:"host_key,omitempty"`
	MaxPushBytes        int64  `json:"max_push_bytes,omitempty"`
	MaxWorkspaceBytes   int64  `json:"max_workspace_bytes,omitempty"`
	MaxWorkspaceEntries int    `json:"max_workspace_entries,omitempty"`
	NTPServer           string `json:"ntp_server,omitempty"`
	PadsRoot            string `json:"pads_root,omitempty"`
	ArtifactsRoot       string `json:"artifacts_root,omitempty"`
	PadsFreeFloorBytes  int64  `json:"pads_free_floor_bytes,omitempty"`
	DataFreeFloorBytes  int64  `json:"data_free_floor_bytes,omitempty"`
	Backend             string `json:"backend,omitempty"`
	Limactl             string `json:"limactl,omitempty"`
	Tart                string `json:"tart,omitempty"`
	// VMBinDir is read only to refuse it: the binary carries the VM's contents.
	VMBinDir   string `json:"vm_bin_dir,omitempty"`
	VMCPUs     int    `json:"vm_cpus,omitempty"`
	VMMemory   string `json:"vm_memory,omitempty"`
	VMIdleStop string `json:"vm_idle_stop,omitempty"`
	// OwnerReserve and ZFSCacheShare are pointers because 0 is a setting.
	OwnerReserve      *int64   `json:"owner_reserve,omitempty"`
	ZFSCacheShare     *float64 `json:"zfs_cache_share,omitempty"`
	JobsCgroup        string   `json:"jobs_cgroup,omitempty"`
	WardenCgroup      string   `json:"warden_cgroup,omitempty"`
	HeartbeatInterval string   `json:"heartbeat_interval,omitempty"`
	TelemetrySpillCap int64    `json:"telemetry_spill_cap,omitempty"`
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
		WardenSocket: f.WardenSocket, ProxyListen: f.ProxyListen,
		TrustFile: f.TrustFile, HostKey: f.HostKey, NTPServer: f.NTPServer,
		DefaultTimeLimit: defaultTimeLimit,
		MaxPushBytes:     f.MaxPushBytes, MaxWorkspaceBytes: f.MaxWorkspaceBytes, MaxWorkspaceEntries: f.MaxWorkspaceEntries,
		PadsRoot: f.PadsRoot, PadsFreeFloorBytes: f.PadsFreeFloorBytes, DataFreeFloorBytes: f.DataFreeFloorBytes,
		ArtifactsRoot: f.ArtifactsRoot,
	}
	if f.MaxPushBytes < 0 || f.MaxWorkspaceBytes < 0 || f.MaxWorkspaceEntries < 0 {
		return Config{}, fmt.Errorf("%s: max_push_bytes, max_workspace_bytes and max_workspace_entries must be positive", path)
	}
	if f.PadsFreeFloorBytes < 0 {
		return Config{}, fmt.Errorf("%s: pads_free_floor_bytes must not be negative", path)
	}
	if f.DataFreeFloorBytes < 0 {
		return Config{}, fmt.Errorf("%s: data_free_floor_bytes must not be negative", path)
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
	if err := f.applyTelemetry(&cfg); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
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
	case BackendLima, BackendMacOS:
		if err := cfg.applyMac(f); err != nil {
			return Config{}, fmt.Errorf("%s: %w", path, err)
		}
	default:
		return Config{}, fmt.Errorf("%s: backend %q must be %q, %q or %q", path, cfg.Backend, BackendWarden, BackendLima, BackendMacOS)
	}
	if cfg.ArtifactsRoot == "" && cfg.StateDir != "" {
		cfg.ArtifactsRoot = defaultArtifactsRoot(cfg.StateDir)
	}
	for _, req := range []struct{ name, value string }{
		{"name", cfg.Name}, {"state_dir", cfg.StateDir}, {"repo_dir", cfg.RepoDir},
		{"staging_root", cfg.StagingRoot}, {"workspace_root", cfg.WorkspaceRoot}, {"warden_socket", cfg.WardenSocket},
		{"trust_file", cfg.TrustFile}, {"host_key", cfg.HostKey},
	} {
		if (req.name == "workspace_root" && cfg.Backend != BackendWarden) || (req.name == "warden_socket" && cfg.Backend == BackendMacOS) {
			continue
		}
		if req.value == "" {
			return Config{}, fmt.Errorf("%s: %s is required", path, req.name)
		}
	}
	tb, err := os.ReadFile(cfg.TrustFile)
	if err != nil {
		return Config{}, err
	}
	var tf TrustFile
	dec = json.NewDecoder(bytes.NewReader(tb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tf); err != nil {
		return Config{}, fmt.Errorf("%s: %w", cfg.TrustFile, err)
	}
	if err := tf.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", cfg.TrustFile, err)
	}
	cfg.Owner, _ = tf.owner()
	cfg.Allowed = tf.Allowed
	return cfg, nil
}

// WriteConfig writes c to path (mode 0600, replacing it atomically) as the
// JSON LoadConfig reads. Fields at their zero value are left out, so
// LoadConfig fills in their defaults. With BackendLima the fields LoadConfig
// derives from state_dir, and proxy_listen, are left out too: LoadConfig
// refuses them there, and a config it returned must load again. Owner and
// Allowed come from the trust file and are not written. A zero OwnerReserve
// or ZFSCacheShare is left out too, so here it means the default, not none.
func WriteConfig(path string, c Config) error {
	f := configFile{
		Name: c.Name, Backend: c.Backend, StateDir: c.StateDir, RepoDir: c.RepoDir,
		StagingRoot: c.StagingRoot, WorkspaceRoot: c.WorkspaceRoot, WardenSocket: c.WardenSocket,
		ProxyListen: c.ProxyListen, TrustFile: c.TrustFile, HostKey: c.HostKey, NTPServer: c.NTPServer,
		PadsRoot: c.PadsRoot, PadsFreeFloorBytes: c.PadsFreeFloorBytes, DataFreeFloorBytes: c.DataFreeFloorBytes,
		ArtifactsRoot: c.ArtifactsRoot,
		MaxPushBytes:  c.MaxPushBytes, MaxWorkspaceBytes: c.MaxWorkspaceBytes, MaxWorkspaceEntries: c.MaxWorkspaceEntries,
		Limactl: c.Limactl, Tart: c.Tart, VMCPUs: c.VMCPUs, VMMemory: c.VMMemory,
	}
	if c.DefaultTimeLimit != 0 {
		f.DefaultTimeLimit = c.DefaultTimeLimit.String()
	}
	if c.VMIdleStop != 0 {
		f.VMIdleStop = c.VMIdleStop.String()
	}
	f.JobsCgroup, f.WardenCgroup, f.TelemetrySpillCap = c.JobsCgroup, c.WardenCgroup, c.TelemetrySpillCap
	if c.OwnerReserve != 0 {
		f.OwnerReserve = &c.OwnerReserve
	}
	if c.ZFSCacheShare != 0 {
		f.ZFSCacheShare = &c.ZFSCacheShare
	}
	if c.HeartbeatInterval != 0 {
		f.HeartbeatInterval = c.HeartbeatInterval.String()
	}
	if c.Backend == BackendLima || c.Backend == BackendMacOS {
		f.StagingRoot, f.WorkspaceRoot, f.WardenSocket, f.ProxyListen, f.ArtifactsRoot = "", "", "", "", ""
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

// refuseLimaFields rejects Lima settings on runners without Lima.
func refuseLimaFields(f configFile) error {
	if f.Tart != "" && f.Backend != BackendMacOS {
		return errors.New("tart is only for Mac runners")
	}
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

// applyMac checks the common Mac settings, then derives paths for each backend.
func (c *Config) applyMac(f configFile) error {
	for _, derived := range []struct{ name, value string }{
		{"staging_root", f.StagingRoot}, {"workspace_root", f.WorkspaceRoot}, {"warden_socket", f.WardenSocket},
		{"artifacts_root", f.ArtifactsRoot},
	} {
		if derived.value != "" {
			return fmt.Errorf("%s cannot be set with the backend %q; remove it", derived.name, c.Backend)
		}
	}
	if f.ProxyListen != "" {
		return fmt.Errorf("proxy_listen: unsupported with the backend %q; remove it", c.Backend)
	}
	// The jobs' and the warden's cgroups are in the VM, where the runner on
	// the Mac can't read them.
	for _, vm := range []struct{ name, value string }{
		{"jobs_cgroup", f.JobsCgroup}, {"warden_cgroup", f.WardenCgroup},
	} {
		if vm.value != "" {
			return fmt.Errorf("%s: unsupported with the backend %q; remove it", vm.name, c.Backend)
		}
	}
	// Mac runners refuse pads until a follow-up (the scratch pads design,
	// "macOS"): with no pads_root the runner refuses jobs that ask for them.
	if f.PadsRoot != "" || f.PadsFreeFloorBytes != 0 {
		return fmt.Errorf("pads_root, pads_free_floor_bytes: a runner with the backend %q has no scratch pads yet; remove them", c.Backend)
	}
	if c.Backend == BackendMacOS {
		if err := refuseLimaFields(f); err != nil {
			return err
		}
		if !filepath.IsAbs(c.StateDir) {
			return errors.New("state_dir must be an absolute path")
		}
		if !filepath.IsAbs(f.Tart) {
			return errors.New("tart must be an absolute path")
		}
		c.Tart = f.Tart
		c.StagingRoot = filepath.Join(c.StateDir, "macos-staging")
		return nil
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
	if f.Tart != "" && !filepath.IsAbs(f.Tart) {
		return errors.New("tart must be an absolute path")
	}
	c.Tart = f.Tart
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

// defaultArtifactsRoot is the artifacts store a config that names none
// uses, and a Mac runner's always.
func defaultArtifactsRoot(stateDir string) string { return filepath.Join(stateDir, "artifacts") }

// LimaHome is the VM's LIMA_HOME, <StateDir>/lima.
func (c Config) LimaHome() string { return filepath.Join(c.StateDir, "lima") }

// ShareDir is the Mac side of the directory shared with the VM,
// <StateDir>/vm-share.
func (c Config) ShareDir() string { return filepath.Join(c.StateDir, "vm-share") }

// VMBinDir is where the runner assembles the binaries and warden config it
// hands the VM through the share, <StateDir>/vm-bin. It assembles it at each
// start from what its binary carries (package vmpayload).
func (c Config) VMBinDir() string { return filepath.Join(c.StateDir, "vm-bin") }

// applyTelemetry checks the telemetry settings and fills them, or their
// defaults, into cfg.
func (f configFile) applyTelemetry(cfg *Config) error {
	cfg.JobsCgroup, cfg.WardenCgroup = f.JobsCgroup, f.WardenCgroup
	cfg.OwnerReserve = defaultOwnerReserve
	if f.OwnerReserve != nil {
		if *f.OwnerReserve < 0 {
			return errors.New("owner_reserve must not be negative")
		}
		cfg.OwnerReserve = *f.OwnerReserve
	}
	cfg.ZFSCacheShare = defaultZFSCacheShare
	if f.ZFSCacheShare != nil {
		if *f.ZFSCacheShare < 0 || *f.ZFSCacheShare > 1 {
			return errors.New("zfs_cache_share must be from 0 to 1")
		}
		cfg.ZFSCacheShare = *f.ZFSCacheShare
	}
	cfg.HeartbeatInterval = DefaultHeartbeatInterval
	if f.HeartbeatInterval != "" {
		d, err := time.ParseDuration(f.HeartbeatInterval)
		if err != nil || d <= 0 {
			return fmt.Errorf("heartbeat_interval %q must be a positive duration such as \"30s\"", f.HeartbeatInterval)
		}
		cfg.HeartbeatInterval = d
	}
	if f.TelemetrySpillCap < 0 {
		return errors.New("telemetry_spill_cap must not be negative")
	}
	cfg.TelemetrySpillCap = f.TelemetrySpillCap
	if cfg.TelemetrySpillCap == 0 {
		cfg.TelemetrySpillCap = defaultTelemetrySpillCap
	}
	if cfg.TelemetrySpillCap < minTelemetrySpillCap {
		return fmt.Errorf("telemetry_spill_cap must be at least %d (2 MiB): each of the two spill files holds half of it, and must fit the 1 MiB RAM buffer", minTelemetrySpillCap)
	}
	return nil
}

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

// TelemetryDir holds the telemetry kept for the sink: the spill files and
// the job output read positions.
func (c Config) TelemetryDir() string { return filepath.Join(c.StateDir, "telemetry") }

// SubmitRequest asks for one run of Job against a snapshot already pushed to
// the runner. Submits from one client key that share a non-empty
// IdempotencyKey are one run.
type SubmitRequest struct {
	Job            job.Job `json:"job"`
	Repo           string  `json:"repo"`     // the repo key: the repo's root commit SHA
	Snapshot       string  `json:"snapshot"` // the snapshot commit's SHA
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
	Branch         string  `json:"branch,omitempty"` // the client's current branch; "" for a detached HEAD
	// Serve, if set, says which of the job's ports may be forwarded to the
	// client. It is not part of Job, whose decoder drops fields it does not
	// know: a runner too old for it must refuse the submit.
	Serve              *Serve    `json:"serve,omitempty"`
	ArtifactKeyExpires time.Time `json:"artifact_key_expires,omitzero"`
	ArtifactRecipient  string    `json:"artifact_recipient,omitempty"`
	// ClientKey comes from the authenticated session and identifies the submitter.
	ClientKey ssh.PublicKey `json:"-"`
}

const (
	maxServePorts = 8
	minServeIdle  = time.Minute
)

// Serve is what a run that serves declares at submit: the TCP ports that may
// be forwarded, and how long the run may go with nothing using a forward.
type Serve struct {
	Ports []int
	Idle  time.Duration
}

// Validate reports the first thing wrong with s, for the client.
func (s Serve) Validate() error {
	if len(s.Ports) == 0 {
		return errors.New("serve: name at least one port")
	}
	if len(s.Ports) > maxServePorts {
		return fmt.Errorf("serve: %d ports is too many; a run may serve at most %d", len(s.Ports), maxServePorts)
	}
	for i, p := range s.Ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("serve: port %d is not between 1 and 65535", p)
		}
		if slices.Contains(s.Ports[:i], p) {
			return fmt.Errorf("serve: port %d is given twice", p)
		}
	}
	if s.Idle < minServeIdle {
		return fmt.Errorf("serve: the idle length %v must be at least 1m", s.Idle)
	}
	return nil
}

// serveWire is Serve's JSON form, with Idle as a Go duration string, like
// the job's time_limit.
type serveWire struct {
	Ports []int  `json:"ports"`
	Idle  string `json:"idle"`
}

// MarshalJSON writes Idle as a duration string.
func (s Serve) MarshalJSON() ([]byte, error) {
	return json.Marshal(serveWire{Ports: s.Ports, Idle: s.Idle.String()})
}

// UnmarshalJSON reads Idle from a duration string.
func (s *Serve) UnmarshalJSON(b []byte) error {
	var w serveWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	d, err := time.ParseDuration(w.Idle)
	if err != nil {
		return fmt.Errorf("serve: idle: %w", err)
	}
	*s = Serve{Ports: w.Ports, Idle: d}
	return nil
}

// contentHash identifies what was asked for: the job against its snapshot
// and, for a run that serves, its Serve too.
func (r SubmitRequest) contentHash() (string, error) {
	h := r.Job.ContentHash(r.Snapshot)
	if r.Serve == nil {
		return h, nil
	}
	b, err := json.Marshal(struct {
		Job   string `json:"job"` // the job's own hash
		Serve *Serve `json:"serve"`
	}{h, r.Serve})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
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
