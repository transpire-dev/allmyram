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
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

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
	// StateDir (state_dir) holds the run records, in <StateDir>/runs, and the
	// tailcat identity, in <StateDir>/tailcat-key.json.
	StateDir string
	// RepoDir (repo_dir) holds one bare repo per client repo, <RepoDir>/<repo key>.git.
	RepoDir string
	// StagingRoot (staging_root) is where the runner prepares each run's
	// workspace, <StagingRoot>/<runID>, for the warden to move into place. It
	// must be the warden's staging_root.
	StagingRoot string
	// WorkspaceRoot (workspace_root) is the warden's workspace_root, where a
	// run's workspace lives while its sandbox exists.
	WorkspaceRoot string
	// WardenSocket (warden_socket) is the warden's unix socket.
	WardenSocket string
	// DefaultTimeLimit (default_time_limit, a Go duration such as "2h") bounds
	// jobs that set no time limit of their own. Default 2h.
	DefaultTimeLimit time.Duration
	// ProxyListen (proxy_listen) is the egress proxy's address. Default 10.78.0.1:3128.
	ProxyListen string
	// TrustFile (trust_file) is the root-owned trust.json holding the owner
	// key, the allowed client node keys and the egress check's tailnet peer.
	// Required.
	TrustFile string
	// Owner is the owner's public key, from the trust file.
	Owner ssh.PublicKey
	// EgressCheckTailnetPeer is the tailnet address of another machine, such
	// as the laptop. The egress self-check proves a job can reach neither it
	// nor anything else but through the proxy. It should be a machine that is
	// up: a down host drops packets whether or not egress is blocked, which
	// weakens the check. From the trust file.
	EgressCheckTailnetPeer string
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
	// PadsFreeFloorBytes (pads_free_floor_bytes) is the free space pads
	// must leave on their filesystem. Zero: the smaller of 10% of the
	// filesystem and 40 GiB.
	PadsFreeFloorBytes int64
}

const (
	defaultTimeLimit           = 2 * time.Hour
	defaultProxyListen         = "10.78.0.1:3128"
	defaultMaxPushBytes        = 2 << 30
	defaultMaxWorkspaceBytes   = 8 << 30
	defaultMaxWorkspaceEntries = 500000
)

// configFile is Config's JSON form.
type configFile struct {
	Name                string `json:"name"`
	StateDir            string `json:"state_dir"`
	RepoDir             string `json:"repo_dir"`
	StagingRoot         string `json:"staging_root"`
	WorkspaceRoot       string `json:"workspace_root"`
	WardenSocket        string `json:"warden_socket"`
	DefaultTimeLimit    string `json:"default_time_limit"`
	ProxyListen         string `json:"proxy_listen"`
	TrustFile           string `json:"trust_file"`
	HostKey             string `json:"host_key"`
	MaxPushBytes        int64  `json:"max_push_bytes"`
	MaxWorkspaceBytes   int64  `json:"max_workspace_bytes"`
	MaxWorkspaceEntries int    `json:"max_workspace_entries"`
	NTPServer           string `json:"ntp_server"`
	PadsRoot            string `json:"pads_root"`
	PadsFreeFloorBytes  int64  `json:"pads_free_floor_bytes"`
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
		if hasOldTrustFields(b) {
			return Config{}, fmt.Errorf("%s holds trust settings (allowed, egress_check_tailnet_peer, ca_public_key or host_cert) from before runners joined by invite: rejoin with install.sh --join", path)
		}
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	cfg := Config{
		Name: f.Name, StateDir: f.StateDir, RepoDir: f.RepoDir, StagingRoot: f.StagingRoot, WorkspaceRoot: f.WorkspaceRoot,
		WardenSocket: f.WardenSocket, ProxyListen: f.ProxyListen,
		TrustFile: f.TrustFile, HostKey: f.HostKey, NTPServer: f.NTPServer,
		DefaultTimeLimit: defaultTimeLimit,
		MaxPushBytes:     f.MaxPushBytes, MaxWorkspaceBytes: f.MaxWorkspaceBytes, MaxWorkspaceEntries: f.MaxWorkspaceEntries,
		PadsRoot: f.PadsRoot, PadsFreeFloorBytes: f.PadsFreeFloorBytes,
	}
	if f.MaxPushBytes < 0 || f.MaxWorkspaceBytes < 0 || f.MaxWorkspaceEntries < 0 {
		return Config{}, fmt.Errorf("%s: max_push_bytes, max_workspace_bytes and max_workspace_entries must be positive", path)
	}
	if f.PadsFreeFloorBytes < 0 {
		return Config{}, fmt.Errorf("%s: pads_free_floor_bytes must not be negative", path)
	}
	cfg.applyLimitDefaults()
	if f.DefaultTimeLimit != "" {
		d, err := time.ParseDuration(f.DefaultTimeLimit)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("%s: default_time_limit %q must be a positive duration such as \"2h\"", path, f.DefaultTimeLimit)
		}
		cfg.DefaultTimeLimit = d
	}
	if cfg.ProxyListen == "" {
		cfg.ProxyListen = defaultProxyListen
	}
	if _, err := netip.ParseAddrPort(cfg.ProxyListen); err != nil {
		return Config{}, fmt.Errorf("%s: proxy_listen: %w", path, err)
	}
	for _, req := range []struct{ name, value string }{
		{"name", cfg.Name}, {"state_dir", cfg.StateDir}, {"repo_dir", cfg.RepoDir},
		{"staging_root", cfg.StagingRoot}, {"workspace_root", cfg.WorkspaceRoot}, {"warden_socket", cfg.WardenSocket},
		{"trust_file", cfg.TrustFile}, {"host_key", cfg.HostKey},
	} {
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
	cfg.Allowed, cfg.EgressCheckTailnetPeer = tf.Allowed, tf.EgressCheckTailnetPeer
	return cfg, nil
}

// hasOldTrustFields reports whether a runner.json still holds the trust
// settings that now live in trust.json.
func hasOldTrustFields(b []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return false
	}
	for _, k := range []string{"allowed", "egress_check_tailnet_peer", "ca_public_key", "host_cert"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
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

// SubmitRequest asks for one run of Job against a snapshot already pushed to
// the runner. Submits that share a non-empty IdempotencyKey are one run.
type SubmitRequest struct {
	Job            job.Job `json:"job"`
	Repo           string  `json:"repo"`     // the repo key: the repo's root commit SHA
	Snapshot       string  `json:"snapshot"` // the snapshot commit's SHA
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
	Branch         string  `json:"branch,omitempty"` // the client's current branch; "" for a detached HEAD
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
