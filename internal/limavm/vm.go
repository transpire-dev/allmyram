// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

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
	"regexp"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/google/renameio/v2"
)

const (
	instanceName = "allmyram"
	// GuestShare is where the VM sees the share, and where the image and the
	// warden expect it.
	GuestShare = "/var/lib/allmyram/share"
	// HostNetworksFile, in the share, lists the Mac's networks, which the
	// VM's proxy refuses as its own (internal/egress's networks file). The
	// image's proxy unit names it; the runner keeps it current.
	HostNetworksFile = "host-networks"
	// hashFile, in Home, holds the sha256 of the template the VM was created from.
	hashFile = "allmyram.template-sha256"
	// cleanStopFile, in Home, exists only while the VM is stopped and its
	// last stop was a clean shutdown of the guest. A stopped VM without it
	// may have lost writes the guest's filesystems had not flushed (a
	// just-unpacked image's files left empty, which containerd still trusts),
	// so it is rebuilt.
	cleanStopFile = "allmyram.clean-stop"
	// maxUnixPath is sun_path on macOS, NUL included.
	maxUnixPath = 104
	// sshMuxSuffix is what OpenSSH appends to a ControlPath while it sets up
	// the master connection: "." and 16 random characters.
	sshMuxSuffix = 17
	// longestSocket is the longest socket path Lima makes under Home: the
	// instance's SSH control socket (ha.sock is shorter).
	longestSocket = "/" + instanceName + "/ssh.sock"
	// dataDiskName is the Lima disk that holds job data: the workspaces, on
	// XFS, which the image makes and mounts at /var/lib/allmyram/warden
	// before the warden starts. Lima keeps a disk in Home's _disks, apart
	// from the instance, and `limactl delete` leaves it (Lima 2.3.0,
	// pkg/instance/delete.go), so a recreated VM finds its data again.
	// Nothing here deletes it.
	dataDiskName = "allmyram-data"
	// DefaultDataDisk is the data disk's size when Config.DataDisk is empty.
	// A raw disk is sparse on APFS, so it takes only what is written.
	DefaultDataDisk = "100GiB"
	// MinimumLimaVersion is the oldest Lima the runner works with: the
	// template's minimumLimaVersion, which limactl itself enforces when it
	// creates the VM. It is the only Lima verified (see vm_test.go).
	MinimumLimaVersion = "2.3.0"
)

var sha512Pattern = regexp.MustCompile(`^[0-9a-f]{128}$`)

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
	// BinDir holds the linux/arm64 allmyram and allmyram-warden, the VM's
	// warden.json and their SHA256SUMS (internal/vmpayload). They are copied
	// into <ShareDir>/bin when the VM is created, and the image's
	// allmyram-binaries.service installs them from there at every boot.
	BinDir string
	// Image is the absolute path of the raw disk image the VM is created
	// from (internal/vmimage). Lima copies it into the instance.
	Image string
	// ImageSHA512 is the pinned sha512 (lower-case hex) of the .raw.zst that
	// Image was unpacked from (vmimage.SHA512). It is part of the rendered
	// template, so a new pin recreates the VM even if the raw's name stays
	// the same.
	ImageSHA512 string
	// CPUs and Memory (a Lima size such as "8GiB") size the VM.
	CPUs   int
	Memory string
	// DataDisk is the size of the job data disk (a Lima size; empty means
	// DefaultDataDisk). It is used only when the disk is made: an existing
	// disk keeps its size.
	DataDisk string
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
	if !filepath.IsAbs(cfg.Image) {
		return nil, fmt.Errorf("limavm: image %q is not absolute", cfg.Image)
	}
	if !sha512Pattern.MatchString(cfg.ImageSHA512) {
		return nil, fmt.Errorf("limavm: image sha512 %q is not 128 lower-case hex digits", cfg.ImageSHA512)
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
	if cfg.DataDisk == "" {
		cfg.DataDisk = DefaultDataDisk
	}
	if err := CheckHome(cfg.Home); err != nil {
		return nil, err
	}
	return &VM{cfg: cfg}, nil
}

// CheckHome refuses a Lima home too long for the unix sockets Lima puts
// under it: a path longer than sun_path can't be bound. New checks it, and
// so does the install, which refuses a long path before the runner ever
// starts.
func CheckHome(home string) error {
	if n := len(filepath.Clean(home)) + len(longestSocket) + sshMuxSuffix; n >= maxUnixPath {
		return fmt.Errorf("limavm: home %q is too long: Lima's sockets under it would be %d bytes, and macOS allows %d", home, n, maxUnixPath-1)
	}
	return nil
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
		"Image":        v.cfg.Image,
		"ImageSHA512":  v.cfg.ImageSHA512,
		"DataDisk":     dataDiskName,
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
	// This lists every instance in Home: asking for one instance that
	// doesn't exist is an error exit.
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
// and creates it again if it was made from a different template or its last
// stop was not a clean shutdown.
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
	recreate := false
	switch {
	case state == Absent:
	case state == Broken || v.storedHash() != hash:
		slog.Info("limavm: VM is broken or out of date, recreating it")
		recreate = true
	case state == Stopped && !v.stoppedCleanly():
		slog.Info("limavm: the VM stopped without a clean shutdown; rebuilding it")
		recreate = true
	}
	if recreate {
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

// startAndVerify starts the VM and checks that allmyram's units are active:
// allmyram-binaries, which installed the runner's binaries and warden.json
// from the share, and the three services. Lima reports a VM running once it
// boots, whatever its units did, so without this a VM with no warden (a
// share whose binaries failed their check, say) would look healthy. A VM
// that fails the check is stopped, so it holds no RAM and the next Start
// boots and checks it again.
func (v *VM) startAndVerify(ctx context.Context) error {
	if err := v.forgetCleanStop(); err != nil {
		return err
	}
	if _, err := v.run(ctx, "start", "--tty=false", instanceName); err != nil {
		return err
	}
	verifyErr := v.verifyServices(ctx)
	if verifyErr == nil {
		return nil
	}
	err := fmt.Errorf("limavm: VM started but its allmyram services are not active (see their journals in the VM, and the boot in %s): %w",
		filepath.Join(v.cfg.Home, instanceName, "ha.stderr.log"), verifyErr)
	// The caller's ctx may be what ran out, and the VM must stop regardless.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if stopErr := v.stop(stopCtx); stopErr != nil {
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
			"allmyram-binaries", "allmyram-warden", "allmyram-egress", "allmyram-proxy")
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
	return v.stop(ctx)
}

// vzPoweredOff is what Lima's vz driver logs in the host agent's
// ha.stderr.log when the guest has powered off. limactl stop asks the guest
// to power off and waits 30 seconds for it. If the guest hasn't by then, the
// host agent exits anyway, which kills the VM, and limactl stop still exits 0
// (Lima 2.3.0, pkg/driver/vz). This line is what tells the two apart. Lima
// starts each host agent with a new log, so it can only be from the last stop.
const vzPoweredOff = "[VZ] - vm state change: stopped"

// stop stops the running VM and, if the guest powered off by itself, records
// that the stop was clean.
func (v *VM) stop(ctx context.Context) error {
	if _, err := v.run(ctx, "stop", instanceName); err != nil {
		return err
	}
	if !v.guestPoweredOff() {
		slog.Warn("limavm: the VM did not power off by itself, so Lima killed it; it will be rebuilt at its next start",
			"log", v.hostAgentLog())
		return nil
	}
	// The VM did stop, so a marker that can't be written fails nothing: with
	// no marker the next start rebuilds the VM, as after an unclean stop.
	if err := renameio.WriteFile(v.cleanStopPath(), nil, 0o600, renameio.WithTempDir(v.cfg.Home)); err != nil {
		slog.Warn("limavm: could not record a clean stop; the VM will be rebuilt at its next start", "err", err)
	}
	return nil
}

func (v *VM) hostAgentLog() string {
	return filepath.Join(v.cfg.Home, instanceName, "ha.stderr.log")
}

// guestPoweredOff reports whether the host agent's log, which is JSON lines,
// says the guest powered off. A log that can't be read says it didn't.
func (v *VM) guestPoweredOff() bool {
	b, err := os.ReadFile(v.hostAgentLog())
	if err != nil {
		return false
	}
	for line := range bytes.Lines(b) {
		var entry struct{ Msg string }
		if json.Unmarshal(line, &entry) == nil && entry.Msg == vzPoweredOff {
			return true
		}
	}
	return false
}

// stoppedCleanly reports whether the VM's last stop was a clean one.
func (v *VM) stoppedCleanly() bool {
	_, err := os.Stat(v.cleanStopPath())
	return err == nil
}

// forgetCleanStop removes the clean-stop marker before the VM boots, and
// makes the removal durable, so a VM that then stops uncleanly never has one.
func (v *VM) forgetCleanStop() error {
	err := os.Remove(v.cleanStopPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("limavm: forget the clean stop: %w", err)
	}
	dir, err := os.Open(v.cfg.Home)
	if err != nil {
		return fmt.Errorf("limavm: forget the clean stop: %w", err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("limavm: forget the clean stop: sync %s: %w", v.cfg.Home, err)
	}
	return nil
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
	if err := v.ensureDataDisk(ctx); err != nil {
		return err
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

// ensureDataDisk makes the data disk if Home has none. A blank disk is
// formatted by the image at boot. The disk is raw, which vz attaches as it
// is.
func (v *VM) ensureDataDisk(ctx context.Context) error {
	// Listing a disk that doesn't exist prints nothing on stdout, a warning
	// on stderr, and exits 0 (Lima 2.3.0).
	out, err := v.run(ctx, "disk", "list", "--json", dataDiskName)
	if err != nil {
		return err
	}
	exists, err := parseDiskList(out)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err = v.run(ctx, "disk", "create", dataDiskName, "--size", v.cfg.DataDisk, "--format", "raw")
	return err
}

// parseDiskList reads `limactl disk list --json` output, one JSON object per
// line, and reports whether it lists the data disk.
func parseDiskList(out []byte) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var disk struct{ Name string }
		if err := dec.Decode(&disk); err == io.EOF {
			return false, nil
		} else if err != nil {
			return false, fmt.Errorf("limavm: read limactl disk list: %w", err)
		}
		if disk.Name == dataDiskName {
			return true, nil
		}
	}
}

// prepareShare puts a fresh copy of BinDir at <ShareDir>/bin, where the image's
// allmyram-binaries.service installs the binaries and warden.json from.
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

func (v *VM) cleanStopPath() string { return filepath.Join(v.cfg.Home, cleanStopFile) }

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
