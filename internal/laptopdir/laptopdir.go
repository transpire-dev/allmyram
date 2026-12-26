// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package laptopdir is the layout of the laptop's files: client.json and the
// keys, certificates and trust state kept beside it, and the locks that keep
// two allmyram processes from overwriting each other's changes.
package laptopdir

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/renameio/v2"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/trust"
)

// File names beside client.json.
const (
	OwnerPubFile    = "owner.pub"
	ClientKeyFile   = "client"
	ClientCertFile  = "client-cert.pub"
	ApprovalFile    = "client-approval"
	DayKeyFile      = "day-key"
	DayCertFile     = "day-key-cert.pub"
	RevocationsFile = "revocations"
	HostExpiryFile  = "host-expiry.json"
	TailcatKeyFile  = "tailcat.json"
	// SinkRecordFile is the newest owner-signed sink record the laptop has
	// signed or seen.
	SinkRecordFile = "sink-record"
	// ClockOffsetFile caches the laptop's last NTP measurement of its own
	// clock (see skew.LaptopOffset).
	ClockOffsetFile = "clock-offset.json"
	// SinkRenewTriedFile holds when the laptop last dialled the sink to
	// renew its host certificate on its own (see
	// owner.Laptop.RenewSinkCertIfDue), as unix seconds.
	SinkRenewTriedFile = "sink-renew-tried"

	DayKeyLock      = "day-key.lock"
	RevocationsLock = "revocations.lock"
	ConfigLock      = "client.json.lock"
	HostExpiryLock  = "host-expiry.json.lock"
	SinkRecordLock  = "sink-record.lock"
)

// A process that holds more than one of the locks at once takes them in this
// order, so two processes never each hold one the other waits for:
// RevocationsLock, then DayKeyLock, then ConfigLock, then SinkRecordLock. A
// join holds the revocations lock while it renews the day key and names the
// runner in client.json; init holds the first two while it sets the laptop
// up, removes the sink record and writes client.json. Nothing holds
// SinkRecordLock while taking another lock. HostExpiryLock is never held
// with another.

// RunnerEntry is one runner in client.json.
type RunnerEntry struct {
	// Address (address) is the runner's tailcat address. It is a secret.
	// The runner's host certificate must name the runner as it is named here.
	Address string `json:"address"`
	// HostKey (host_key) is the runner's host key as an authorized-key
	// line. Its host certificate must certify this key.
	HostKey string `json:"host_key"`
}

// SinkEntry is one sink in client.json.
type SinkEntry struct {
	// Address (address) is the sink's tailcat address. It is a secret.
	// The sink's host certificate must name the sink as it is named here.
	Address string `json:"address"`
	// HostKey (host_key) is the sink's host key as an authorized-key line.
	// Its host certificate must certify this key.
	HostKey string `json:"host_key"`
	// ClientNodeKey (client_node_key) is the sink's lasting tailcat client
	// key ("nodekey:..."), which it dials runners with.
	ClientNodeKey string `json:"client_node_key"`
}

// Config is client.json. Paths left empty default to files beside it. A
// name is a runner's or a sink's, never both; AddRunner and AddSink keep it
// so.
type Config struct {
	Runners          map[string]RunnerEntry `json:"runners"`
	Sinks            map[string]SinkEntry   `json:"sinks,omitempty"`
	OwnerPublicKey   string                 `json:"owner_public_key,omitempty"`   // default owner.pub
	OwnerAgentSocket string                 `json:"owner_agent_socket,omitempty"` // default $SSH_AUTH_SOCK
	ClientKey        string                 `json:"client_key,omitempty"`         // default client
	ClientCert       string                 `json:"client_cert,omitempty"`        // default client-cert.pub
	TailcatKey       string                 `json:"tailcat_key,omitempty"`        // default tailcat.json
	// NTPServer (ntp_server) is the NTP server the laptop asks about its own
	// clock when it disagrees with a runner's: "" for skew.DefaultNTPServer
	// (pool.ntp.org, from the NTP Pool project), "off" to never ask.
	NTPServer string `json:"ntp_server,omitempty"`
}

// AddRunner records runner name, replacing a runner of that name. It refuses
// a name a sink has.
func (c *Config) AddRunner(name string, e RunnerEntry) error {
	if _, ok := c.Sinks[name]; ok {
		return fmt.Errorf("%q is a sink; a runner needs another name", name)
	}
	if c.Runners == nil {
		c.Runners = map[string]RunnerEntry{}
	}
	c.Runners[name] = e
	return nil
}

// AddSink records sink name, replacing a sink of that name. It refuses a
// name a runner has.
func (c *Config) AddSink(name string, e SinkEntry) error {
	if _, ok := c.Runners[name]; ok {
		return fmt.Errorf("%q is a runner; a sink needs another name", name)
	}
	if c.Sinks == nil {
		c.Sinks = map[string]SinkEntry{}
	}
	c.Sinks[name] = e
	return nil
}

// DefaultConfigPath is ~/.config/allmyram/client.json.
func DefaultConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "allmyram", "client.json"), nil
}

// HoardAgentSocket is where the Hoard app's ssh-agent listens for the user
// whose home directory is home.
func HoardAgentSocket(home string) string {
	return filepath.Join(home, "Library", "Application Support", "Hoard", "agent.sock")
}

// Command is the command line to tell the user to run on the laptop: allmyram
// with subcommand sub and operands args, each quoted for the shell. It carries
// --config PATH, placed after sub because flags must come before operands,
// when configPath is a config other than the default, so that a command
// copied from a hint acts on the config the hint came from. An empty
// configPath means the default. A relative configPath is made absolute by
// putting the working directory before it, as the hint may be pasted from
// another directory. The path is not cleaned, since a ".." after a symlink
// names another directory than the one the cleaned path does; a path with a
// ".." in it is therefore never taken for the default config. Two names for
// one file (a symlink) count as different configs, which only makes the hint
// longer.
func Command(configPath, sub string, args ...string) string {
	words := []string{"allmyram", sub}
	if p := nonDefaultConfig(configPath); p != "" {
		words = append(words, "--config", ShellWord(p))
	}
	for _, a := range args {
		words = append(words, ShellWord(a))
	}
	return strings.Join(words, " ")
}

// nonDefaultConfig is configPath as an absolute path, or "" when it is empty
// or names the default config.
func nonDefaultConfig(configPath string) string {
	if configPath == "" {
		return ""
	}
	abs := configPath
	if !filepath.IsAbs(abs) {
		cwd, err := os.Getwd()
		if err != nil {
			return configPath
		}
		abs = cwd + string(filepath.Separator) + abs
	}
	hasDotDot := slices.Contains(strings.Split(filepath.ToSlash(abs), "/"), "..")
	if def, err := DefaultConfigPath(); err == nil && !hasDotDot && filepath.Clean(abs) == filepath.Clean(def) {
		return ""
	}
	return abs
}

// shellSafe matches a word no shell changes. "=" may not lead: zsh expands
// "=cmd" to cmd's path.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+:,./-][A-Za-z0-9_@%+=:,./-]*$`)

// ShellWord is s as a shell word for a command the user is told to run: bare
// when it needs no quoting, single-quoted otherwise.
func ShellWord(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// WriteSecret replaces the file at path with data, atomically, mode 0600
// whatever the mode of the file it replaces. (renameio.WriteFile keeps an
// existing file's mode, even with WithStaticPermissions.)
func WriteSecret(path string, data []byte) error {
	f, err := renameio.NewPendingFile(path, renameio.WithTempDir(filepath.Dir(path)), renameio.WithStaticPermissions(0o600))
	if err != nil {
		return err
	}
	defer f.Cleanup()
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.CloseAtomicallyReplace()
}

// CheckPrivate refuses a secret file that others may read.
func CheckPrivate(path, what string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; it holds %s, so it must be 0600 (chmod 600 it)", path, info.Mode().Perm(), what)
	}
	return nil
}

// DefaultsBeside returns a function that resolves a configured path, or the
// default name in the config file's directory when it is empty.
func DefaultsBeside(configPath string) func(p, def string) string {
	return func(p, def string) string {
		if p == "" {
			return filepath.Join(filepath.Dir(configPath), def)
		}
		return p
	}
}

// ReadConfig reads client.json, refusing unknown fields and a file others
// may read.
func ReadConfig(path string) (Config, error) {
	if err := CheckPrivate(path, "runner addresses, which are secrets"); err != nil {
		return Config{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Dir is the directory holding client.json and the laptop's other files.
type Dir struct {
	ConfigPath string // client.json
	Path       string // its directory
}

// Open returns the laptop directory that holds the config at configPath,
// refusing one that others may enter.
func Open(configPath string) (Dir, error) {
	d := Dir{ConfigPath: configPath, Path: filepath.Dir(configPath)}
	info, err := os.Stat(d.Path)
	if err != nil {
		return Dir{}, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return Dir{}, fmt.Errorf("%s has mode %04o; it holds the laptop's keys, so it must be 0700 (chmod 700 it)", d.Path, info.Mode().Perm())
	}
	return d, nil
}

// File is the path of the named file in the directory.
func (d Dir) File(name string) string { return filepath.Join(d.Path, name) }

// ReadConfig reads client.json.
func (d Dir) ReadConfig() (Config, error) { return ReadConfig(d.ConfigPath) }

// UpdateConfig rereads client.json under its lock (a missing file is an empty
// config), applies f, and writes the result 0600, replacing the file whole.
func (d Dir) UpdateConfig(f func(*Config) error) error {
	unlock, err := filelock.Lock(d.File(ConfigLock))
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := d.ReadConfig()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := f(&cfg); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return WriteSecret(d.ConfigPath, append(data, '\n'))
}

// OwnerPub reads the owner's public key (owner_public_key, default owner.pub).
func (d Dir) OwnerPub() (ssh.PublicKey, error) {
	cfg, err := d.ReadConfig()
	if err != nil {
		return nil, err
	}
	path := DefaultsBeside(d.ConfigPath)(cfg.OwnerPublicKey, OwnerPubFile)
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		// client.json is there, so plain init would refuse: the laptop has
		// an owner, whose key is in Hoard or in another agent.
		return nil, fmt.Errorf("this laptop's owner key file %s is missing (%w); put it back, or replace the owner key with `%s` (adding --owner-key SHA256:... and --agent-socket SOCKET for a key in another ssh-agent), which drops every runner and sink", path, err, Command(d.ConfigPath, "init", "--new-owner"))
	}
	if err != nil {
		return nil, err
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := trust.CheckOwnerKeyType(k); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// Revocations reads the saved revocations, verifying each under the owner
// key. A missing file is an empty set.
func (d Dir) Revocations() (*trust.Revocations, error) {
	owner, err := d.OwnerPub()
	if err != nil {
		return nil, err
	}
	return d.revocations(owner)
}

func (d Dir) revocations(owner ssh.PublicKey) (*trust.Revocations, error) {
	b, err := os.ReadFile(d.File(RevocationsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return trust.NewRevocations(owner), nil
	}
	if err != nil {
		return nil, err
	}
	return trust.ParseRevocations(owner, b)
}

// UpdateRevocations rereads the revocations under their lock, applies f, and
// saves the result 0600.
func (d Dir) UpdateRevocations(f func(*trust.Revocations) error) error {
	h, err := d.LockRevocations()
	if err != nil {
		return err
	}
	defer h.Unlock()
	revs, err := h.Read()
	if err != nil {
		return err
	}
	if err := f(revs); err != nil {
		return err
	}
	return h.Write(revs)
}

// RevocationsReset holds the revocations lock for init, which runs before
// owner.pub exists or while it is being replaced, and so cannot read the
// revocations as a RevocationsHandle does.
type RevocationsReset struct {
	d      Dir
	unlock func()
}

// ErrDayKeyBusy is LockDayKey's error when its ctx ended while another
// process held the day key lock. The error also wraps ctx's, but says only
// this: nothing else was tried.
var ErrDayKeyBusy = errors.New("the day key is in use by another allmyram process, which may be waiting for you to approve a signature")

// dayKeyBusy is ErrDayKeyBusy with the ctx error that ended the wait.
type dayKeyBusy struct{ ctxErr error }

func (e dayKeyBusy) Error() string   { return ErrDayKeyBusy.Error() }
func (e dayKeyBusy) Unwrap() []error { return []error{ErrDayKeyBusy, e.ctxErr} }

// DayKeyProblem says why a command could not use the day key, when only a
// new day key (`allmyram renew-day-key`) mends it. serve reports it as
// day_key_problem, so Hoard can offer the renewal without reading the
// error's words, which are for a terminal.
type DayKeyProblem string

const (
	// DayKeyEnded: the day key, or the client certificate it signed, has ended.
	DayKeyEnded DayKeyProblem = "ended"
	// NoDayKey: the laptop has no day key yet.
	NoDayKey DayKeyProblem = "missing"
	// DayKeyBroken: the day key's files can't be used as they are.
	DayKeyBroken DayKeyProblem = "broken"
)

// DayKeyError is an error that says text, for a person at a terminal, and
// carries problem for DayKeyProblemOf.
func DayKeyError(problem DayKeyProblem, text string) error { return dayKeyError{problem, text} }

type dayKeyError struct {
	problem DayKeyProblem
	text    string
}

func (e dayKeyError) Error() string                { return e.text }
func (e dayKeyError) DayKeyProblem() DayKeyProblem { return e.problem }

// DayKeyProblemOf is the day key problem anywhere in err's chain: an error
// with a DayKeyProblem method, as DayKeyError makes. "" when there is none.
func DayKeyProblemOf(err error) DayKeyProblem {
	var p interface{ DayKeyProblem() DayKeyProblem }
	if errors.As(err, &p) {
		return p.DayKeyProblem()
	}
	return ""
}

// dayKeyLockPoll is how often LockDayKey tries the lock again.
const dayKeyLockPoll = 50 * time.Millisecond

// LockDayKey takes DayKeyLock, as filelock.Lock does, but gives up when ctx
// ends: another allmyram process holds that lock while the owner key's agent
// waits for the owner to approve a signature, which may sit unanswered. It
// is for callers that never prompt and must keep their caller's deadline,
// such as a sink query; the others wait with filelock.Lock. Call unlock to
// release it.
func (d Dir) LockDayKey(ctx context.Context) (unlock func(), err error) {
	path := d.File(DayKeyLock)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	tick := time.NewTicker(dayKeyLockPoll)
	defer tick.Stop()
	for {
		// Non-blocking, so the wait can end with ctx: the flock interface
		// has no timeout.
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return func() { f.Close() }, nil // closing releases the flock
		case err != unix.EWOULDBLOCK && err != unix.EINTR:
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, dayKeyBusy{ctx.Err()}
		case <-tick.C:
		}
	}
}

// LockRevocationsForReset takes the revocations lock without reading
// owner.pub. Call Unlock when done.
func (d Dir) LockRevocationsForReset() (*RevocationsReset, error) {
	unlock, err := filelock.Lock(d.File(RevocationsLock))
	if err != nil {
		return nil, err
	}
	return &RevocationsReset{d: d, unlock: unlock}, nil
}

// Remove deletes the saved revocations. A new owner key needs this: it could
// not verify the old owner's revocations.
func (r *RevocationsReset) Remove() error {
	if err := os.Remove(r.d.File(RevocationsFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Unlock releases the lock.
func (r *RevocationsReset) Unlock() { r.unlock() }

// RevocationsHandle holds the revocations lock, for a change that must keep
// it across steps UpdateRevocations cannot wrap (a join holds it from Finish
// until client.json names the runner).
type RevocationsHandle struct {
	d      Dir
	owner  ssh.PublicKey
	unlock func()
}

// LockRevocations takes the revocations lock. Call Unlock when done.
func (d Dir) LockRevocations() (*RevocationsHandle, error) {
	owner, err := d.OwnerPub()
	if err != nil {
		return nil, err
	}
	unlock, err := filelock.Lock(d.File(RevocationsLock))
	if err != nil {
		return nil, err
	}
	return &RevocationsHandle{d: d, owner: owner, unlock: unlock}, nil
}

// Read reads the saved revocations, verifying each under the owner key. A
// missing file is an empty set.
func (h *RevocationsHandle) Read() (*trust.Revocations, error) {
	return h.d.revocations(h.owner)
}

// Write saves revs 0600, replacing the file whole. revs must be under the
// owner key the handle was opened with, or owner.pub could not read it back.
func (h *RevocationsHandle) Write(revs *trust.Revocations) error {
	if !bytes.Equal(revs.Owner().Marshal(), h.owner.Marshal()) {
		return errors.New("laptopdir: the revocations are under another owner key than owner.pub")
	}
	return WriteSecret(h.d.File(RevocationsFile), revs.Marshal())
}

// Unlock releases the lock.
func (h *RevocationsHandle) Unlock() { h.unlock() }

// ReadSinkRecord reads the saved sink record and verifies it under owner. A
// missing file means the laptop holds none: nil, nil.
func (d Dir) ReadSinkRecord(owner ssh.PublicKey) (*trust.SinkRecord, error) {
	path := d.File(SinkRecordFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec, err := trust.ParseSinkRecord(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := rec.Verify(owner); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &rec, nil
}

// UpdateSinkRecord rereads the sink record under its lock and passes it to
// f: nil when there is none, and also when the file cannot be read or does
// not verify under owner, so that a damaged file is replaced rather than
// kept. The record f returns, unless nil, is saved 0600.
func (d Dir) UpdateSinkRecord(owner ssh.PublicKey, f func(held *trust.SinkRecord) (*trust.SinkRecord, error)) error {
	unlock, err := filelock.Lock(d.File(SinkRecordLock))
	if err != nil {
		return err
	}
	defer unlock()
	held, err := d.ReadSinkRecord(owner)
	if err != nil {
		held = nil
	}
	rec, err := f(held)
	if err != nil || rec == nil {
		return err
	}
	return WriteSecret(d.File(SinkRecordFile), rec.Marshal())
}

// RemoveSinkRecord deletes the saved sink record, under its lock. A missing
// file is no error.
func (d Dir) RemoveSinkRecord() error {
	unlock, err := filelock.Lock(d.File(SinkRecordLock))
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Remove(d.File(SinkRecordFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// AgentSocket is the ssh-agent socket that holds the owner key:
// owner_agent_socket in client.json, else $SSH_AUTH_SOCK.
func (d Dir) AgentSocket() (string, error) {
	cfg, err := d.ReadConfig()
	if err != nil {
		return "", err
	}
	if cfg.OwnerAgentSocket != "" {
		return cfg.OwnerAgentSocket, nil
	}
	if s := os.Getenv("SSH_AUTH_SOCK"); s != "" {
		return s, nil
	}
	return "", fmt.Errorf("no ssh-agent for the owner key: set owner_agent_socket in %s, or SSH_AUTH_SOCK", d.ConfigPath)
}

// RecordHostExpiry notes when runner name's host certificate ends, as last
// seen on connecting, in host-expiry.json (a map of runner name to unix
// seconds). It is a cache kept apart from client.json, so that connecting
// never rewrites the file holding the runners' addresses; an unreadable cache
// is started afresh.
func (d Dir) RecordHostExpiry(name string, validBefore time.Time) error {
	unlock, err := filelock.Lock(d.File(HostExpiryLock))
	if err != nil {
		return err
	}
	defer unlock()
	expiries, err := d.readHostExpiries()
	if err != nil {
		return err
	}
	expiries[name] = validBefore.Unix()
	data, err := json.MarshalIndent(expiries, "", "  ")
	if err != nil {
		return err
	}
	return WriteSecret(d.File(HostExpiryFile), append(data, '\n'))
}

// HostExpiries is host-expiry.json: when each runner's host certificate ends,
// as last seen on connecting. A runner never connected to is missing, and an
// unreadable cache reads as empty.
func (d Dir) HostExpiries() (map[string]time.Time, error) {
	expiries, err := d.readHostExpiries()
	if err != nil {
		return nil, err
	}
	out := make(map[string]time.Time, len(expiries))
	for name, secs := range expiries {
		out[name] = time.Unix(secs, 0)
	}
	return out, nil
}

// readHostExpiries reads host-expiry.json as unix seconds. A missing or
// unreadable cache is empty.
func (d Dir) readHostExpiries() (map[string]int64, error) {
	expiries := map[string]int64{}
	b, err := os.ReadFile(d.File(HostExpiryFile))
	if errors.Is(err, fs.ErrNotExist) {
		return expiries, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(b, &expiries) != nil || expiries == nil {
		return map[string]int64{}, nil
	}
	return expiries, nil
}
