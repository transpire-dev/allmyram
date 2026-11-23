// Package runner is the network-facing, unprivileged half of an allmyram
// runner. It keeps each run's record on disk, stages workspaces from the
// snapshots clients push, asks the helper to start and stop sandboxes,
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

	"allmyram/internal/helper"
	"allmyram/internal/job"
)

var (
	runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)
	// shaPattern matches a commit SHA in a SHA-1 or a SHA-256 repo. A repo key
	// is the repo's root commit SHA, so it has the same form.
	shaPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Backend starts, inspects and stops sandboxes. helper.Client is the real one.
type Backend interface {
	Create(ctx context.Context, r helper.CreateRequest) (helper.CreateResponse, error)
	Stop(ctx context.Context, runID string) error
	Status(ctx context.Context, runID string) (helper.StatusResponse, error)
}

var _ Backend = helper.Client{}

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
	// workspace, <StagingRoot>/<runID>, for the helper to move into place. It
	// must be the helper's staging_root.
	StagingRoot string
	// WorkspaceRoot (workspace_root) is the helper's workspace_root, where a
	// run's workspace lives while its sandbox exists.
	WorkspaceRoot string
	// HelperSocket (helper_socket) is the helper's unix socket.
	HelperSocket string
	// DefaultTimeLimit (default_time_limit, a Go duration such as "2h") bounds
	// jobs that set no time limit of their own. Default 2h.
	DefaultTimeLimit time.Duration
	// ProxyListen (proxy_listen) is the egress proxy's address. Default 10.78.0.1:3128.
	ProxyListen string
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

const (
	defaultTimeLimit           = 2 * time.Hour
	defaultProxyListen         = "10.78.0.1:3128"
	defaultMaxPushBytes        = 2 << 30
	defaultMaxWorkspaceBytes   = 8 << 30
	defaultMaxWorkspaceEntries = 500000
)

// configFile is Config's JSON form.
type configFile struct {
	Name                   string   `json:"name"`
	StateDir               string   `json:"state_dir"`
	RepoDir                string   `json:"repo_dir"`
	StagingRoot            string   `json:"staging_root"`
	WorkspaceRoot          string   `json:"workspace_root"`
	HelperSocket           string   `json:"helper_socket"`
	DefaultTimeLimit       string   `json:"default_time_limit"`
	ProxyListen            string   `json:"proxy_listen"`
	EgressCheckTailnetPeer string   `json:"egress_check_tailnet_peer"`
	Allowed                []string `json:"allowed"`
	CAPublicKey            string   `json:"ca_public_key"`
	HostKey                string   `json:"host_key"`
	HostCert               string   `json:"host_cert"`
	MaxPushBytes           int64    `json:"max_push_bytes"`
	MaxWorkspaceBytes      int64    `json:"max_workspace_bytes"`
	MaxWorkspaceEntries    int      `json:"max_workspace_entries"`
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
		Name: f.Name, StateDir: f.StateDir, RepoDir: f.RepoDir, StagingRoot: f.StagingRoot, WorkspaceRoot: f.WorkspaceRoot,
		HelperSocket: f.HelperSocket, ProxyListen: f.ProxyListen, Allowed: f.Allowed,
		CAPublicKey: f.CAPublicKey, HostKey: f.HostKey, HostCert: f.HostCert,
		EgressCheckTailnetPeer: f.EgressCheckTailnetPeer,
		DefaultTimeLimit:       defaultTimeLimit,
		MaxPushBytes:           f.MaxPushBytes, MaxWorkspaceBytes: f.MaxWorkspaceBytes, MaxWorkspaceEntries: f.MaxWorkspaceEntries,
	}
	if f.MaxPushBytes < 0 || f.MaxWorkspaceBytes < 0 || f.MaxWorkspaceEntries < 0 {
		return Config{}, fmt.Errorf("%s: max_push_bytes, max_workspace_bytes and max_workspace_entries must be positive", path)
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
	if cfg.EgressCheckTailnetPeer == "" {
		return Config{}, fmt.Errorf("%s: egress_check_tailnet_peer is required: the egress self-check needs a tailnet address a job must not reach", path)
	}
	if _, err := netip.ParseAddr(cfg.EgressCheckTailnetPeer); err != nil {
		return Config{}, fmt.Errorf("%s: egress_check_tailnet_peer: %w", path, err)
	}
	for _, req := range []struct{ name, value string }{
		{"name", cfg.Name}, {"state_dir", cfg.StateDir}, {"repo_dir", cfg.RepoDir},
		{"staging_root", cfg.StagingRoot}, {"workspace_root", cfg.WorkspaceRoot}, {"helper_socket", cfg.HelperSocket},
		{"ca_public_key", cfg.CAPublicKey}, {"host_key", cfg.HostKey}, {"host_cert", cfg.HostCert},
	} {
		if req.value == "" {
			return Config{}, fmt.Errorf("%s: %s is required", path, req.name)
		}
	}
	if len(cfg.Allowed) == 0 || slices.Contains(cfg.Allowed, "") {
		return Config{}, fmt.Errorf("%s: allowed must list at least one client node key, and no empty ones", path)
	}
	return cfg, nil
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
