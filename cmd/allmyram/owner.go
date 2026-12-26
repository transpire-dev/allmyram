// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/client"
	"allmyram.org/internal/join"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"
)

// startHoard launches Hoard for the commands that need its ssh-agent. Tests
// replace it, so that none of them launches anything.
var startHoard owner.HoardStarter = owner.StartHoard

// openLaptop opens the laptop whose client config is configPath, or the
// default config when configPath is empty.
func openLaptop(configPath string) (*owner.Laptop, error) {
	if configPath == "" {
		var err error
		if configPath, err = laptopdir.DefaultConfigPath(); err != nil {
			return nil, err
		}
	}
	l, err := owner.Open(configPath)
	if err != nil {
		return nil, err
	}
	l.StartHoard = startHoard
	return l, nil
}

func runInit(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("init", "once on the laptop, to set it up from the owner key: Hoard's, when Hoard has made one, or one held in an ssh-agent and named by --owner-key. It makes the client key and the tailcat key, has the owner key approve the client key and make the first day key (the owner key is asked for two signatures), and writes client.json last. To replace the owner key, after losing it, add --new-owner: every runner is dropped and must rejoin.", stderr)
	configPath := configFlag(fs)
	ownerKey := fs.String("owner-key", "", "the owner key's fingerprint, SHA256:... (ssh-add -l lists them); without it, Hoard's key")
	agentSocket := fs.String("agent-socket", "", "the ssh-agent socket holding the owner key, saved in client.json (default $SSH_AUTH_SOCK, read on each use); needs --owner-key")
	newOwner := fs.Bool("new-owner", false, "replace this laptop's owner key, dropping its runners and revocations")
	asJSON := fs.Bool("json", false, "print the result as one JSON object")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	path := *configPath
	if path == "" {
		var err error
		if path, err = laptopdir.DefaultConfigPath(); err != nil {
			fmt.Fprintf(stderr, "allmyram init: %v\n", err)
			return 1
		}
	}
	opts := owner.InitOptions{
		ConfigPath: path, AgentSocket: *agentSocket, OwnerFingerprint: *ownerKey, NewOwner: *newOwner, StartHoard: startHoard,
	}
	// Hoard is a Mac app. Its socket is known whenever there is a home
	// directory, so that a key named in Hoard's agent starts Hoard too; its
	// key is used only when none is named, which needs it.
	if runtime.GOOS == "darwin" {
		if home, err := os.UserHomeDir(); err == nil {
			opts.HoardSocket = laptopdir.HoardAgentSocket(home)
		} else if *ownerKey == "" {
			fmt.Fprintf(stderr, "allmyram init: %v\n", err)
			return 1
		}
	}
	res, err := owner.Init(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram init: %v\n", err)
		return 1
	}
	if *asJSON {
		out := struct {
			OwnerFingerprint     string   `json:"owner_fingerprint"`
			ClientKeyFingerprint string   `json:"client_key_fingerprint"`
			DroppedRunners       []string `json:"dropped_runners"`
			DroppedSinks         []string `json:"dropped_sinks"`
		}{res.OwnerFingerprint, res.ClientKeyFingerprint, nonNil(res.DroppedRunners), nonNil(res.DroppedSinks)}
		if err := json.NewEncoder(stdout).Encode(out); err != nil {
			fmt.Fprintf(stderr, "allmyram init: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "owner key:  %s\nclient key: %s\n", res.OwnerFingerprint, res.ClientKeyFingerprint)
	if len(res.DroppedRunners) > 0 {
		fmt.Fprintf(stdout, "dropped runners trusted under the old setup; rejoin each with `%s` and `allmyram-warden install --join` (`allmyram install --join` on a Mac): %s\n", laptopdir.Command(path, "invite"), strings.Join(res.DroppedRunners, ", "))
	}
	if len(res.DroppedSinks) > 0 {
		fmt.Fprintf(stdout, "dropped sinks trusted under the old setup; rejoin each with `%s` and "+sinkInstallCommand("NAME")+": %s\n", laptopdir.Command(path, "invite", "--sink"), strings.Join(res.DroppedSinks, ", "))
	}
	return 0
}

// nonNil is s, or an empty slice for nil, so that JSON shows [] and not null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func runInvite(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("invite", "on the laptop to add a runner, or to rejoin one. It prints an invite: a secret to paste into `sudo allmyram-warden install --name NAME --join` on a Linux runner, or `allmyram install --name NAME --join` on a Mac, within 15 minutes. When the runner connects, check that both screens show the same fingerprint, then approve; once it joins, the laptop gives it the sink record, if it holds one, as soon as its service answers. With --sink it invites the sink instead, which collects the runners' telemetry: paste the invite into `sudo allmyram-warden install --role sink --name NAME --join` there (`allmyram install --role sink --name NAME --join` on a Mac), and once it joins the owner key signs a record making it the runners' sink (the owner key may ask you to approve), which goes to every runner, and the laptop sends the sink the runner list once its service answers. It needs a terminal, since nothing else can approve.", stderr)
	configPath := configFlag(fs)
	sink := fs.Bool("sink", false, "invite the sink rather than a runner")
	verbose := verboseFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	role := trust.RoleRunner
	if *sink {
		role = trust.RoleSink
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram invite: %v\n", err)
		return 1
	}
	atTerminal := stdinIsTerminal()
	if !atTerminal {
		return fail(errors.New("needs a terminal: the owner approves the join here, after comparing fingerprints"))
	}
	laptop, err := openLaptop(*configPath)
	if err != nil {
		return fail(err)
	}
	laptop.Warn = stderr
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	opts := owner.InviteOptions{
		Role: role,
		Approve: func(ctx context.Context, p join.Pending) (bool, error) {
			return askApprovalUntil(ctx, stdin, stderr, p)
		},
		AtTerminal: atTerminal,
	}
	if *verbose {
		opts.Log = stderr
	}
	inviting, err := laptop.StartInvite(ctx, opts)
	if err != nil {
		return fail(err)
	}
	fmt.Fprint(stdout, inviteOutput(*sink, inviting.Invite))
	fmt.Fprintf(stderr, "waiting for the %s to connect...\n", role)
	p, err := inviting.Wait(ctx)
	code := reportInvite(*configPath, p, err, stdout, stderr)
	if *sink && code == 0 {
		code = reportSinkSet(inviting.SinkPush, inviting.SinkErr, stdout, stderr)
		// Only the runners' sink is sent the runner list, which this one is
		// only if setting it worked.
		if inviting.SinkErr == nil {
			fmt.Fprintln(stderr, "waiting for the sink's service to take the runner list...")
			code = max(code, reportSinkSync(laptop.SyncNewSink(ctx), stdout, stderr))
		}
	}
	// A runner is given the sink record once its service answers, so the
	// sink can collect from it before the laptop next connects to it.
	if !*sink && code == 0 {
		held, err := laptop.HoldsSinkRecord()
		if err != nil {
			fmt.Fprintf(stderr, "allmyram invite: warning: reading the sink record: %v\n", err)
		} else if held {
			fmt.Fprintln(stderr, "waiting for the runner's service to take the sink record...")
			code = max(code, reportRunnerSinkRecord(laptop.GiveNewRunnerSinkRecord(ctx, p.Name), stdout, stderr))
		}
	}
	return code
}

// reportRunnerSinkRecord says whether a newly joined runner took the sink
// record, and returns invite's exit status for that step: 0 either way,
// since the runner has joined and gets the record the next time the laptop
// connects to it, which err says.
func reportRunnerSinkRecord(err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "allmyram invite: warning: %v\n", err)
		return 0
	}
	fmt.Fprintln(stdout, "gave the runner the sink record")
	return 0
}

// reportSinkSync says whether a newly joined sink took the runner list, and
// returns invite's exit status for that step: 0 either way, since the sink
// has joined and is the runners' sink, and `allmyram sync-sink`, which err
// names, sends the list later.
func reportSinkSync(err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "allmyram invite: warning: %v\n", err)
		return 0
	}
	fmt.Fprintln(stdout, "sent the sink the runner list")
	return 0
}

// reportSinkSet says how making a newly recorded sink the runners' sink
// went, and returns invite's exit status: 1 if it failed, even when the join
// itself ended well enough to exit 0.
func reportSinkSet(rep owner.PushReport, sinkErr error, stdout, stderr io.Writer) int {
	if sinkErr != nil {
		fmt.Fprintf(stderr, "allmyram invite: %v\n", sinkErr)
		return 1
	}
	printSinkPush(stdout, stderr, "invite", rep)
	return 0
}

// reportInvite says how an invite ended and returns invite's exit status. A
// lost acknowledgement still exits 0: the member is recorded on the laptop,
// and Wait's error says so and that the member may not have heard back.
func reportInvite(configPath string, p join.Pending, err error, stdout, stderr io.Writer) int {
	sink := p.Role == trust.RoleSink
	switch {
	case err == nil && sink:
		fmt.Fprintf(stdout, "sink %s joined\n", p.Name)
		return 0
	case err == nil:
		fmt.Fprintf(stdout, "%s joined\n", p.Name)
		return 0
	case errors.Is(err, join.ErrAckLost) && sink:
		fmt.Fprintf(stderr, "allmyram invite: %v\nIf the install on %s did not finish, run `%s` and %s again.\n", err, p.Name, laptopdir.Command(configPath, "invite", "--sink"), sinkInstallCommand(p.Name))
		return 0
	case errors.Is(err, join.ErrAckLost):
		fmt.Fprintf(stderr, "allmyram invite: %v\nIf allmyram-warden install on %s did not finish, run `%s` and `allmyram-warden install --join` again. On a Mac, `allmyram install --join` takes the place of allmyram-warden install.\n", err, p.Name, laptopdir.Command(configPath, "invite"))
		return 0
	default:
		fmt.Fprintf(stderr, "allmyram invite: %v\n", err)
		return 1
	}
}

// askApprovalUntil is askApproval, given up when ctx ends: a read from a
// terminal cannot be interrupted, so it runs on its own.
func askApprovalUntil(ctx context.Context, stdin io.Reader, stderr io.Writer, p join.Pending) (bool, error) {
	type answer struct {
		ok  bool
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		ok, err := askApproval(stdin, stderr, p.Role, p.Name, p.Replacement, p.Fingerprint)
		ch <- answer{ok, err}
	}()
	select {
	case a := <-ch:
		return a.ok, a.err
	case <-ctx.Done():
		fmt.Fprintln(stderr)
		return false, ctx.Err()
	}
}

// askApproval asks the owner to approve a member in role and reads the
// answer, one line. Only y or yes approves.
func askApproval(stdin io.Reader, stderr io.Writer, role trust.Role, name string, replacement bool, fingerprint string) (bool, error) {
	kind := "new " + string(role)
	if replacement {
		kind = "replacement for " + name
	}
	fmt.Fprintf(stderr, "Approve %s (%s), fingerprint %s? [y/N] ", name, kind, fingerprint)
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

func runInfo(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("info", "to see the laptop's state: the owner key and whether the ssh-agent offers it, the client key and its approval, how long the day key and client certificate have left, each runner's and sink's host-certificate expiry as last seen, and how many revocations it holds. It never prompts.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	laptop, err := openLaptop(*configPath)
	if err == nil {
		var info owner.Info
		if info, err = laptop.Info(context.Background()); err == nil {
			printInfo(stdout, info, *configPath, time.Now())
			return 0
		}
	}
	fmt.Fprintf(stderr, "allmyram info: %v\n", err)
	return 1
}

// printInfo writes info as one line per item.
func printInfo(w io.Writer, info owner.Info, configPath string, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 0, 1, ' ', 0)
	fmt.Fprintf(tw, "allmyram:\t%s\n", version.Summary())
	fmt.Fprintf(tw, "owner key:\t%s\n", info.OwnerFingerprint)
	switch {
	case errors.Is(info.AgentErr, owner.ErrHoardNotRunning):
		// A failed launch wraps its error after ErrHoardNotRunning's text.
		if cause, ok := strings.CutPrefix(info.AgentErr.Error(), owner.ErrHoardNotRunning.Error()+": "); ok {
			fmt.Fprintf(tw, "agent:\tHoard isn't running, and starting it failed: %s\n", cause)
		} else {
			fmt.Fprintf(tw, "agent:\tHoard isn't running\n")
		}
	case errors.Is(info.AgentErr, owner.ErrHoardCanNotUseKey), errors.Is(info.AgentErr, owner.ErrHoardAgentSilent):
		fmt.Fprintf(tw, "agent:\t%v\n", info.AgentErr)
	case info.AgentErr != nil:
		fmt.Fprintf(tw, "agent:\tcannot be reached: %v\n", info.AgentErr)
	case info.OwnerInAgent:
		fmt.Fprintf(tw, "agent:\toffers the owner key\n")
	case info.OwnerAgentIsHoard:
		fmt.Fprintf(tw, "agent:\tHoard does not offer the owner key: it is lost (make a new one in Hoard's Settings)\n")
	default:
		fmt.Fprintf(tw, "agent:\tdoes not offer the owner key (if it is lost, run `%s`, adding --agent-socket if that agent isn't $SSH_AUTH_SOCK's)\n", laptopdir.Command(configPath, "init", "--new-owner", "--owner-key", "SHA256:..."))
	}
	approval := "approval valid"
	if !info.ApprovalOK {
		approval = "approval does not verify under owner.pub"
	}
	revoked := "not revoked"
	if info.ClientKeyRevoked {
		revoked = "REVOKED: run `" + laptopdir.Command(configPath, "rotate-client-key") + "`"
	}
	fmt.Fprintf(tw, "client key:\t%s (%s, %s)\n", info.ClientKeyFingerprint, approval, revoked)
	fmt.Fprintf(tw, "day key:\t%s\n", describeExpiry(info.DayKeyExpires, now))
	fmt.Fprintf(tw, "client cert:\t%s\n", describeExpiry(info.ClientCertExpires, now))
	// A sink's certificate gets a hint when it is close to ending: the
	// laptop reaches a sink far less often than it reaches the runners, so
	// it is the one likely to lapse.
	printMembers := func(kind string, members []owner.MemberInfo, hint bool) {
		for _, m := range members {
			if m.HostCertExpires.IsZero() {
				fmt.Fprintf(tw, "%s %s:\thost certificate not seen yet\n", kind, m.Name)
				continue
			}
			line := "host certificate " + describeExpiry(m.HostCertExpires, now)
			switch left := m.HostCertExpires.Sub(now); {
			case !hint:
			case left <= 0:
				line += fmt.Sprintf("; run `%s`", laptopdir.Command(configPath, "renew", m.Name))
			case left < client.HostRenewBefore:
				line += fmt.Sprintf("; `%s` renews it now", laptopdir.Command(configPath, "renew", m.Name))
			}
			fmt.Fprintf(tw, "%s %s:\t%s\n", kind, m.Name, line)
		}
	}
	printMembers("runner", info.Runners, false)
	printMembers("sink", info.Sinks, true)
	fmt.Fprintf(tw, "revocations:\t%d\n", info.Revocations)
	switch {
	case info.NTPOff:
		fmt.Fprintf(tw, "laptop clock:\tnot measured (client.json's ntp_server is off)\n")
	case !info.LaptopClockFailedAt.IsZero():
		fmt.Fprintf(tw, "laptop clock:\tlast check failed at %s (no NTP answer)\n", info.LaptopClockFailedAt.Local().Format("2006-01-02 15:04 MST"))
	case info.LaptopClock.Kind == skew.Unknown:
		fmt.Fprintf(tw, "laptop clock:\tnot measured (no disagreement seen)\n")
	default:
		fmt.Fprintf(tw, "laptop clock:\t%s at %s\n", info.LaptopClock, info.LaptopClock.At.Local().Format("2006-01-02 15:04 MST"))
	}
	tw.Flush()
}

// describeExpiry says when a certificate ends and how long it has left.
func describeExpiry(end, now time.Time) string {
	if end.IsZero() {
		return "none"
	}
	when := end.Local().Format("2006-01-02 15:04 MST")
	left := end.Sub(now)
	switch {
	case left <= 0:
		return "ended " + when + " (expired)"
	case left >= 48*time.Hour:
		return fmt.Sprintf("ends %s (%dd%dh left)", when, int(left/(24*time.Hour)), int(left%(24*time.Hour)/time.Hour))
	default:
		return fmt.Sprintf("ends %s (%dh%dm left)", when, int(left/time.Hour), int(left%time.Hour/time.Minute))
	}
}

func runRenewDayKey(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("renew-day-key", "to get a new day key from the owner key now (the owner key may ask you to approve), whatever is left of the current one, for instance before leaving agents running overnight.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	laptop, err := openLaptop(*configPath)
	if err == nil {
		err = laptop.RenewDayKey(context.Background())
	}
	if err != nil {
		fmt.Fprintf(stderr, "allmyram renew-day-key: %v\n", err)
		return 1
	}
	// The day key alone, read from its files: nothing else the laptop
	// holds can stop its end being said.
	day, err := laptop.CurrentDayKey()
	var end time.Time
	if err == nil {
		end = time.Unix(int64(day.Cert.ValidBefore), 0)
	}
	return sayRenewed(stdout, stderr, end, err)
}

// sayRenewed says a renewal that worked, with the new day key's end, read
// back as end or failing with readErr. The exit status is 0 either way: it
// says whether the renewal worked, which Hoard goes by, and a read back
// that fails is only a warning.
func sayRenewed(stdout, stderr io.Writer, end time.Time, readErr error) int {
	if readErr != nil {
		fmt.Fprintln(stdout, "day key: renewed")
		fmt.Fprintf(stderr, "allmyram renew-day-key: warning: the new day key's end could not be read: %v\n", readErr)
		return 0
	}
	fmt.Fprintf(stdout, "day key: %s\n", describeExpiry(end, time.Now()))
	return 0
}

func runRenew(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("renew", "NAME", "when a runner's or the sink's host certificate has expired, after a long time unused: it connects anyway, checking everything but the expiry, and sends it a new 30-day certificate. A certificate with time left renews itself whenever the laptop connects.", stderr)
	configPath := configFlag(fs)
	operands, code, ok := parseFlagsWithArgs(fs, args, 1)
	if !ok {
		return code
	}
	name := operands[0]
	laptop, err := openLaptop(*configPath)
	if err == nil {
		err = laptop.Renew(context.Background(), name)
	}
	if err != nil {
		fmt.Fprintf(stderr, "allmyram renew: %s: %v\n", name, err)
		return 1
	}
	fmt.Fprintf(stdout, "sent %s a new host certificate\n", name)
	return 0
}

func runRevoke(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("revoke", "KEY", "to revoke a client key for good: the owner key signs the revocation (the owner key may ask you to approve) and it goes to every runner and the sink. KEY is a .pub file or an authorized-key line (quote it). Runners not reached get it on the laptop's next connection; run revoke again to retry them now. To replace this laptop's own key, use rotate-client-key.", stderr)
	configPath := configFlag(fs)
	operands, code, ok := parseFlagsWithArgs(fs, args, 1)
	if !ok {
		return code
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram revoke: %v\n", err)
		return 1
	}
	key, err := parseRevokeKey(operands[0])
	if err != nil {
		return fail(err)
	}
	laptop, err := openLaptop(*configPath)
	if err != nil {
		return fail(err)
	}
	laptop.Warn = stderr
	rep, err := laptop.Revoke(context.Background(), key)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "revoked %s\n", ssh.FingerprintSHA256(key))
	printPushReport(stdout, stderr, "revoke", rep)
	return 0
}

// parseRevokeKey reads the key to revoke from arg: an authorized-key line, or
// else a file holding one.
func parseRevokeKey(arg string) (ssh.PublicKey, error) {
	if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(arg)); err == nil {
		return k, nil
	}
	b, err := os.ReadFile(arg)
	if err != nil {
		return nil, fmt.Errorf("%q is neither a public key line nor a readable .pub file: %w", arg, err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", arg, err)
	}
	return k, nil
}

// printPushReport says which runners a revocation reached and, on stderr,
// which it did not and why, and which reached runners did not take the sink
// record.
func printPushReport(stdout, stderr io.Writer, cmd string, rep owner.PushReport) {
	if printReached(stdout, stderr, cmd, rep) {
		fmt.Fprintf(stderr, "allmyram %s: runners not reached still admit the revoked key while its certificate lasts; they get the revocation on the next connection\n", cmd)
	}
}

// printSinkPush says which runners a new sink record (from cmd) reached
// and, on stderr, which it did not and why.
func printSinkPush(stdout, stderr io.Writer, cmd string, rep owner.PushReport) {
	if printReached(stdout, stderr, cmd, rep) {
		fmt.Fprintf(stderr, "allmyram %s: runners not reached keep their old sink until the laptop next connects to them\n", cmd)
	}
}

// printReached is what printPushReport and printSinkPush share: the runners
// reached, those that did not take the sink record, and those not reached.
// It reports whether any were not reached.
func printReached(stdout, stderr io.Writer, cmd string, rep owner.PushReport) bool {
	if len(rep.Reached) > 0 {
		fmt.Fprintf(stdout, "reached: %s\n", strings.Join(rep.Reached, ", "))
	}
	for _, name := range slices.Sorted(maps.Keys(rep.SinkRecordFailed)) {
		fmt.Fprintf(stderr, "allmyram %s: warning: %s did not take the sink record, and gets it on the next connection: %v\n", cmd, name, rep.SinkRecordFailed[name])
	}
	for _, name := range slices.Sorted(maps.Keys(rep.NotReached)) {
		fmt.Fprintf(stderr, "allmyram %s: not reached: %s: %v\n", cmd, name, rep.NotReached[name])
	}
	return len(rep.NotReached) > 0
}

func runRotateClientKey(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("rotate-client-key", "when this laptop's client key may have been copied, or the laptop finds it revoked: it makes a new key, has the owner key approve it, switches to it, then has the owner key revoke the old key and sends the revocation to every runner (two signatures, three if the day key is renewed too). The new key works at once on every runner.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	laptop, err := openLaptop(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram rotate-client-key: %v\n", err)
		return 1
	}
	laptop.Warn = stderr
	rep, err := laptop.RotateClientKey(context.Background(), stdinIsTerminal())
	if err != nil {
		// A *owner.RotateRevokeError says how to revoke the old key later.
		fmt.Fprintf(stderr, "allmyram rotate-client-key: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "replaced the client key and revoked the old one")
	printPushReport(stdout, stderr, "rotate-client-key", rep)
	return 0
}

func runRemove(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("remove", "NAME", "to stop trusting and using a runner or a sink: it is dropped from client.json. Nothing changes on a runner, which keeps admitting this laptop's key; to retire the machine, uninstall allmyram there too. The sink is sent the runners left, which may need the owner key's approval to renew the day key. Removing the runners' sink first has the owner key sign a record saying there is no sink (the owner key may ask you to approve), which goes to every runner, so they stop keeping telemetry.", stderr)
	configPath := configFlag(fs)
	operands, code, ok := parseFlagsWithArgs(fs, args, 1)
	if !ok {
		return code
	}
	name := operands[0]
	laptop, err := openLaptop(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram remove: %v\n", err)
		return 1
	}
	laptop.Warn = stderr
	cfg, err := laptop.Dir.ReadConfig()
	if err != nil {
		fmt.Fprintf(stderr, "allmyram remove: %v\n", err)
		return 1
	}
	_, isSink := cfg.Sinks[name]
	rep, err := laptop.Remove(context.Background(), name)
	if err != nil {
		if rep != nil {
			printSinkPush(stdout, stderr, "remove", *rep)
		}
		fmt.Fprintf(stderr, "allmyram remove: %v\n", err)
		return 1
	}
	switch {
	case rep != nil:
		fmt.Fprintf(stdout, "removed sink %s; the runners now have no sink\n", name)
		printSinkPush(stdout, stderr, "remove", *rep)
	case isSink:
		fmt.Fprintf(stdout, "removed sink %s\n", name)
	default:
		fmt.Fprintf(stdout, "removed %s\n", name)
	}
	return 0
}

func runSyncSink(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("sync-sink", "to send the runners' sink (the one the laptop's sink record names) the list of runners it collects telemetry from, when a join or remove could not reach it, and the laptop's revocations, when a revoke could not; it also renews the sink's host certificate when it has under 10 days left. Every runner join and removal sends the list by itself, and every revoke the revocations.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	laptop, err := openLaptop(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram sync-sink: %v\n", err)
		return 1
	}
	laptop.Warn = stderr
	name, err := laptop.CurrentSink()
	if err == nil && name == "" {
		fmt.Fprintln(stdout, "no sink to send the runner list to: the laptop's sink record names none in client.json")
		return 0
	}
	if err == nil {
		err = laptop.SyncSink(context.Background())
	}
	if err != nil {
		fmt.Fprintf(stderr, "allmyram sync-sink: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "sent the sink the runner list")
	return 0
}

// inviteOutput is what invite prints before it waits: the invite and where
// to paste it.
func inviteOutput(sink bool, invite join.Invite) string {
	if sink {
		return fmt.Sprintf("invite (a secret until it is used; paste it into %s on the sink within %s):\n%s\n", sinkInstallCommand("NAME"), owner.InviteWait, invite)
	}
	return fmt.Sprintf("invite (a secret until it is used; paste it into allmyram-warden install --join on the runner, or allmyram install --join on a Mac, within %s):\n%s\n", owner.InviteWait, invite)
}
