// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/renameio/v2"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"allmyram.org/internal/components"
	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/version"
)

const (
	unitDir         = "/etc/systemd/system/"
	hostKeyPath     = etcDir + "/runner-host-key"
	trustPath       = etcDir + "/trust.json"
	runnerConfig    = etcDir + "/runner.json"
	registriesPath  = etcDir + "/registries"
	containerdTOML  = etcDir + "/containerd/config.toml"
	runnerStateDir  = libDir + "/runner/state"
	hostCertName    = "host-cert.pub"
	installedWarden = "/usr/local/bin/allmyram-warden"
	// runtimeDomain is the SELinux domain container-selinux gives the
	// container runtime, which allmyram's containerd must run in.
	runtimeDomain = "container_runtime_t"
)

const (
	// polkitRule lets the warden start and stop the jobs' slices.
	polkitRule = "/etc/polkit-1/rules.d/50-allmyram.rules"
	// tmpfilesRule clears the egress network's CNI result cache at boot.
	tmpfilesRule = "/etc/tmpfiles.d/allmyram-cni.conf"
	// oldJobsCgroup is where an earlier layout kept the jobs: under the
	// warden's own delegated cgroup. It exists only on a host that ran one.
	oldJobsCgroup = "/sys/fs/cgroup/allmyram.slice/allmyram-warden.service/jobs"
)

// dieAfterSteps are the points the test hook can stop at: "binaries" once
// the binaries are in place, "files" once the rendered files are written and
// before any unit restarts.
var dieAfterSteps = []string{"binaries", "files"}

// dieAfterStep is a test hook: when it names a step, install exits with
// status 137 right after that step, as if killed by SIGKILL, so an acceptance
// test can check that a rerun recovers from an interrupted install.
var dieAfterStep string

// SetDieAfter sets the test hook's step. allmyram-warden install calls it
// from a flag its help never shows.
func SetDieAfter(step string) error {
	if !slices.Contains(dieAfterSteps, step) {
		return fmt.Errorf("--test-die-after must be one of %s, got %q", strings.Join(dieAfterSteps, ", "), step)
	}
	dieAfterStep = step
	return nil
}

func dieAfter(step string) {
	if dieAfterStep == step {
		os.Exit(137)
	}
}

// unitFiles is a unit and the files it reads when it starts.
type unitFiles struct {
	name string
	deps []string
}

// runnerUnits are the runner's units in dependency order, each with the files
// it reads when it starts: a unit started before one of them last changed
// runs on old settings and must restart. A new BinDir shows up as a change to
// allmyram-containerd.service, whose ExecStart names it. The gVisor handler
// settings and the CNI config are containerd's too: it reads them when it
// starts. The binaries in /usr/local/bin count as files: install rewrites one
// only when its content changes.
var runnerUnits = []unitFiles{
	{"allmyram-containerd", []string{unitDir + "allmyram-containerd.service", hostrender.ContainerdProxyDropIn,
		unitDir + "allmyram.slice", containerdTOML, etcDir + "/containerd/runsc.toml", etcDir + "/cni/05-allmyram-egress.conflist"}},
	{"allmyram-egress", []string{unitDir + "allmyram-egress.service", etcDir + "/egress.nft"}},
	{"allmyram-warden", []string{unitDir + "allmyram-warden.service", unitDir + "allmyram.slice",
		unitDir + "allmyram-jobs.slice", polkitRule, etcDir + "/warden.json", installedWarden,
		hostrender.WardenDataDirDropIn,
		// systemd applies a changed slice setting when a unit next starts
		// in the slice; the warden's restart is that start.
		hostrender.SliceYieldDropIn}},
	{"allmyram-runner", []string{unitDir + "allmyram-runner.service", runnerConfig, trustPath,
		hostKeyPath, hostKeyPath + ".pub", installedAllmyram, hostrender.RunnerDataDirDropIn}},
}

// ApplyRunner installs the runner role as p says, on a host whose facts are
// f, and returns install's exit status: 0 when the runner's egress self-check
// passed, 1 on any failure, 2 when everything but the runner is installed and
// it awaits a join.
func ApplyRunner(p Plan, f Facts, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram-warden install: %v\n", err)
		return 1
	}
	for _, w := range p.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	// What an interrupted run left: containerd's config check's temp file.
	stale, _ := filepath.Glob(filepath.Join(filepath.Dir(containerdTOML), ".config-check-*.toml"))
	for _, p := range stale {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail(err)
		}
	}

	if err := CheckDataDir(p.DataDir); err != nil {
		return fail(err)
	}

	fmt.Fprintln(stdout, "== users")
	if err := ensureUsers(RoleRunner); err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, "== directories")
	if err := ensureRunnerDirs(p.DataDir); err != nil {
		return fail(err)
	}

	fmt.Fprintln(stdout, "== binaries")
	if err := installBinaries(); err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, BinDir())
	dieAfter("binaries")
	// Every binary is labelled before containerd's config check runs one, and
	// before any unit starts.
	if f.SELinuxPresent {
		fmt.Fprintln(stdout, "== labels")
	}
	if err := applyLabels(BinDir(), p.DataDir); err != nil {
		return fail(err)
	}

	fmt.Fprintln(stdout, "== configs")
	files, runnerJSON, err := renderRunner(p)
	if err != nil {
		return fail(err)
	}
	if err := checkContainerdConfig(files); err != nil {
		return fail(err)
	}
	// systemd-tmpfiles reads /etc/tmpfiles.d, which a host may not have made.
	// The drop-ins go in directories of their own.
	for _, f := range files {
		if dir := filepath.Dir(f.Path); f.Path == tmpfilesRule || (strings.HasPrefix(dir, unitDir) && strings.HasSuffix(dir, ".d")) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fail(err)
			}
		}
	}
	if err := writeAndLabel(files, f.SELinuxPresent, stdout); err != nil {
		return fail(err)
	}
	if err := applyUDPBuffers(p.UDPBuffers, procSysDir, udpBufferDropIn, f.SELinuxPresent, stdout); err != nil {
		return fail(err)
	}
	dieAfter("files")

	runnerGID, err := lookupGID("allmyram-runner")
	if err != nil {
		return fail(err)
	}
	if err := installHostKey(p, runnerGID, stdout); err != nil {
		return fail(err)
	}

	if p.Join {
		// WriteTrust rewrites trust.json, so the runner restarts even when a
		// rejoin comes out the same: its host certificate is new.
		if err := joinRunner(p, runnerGID, stdout, stderr); err != nil {
			return fail(err)
		}
	}
	// The name is the host certificate's from here on, so it is kept even if
	// a later step fails.
	if err := WriteRecord(RecordPath, p.Record); err != nil {
		return fail(err)
	}
	joined := exists(trustPath) && stateCertExists()
	if joined {
		if err := writeAndLabel([]hostrender.File{runnerJSON}, f.SELinuxPresent, stdout); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, FloorSummary(p.DataFreeFloorBytes))
	} else {
		fmt.Fprintln(stdout, FloorSummaryBeforeJoin(p.DataFreeFloorBytes))
	}

	fmt.Fprintln(stdout, "== services")
	units := []string{"allmyram-containerd", "allmyram-egress", "allmyram-warden"}
	if joined {
		units = append(units, "allmyram-runner")
	} else {
		// A runner without a join must not run: it has no trust to serve with.
		if err := run("systemctl", "daemon-reload"); err != nil {
			return fail(err)
		}
		_ = run("systemctl", "disable", "--quiet", "--now", "allmyram-runner") // absent on a first install
	}
	// Decided from the host, not from what this run wrote, so a rerun after
	// an interrupted or failed run still restarts what that run changed.
	restart := unitsToRestart(units, unitStartedAt, fileModTime)
	// Jobs an earlier layout started sit in the warden's own cgroup, which
	// the new warden neither tracks nor leaves alone. End them before it
	// restarts; the runner records them RunnerRestarted as it stops, and
	// must start again.
	ended, err := endOldLayoutJobs(stdout)
	if err != nil {
		return fail(err)
	}
	if ended && joined && !slices.Contains(restart, "allmyram-runner") {
		restart = append(restart, "allmyram-runner")
	}
	for _, u := range staleOnSharedBinary(sinkUnits, unitStartedAt, fileModTime) {
		fmt.Fprintf(stdout, "%s runs %s too, which changed since it started: restarting it\n", u, installedAllmyram)
		restart = append(restart, u)
	}
	if err := restartUnits(units, restart, stderr); err != nil {
		return fail(err)
	}
	if len(restart) == 0 {
		fmt.Fprintln(stdout, "nothing changed: no unit restarted")
	} else {
		fmt.Fprintln(stdout, "restarted:", strings.Join(restart, " "))
	}
	if f.SELinuxPresent {
		label, err := checkContainerdDomain()
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "allmyram-containerd runs as", label)
	}

	selfCheck := "not run: the runner is not configured"
	if joined {
		fmt.Fprintln(stdout, "waiting up to 5 minutes for the runner's egress self-check (it pulls a probe image the first time)")
		selfCheck = waitForSelfCheck(selfCheckLimit)
		time.Sleep(2 * time.Second) // the per-check lines follow the summary line
		printSelfCheckLines(stdout)
	} else {
		fmt.Fprint(stdout, `
The runner has not joined the owner's hoard yet. On the laptop run:
  allmyram invite
then here, pasting the invite when asked:
  sudo allmyram-warden install --join
`)
	}

	// The old versions' directories go only once the units run the new one.
	kept, err := pruneBinDirs()
	if err != nil {
		fmt.Fprintf(stderr, "warning: removing old versions under %s: %v\n", binRoot, err)
	}
	for _, dir := range kept {
		fmt.Fprintf(stdout, "kept %s: running processes still use it; a later install removes it\n", dir)
	}

	fmt.Fprintln(stdout, "\n== status")
	for _, u := range runnerUnits {
		fmt.Fprintf(stdout, "%-20s %s\n", u.name, unitState(u.name))
	}
	// The sink, when this install restarted it, so its state after the restart is shown.
	for _, name := range otherRoleRestarted(restart, sinkUnits) {
		fmt.Fprintf(stdout, "%-20s %s\n", name, unitState(name))
	}
	fmt.Fprintln(stdout, version.Line("allmyram"))
	if v, err := componentVersions(); err == nil {
		fmt.Fprintln(stdout, v)
	} else {
		fmt.Fprintf(stderr, "warning: %v\n", err)
	}
	if err := checkRunnerNotInWardenGroup(); err != nil {
		return fail(err)
	}
	if others := groupMembers("allmyram-warden"); others != "" {
		fmt.Fprintf(stderr, "note: group allmyram-warden (containerd's socket, root-equivalent) also has: %s\n", others)
	}
	if !ioWeightWorks("/sys") {
		fmt.Fprintln(stdout, ioWeightNote)
	}
	fmt.Fprintf(stdout, "egress self-check: %s\n", selfCheck)
	if !joined {
		return 2
	}
	fmt.Fprintln(stdout, "\nIts log: sudo journalctl -u allmyram-runner")
	if selfCheck != selfCheckPassed {
		return 1
	}
	return 0
}

// renderRunner renders the runner's files and, when --registries was given,
// the registries file. runner.json comes back on its own: it is written only
// once the runner has joined.
func renderRunner(p Plan) (files []hostrender.File, runnerJSON hostrender.File, err error) {
	wardenGID, err := lookupGID("allmyram-warden")
	if err != nil {
		return nil, runnerJSON, err
	}
	runnerUID, err := lookupUID("allmyram-runner")
	if err != nil {
		return nil, runnerJSON, err
	}
	runnerGID, err := lookupGID("allmyram-runner")
	if err != nil {
		return nil, runnerJSON, err
	}
	// The owner's list is kept in registriesPath; without one the warden's
	// defaults apply.
	regs := p.Registries
	if p.RegistriesFromFlag {
		files = append(files, hostrender.File{
			Path: registriesPath, Mode: 0o644,
			Content: []byte(strings.Join(append(slices.Clone(regs), ""), "\n")),
		})
	} else if exists(registriesPath) {
		if regs, err = readRegistries(registriesPath); err != nil {
			return nil, runnerJSON, err
		}
	}
	if regs == nil && (p.RegistriesFromFlag || exists(registriesPath)) {
		regs = []string{} // a file with no hosts allows none
	}
	rendered, err := hostrender.Runner(hostrender.RunnerValues{
		BinDir: BinDir(), WardenGID: wardenGID, RunnerUID: runnerUID, RunnerGID: runnerGID,
		Name: p.Name, Registries: regs, DataDir: p.DataDir, DataFreeFloorBytes: p.DataFreeFloorBytes,
	})
	if err != nil {
		return nil, runnerJSON, err
	}
	for _, f := range rendered {
		if f.Path == runnerConfig {
			runnerJSON = f
			continue
		}
		files = append(files, f)
	}
	return files, runnerJSON, nil
}

// checkContainerdConfig has the pinned containerd parse the rendered config
// before it replaces the old one.
func checkContainerdConfig(files []hostrender.File) error {
	i := slices.IndexFunc(files, func(f hostrender.File) bool { return f.Path == containerdTOML })
	if i < 0 {
		return fmt.Errorf("no %s among the rendered files", containerdTOML)
	}
	tmp, err := os.CreateTemp(filepath.Dir(containerdTOML), ".config-check-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(files[i].Content)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	out, err := exec.Command(filepath.Join(BinDir(), "containerd"), "--config", tmp.Name(), "config", "dump").CombinedOutput()
	if err != nil {
		return fmt.Errorf("the rendered containerd config does not parse, so %s is unchanged: %w: %s", containerdTOML, err, lastLines(out, 10))
	}
	return nil
}

// writeAndLabel writes files, prints each one replaced, and with SELinux
// gives it its policy label.
func writeAndLabel(files []hostrender.File, selinux bool, stdout io.Writer) error {
	written, err := writeRendered(files)
	if err != nil {
		return err
	}
	for _, p := range written {
		fmt.Fprintln(stdout, "wrote", p)
	}
	if selinux && len(written) > 0 {
		return run("restorecon", written...)
	}
	return nil
}

// writeRendered writes each file atomically (renameio), owned by this process's
// user (root, in install) and by the file's group, and returns the paths it
// replaced. A file whose content is already right is not rewritten; only its
// mode and owner are put right.
func writeRendered(files []hostrender.File) (changed []string, err error) {
	for _, f := range files {
		gid := os.Getegid()
		if f.Group != "" {
			if gid, err = lookupGID(f.Group); err != nil {
				return changed, err
			}
		}
		old, err := os.ReadFile(f.Path)
		if err == nil && bytes.Equal(old, f.Content) {
			if err := os.Chown(f.Path, os.Geteuid(), gid); err != nil {
				return changed, err
			}
			if err := os.Chmod(f.Path, f.Mode); err != nil {
				return changed, err
			}
			continue
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changed, err
		}
		if err := writeFileAs(f.Path, f.Content, f.Mode, gid); err != nil {
			return changed, err
		}
		changed = append(changed, f.Path)
	}
	return changed, nil
}

// writeFileAs replaces path with content in one rename, with mode (the umask
// does not trim it) and group gid set before the rename, so the file never
// exists with the wrong ones.
func writeFileAs(path string, content []byte, mode fs.FileMode, gid int) error {
	pf, err := renameio.NewPendingFile(path, renameio.WithStaticPermissions(mode))
	if err != nil {
		return err
	}
	defer pf.Cleanup()
	if _, err := pf.Write(content); err != nil {
		return err
	}
	if err := pf.Chown(os.Geteuid(), gid); err != nil {
		return err
	}
	return pf.CloseAtomicallyReplace()
}

// unitsToRestart is the units, in order, that must restart: those not
// running, and those that started before one of their files last changed.
// startedAt gives when a unit became active, false when it is not active (or
// that is unknown); modTime gives a file's mtime, false when it is missing.
func unitsToRestart(units []string, startedAt, modTime func(string) (time.Time, bool)) []string {
	return unitsToRestartIn(runnerUnits, units, startedAt, modTime)
}

// unitsToRestartIn is unitsToRestart over the table of one role's units.
func unitsToRestartIn(table []unitFiles, units []string, startedAt, modTime func(string) (time.Time, bool)) []string {
	var restart []string
	for _, u := range table {
		if !slices.Contains(units, u.name) {
			continue
		}
		start, active := startedAt(u.name)
		need := !active
		for _, d := range u.deps {
			if mt, ok := modTime(d); ok && mt.After(start) {
				need = true
			}
		}
		if need {
			restart = append(restart, u.name)
		}
	}
	return restart
}

// staleOnSharedBinary is the units in table, in order, that run
// installedAllmyram, are running, and started before it last changed. A host
// can be both a runner and a sink, and both roles run that one binary, so an
// install of either role that replaces it restarts these units of the other
// role. A unit that isn't running is left as it is.
func staleOnSharedBinary(table []unitFiles, startedAt, modTime func(string) (time.Time, bool)) []string {
	changed, ok := modTime(installedAllmyram)
	if !ok {
		return nil
	}
	var restart []string
	for _, u := range table {
		if !slices.Contains(u.deps, installedAllmyram) {
			continue
		}
		if start, active := startedAt(u.name); active && changed.After(start) {
			restart = append(restart, u.name)
		}
	}
	return restart
}

func fileModTime(path string) (time.Time, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return st.ModTime(), true
}

// installHostKey puts the runner's host key in place: the --host-key copy, or
// a new one when there is none. A host certificate names one key, so one made
// for another key is removed, and the runner must rejoin. The private half is
// root's and readable by allmyram-runner's group, so the join and the runner
// can read it.
func installHostKey(p Plan, runnerGID int, stdout io.Writer) error {
	dropCert := func(why string) error {
		removed, err := removeStateCert()
		if removed {
			fmt.Fprintf(stdout, "%s: removed the old host certificate; the runner must rejoin (--join)\n", why)
		}
		return err
	}
	switch {
	case p.HostKeyIn != nil:
		old, err := os.ReadFile(hostKeyPath)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// No key to compare with, so a certificate here cannot be known
			// to name this one.
			if err := dropCert("the old host key is missing"); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			same, cerr := sameKey(old, p.HostKeyPubIn)
			if cerr != nil {
				err = dropCert("could not read the old host key to compare")
			} else if !same {
				err = dropCert("the host key changed")
			}
			if err != nil {
				return err
			}
		}
		// The public half first, as GenerateHostKey writes it: a public half
		// without its private one is what an interrupted write leaves.
		if _, err := writeRendered([]hostrender.File{
			{Path: hostKeyPath + ".pub", Mode: 0o644, Content: p.HostKeyPubIn},
			{Path: hostKeyPath, Mode: 0o640, Group: "allmyram-runner", Content: p.HostKeyIn},
		}); err != nil {
			return err
		}
	case !exists(hostKeyPath):
		// A public half alone is what an interrupted generation leaves.
		if err := os.Remove(hostKeyPath + ".pub"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := dropCert("a new host key"); err != nil {
			return err
		}
		if err := hosttrust.GenerateHostKey(hostKeyPath); err != nil {
			return err
		}
	}
	if err := os.Chown(hostKeyPath, 0, runnerGID); err != nil {
		return err
	}
	if err := os.Chmod(hostKeyPath, 0o640); err != nil {
		return err
	}
	return os.Chmod(hostKeyPath+".pub", 0o644)
}

// sameKey reports whether pub is the public half of the private key priv.
func sameKey(priv, pub []byte) (bool, error) {
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		return false, err
	}
	want, _, _, _, err := ssh.ParseAuthorizedKey(pub)
	if err != nil {
		return false, err
	}
	return bytes.Equal(signer.PublicKey().Marshal(), want.Marshal()), nil
}

// joinRunner joins the runner by invite. The join runs as allmyram-runner, so
// no network-facing code runs as root; it saves the host certificate and
// revocations in the runner's state and prints the signed trust bundle,
// which root checks against the invite before writing trust.json. Nothing
// serves while the trust settings change; a runner that was ready before
// starts again if the join failed before replacing its host certificate.
func joinRunner(p Plan, runnerGID int, stdout, stderr io.Writer) error {
	fmt.Fprintln(stdout, "== join")
	certBefore, err := readStateCert()
	if err != nil {
		return err
	}
	wasReady := exists(trustPath) && certBefore != nil
	_ = run("systemctl", "stop", "allmyram-runner") // absent on a first install
	failed := func(what string) error {
		const again = "Run allmyram invite on the laptop for a new invite and rerun with --join"
		if !wasReady {
			return fmt.Errorf("%s; the runner was not configured and is not running. %s", what, again)
		}
		certNow, err := readStateCert()
		if err != nil || !bytes.Equal(certNow, certBefore) {
			return fmt.Errorf("%s; the join already replaced the host certificate, so the runner stays stopped. %s", what, again)
		}
		// This run may have written new unit files already.
		_ = run("systemctl", "daemon-reload")
		if err := run("systemctl", "start", "allmyram-runner"); err != nil {
			return fmt.Errorf("%s; nothing changed, but starting the runner again failed (%v). %s", what, err, again)
		}
		return fmt.Errorf("%s; nothing changed, so the runner was started again with its previous trust. %s", what, again)
	}

	// The invite goes in on stdin, never as an argument, so ps cannot show it.
	// The fingerprint and progress go to the terminal.
	var bundle bytes.Buffer
	if err := runAs("allmyram-runner", strings.NewReader(p.Invite.String()+"\n"), &bundle, stderr,
		installedAllmyram, "join", "--name", p.Name, "--host-key", hostKeyPath,
		"--state-dir", runnerStateDir, "--trust-file", trustPath); err != nil {
		return failed(fmt.Sprintf("the join failed (%v)", err))
	}
	pubLine, err := os.ReadFile(hostKeyPath + ".pub")
	if err != nil {
		return failed(err.Error())
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(pubLine)
	if err != nil {
		return failed(fmt.Sprintf("%s.pub: %v", hostKeyPath, err))
	}
	if err := hosttrust.WriteTrust(etcDir, p.Name, pub, *p.Invite, bundle.Bytes(), runnerGID); err != nil {
		return failed(fmt.Sprintf("the trust bundle was refused, so trust.json is unchanged (%v)", err))
	}
	fmt.Fprintln(stdout, "joined as", p.Name)
	return nil
}

// The runner owns its state directory and could swap it for a symlink, so
// root reaches the host certificate there only through openDir, which follows
// no link, and never follows a link at the certificate itself.

func readStateCert() ([]byte, error) {
	dfd, err := openDir(runnerStateDir, false)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, hostCertName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w", runnerStateDir, hostCertName, err)
	}
	f := os.NewFile(uintptr(fd), hostCertName)
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s/%s is not a regular file", runnerStateDir, hostCertName)
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

func stateCertExists() bool {
	b, err := readStateCert()
	return err == nil && b != nil
}

func removeStateCert() (removed bool, err error) {
	dfd, err := openDir(runnerStateDir, false)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer unix.Close(dfd)
	switch err := unix.Unlinkat(dfd, hostCertName, 0); err {
	case nil:
		return true, nil
	case unix.ENOENT:
		return false, nil
	default:
		return false, fmt.Errorf("remove %s/%s: %w", runnerStateDir, hostCertName, err)
	}
}

// checkContainerdDomain reads the SELinux label allmyram-containerd's main
// process runs with and returns it, or an error unless its domain is
// container_runtime_t: in any other the container policy does not apply to
// its containers.
func checkContainerdDomain() (string, error) {
	pid, err := unitProperty("allmyram-containerd", "MainPID")
	if err != nil {
		return "", err
	}
	if pid == "" || pid == "0" {
		return "", errors.New("allmyram-containerd has no main process to check its SELinux domain")
	}
	b, err := os.ReadFile("/proc/" + pid + "/attr/current")
	if err != nil {
		return "", err
	}
	label := strings.TrimRight(string(b), "\x00\n")
	return label, runtimeDomainOK(label)
}

// runtimeDomainOK checks that label (user:role:type:level) has the container
// runtime's type.
func runtimeDomainOK(label string) error {
	parts := strings.SplitN(label, ":", 4)
	if len(parts) < 3 || parts[2] != runtimeDomain {
		return fmt.Errorf("allmyram-containerd runs as %q, not in %s: its binary in %s lacks the container runtime's label (see semanage fcontext -l -C and ls -Z)", label, runtimeDomain, BinDir())
	}
	return nil
}

// checkRunnerNotInWardenGroup refuses an install where allmyram-runner is in
// allmyram-warden, containerd's socket group, which would give it root through
// containerd. It checks the group file and the running process.
func checkRunnerNotInWardenGroup() error {
	g, err := user.LookupGroup("allmyram-warden")
	if err != nil {
		return err
	}
	in := false
	if u, err := user.Lookup("allmyram-runner"); err == nil {
		if gids, err := u.GroupIds(); err == nil && slices.Contains(gids, g.Gid) {
			in = true
		}
	}
	if pid, err := unitProperty("allmyram-runner", "MainPID"); err == nil && pid != "" && pid != "0" {
		if b, err := os.ReadFile("/proc/" + pid + "/status"); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if rest, ok := strings.CutPrefix(line, "Groups:"); ok && slices.Contains(strings.Fields(rest), g.Gid) {
					in = true
				}
			}
		}
	}
	if in {
		return errors.New("allmyram-runner is in group allmyram-warden, containerd's socket group, which is root-equivalent; remove it (gpasswd -d allmyram-runner allmyram-warden, and any SupplementaryGroups= naming it) and rerun")
	}
	return nil
}

// groupMembers is the supplementary members of group, comma-separated, as
// getent prints them.
func groupMembers(group string) string {
	out, err := exec.Command("getent", "group", group).Output()
	if err != nil {
		return ""
	}
	fields := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(fields) < 4 {
		return ""
	}
	return fields[3]
}

// componentVersions is the line naming the pinned containerd, runc and gVisor.
func componentVersions() (string, error) {
	cf, err := components.Load()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("containerd %s, runc %s, gVisor %s (%s)",
		cf.Components["containerd"].Version, cf.Components["runc"].Version,
		cf.Components["gvisor"].Version, BinDir()), nil
}

// lastLines is the last n lines of out, for an error message.
func lastLines(out []byte, n int) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// endOldLayoutJobs ends the jobs an earlier layout kept under the warden's
// cgroup, when that layout's jobs cgroup is still there: it stops the runner,
// whose shutdown records its active runs as RunnerRestarted, and removes
// every pod. It reports whether it did; the caller starts the runner again.
func endOldLayoutJobs(stdout io.Writer) (ended bool, err error) {
	if !exists(oldJobsCgroup) {
		return false, nil
	}
	if err := stopUnits(stdout, "allmyram-runner"); err != nil {
		return false, err
	}
	n := removePods(stdout)
	fmt.Fprintf(stdout, "ended the old layout's jobs: removed %d pods\n", n)
	return true, nil
}

// otherRoleRestarted is the units of table, the other role's, that restart
// lists: what an install restarted beyond its own role, which its status
// section shows too.
func otherRoleRestarted(restart []string, table []unitFiles) []string {
	var shown []string
	for _, u := range table {
		if slices.Contains(restart, u.name) {
			shown = append(shown, u.name)
		}
	}
	return shown
}
