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
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/version"
)

const (
	sinkDir      = "/var/lib/allmyram-sink"
	sinkStateDir = sinkDir + "/state"
	sinkUnit     = "allmyram-sink"
)

// sinkUnits is the sink's one unit with the files it reads when it starts: a
// rejoin replaces the sink's trust and host certificate, which it reads only
// at start.
var sinkUnits = []unitFiles{
	{sinkUnit, []string{unitDir + sinkUnit + ".service", installedAllmyram,
		sinkStateDir + "/trust.json", sinkStateDir + "/" + hostCertName, sinkStateDir + "/host_key"}},
}

// ApplySink installs the sink role as p says, on a host whose facts are f,
// and returns install's exit status: 0 when the sink is joined and was
// started, 1 on any failure, 2 when everything is installed and the sink
// awaits a join (its unit then stays disabled and stopped).
func ApplySink(p Plan, f Facts, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram-warden install: %v\n", err)
		return 1
	}
	for _, w := range p.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	// The plan does not ask a sink host for these, so check before changing
	// anything.
	need := []string{"useradd", "groupadd", "systemctl"}
	if f.SudoUser != "" {
		need = append(need, "usermod")
	}
	var missing []string
	for _, t := range need {
		if _, err := exec.LookPath(t); err != nil {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		return fail(missingTools(missing))
	}

	fmt.Fprintln(stdout, "== users")
	if err := ensureUsers(RoleSink); err != nil {
		return fail(err)
	}
	if f.SudoUser != "" {
		if err := run("usermod", "-aG", "allmyram-sink", f.SudoUser); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "%s is in group allmyram-sink; a new login reads the telemetry\n", f.SudoUser)
	}
	fmt.Fprintln(stdout, "== directories")
	if err := ensureDirs(sinkDirs()); err != nil {
		return fail(err)
	}
	if f.SELinuxPresent {
		if err := run("restorecon", "-R", sinkDir); err != nil {
			return fail(err)
		}
	}

	fmt.Fprintln(stdout, "== binaries")
	if err := installCoreBinaries(); err != nil {
		return fail(err)
	}

	rec := p.Record
	if p.Join {
		// The name is the host certificate's once the join writes it, so it
		// is kept even if a later step fails. The owner key stays until the
		// join says otherwise (see joinSink).
		if err := WriteRecord(RecordPath, rec); err != nil {
			return fail(err)
		}
		ownerKey, err := joinSink(p, stdout, stderr)
		if err != nil {
			return fail(err)
		}
		s := *rec.Sink
		s.OwnerKey = ownerKey
		rec = rec.MergeRole(RoleSink, nil, &s)
	}
	if err := WriteRecord(RecordPath, rec); err != nil {
		return fail(err)
	}

	fmt.Fprintln(stdout, "== service")
	files, err := hostrender.Sink(hostrender.SinkValues{Name: p.Name})
	if err != nil {
		return fail(err)
	}
	if err := writeAndLabel(files, f.SELinuxPresent, stdout); err != nil {
		return fail(err)
	}
	if err := applyUDPBuffers(p.UDPBuffers, procSysDir, udpBufferDropIn, f.SELinuxPresent, stdout); err != nil {
		return fail(err)
	}
	// A runner on this host runs the same binary; restart it whether or not
	// the sink has joined, so it never keeps running a replaced one.
	var runnerStale []string
	for _, u := range staleOnSharedBinary(runnerUnits, unitStartedAt, fileModTime) {
		fmt.Fprintf(stdout, "%s runs %s too, which changed since it started: restarting it; its running jobs end as RunnerRestarted\n", u, installedAllmyram)
		runnerStale = append(runnerStale, u)
	}
	joined := sinkJoined(sinkStateDir)
	if !joined {
		// A sink without a join must not run: it has no trust to serve with.
		if err := run("systemctl", "daemon-reload"); err != nil {
			return fail(err)
		}
		_ = run("systemctl", "disable", "--quiet", "--now", sinkUnit) // absent on a first install
		if err := restartUnits(nil, runnerStale, stderr); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, `
The sink has not joined the owner's hoard yet. On the laptop run:
  allmyram invite --sink
then here, pasting the invite when asked:
  sudo allmyram-warden install --role sink --join
`)
		fmt.Fprintf(stdout, "%-20s %s\n", sinkUnit, unitState(sinkUnit))
		printOtherRoleStatus(stdout, runnerStale)
		return 2
	}
	// Decided from the host, not from what this run wrote, so a rerun after an
	// interrupted or failed run still restarts what that run changed.
	restart := unitsToRestartIn(sinkUnits, []string{sinkUnit}, unitStartedAt, fileModTime)
	restart = append(restart, runnerStale...)
	if err := restartUnits([]string{sinkUnit}, restart, stderr); err != nil {
		return fail(err)
	}
	if len(restart) == 0 {
		fmt.Fprintln(stdout, "nothing changed: the sink was not restarted")
	} else {
		fmt.Fprintln(stdout, "restarted:", strings.Join(restart, " "))
	}
	fmt.Fprintf(stdout, "%-20s %s\n", sinkUnit, unitState(sinkUnit))
	printOtherRoleStatus(stdout, restart)
	if rec.Sink.OwnerKey == "" {
		fmt.Fprintln(stdout, "note: this sink has no recorded owner key, so it updates on the cooldown alone; rejoin it (install --role sink --join) to enable expected updates")
	}
	fmt.Fprintln(stdout, version.Line("allmyram"))
	fmt.Fprintln(stdout, "\nIts log: sudo journalctl -u allmyram-sink")
	return 0
}

// joinSink joins the sink by invite, as allmyram-sink, so no network-facing
// code runs as root. The join writes the sink's own trust.json in its state
// directory and prints the signed trust bundle; root checks that bundle
// against the invite, the sink's name and its host key, never the sink-owned
// trust.json, and returns the owner key it names as an authorized_keys line.
func joinSink(p Plan, stdout, stderr io.Writer) (ownerKey string, err error) {
	fmt.Fprintln(stdout, "== join")
	before, err := readSinkJoinState(sinkStateDir)
	if err != nil {
		return "", err
	}
	const again = "Run allmyram invite --sink on the laptop for a new invite and rerun with --join"
	// fail ends the join without a verified bundle. What it does to the sink
	// follows from whether the join changed anything on disk.
	fail := func(what string) (string, error) {
		after, serr := readSinkJoinState(sinkStateDir)
		if serr != nil {
			after = sinkJoinState{} // unreadable counts as changed
			after.trust = "unreadable"
		}
		if joinFailureOutcome(before, after) == joinKept {
			return "", fmt.Errorf("%s; nothing changed, so the sink keeps its previous join. %s", what, again)
		}
		// join --sink wrote its own trust.json and host certificate, so
		// without this a rerun would see a joined sink and start it with no
		// verified owner key.
		for _, path := range joinLeftovers(sinkStateDir) {
			if rerr := os.Remove(path); rerr != nil {
				fmt.Fprintf(stderr, "warning: %v\n", rerr)
			}
		}
		_ = run("systemctl", "disable", "--quiet", "--now", sinkUnit) // absent on a first install
		s := SinkRecord{Name: p.Name}
		if werr := WriteRecord(RecordPath, p.Record.MergeRole(RoleSink, nil, &s)); werr != nil {
			fmt.Fprintf(stderr, "warning: %v\n", werr)
		}
		return "", fmt.Errorf("%s; the join was undone and the sink is stopped. %s", what, again)
	}

	// The invite goes in on stdin, never as an argument, so ps cannot show it.
	// The fingerprint and progress go to the terminal.
	var bundle bytes.Buffer
	if err := runAs("allmyram-sink", strings.NewReader(p.Invite.String()+"\n"), &bundle, stderr,
		installedAllmyram, "join", "--sink", "--name", p.Name, "--state-dir", sinkStateDir); err != nil {
		return fail(fmt.Sprintf("the join failed (%v)", err))
	}
	pubPath := filepath.Join(sinkStateDir, "host_key.pub")
	pubLine, err := os.ReadFile(pubPath)
	if err != nil {
		return fail(err.Error())
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(pubLine)
	if err != nil {
		return fail(fmt.Sprintf("%s: %v", pubPath, err))
	}
	owner, err := hosttrust.SinkOwnerKey(*p.Invite, bundle.Bytes(), p.Name, pub)
	if err != nil {
		return fail(fmt.Sprintf("the trust bundle was refused (%v)", err))
	}
	fmt.Fprintln(stdout, "joined as", p.Name)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(owner))), nil
}

// sinkJoinState is what a join changes in the sink's state directory: the
// sink's own trust.json and its host certificate, "" when missing.
type sinkJoinState struct{ trust, cert string }

func readSinkJoinState(dir string) (sinkJoinState, error) {
	var s sinkJoinState
	for _, f := range []struct {
		name string
		to   *string
	}{{"trust.json", &s.trust}, {hostCertName, &s.cert}} {
		b, err := os.ReadFile(filepath.Join(dir, f.name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return s, err
		}
		*f.to = string(b)
	}
	return s, nil
}

type joinOutcome int

const (
	// joinKept: a join that failed changed nothing, so the sink's previous
	// join, owner key included, still stands.
	joinKept joinOutcome = iota
	// joinUndone: a join that failed after changing the state leaves a sink
	// that looks joined without a verified owner key; it is taken back.
	joinUndone
)

// joinFailureOutcome says what to do after a join that did not end in a
// verified bundle, from the state before and after it. (A verified join
// records its new owner key and needs no decision.)
func joinFailureOutcome(before, after sinkJoinState) joinOutcome {
	if before == after {
		return joinKept
	}
	return joinUndone
}

// sinkJoined reports whether the sink state in dir holds a join: its trust
// settings and its host certificate.
func sinkJoined(dir string) bool {
	return exists(filepath.Join(dir, "trust.json")) && exists(filepath.Join(dir, hostCertName))
}

// joinLeftovers are the files of a join in the sink's state directory dir,
// which `allmyram join --sink` writes (trust.json, the host certificate and
// the revocations) and which must go when root refuses the join's bundle. The
// host key and tailcat keys stay: a new join reuses them. Only those that
// exist are listed.
func joinLeftovers(dir string) []string {
	var found []string
	for _, name := range []string{"trust.json", hostCertName, "revocations"} {
		if exists(filepath.Join(dir, name)) {
			found = append(found, filepath.Join(dir, name))
		}
	}
	return found
}

// printOtherRoleStatus shows the state of the runner's units this install
// restarted, so a restart of the runner is never left unreported.
func printOtherRoleStatus(stdout io.Writer, restart []string) {
	for _, name := range otherRoleRestarted(restart, runnerUnits) {
		fmt.Fprintf(stdout, "%-20s %s\n", name, unitState(name))
	}
}
