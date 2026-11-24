// Package limavm runs allmyram's own Lima VM: the Linux VM in which a Mac
// runner keeps its gVisor sandboxes. The VM is disposable. Its template is
// embedded here, the template's hash is stored beside the VM, and a VM built
// from a different template is deleted and created again.
//
// Every limactl call uses an absolute limactl path and its own LIMA_HOME, so
// the owner's other Lima VMs (~/.lima, Rancher Desktop) are never touched.
package limavm

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"
)

const (
	instanceName = "allmyram"
	// GuestShare is where the VM sees the share, and where install.sh and the
	// warden expect it.
	GuestShare = "/var/lib/allmyram/share"
	// hashFile, in Home, holds the sha256 of the template the VM was created from.
	hashFile = "allmyram.template-sha256"
	// maxUnixPath is sun_path on macOS, NUL included.
	maxUnixPath = 104
	// sshMuxSuffix is what OpenSSH appends to a ControlPath while it sets up
	// the master connection: "." and 16 random characters.
	sshMuxSuffix = 17
	// longestSocket is the longest socket path Lima makes under Home: the
	// instance's SSH control socket (ha.sock is shorter).
	longestSocket = "/" + instanceName + "/ssh.sock"
)

//go:embed template.yaml
var templateText string

var tmpl = template.Must(template.New("lima").Funcs(template.FuncMap{
	// q quotes a string as a YAML (and JSON) string.
	"q": func(s string) (string, error) {
		b, err := json.Marshal(s)
		return string(b), err
	},
}).Parse(templateText))

// Config says where the VM lives and how big it is.
type Config struct {
	// Limactl is the absolute path of the limactl binary. PATH is never searched.
	Limactl string
	// Home is the VM's LIMA_HOME, which only this VM uses.
	Home string
	// ShareDir is the Mac directory mounted writable at /var/lib/allmyram/share.
	ShareDir string
	// BinDir holds the linux/arm64 allmyram, allmyram-warden, gvisor.tar.zstd,
	// install.sh and its siblings. They are copied into <ShareDir>/bin when
	// the VM is created, and install.sh runs from there.
	BinDir string
	// CPUs and Memory (a Lima size such as "8GiB") size the VM.
	CPUs   int
	Memory string
	// AllowedUID is the uid in the VM allowed to call the warden.
	AllowedUID int
}

// State is the VM's lifecycle state.
type State string

const (
	Absent  State = "absent"
	Stopped State = "stopped"
	Running State = "running"
	// Broken is a VM Lima reports in any other status. Only deleting it helps.
	Broken State = "broken"
)

// VM is allmyram's Lima VM.
type VM struct {
	cfg Config
	// mu keeps Start, Stop and Rebuild from interleaving their
	// read-state-then-act steps.
	mu sync.Mutex
}

// New checks cfg and returns the VM it describes. It refuses configurations
// that could reach VMs that aren't allmyram's: a relative limactl path, and a
// Home that is the owner's ~/.lima or inside it.
func New(cfg Config) (*VM, error) {
	if !filepath.IsAbs(cfg.Limactl) {
		return nil, fmt.Errorf("limavm: limactl path %q is not absolute", cfg.Limactl)
	}
	if !filepath.IsAbs(cfg.Home) {
		return nil, fmt.Errorf("limavm: home %q is not absolute", cfg.Home)
	}
	if !filepath.IsAbs(cfg.ShareDir) {
		return nil, fmt.Errorf("limavm: share dir %q is not absolute", cfg.ShareDir)
	}
	if !filepath.IsAbs(cfg.BinDir) {
		return nil, fmt.Errorf("limavm: bin dir %q is not absolute", cfg.BinDir)
	}
	if userHome, err := os.UserHomeDir(); err == nil {
		owners := filepath.Join(userHome, ".lima")
		if rel, err := filepath.Rel(owners, filepath.Clean(cfg.Home)); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("limavm: home %q is the owner's Lima home, which allmyram never touches", cfg.Home)
		}
	}
	if cfg.CPUs < 1 {
		return nil, fmt.Errorf("limavm: cpus %d, want at least 1", cfg.CPUs)
	}
	if cfg.Memory == "" {
		return nil, errors.New("limavm: memory is empty")
	}
	if cfg.AllowedUID < 0 {
		return nil, fmt.Errorf("limavm: allowed uid %d is negative", cfg.AllowedUID)
	}
	// Lima puts unix sockets under Home, and a path longer than sun_path
	// can't be bound. Say so now rather than as a failed start.
	if n := len(filepath.Clean(cfg.Home)) + len(longestSocket) + sshMuxSuffix; n >= maxUnixPath {
		return nil, fmt.Errorf("limavm: home %q is too long: Lima's sockets under it would be %d bytes, and macOS allows %d", cfg.Home, n, maxUnixPath-1)
	}
	return &VM{cfg: cfg}, nil
}

// WardenSocket is the Mac path of the warden's unix socket, forwarded from
// the VM.
func (v *VM) WardenSocket() string {
	return filepath.Join(v.cfg.Home, "warden.sock")
}

// Render fills in the embedded Lima template and returns it with its sha256
// (hex).
func (v *VM) Render() ([]byte, string, error) {
	var buf bytes.Buffer
	err := tmpl.Execute(&buf, map[string]any{
		"CPUs":         v.cfg.CPUs,
		"Memory":       v.cfg.Memory,
		"ShareDir":     v.cfg.ShareDir,
		"WardenSocket": v.WardenSocket(),
		"AllowedUID":   v.cfg.AllowedUID,
	})
	if err != nil {
		return nil, "", fmt.Errorf("limavm: render template: %w", err)
	}
	return buf.Bytes(), sha256Hex(buf.Bytes()), nil
}

// command builds a limactl call with LIMA_HOME set to this VM's home. The rest
// of the environment is the caller's, minus the variables that would pick
// another Lima home or instance.
func (v *VM) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, v.cfg.Limactl, args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LIMA_HOME=") && !strings.HasPrefix(kv, "LIMA_INSTANCE=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "LIMA_HOME="+v.cfg.Home)
	return cmd
}

// run runs limactl and returns its stdout. A failure carries the tail of
// stderr.
func (v *VM) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := v.command(ctx, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("limactl %s: %w: %s", strings.Join(args, " "), err, tail(stderr.String(), 2000))
	}
	return stdout.Bytes(), nil
}

// State reports whether the VM exists and is running.
func (v *VM) State(ctx context.Context) (State, error) {
	// Listing everything in Home, not just allmyram: asking for an instance
	// that doesn't exist is an error exit.
	out, err := v.run(ctx, "list", "--json")
	if err != nil {
		return "", err
	}
	return parseState(out)
}

// parseState reads `limactl list --json` output, one JSON object per line.
func parseState(out []byte) (State, error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var inst struct{ Name, Status string }
		if err := dec.Decode(&inst); err == io.EOF {
			return Absent, nil
		} else if err != nil {
			return "", fmt.Errorf("limavm: read limactl list: %w", err)
		}
		if inst.Name != instanceName {
			continue
		}
		switch inst.Status {
		case "Running":
			return Running, nil
		case "Stopped":
			return Stopped, nil
		default:
			return Broken, nil
		}
	}
}

// Start makes the VM Running. It creates the VM if there is none, or deletes
// and creates it again if it was made from a different template.
func (v *VM) Start(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	state, err := v.State(ctx)
	if err != nil {
		return err
	}
	hash, err := v.buildHash()
	if err != nil {
		return err
	}
	if state != Absent && (state == Broken || v.storedHash() != hash) {
		slog.Info("limavm: VM is broken or out of date, recreating it")
		if err := v.destroy(ctx, state); err != nil {
			return err
		}
		state = Absent
	}
	if state == Absent {
		if err := v.create(ctx); err != nil {
			return err
		}
		state = Stopped
	}
	if state == Running {
		return nil
	}
	return v.startAndVerify(ctx)
}

// startAndVerify starts the VM and checks that provisioning left allmyram's
// three services active. Lima treats a failed provision script as a warning
// and reports the VM running, so without this a VM with no warden would look
// healthy. A VM that fails the check is stopped, so it holds no RAM and the
// next Start boots and checks it again.
func (v *VM) startAndVerify(ctx context.Context) error {
	if _, err := v.run(ctx, "start", "--tty=false", instanceName); err != nil {
		return err
	}
	verifyErr := v.verifyServices(ctx)
	if verifyErr == nil {
		return nil
	}
	err := fmt.Errorf("limavm: VM started but its allmyram services are not active (see the provision output in %s): %w",
		filepath.Join(v.cfg.Home, instanceName, "ha.stderr.log"), verifyErr)
	// The caller's ctx may be what ran out, and the VM must stop regardless.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if _, stopErr := v.run(stopCtx, "stop", instanceName); stopErr != nil {
		err = fmt.Errorf("%w; stopping it also failed: %v", err, stopErr)
	}
	return err
}

// The service check retries because a unit can still be activating just
// after boot. They are variables so tests needn't wait.
var (
	verifyAttempts = 5
	verifyInterval = 2 * time.Second
	verifyTimeout  = 2 * time.Minute
)

func (v *VM) verifyServices(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	var err error
	for i := 0; i < verifyAttempts; i++ {
		if i > 0 {
			select {
			case <-time.After(verifyInterval):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		_, err = v.run(ctx, "shell", instanceName, "systemctl", "is-active", "--quiet",
			"allmyram-warden", "allmyram-egress", "allmyram-proxy")
		if err == nil {
			return nil
		}
	}
	return err
}

// Stop stops the VM. Stopping one that isn't running is not an error.
func (v *VM) Stop(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	state, err := v.State(ctx)
	if err != nil {
		return err
	}
	if state != Running {
		return nil
	}
	_, err = v.run(ctx, "stop", instanceName)
	return err
}

// Rebuild stops and deletes the VM, creates it from the current template and
// starts it.
func (v *VM) Rebuild(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	state, err := v.State(ctx)
	if err != nil {
		return err
	}
	if err := v.destroy(ctx, state); err != nil {
		return err
	}
	if err := v.create(ctx); err != nil {
		return err
	}
	return v.startAndVerify(ctx)
}

// Gateway is the VM's default IPv4 route: where the Mac sits as seen from the VM.
func (v *VM) Gateway(ctx context.Context) (netip.Addr, error) {
	out, err := v.run(ctx, "shell", instanceName, "ip", "-4", "route", "show", "default")
	if err != nil {
		return netip.Addr{}, err
	}
	return parseGateway(out)
}

// parseGateway reads the "via" address from `ip -4 route show default`.
func parseGateway(out []byte) (netip.Addr, error) {
	fields := strings.Fields(string(out))
	for i, f := range fields {
		if f == "via" && i+1 < len(fields) {
			addr, err := netip.ParseAddr(fields[i+1])
			if err != nil || !addr.Is4() {
				return netip.Addr{}, fmt.Errorf("limavm: default route gateway %q is not an IPv4 address", fields[i+1])
			}
			return addr, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("limavm: no default IPv4 route in %q", strings.TrimSpace(string(out)))
}

// destroy stops and deletes the VM if there is one, and forgets its template hash.
func (v *VM) destroy(ctx context.Context, state State) error {
	if state == Absent {
		return nil
	}
	if state == Running {
		if _, err := v.run(ctx, "stop", instanceName); err != nil {
			return err
		}
	}
	if _, err := v.run(ctx, "delete", "--force", instanceName); err != nil {
		return err
	}
	if err := os.Remove(v.hashPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("limavm: forget template hash: %w", err)
	}
	return nil
}

// create makes the VM from the rendered template, without starting it, and
// records the template's hash.
func (v *VM) create(ctx context.Context) error {
	text, _, err := v.Render()
	if err != nil {
		return err
	}
	if err := v.prepareShare(); err != nil {
		return err
	}
	if err := os.MkdirAll(v.cfg.Home, 0o700); err != nil {
		return fmt.Errorf("limavm: %w", err)
	}
	cmd := v.command(ctx, "create", "--tty=false", "--name", instanceName, "-")
	cmd.Stdin = bytes.NewReader(text)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("limactl create: %w: %s", err, tail(stderr.String(), 2000))
	}
	hash, err := v.buildHash()
	if err != nil {
		return err
	}
	if err := os.WriteFile(v.hashPath(), []byte(hash+"\n"), 0o600); err != nil {
		return fmt.Errorf("limavm: record template hash: %w", err)
	}
	return nil
}

// prepareShare puts a fresh copy of BinDir at <ShareDir>/bin, where the VM's
// provisioning finds install.sh and what it installs.
func (v *VM) prepareShare() error {
	dst := filepath.Join(v.cfg.ShareDir, "bin")
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("limavm: clear %s: %w", dst, err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return fmt.Errorf("limavm: %w", err)
	}
	err := filepath.WalkDir(v.cfg.BinDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(v.cfg.BinDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case info.Mode().IsRegular():
			return copyFile(path, target, info.Mode().Perm())
		default:
			return fmt.Errorf("%s is neither a file nor a directory", path)
		}
	})
	if err != nil {
		return fmt.Errorf("limavm: copy %s into the share: %w", v.cfg.BinDir, err)
	}
	return nil
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// buildHash identifies everything the VM is built from: the rendered template
// and the files of BinDir. A stored hash that differs means the VM is stale.
func (v *VM) buildHash() (string, error) {
	_, tmplHash, err := v.Render()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(tmplHash))
	err = filepath.WalkDir(v.cfg.BinDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(v.cfg.BinDir, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "\x00%s\x00", rel)
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%d\x00", info.Size())
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(h, f)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("limavm: hash %s: %w", v.cfg.BinDir, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (v *VM) hashPath() string { return filepath.Join(v.cfg.Home, hashFile) }

// storedHash is the hash of the template the VM was created from, or "" if
// none is recorded.
func (v *VM) storedHash() string {
	b, err := os.ReadFile(v.hashPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// tail returns the last n bytes of s, trimmed.
func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "..." + s[len(s)-n:]
	}
	return s
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
