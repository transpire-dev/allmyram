# Join by Invite Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A runner joins the hoard with `allmyram invite` on the laptop, `install.sh --join` on the runner and an approval after comparing a fingerprint; the owner key lives behind Touch ID and signs a day key once a day; client keys carry owner approvals and revocations are permanent.

**Architecture:** A new `internal/trust` package holds every signed object (approvals, revocations, day keys, certificates) and the one shared verifier. `internal/sshsrv` enforces it on runners, including closing connections at expiry or revocation; `internal/client` enforces it on the laptop. `internal/join` is the transport-free join protocol; `internal/owner` is the laptop's library (init, day key, invite, revoke, rotate, renew, remove, info); `cmd/allmyram` is a thin CLI over it; `install.sh` runs `join` as `allmyram-runner` and writes trust settings as root through `allmyram install-step`.

**Tech Stack:** Go 1.27.1, `golang.org/x/crypto/ssh` and `ssh/agent` (v0.59.0), `github.com/tailscale/tailcat` v0.7.0, `golang.org/x/sys/unix` (flock), `golang.org/x/term` (promoted to a direct dependency), bash for `install.sh`.

**Spec:** `docs/superpowers/specs/2026-11-23-join-by-invite-design.md` (approved at `87dc077`). Read it before any task; it holds the reasons this plan does not repeat.

## Global Constraints

- Work in `/Users/gavin/Programing/allmyram/.claude/worktrees/bootstrap-design`, branch `wip/bootstrap-design`. `just test` and `just vet` pass after every task.
- Commit subjects are `subsystem: imperative summary` (e.g. `trust: add approvals and revocations`). Never `feat:`/`fix:`. Never `git add -A` without `git status` first.
- The owner key is reached only through an ssh-agent: the socket in `client.json`'s `owner_agent_socket`, else `$SSH_AUTH_SOCK`. No key-file fallback anywhere.
- Owner key types: `ecdsa-sha2-nistp256` and `ssh-ed25519` only (*plan call*: keeps 256 revocations inside 64 KiB). Client keys, day keys and host keys allmyram makes are `ssh-ed25519`; only `ssh-ed25519` client keys can be revoked.
- Every signature the agent returns is verified against `owner.pub` before anything is saved.
- Domain tags, verbatim: approvals `"allmyram-client-key-v1\x00"`, revocations `"allmyram-revoke-v1\x00"`, fingerprint `"allmyram-join-sas-v1\x00"`. Plan's own: commitment `"allmyram-join-commit-v1\x00"`, runner hello signature `"allmyram-join-runner-v1\x00"`, trust bundle `"allmyram-trust-bundle-v1\x00"`.
- Constants: day key 24 h; client certificate ends at its day key's `ValidBefore`; host certificate 30 days; skew/backdate 5 min; day-key span at most 24h10m; host span at most 30 days + 10 min; early day-key renewal under 8 h, only at a terminal; automatic host renewal under 10 days; at most 256 revocations; invite waits 15 min for one connection; join exchange 30 s; join and sync messages at most 64 KiB; fingerprint 40 bits; open-connection expiry check every 30 s.
- Names: client principal `client`; day-key principal `allmyram-day-key`; certificate extensions `day-key-cert@allmyram` and `client-key-approval@allmyram`; runner exec commands `trust-sync` and `renew-host-cert`; join TCP port `4747` inside the invite tunnel (*plan call*).
- Laptop files live beside `client.json` (default `~/.config/allmyram/`): every secret file 0600 in a 0700 directory, checked on every load.
- Runner: trust settings in root-owned `/etc/allmyram/trust.json`, written only by `allmyram install-step write-trust` with `json.Marshal`. The state directory holds only owner-signed items: `host-cert.pub` and `revocations`.
- The library never reads a terminal or prints: approvals are callbacks, "at a terminal" is a parameter, reports are values.
- Removed: `allmyram ca …`, `allmyram keygen`, `internal/ca`, and `install.sh`'s `--ca-pub`, `--host-cert`, `--allowed`.
- Tests use real keys and an in-process agent (`agent.NewKeyring` served with `agent.ServeAgent` on a unix socket in `t.TempDir()`). No mocks of code under test. Test output stays clean.
- Out of scope: the macOS installer (`allmyram install` on `wip/plan-2-macos-runner`). Whichever of the two branches merges second adds `--join` to it the way Task 14 does for `install.sh`.

## Review Focus

1. **Runner clock up to 5 minutes behind the laptop.** A certificate made at laptop time T must pass checks at T−4m. Test in Task 2 (`TestSkewTolerated`).
2. **Several commands start at once with an expired day key** (`run` and its `git-ssh`, or two agents). Exactly one Touch ID prompt. Test in Task 4 (`TestConcurrentEnsureSignsOnce`).
3. **The laptop sleeps across the day key's expiry with an `attach` open.** The runner closes the connection by wall clock within one check interval after waking. Test in Task 6 (`TestExpiryClosesOpenConnection`).
4. **The invite pasted with surrounding spaces, wrapped across lines, or cut short.** Spaces and line breaks are ignored; a truncated invite fails `check-invite` before any package is installed. Tests in Task 10 (`TestParseInvite`) and Task 13 (`TestInstallStepCheckInvite`).
5. **A runner rejoined under the same name** (reinstalled, new host key). The laptop says "replacement", and afterwards `client.json` holds only the new host key and address. Test in Task 11 (`TestJoinReplacementUpdatesEntry`).

---

### Task 1: trust — approvals and revocations

**Files:**
- Create: `internal/trust/signed.go`, `internal/trust/signed_test.go`

**Interfaces:**
- Produces:
  - `const ApprovalTag = "allmyram-client-key-v1\x00"`, `const RevocationTag = "allmyram-revoke-v1\x00"`, `const MaxRevocations = 256`
  - `var ErrTooManyRevocations = errors.New(...)`
  - `func CheckOwnerKeyType(k ssh.PublicKey) error`
  - `type Approval struct { Key ssh.PublicKey; Sig *ssh.Signature }` with `func SignApproval(owner ssh.Signer, key ssh.PublicKey) (Approval, error)`, `func (a Approval) Verify(owner ssh.PublicKey) error`, `func (a Approval) Marshal() []byte`, `func ParseApproval(b []byte) (Approval, error)`
  - `type Revocation struct { Key ssh.PublicKey; Sig *ssh.Signature }` with the same four functions (`SignRevocation`, `Verify`, `Marshal`, `ParseRevocation`)
  - `type Revocations struct` (not safe for concurrent use; callers lock): `func NewRevocations(owner ssh.PublicKey) *Revocations`, `func (r *Revocations) Owner() ssh.PublicKey`, `func (r *Revocations) Has(k ssh.PublicKey) bool`, `func (r *Revocations) List() []Revocation` (sorted by `Key.Marshal()`), `func (r *Revocations) Len() int`, `func (r *Revocations) Merge(rs []Revocation) (added []Revocation, err error)`, `func (r *Revocations) Marshal() []byte`, `func ParseRevocations(owner ssh.PublicKey, b []byte) (*Revocations, error)`

- [ ] **Step 1: Write the failing tests**

```go
func TestApprovalRoundTrip(t *testing.T) {
	owner, client := p256Signer(t), ed25519Pub(t)
	a, err := SignApproval(owner, client)
	must(t, err)
	b, err := ParseApproval(a.Marshal())
	must(t, err)
	must(t, b.Verify(owner.PublicKey()))
	if !bytes.Equal(b.Key.Marshal(), client.Marshal()) { t.Fatal("key changed") }
}
func TestApprovalWrongOwner(t *testing.T)        // Verify under another owner key fails
func TestApprovalIsNotARevocation(t *testing.T)  // Revocation{Key: a.Key, Sig: a.Sig}.Verify(owner) fails (domain tags differ)
func TestSignVerifiesAgentReply(t *testing.T)    // a Signer returning another key's signature: SignApproval errors, mentioning owner.pub
func TestOwnerKeyTypes(t *testing.T)             // P-256 and ed25519 accepted; RSA and P-384 rejected
func TestOnlyEd25519ClientKeysRevocable(t *testing.T) // Merge of a revocation naming a P-256 key errors
func TestMergeIsUnion(t *testing.T)              // merge {A,B} into {B,C}: {A,B,C}; added == [A]; merging again adds nothing
func TestMergeRejectsForgedWholly(t *testing.T)  // one bad signature among good ones: error, set unchanged
func TestRevocationsCap(t *testing.T)            // 256 merge fine; the 257th: errors.Is(err, ErrTooManyRevocations), Len()==256
func TestFullSetFitsInMessage(t *testing.T)      // 256 revocations under a P-256 owner: len(Marshal()) < 64<<10
func TestParseRevocationsRoundTrip(t *testing.T) // ParseRevocations(owner, r.Marshal()) lists the same keys
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/trust/`
Expected: FAIL (package does not build: undefined names).

- [ ] **Step 3: Implement `internal/trust/signed.go`**

The signed message is the tag's bytes followed by `ssh.Marshal(struct{ Owner, Key []byte }{owner.Marshal(), key.Marshal()})`. `Marshal` of an approval or revocation is `ssh.Marshal(struct{ Key, Sig []byte }{key.Marshal(), ssh.Marshal(sig)})`; a set is `ssh.Marshal(struct{ Items []byte })` over the concatenated items, each length-prefixed (`ssh.Marshal` of a `[]byte` field does that). `SignApproval`/`SignRevocation` verify the returned signature under `owner.PublicKey()` and fail with "the agent returned a signature that does not verify under owner.pub" otherwise. `Merge` verifies everything and checks the cap before changing anything.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/trust/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/trust/signed.go internal/trust/signed_test.go
git commit -m "trust: add owner-signed approvals and permanent revocations"
```

---

### Task 2: trust — the certificate checks

**Files:**
- Create: `internal/trust/verify.go`, `internal/trust/verify_test.go`

**Interfaces:**
- Consumes: Task 1 (`Approval`, `ParseApproval`).
- Produces:
  - `const ClientPrincipal = "client"`, `DayKeyPrincipal = "allmyram-day-key"`, `ExtDayCert = "day-key-cert@allmyram"`, `ExtApproval = "client-key-approval@allmyram"`, `Skew = 5 * time.Minute`, `DayKeyLifetime = 24 * time.Hour`, `HostLifetime = 30 * 24 * time.Hour`
  - `func DayCertOf(cert *ssh.Certificate) (*ssh.Certificate, error)`
  - `func CheckDayCert(owner ssh.PublicKey, day *ssh.Certificate, now time.Time) error`
  - `func CheckClientCert(owner ssh.PublicKey, cert *ssh.Certificate, now time.Time, revoked func(ssh.PublicKey) bool) (expires time.Time, err error)` — `expires` is the earlier of the certificate's and its day key's `ValidBefore`
  - `type HostCheck struct { Name string; HostKey ssh.PublicKey; IgnoreExpiry bool }`
  - `func CheckHostCert(owner ssh.PublicKey, cert *ssh.Certificate, now time.Time, hc HostCheck) error`

- [ ] **Step 1: Write the failing tests**

One table test per certificate kind. Test helpers build certificates by hand (`ssh.Certificate{...}.SignCert`) so each rule can be broken alone; `good*` helpers return a valid set at time `t0`.

```go
func TestDayCertRules(t *testing.T) {
	cases := map[string]func(*ssh.Certificate){
		"never expires":     func(c *ssh.Certificate) { c.ValidBefore = ssh.CertTimeInfinity },
		"span 24h11m":       func(c *ssh.Certificate) { c.ValidBefore = c.ValidAfter + uint64((24*time.Hour+11*time.Minute)/time.Second) },
		"starts in future":  func(c *ssh.Certificate) { c.ValidAfter = uint64(t0.Add(time.Minute).Unix()) },
		"after before":      func(c *ssh.Certificate) { c.ValidAfter, c.ValidBefore = c.ValidBefore, c.ValidAfter },
		"critical option":   func(c *ssh.Certificate) { c.CriticalOptions = map[string]string{"force-command": "x"} },
		"host type":         func(c *ssh.Certificate) { c.CertType = ssh.HostCert },
		"extra principal":   func(c *ssh.Certificate) { c.ValidPrincipals = append(c.ValidPrincipals, "client") },
		"other principal":   func(c *ssh.Certificate) { c.ValidPrincipals = []string{"client"} },
	}
	// each: mutate, re-sign with the owner, CheckDayCert(owner, c, t0) != nil
	// plus: signed by a non-owner key fails; goodDay passes
}
func TestClientCertRules(t *testing.T) // fails: signed directly by the owner; ValidBefore after its day key's;
	// checked after the day key expired; no approval extension; approval for another key; approval by
	// another owner; revoked(key)==true; critical option; host type; principal not "client";
	// day-key extension holding a host cert. Passes: good one, and expires == day key's ValidBefore.
func TestHostCertRules(t *testing.T) // fails: wrong Name; HostKey differs from the certified key;
	// ValidBefore > day ValidBefore + 30d; span 30d11m; never expires; critical option; signed by a key
	// other than its day key; day cert not from owner. Passes: checked 20 days after its day key expired.
func TestHostCertIgnoreExpiry(t *testing.T) // an expired host cert from an expired day key passes with
	// IgnoreExpiry, and every non-time case above still fails with IgnoreExpiry
func TestSkewTolerated(t *testing.T) // client and host certs issued with ValidAfter = t0-Skew pass at t0-4m
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/trust/ -run 'Cert|Skew'`
Expected: FAIL (undefined names).

- [ ] **Step 3: Implement `internal/trust/verify.go`**

Signature checks: compare `cert.SignatureKey` with the expected signer (owner, or the embedded day key's `Key`) by `Marshal()` bytes, then call `(&ssh.CertChecker{Clock: …}).CheckCert(principal, cert)`. `CheckCert` verifies the signature, principals and unknown critical options, but also time; when a rule deliberately ignores a certificate's expiry (a host certificate's day key; everything under `IgnoreExpiry`), set `Clock` to `ValidAfter` of that certificate so only the signature and principals are decided there. Apply every time rule explicitly afterwards, in this order: reject `ValidBefore == ssh.CertTimeInfinity` before any arithmetic; `ValidAfter < ValidBefore`; `ValidAfter <= now` (+ nothing: the 5-minute backdate is the signer's job); span limits; client `ValidBefore <=` day `ValidBefore`; host `ValidBefore <=` day `ValidBefore + HostLifetime`; validity now unless ignored; no critical options on any of the three.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/trust/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/trust/verify.go internal/trust/verify_test.go
git commit -m "trust: check day-key, client and host certificates in one place"
```

---

### Task 3: trust — the owner through an agent, and the day key

**Files:**
- Create: `internal/trust/owner.go`, `internal/trust/daykey.go`, `internal/trust/owner_test.go`, `internal/trust/daykey_test.go`, `internal/trust/agenttest_test.go` (the in-process agent helper)
- Modify: `docs/superpowers/specs/2026-11-23-join-by-invite-design.md` (Step 0 only)

**Interfaces:**
- Consumes: Tasks 1–2.
- Produces:
  - `var ErrOwnerKeyMissing = errors.New(...)` — its text gives the recovery steps (new current-biometry key in Secretive, `allmyram init --new-owner`, rejoin each runner)
  - `type Owner struct { Pub ssh.PublicKey; … }`, `func ConnectOwner(socket string, pub ssh.PublicKey) (*Owner, error)`, `func (o *Owner) Signer() ssh.Signer`, `func (o *Owner) Close() error`
  - `func AgentHasKey(socket string, pub ssh.PublicKey) (bool, error)` (lists keys, never signs)
  - `func AgentKeys(socket string) ([]ssh.PublicKey, error)`
  - `type DayKey struct { Signer ssh.Signer; Cert *ssh.Certificate }`
  - `func NewDayKey(owner ssh.Signer, now time.Time) (DayKey, []byte, error)` (the `[]byte` is the private key PEM)
  - `func LoadDayKey(keyPEM, certText []byte) (DayKey, error)`
  - `func (d DayKey) SignClient(pub ssh.PublicKey, approval Approval, now time.Time) (*ssh.Certificate, error)`
  - `func (d DayKey) SignHost(pub ssh.PublicKey, name string, now time.Time) (*ssh.Certificate, error)`

- [ ] **Step 0: Check the unlock-mode claim the spec flags as unchecked**

Read Apple's documentation for `SecAccessControlCreateFlags.biometryCurrentSet` and `.userPresence` and confirm or correct the spec's statement that `.userPresence` accepts the login password and `.biometryCurrentSet` does not. Edit that paragraph of the spec to cite the pages and drop "neither has been checked". Commit with `docs: confirm what Secretive's unlock modes accept`. If Apple's pages say otherwise, stop and tell Gavin before going on.

- [ ] **Step 1: Write the failing tests**

```go
func TestOwnerSignerVerifies(t *testing.T)      // keyring with a P-256 key; ConnectOwner(sock, pub); a day key signed through it passes CheckDayCert
func TestOwnerMissingFromAgent(t *testing.T)    // agent without the key: errors.Is(err, ErrOwnerKeyMissing)
func TestOwnerRejectsBadAgentSignature(t *testing.T) // newOwner(pub, signerForOtherKey).Signer().Sign(...) errors
func TestAgentHasKeyNeverSigns(t *testing.T)    // counting agent: AgentHasKey makes 0 sign requests
func TestDayKeyLifetime(t *testing.T)           // Cert.ValidBefore-ValidAfter == 24h5m; ValidAfter == now-5m; principal "allmyram-day-key"
func TestDayKeySignsPassingCerts(t *testing.T)  // SignClient passes CheckClientCert (expires == day ValidBefore); SignHost passes CheckHostCert; host span == 30d5m
func TestClientCertKeyID(t *testing.T)          // KeyId == ssh.FingerprintSHA256(pub)
func TestLoadDayKeyRoundTrip(t *testing.T)
func TestEd25519Owner(t *testing.T)             // the whole chain also works with an ed25519 owner key
```

The counting agent wraps `agent.NewKeyring()` in a type that counts `Sign` and `SignWithFlags` calls; `agenttest_test.go` serves it with `agent.ServeAgent` on a unix socket in `t.TempDir()`. Tasks 4, 5, 11 and 12 copy this helper into their own test files (or into an `internal/trust/trusttest` package; executor's choice, used by all).

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/trust/ -run 'Owner|DayKey|Agent|ClientCertKeyID|Ed25519'`
Expected: FAIL (undefined names).

- [ ] **Step 3: Implement**

`ConnectOwner` dials the unix socket, uses `agent.NewClient`, finds the signer whose public key matches `pub` by `Marshal()` bytes. `Owner.Signer()` returns a wrapper whose `Sign` verifies the result under `Pub`. `NewDayKey` makes an ed25519 key, a user certificate (principal `DayKeyPrincipal`, KeyId `allmyram day key`, `ValidAfter = now-Skew`, `ValidBefore = now+DayKeyLifetime`), signs it with `owner`, and runs `CheckDayCert` on the result before returning. `SignClient`: principal `ClientPrincipal`, `ValidAfter = now-Skew`, `ValidBefore = d.Cert.ValidBefore`, extensions `ExtDayCert = string(d.Cert.Marshal())` and `ExtApproval = string(approval.Marshal())`. `SignHost`: host type, principal and KeyId `name`, `ValidAfter = now-Skew`, `ValidBefore = now+HostLifetime`, extension `ExtDayCert`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/trust/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/trust/
git commit -m "trust: reach the owner key through an agent and sign with a day key"
```

---

### Task 4: laptopdir and owner — the laptop's files and the day key

`client` and `owner` both read the laptop's files, and `owner` imports `client`, so the files' layout lives in a package of its own that both import.

**Files:**
- Create: `internal/filelock/filelock.go`, `internal/filelock/filelock_test.go`, `internal/laptopdir/laptopdir.go`, `internal/laptopdir/laptopdir_test.go`, `internal/owner/laptop.go`, `internal/owner/daykey.go`, `internal/owner/laptop_test.go`, `internal/owner/daykey_test.go`
- Modify: `internal/client/client.go` (use `laptopdir`'s config types; no behaviour change)

**Interfaces:**
- Consumes: Tasks 1–3.
- Produces:
  - `func filelock.Lock(path string) (unlock func(), err error)` — blocking `unix.Flock(LOCK_EX)` on a 0600 file
  - `laptopdir`: `Config` and `RunnerEntry` move here from `client` (`client` refers to them; `DefaultConfigPath` and `checkPrivate` move too, the latter exported as `CheckPrivate(path, what string) error`). `Config` gains `OwnerPublicKey` (`owner_public_key`, default `owner.pub`) and `OwnerAgentSocket` (`owner_agent_socket`); `CAPublicKey` stays until Task 8 removes it.
  - `laptopdir` file names: `OwnerPubFile = "owner.pub"`, `ClientKeyFile = "client"`, `ClientCertFile = "client-cert.pub"`, `ApprovalFile = "client-approval"`, `DayKeyFile = "day-key"`, `DayCertFile = "day-key-cert.pub"`, `RevocationsFile = "revocations"`, `HostExpiryFile = "host-expiry.json"`, `TailcatKeyFile = "tailcat.json"`; lock files `day-key.lock`, `revocations.lock`, `client.json.lock`
  - `type laptopdir.Dir struct { ConfigPath, Path string }`, `func laptopdir.Open(configPath string) (Dir, error)` (refuses a directory looser than 0700), `func (d Dir) ReadConfig() (Config, error)`, `func (d Dir) UpdateConfig(f func(*Config) error) error` (under `client.json.lock`: reread, change, write 0600 atomically), `func (d Dir) OwnerPub() (ssh.PublicKey, error)`, `func (d Dir) Revocations() (*trust.Revocations, error)` (missing file: empty set), `func (d Dir) UpdateRevocations(f func(*trust.Revocations) error) error` (under `revocations.lock`: reread, change, save 0600), `func (d Dir) AgentSocket() (string, error)` (`owner_agent_socket`, else `$SSH_AUTH_SOCK`, else an error saying to set one)
  - `const owner.EarlyRenewal = 8 * time.Hour`
  - `type owner.Laptop struct { Dir laptopdir.Dir; Now func() time.Time }`, `func owner.Open(configPath string) (*Laptop, error)`
  - `func (l *Laptop) EnsureClientCert(ctx context.Context, atTerminal bool) error`
  - `func (l *Laptop) RenewDayKey(ctx context.Context) error`
  - `func (l *Laptop) CurrentDayKey() (trust.DayKey, error)` — never prompts; errors if missing or expired

- [ ] **Step 1: Write the failing tests**

```go
func TestConcurrentEnsureSignsOnce(t *testing.T) {
	l, agent := newLaptop(t) // after init-like setup with an expired day key
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); must(t, l.EnsureClientCert(ctx, false)) }()
	}
	wg.Wait()
	if got := agent.Signs(); got != 1 { t.Fatalf("signed %d times, want 1", got) }
}
func TestEarlyRenewalOnlyAtTerminal(t *testing.T) // 7h left: atTerminal=false signs 0; true signs 1
func TestNoRenewalWithPlentyLeft(t *testing.T)    // 9h left, atTerminal=true: signs 0
func TestExpiredRenewsWithoutTerminal(t *testing.T) // expired, atTerminal=false: signs 1
func TestClientCertFollowsDayKey(t *testing.T)    // after a renewal the client cert's ValidBefore == the new day key's
func TestRenewDayKeyForces(t *testing.T)          // 20h left: RenewDayKey signs 1
func TestCurrentDayKeyNeverPrompts(t *testing.T)  // expired: error, 0 signs
func TestLoosePermissionsRefused(t *testing.T)    // dir 0755 → Open errors; day-key 0644 → EnsureClientCert errors naming the file
func TestMissingOwnerKeyExplained(t *testing.T)   // agent without the key: error wraps trust.ErrOwnerKeyMissing
func TestUpdateRevocationsSerialized(t *testing.T) // laptopdir: two goroutines each merging one revocation: both present
func TestUpdateConfigSerialized(t *testing.T)      // laptopdir: two goroutines each adding a runner: both present, file 0600
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/filelock/ ./internal/laptopdir/ ./internal/owner/`
Expected: FAIL (undefined names).

- [ ] **Step 3: Implement**

`EnsureClientCert`: take `day-key.lock`; reread the day key; make a new one if missing, expired, or (`atTerminal` and under `EarlyRenewal` left); then, if the client certificate is missing, from another day key, or ending before the day key, sign a new one with the stored approval. Release the lock. Writes go through `renameio` with mode 0600. A refused or unreachable agent returns an error at once.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `just test`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/filelock internal/laptopdir internal/owner internal/client/client.go
git commit -m "owner: keep the laptop's keys and renew the day key once"
```

---

### Task 5: owner — `Init`

**Files:**
- Create: `internal/owner/init.go`, `internal/owner/init_test.go`

**Interfaces:**
- Consumes: Tasks 1–4; `transport.ClientPublicKey` (existing).
- Produces:
  - `type InitOptions struct { ConfigPath, AgentSocket, OwnerFingerprint string; NewOwner bool }`
  - `type InitResult struct { OwnerFingerprint, ClientKeyFingerprint string; DroppedRunners []string }`
  - `func Init(ctx context.Context, opts InitOptions) (InitResult, error)`

- [ ] **Step 1: Write the failing tests**

```go
func TestInitFromAgent(t *testing.T) {
	sock, agent, ownerPub := testAgent(t) // P-256 key in the keyring
	res, err := Init(ctx, InitOptions{ConfigPath: cfg, AgentSocket: sock, OwnerFingerprint: ssh.FingerprintSHA256(ownerPub)})
	must(t, err)
	if agent.Signs() != 2 { t.Fatal("want exactly the approval and the day key") }
	// owner.pub, client, client-cert.pub, client-approval, day-key, day-key-cert.pub, tailcat.json exist;
	// secrets 0600, dir 0700; client.json has "runners": {} and "owner_agent_socket": sock;
	// trust.CheckClientCert(ownerPub, cert, now, nil) passes
}
func TestInitRefusesExistingOwner(t *testing.T)       // second Init without NewOwner errors, 0 signs
func TestInitNewOwnerResets(t *testing.T)             // NewOwner: runners dropped and returned, revocations file gone, new client key
func TestInitUnknownFingerprint(t *testing.T)         // error lists the fingerprints the agent offers
func TestInitRejectsRSAOwner(t *testing.T)
func TestInitKeepsTailcatIdentity(t *testing.T)       // an existing tailcat.json is kept
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/owner/ -run Init`
Expected: FAIL

- [ ] **Step 3: Implement `Init`**

Order: check or create the directory (0700); find the agent key by fingerprint and check its type; refuse an existing `owner.pub` unless `NewOwner`; write `owner.pub`; new ed25519 client key (replacing the old one under `NewOwner`); `transport.ClientPublicKey` for `tailcat.json`; `SignApproval` (prompt 1); `NewDayKey` (prompt 2); client certificate; `client.json` written last (create with empty `runners`, or with `NewOwner` clear `runners`); remove `revocations` under `NewOwner`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/owner/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/owner/init.go internal/owner/init_test.go
git commit -m "owner: set up the laptop from an agent-held owner key"
```

---

### Task 6: sshsrv — owner trust, revocations and connection lifetimes

**Files:**
- Modify: `internal/sshsrv/server.go`, `internal/sshsrv/server_test.go`
- Create: `internal/sshsrv/trust.go`, `internal/sshsrv/trust_test.go`

**Interfaces:**
- Consumes: Tasks 1–3.
- Produces:
  - `type Store interface { SaveRevocations(*trust.Revocations) error; SaveHostCert(*ssh.Certificate) error }`
  - `type Config struct { Name string; Owner ssh.PublicKey; HostKey ssh.Signer; HostCert *ssh.Certificate; Revocations *trust.Revocations; Store Store; Commands map[string]Handler; Now func() time.Time; Log *slog.Logger }`
  - `func NewServer(cfg Config) (*Server, error)` (replaces the old signature; checks the host certificate with `IgnoreExpiry: true` and logs a warning if it has expired, so `renew` can still reach the runner)
  - `func (s *Server) AddRevocations(rs []trust.Revocation) (added int, err error)`
  - `func (s *Server) RenewHostCert(cert *ssh.Certificate) error`
  - built-in commands `trust-sync` and `renew-host-cert` (a `Commands` entry with the same name is an error)
  - unexported `expiryCheckEvery = 30 * time.Second`, a field tests can shorten

- [ ] **Step 1: Write the failing tests**

```go
func TestClientCertAccepted(t *testing.T)              // rewritten on a real owner, day key and approval
func TestRejected(t *testing.T)                        // cert signed by the owner directly; expired day key;
	// no approval; revoked key; critical option; wrong login name: each fails the handshake
func TestRevocationClosesOpenConnection(t *testing.T) // handler blocks on ctx; AddRevocations([that key]);
	// the handler's ctx is done within 1s; a new connection with that key is refused
func TestExpiryClosesOpenConnection(t *testing.T)     // Now is a settable clock; check interval 10ms; move the
	// clock past the day key's ValidBefore; the connection closes
func TestNewChannelAfterExpiryRefused(t *testing.T)   // clock past expiry, ticker not yet fired: NewSession fails
func TestRegisterRechecksRevocation(t *testing.T)     // revoke between auth and register: register errors
func TestTrustSyncUnion(t *testing.T)                 // runner holds {A}; client sends {B}; reply lists {A,B}; Store saw {A,B}
func TestTrustSyncRejectsForged(t *testing.T)         // a bad signature: exit status 1, Store not called, set unchanged
func TestTrustSyncTooLarge(t *testing.T)              // 64 KiB + 1 on stdin: exit status 1
func TestRenewHostCert(t *testing.T)                  // later cert accepted, saved, presented on the next connection;
	// earlier end refused; cert from an expired day key refused; cert for another host key refused
func TestHostCertVerifiedByClient(t *testing.T)       // rewritten with trust.CheckHostCert on the client side
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sshsrv/`
Expected: FAIL

- [ ] **Step 3: Implement**

`PublicKeyCallback`: login name `trust.ClientPrincipal`; a user certificate; `trust.CheckClientCert(owner, cert, now, s.isRevoked)`; return `Permissions` with the key ID and, in `Extensions`, the client key's marshalled bytes and the expiry (unix seconds) for `ServeConn` to read. `ServeConn`, after the handshake: under `s.mu` recheck revoked and expiry, then register `{key, expires, cancel}`; deregister on return. Before each `nc.Accept()`, close if expired or revoked. One goroutine per server ticks every `expiryCheckEvery` and closes expired connections. `AddRevocations` holds `s.mu` across `Merge`, `Store.SaveRevocations` and closing matching connections. Host certificate: keep the host key and current certificate under `s.mu`; build each connection's `ssh.ServerConfig` from the current pair, so a renewal applies to new connections without a restart. `RenewHostCert` requires `CheckHostCert` (not ignoring expiry), its day key valid now, the new `ValidBefore` later than the current one, and the same host key; then saves and swaps. `trust-sync` reads at most 64 KiB, `trust.ParseRevocations`-style parse under the server's owner, `AddRevocations`, then writes `Marshal()` of the full set. `renew-host-cert` reads one authorized-key line (at most 64 KiB).

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/sshsrv/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/sshsrv
git commit -m "sshsrv: admit clients by owner chain and close revoked or expired connections"
```

---

### Task 7: runner — trust settings and state

**Files:**
- Modify: `internal/runner/runner.go`, `internal/runner/runner_test.go` (config tests), `cmd/allmyram/runner.go`, `cmd/allmyram/runner_test.go`
- Create: `internal/runner/truststore.go`, `internal/runner/truststore_test.go`

**Interfaces:**
- Consumes: Tasks 1, 6.
- Produces:
  - `type TrustFile struct { OwnerPublicKey string `json:"owner_public_key"`; Allowed []string `json:"allowed"`; EgressCheckTailnetPeer string `json:"egress_check_tailnet_peer"` }`
  - `func (t TrustFile) Validate() error` (owner parses and passes `trust.CheckOwnerKeyType`; `allowed` non-empty, each `nodekey:` + 64 hex; peer parses as an IP)
  - `Config` loses `CAPublicKey`, `HostCert`; gains `TrustFile string` (`trust_file`, required) and `Owner ssh.PublicKey` (filled from it); `Allowed` and `EgressCheckTailnetPeer` are now filled from the trust file, and `runner.json` fields `allowed`, `egress_check_tailnet_peer`, `ca_public_key`, `host_cert` become unknown fields (an old `runner.json` fails with a message saying to rejoin with `install.sh --join`)
  - `func (c Config) HostCertFile() string` (`<StateDir>/host-cert.pub`), `func (c Config) RevocationsFile() string` (`<StateDir>/revocations`)
  - `type FileStore struct { Config Config }` implementing `sshsrv.Store` (0600, atomic)
  - `func LoadTrustState(cfg Config) (hostCert *ssh.Certificate, revs *trust.Revocations, err error)` — a missing host certificate errors "this runner has not joined: run install.sh --join"; a missing revocations file is an empty set

- [ ] **Step 1: Write the failing tests**

```go
func TestLoadConfigReadsTrustFile(t *testing.T)   // Owner, Allowed, EgressCheckTailnetPeer filled from trust.json
func TestLoadConfigRejectsBadTrust(t *testing.T)  // RSA owner; empty allowed; bad node key; bad peer; unknown field
func TestOldRunnerJSONExplained(t *testing.T)     // ca_public_key present: error mentions install.sh --join
func TestFileStoreRoundTrip(t *testing.T)         // SaveHostCert + SaveRevocations then LoadTrustState returns them; files 0600
func TestNotJoinedExplained(t *testing.T)         // no host-cert.pub: error mentions install.sh --join
```

Update the existing `cmd/allmyram/runner_test.go` fixtures to write `trust.json` and state files.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/runner/ ./cmd/allmyram/ -run 'Config|Trust|Joined|FileStore'`
Expected: FAIL

- [ ] **Step 3: Implement** the config changes, `FileStore`, `LoadTrustState`, and in `serveRunner` replace `loadSSHKeys` with: read the host key, `LoadTrustState`, `sshsrv.NewServer(sshsrv.Config{…, Store: runner.FileStore{cfg}})`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `just test`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/runner cmd/allmyram/runner.go cmd/allmyram/runner_test.go
git commit -m "runner: read trust from trust.json and keep owner-signed state"
```

---

### Task 8: client — owner chain, pinned host key, sync and renewal on connect

**Files:**
- Modify: `internal/client/client.go`, `internal/client/client_test.go`, `cmd/allmyram/run.go`, `cmd/allmyram/gitssh.go`, `cmd/allmyram/run_test.go`, `go.mod` (`golang.org/x/term` direct)
- Create: `internal/client/trust.go`, `internal/client/trust_test.go`

**Interfaces:**
- Consumes: Tasks 1–4, 6.
- Produces:
  - `laptopdir.Config` loses `CAPublicKey`; `laptopdir.RunnerEntry` gains `HostKey string `json:"host_key"`` (authorized-key line, required)
  - `type Options struct { SignHost func(hostKey ssh.PublicKey, name string) (*ssh.Certificate, error); RelaxHostExpiry bool; Warn io.Writer }`
  - `func Load(path, name string, opts Options) (*Client, error)`
  - `func (c *Client) SyncTrust(ctx context.Context) error`
  - `func (c *Client) RenewHostCert(ctx context.Context) error`
  - `const HostRenewBefore = 10 * 24 * time.Hour`

- [ ] **Step 1: Write the failing tests**

Rebuild the shared test fixture on a real owner keyring, day key, approval and a `sshsrv.Server` from Task 6.

```go
func TestHostKeyMismatchRefused(t *testing.T)       // runner presents a valid cert for another host key: permanent error naming the runner
func TestHostCertFromOldDayKeyAccepted(t *testing.T) // its day key expired 5 days ago: connects
func TestSyncTrustOnConnect(t *testing.T)           // runner {R1}, laptop {R2}: after one call both hold {R1,R2}
func TestSyncFailureOnlyWarns(t *testing.T)         // runner returns a forged set: the call succeeds; Warn got one line; laptop set unchanged
func TestSyncLearnsOwnKeyRevoked(t *testing.T)      // the runner's set revokes the laptop's key (as seen by a second, still-admitting runner): warning names rotate-client-key
func TestAutoRenewUnder10Days(t *testing.T)         // 9 days left: runner's Store saw a new cert; 11 days: none
func TestRenewFailureOnlyWarns(t *testing.T)        // SignHost errors: call succeeds, one warning
func TestExpiryCacheBesideConfig(t *testing.T)      // host-expiry.json 0600 holds the runner's ValidBefore; client.json bytes unchanged
func TestRefusedCertExplained(t *testing.T)         // revoked client key: error mentions `allmyram info` and rotate-client-key
func TestRelaxHostExpiry(t *testing.T)              // expired host cert: refused normally, accepted with RelaxHostExpiry
```

In `cmd/allmyram/run_test.go`: `TestGitSSHNeverRenewsEarly` (day key with 7 h left: `git-ssh` signs 0) and `TestRunRenewsAtStartOnly` (expired day key: one `run`, including its `git-ssh`, signs once).

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/client/ ./cmd/allmyram/`
Expected: FAIL

- [ ] **Step 3: Implement**

`connect`'s `HostKeyCallback` calls `trust.CheckHostCert(owner, cert, now, HostCheck{Name: c.name, HostKey: pinned, IgnoreExpiry: c.relax})`. After the handshake, in order: write the host certificate's `ValidBefore` into `host-expiry.json` (map of runner name to unix seconds, rewritten atomically 0600, never touching `client.json`); run `trust-sync` on a new session, merging the reply with `laptopdir.UpdateRevocations` (and if the merged set revokes the laptop's own client key, one warning saying so and pointing to `allmyram rotate-client-key`); if `SignHost` is set and under `HostRenewBefore` remains, sign and send `renew-host-cert`. Sync and renewal failures write one line to `Warn` and do not fail the call. `loadClientIdentity` checks the certificate with `trust.CheckClientCert` against `owner.pub` and the laptop's revocations, so a bad credential fails before dialling.

In `cmd/allmyram`: `run`, `attach`, `status`, `cancel` compute `atTerminal := term.IsTerminal(int(os.Stdin.Fd()))` once and call `laptop.EnsureClientCert(ctx, atTerminal)` before `client.Load`; `git-ssh` calls it with `false`. `SignHost` is `laptop.CurrentDayKey()` then `SignHost`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `just test`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/client cmd/allmyram go.mod go.sum
git commit -m "client: check runners by owner chain and pinned key, sync revocations, renew host certs"
```

---

### Task 9: transport — invite listener, throwaway dial, runner address

**Files:**
- Modify: `internal/transport/tailcat.go`, `internal/transport/tailcat_integration_test.go`
- Create: `internal/transport/invite.go`, `internal/transport/invite_test.go`

**Interfaces:**
- Produces:
  - `const JoinPort uint16 = 4747`
  - `func NodeAddr(k key.NodePublic) netip.Addr` — tailcat's address for a node key: `fd7a:115c:a1e0` then the first 10 bytes of `k.Raw32()` (tailcat v0.7.0's unexported `tcAddrForKey`)
  - `type InviteListener struct { Addr tailcat.Addr; … }`, `func ListenInvite(ctx context.Context, logOut io.Writer) (*InviteListener, error)`, `func (l *InviteListener) Accept(ctx context.Context) (net.Conn, error)`, `func (l *InviteListener) Drain(ctx context.Context) error`, `func (l *InviteListener) Close() error`
  - `type InviteConn struct { net.Conn; … }`, `func DialInvite(ctx context.Context, addr tailcat.Addr, logOut io.Writer) (*InviteConn, key.NodePublic, error)`, `func (c *InviteConn) Drain(ctx context.Context) error`
  - `func ServerAddress(ctx context.Context, keyFile string) (tailcat.Addr, error)`

- [ ] **Step 1: Write the failing tests**

```go
func TestNodeAddr(t *testing.T) // for a fixed key: prefix fd7a:115c:a1e0::/48 and bytes 6..15 == Raw32()[:10]
```

Integration (`//go:build integration`, needs the internet):

```go
func TestInviteRemoteAddrIsNodeAddr(t *testing.T) // server-side conn.RemoteAddr() IP == NodeAddr(dial key)
func TestInviteAcceptsOneConnection(t *testing.T) // a second DialInvite fails or is closed at once
func TestInviteWritesNoFiles(t *testing.T)        // HOME and cwd are temp dirs; nothing appears in them
func TestServerAddressMatchesListen(t *testing.T) // ServerAddress(keyFile) == the address Listen reports later
func TestInviteDrainDeliversLastBytes(t *testing.T) // runner writes then Drain+Close; laptop reads every byte
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/transport/` then `go test -tags integration ./internal/transport/ -run 'Invite|ServerAddress'`
Expected: FAIL (undefined names)

- [ ] **Step 3: Implement**

`ListenInvite`: `refuseDebugAddr`; fresh `key.NewNode()` and `tailcat.NewPresharedKey()`; `pickRegion`; `tailcat.Server` with `AllowedClients: nil`, `ServedTCPPorts: []filter.PortRange{{First: JoinPort, Last: JoinPort}}` (`tailscale.com/wgengine/filter`), `OnTCP` serving only `JoinPort`, the first connection handed to `Accept`, later ones closed; `Logf` through `redactingLogf`. Writes nothing. `DialInvite`: `tailcat.NewClient(addr)` with `Key = key.NewNode()` so the throwaway public key is known; wraps `Client.DrainTCP`. `ServerAddress`: factor `loadOrCreateServerKey(ctx, keyFile)` out of `Listen`; start a `tailcat.Server` with that key, `ServedTCPPorts: []filter.PortRange{}` (non-nil, empty: no port is served) and `AllowedClients` holding one fresh random key; read `TailcatAddr()`; close.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/transport/ && go test -tags integration ./internal/transport/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/transport
git commit -m "transport: add a single-use invite listener and throwaway dial"
```

---

### Task 10: join — invite, messages, fingerprint and both sides of the exchange

**Files:**
- Create: `internal/join/invite.go`, `internal/join/wire.go`, `internal/join/bundle.go`, `internal/join/laptop.go`, `internal/join/runner.go`, and a `_test.go` beside each

**Interfaces:**
- Consumes: Tasks 1–3; `transport.NodeAddr`; `runner.TrustFile`.
- Produces:
  - `type Invite struct { Addr tailcat.Addr; SignKey ed25519.PublicKey }`, `func (i Invite) String() string` (`"allmyram-invite-v1:"` + base64url, no padding, of `ssh.Marshal(struct{ Addr string; SignKey []byte })`), `func ParseInvite(s string) (Invite, error)` (drops all whitespace first; checks the prefix, `tailcat.ParseAddr`, a 32-byte key)
  - `const MaxMessage = 64 << 10`; frames are a 4-byte big-endian length then the bytes
  - `func Fingerprint(inv Invite, runnerNode key.NodePublic, laptopNonce, runnerNonce [32]byte, runnerMsg, laptopMsg []byte) string` — SHA-256 over the tag then each part length-prefixed, the two messages each preceded by a length-prefixed direction label (`"runner->laptop"`, `"laptop->runner"`); the first 40 bits as 8 base32 characters shown `XXXX-XXXX`
  - `type TrustBundle struct { Name, HostKey string; Trust runner.TrustFile }`, `func SignBundle(priv ed25519.PrivateKey, b TrustBundle) ([]byte, error)`, `func VerifyBundle(inv Invite, data []byte, name string, hostKey ssh.PublicKey) (runner.TrustFile, error)`
  - `type Pending struct { Name string; HostKey ssh.PublicKey; Address tailcat.Addr; Fingerprint string; Replacement bool }`
  - `var ErrRefused`, `var ErrClientKeyRevoked` (its text points to `allmyram rotate-client-key`)
  - `type LaptopHello struct { Owner ssh.PublicKey; ClientKey ssh.PublicKey; Revocations *trust.Revocations; NodeKey key.NodePublic; TailnetPeer netip.Addr }`
  - `type LaptopHooks struct { IsReplacement func(name string, hostKey ssh.PublicKey, addr tailcat.Addr) bool; Approve func(context.Context, Pending) (bool, error); Finish func(ctx context.Context, p Pending, runnerRevs []trust.Revocation) (hostCert *ssh.Certificate, revs *trust.Revocations, err error); Commit func(Pending) error }`
  - `func RunLaptop(ctx context.Context, conn net.Conn, peer netip.Addr, inv Invite, signKey ed25519.PrivateKey, hello LaptopHello, h LaptopHooks) (Pending, error)`
  - `type RunnerParams struct { Name string; HostKey ssh.Signer; Address tailcat.Addr; NodeKey key.NodePublic; Owner ssh.PublicKey; Revocations *trust.Revocations; ShowFingerprint func(string) }`
  - `type RunnerResult struct { Owner ssh.PublicKey; HostCert *ssh.Certificate; Revocations *trust.Revocations; Bundle []byte }`
  - `func RunRunner(ctx context.Context, conn net.Conn, inv Invite, p RunnerParams, save func(RunnerResult) error) (RunnerResult, error)`
  - an unexported `exchangeTimeout = 30 * time.Second` and `ackTimeout = 30 * time.Second` that tests can shorten

The message flow, each a JSON body in a frame:

1. laptop → runner: `{commitment}` = SHA-256 of the commit tag, the laptop's nonce, and its whole hello body.
2. runner → laptop: `{body, sig}`; body = `{nonce, name, host_key, address, node_key, owner?, revocations?}`; `sig` is the host key's signature over the runner tag and body.
3. laptop → runner: `{nonce, body}` (the reveal); body = `{owner, client_key, revocations, node_key, tailnet_peer, invite_sign_key}`.
4. Both compute the fingerprint. The laptop calls `Approve` with no exchange deadline; on refusal it sends `{refused}`.
5. laptop → runner: `{host_cert, revocations, bundle}`.
6. runner → laptop: `{done}` after `save` succeeded; laptop calls `Commit`, then sends `{ack}`.

Checks: the laptop verifies the hello signature with the host key in it, that `transport.NodeAddr(node_key) == peer`, a valid runner name (`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`), and, when the runner's owner equals its own, each runner revocation; if one revokes `hello.ClientKey` it sends `{refused}` and returns `ErrClientKeyRevoked` before `Approve`. The runner checks the reveal against the commitment and `invite_sign_key == inv.SignKey` before calling `ShowFingerprint`; on step 5 it checks the host certificate with `trust.CheckHostCert(owner, cert, now, HostCheck{Name, HostKey})` and its day key with `CheckDayCert` at now, the revocations under that owner, and `VerifyBundle`; with the same owner it merges revocations, with a new owner it replaces them. Steps 1–3 and 5–6 run under `exchangeTimeout` per step; the runner waits for step 5 until `ctx` ends.

- [ ] **Step 1: Write the failing tests** (both sides over `net.Pipe`, real keys)

```go
func TestJoinHappyPath(t *testing.T)            // equal fingerprints; Commit got name, address, host key; save got a host
	// cert passing CheckHostCert and a bundle passing VerifyBundle with the laptop's node key and peer
func TestRefusalWritesNothing(t *testing.T)     // Approve false: save and Commit never called; both return ErrRefused
func TestRewrittenMessageChangesFingerprint(t *testing.T) // a relay rewrites the runner's name: the two fingerprints differ
func TestRevealMismatch(t *testing.T)           // reveal not matching the commitment: runner errors, ShowFingerprint not called
func TestInviteSignKeyMismatch(t *testing.T)    // runner holds an invite with another sign key: stops before ShowFingerprint
func TestNodeKeyMismatch(t *testing.T)          // peer != NodeAddr(claimed key): laptop errors before Approve
func TestRunnerRevokedClientKey(t *testing.T)   // ErrClientKeyRevoked; Approve, save, Commit not called
func TestRevocationsUnioned(t *testing.T)       // same owner: the runner ends with both sides' revocations
func TestNewOwnerReplacesRevocations(t *testing.T)
func TestOversizeFrame(t *testing.T)            // a 64 KiB + 1 frame: error, nothing read beyond the limit
func TestExchangeDeadline(t *testing.T)         // the runner says nothing: the laptop errors after the (shortened) timeout
func TestParseInvite(t *testing.T)              // round trip; surrounding spaces and a line break inside accepted;
	// last 10 characters cut: error; wrong prefix: error
func TestBundleTamper(t *testing.T)             // changed allowed list, other name, other host key: VerifyBundle errors
func TestFingerprintFormat(t *testing.T)        // matches ^[A-Z2-7]{4}-[A-Z2-7]{4}$
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/join/`
Expected: FAIL

- [ ] **Step 3: Implement** the files above to the flow and checks listed.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/join/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/join
git commit -m "join: add the invite, the committed exchange and the signed trust bundle"
```

---

### Task 11: owner — inviting a runner, and finding the tailnet IP

**Files:**
- Create: `internal/owner/invite.go`, `internal/owner/tailnet.go`, `internal/owner/invite_test.go`, `internal/owner/tailnet_test.go`

**Interfaces:**
- Consumes: Tasks 4 (`laptopdir.UpdateConfig`), 8, 9, 10.
- Produces:
  - `type InviteOptions struct { TailnetPeer netip.Addr; Approve func(context.Context, join.Pending) (bool, error); Wait time.Duration; Log io.Writer }` (`Wait` defaults to 15 min)
  - `type Inviting struct { Invite join.Invite; TailnetPeer netip.Addr; … }`
  - `func (l *Laptop) StartInvite(ctx context.Context, opts InviteOptions) (*Inviting, error)`
  - `func (i *Inviting) Wait(ctx context.Context) (join.Pending, error)`
  - `func (l *Laptop) joinHooks(…) join.LaptopHooks` (unexported; tested directly)
  - `func DetectTailnetIP(ctx context.Context) (netip.Addr, error)` with package vars `tailscaleIP func(context.Context) ([]byte, error)` (runs `tailscale ip -4`) and `interfaceAddrs func() (map[string][]netip.Prefix, error)` for tests

- [ ] **Step 1: Write the failing tests**

```go
func TestDetectPrefersTailscaleCLI(t *testing.T)  // CLI says 100.101.1.2: that, whatever the interfaces say
func TestDetectUtun32(t *testing.T)               // no CLI; utun4 has 100.101.1.2/32: that
func TestDetectTailscale0(t *testing.T)           // no CLI; tailscale0 has 100.101.1.2/32: that
func TestDetectIgnoresQuad100AndOthers(t *testing.T) // 100.100.100.100 and a 100.64/10 address on en0 are not candidates
func TestDetectAmbiguous(t *testing.T)            // two candidates: error mentions --tailnet-peer
func TestJoinWritesClientJSONAfterAck(t *testing.T) // hooks + join.RunRunner over net.Pipe: client.json gains
	// {address, host_key}, keeps other runners, stays 0600; nothing written before the runner's done
func TestJoinReplacementUpdatesEntry(t *testing.T) // existing smaug entry with another host key: Pending.Replacement;
	// afterwards only the new host key and address
func TestRevokeDuringApprovalIncluded(t *testing.T) // a revocation added while Approve blocks reaches the runner in step 5
func TestJoinSignsHostCertWithDayKey(t *testing.T)  // expired day key: one prompt, then the host cert's day key is the new one
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/owner/ -run 'Detect|Join|Revoke'`
Expected: FAIL

- [ ] **Step 3: Implement**

`StartInvite`: detect the tailnet IP unless given; `ed25519.GenerateKey`; `transport.ListenInvite`. `Wait`: `Accept` within `Wait`; peer IP from `conn.RemoteAddr()`; `join.RunLaptop` with hooks: `IsReplacement` reads `client.json`; `Finish` takes `revocations.lock` and holds it until `Commit` returns (release in `Wait` after `RunLaptop` returns), merges the runner's revocations when owners match, makes a day key if needed (`EnsureClientCert(ctx, true)`, as the owner is at the screen approving), signs the host certificate, and builds the bundle (`Trust{owner.pub, [laptop node key], tailnet peer}`); `Commit` calls `laptopdir.UpdateConfig` to set the runner's entry. Then `Drain` with a 5 s timeout and `Close`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/owner/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/owner
git commit -m "owner: invite a runner and approve it by fingerprint"
```

---

### Task 12: owner — revoke, rotate, renew, remove, info

**Files:**
- Create: `internal/owner/manage.go`, `internal/owner/info.go`, `internal/owner/manage_test.go`, `internal/owner/info_test.go`

**Interfaces:**
- Consumes: Tasks 4, 8, 11.
- Produces:
  - `type PushReport struct { Reached []string; NotReached map[string]error }`
  - `var ErrActiveKey` (text points to `rotate-client-key`)
  - `func (l *Laptop) Revoke(ctx context.Context, key ssh.PublicKey) (PushReport, error)`
  - `func (l *Laptop) RotateClientKey(ctx context.Context) (PushReport, error)`
  - `func (l *Laptop) Renew(ctx context.Context, runner string) error`
  - `func (l *Laptop) Remove(runner string) error`
  - `type RunnerInfo struct { Name string; HostCertExpires time.Time }` (zero when never seen)
  - `type Info struct { OwnerFingerprint string; OwnerInAgent bool; AgentErr error; ClientKeyFingerprint string; ApprovalOK, ClientKeyRevoked bool; DayKeyExpires, ClientCertExpires time.Time; Runners []RunnerInfo; Revocations int }`
  - `func (l *Laptop) Info(ctx context.Context) (Info, error)`

- [ ] **Step 1: Write the failing tests** (runners are in-process `sshsrv` servers reached through the client test dialer)

```go
func TestRevokeRefusesActiveKey(t *testing.T)    // errors.Is(err, ErrActiveKey); 0 signs
func TestRevokePushesAndReports(t *testing.T)    // two runners, one unreachable: Reached [a], NotReached {b}; a refuses the key at once
func TestRevokeAtCap(t *testing.T)               // 256 held: error mentions init and rejoin; 0 signs
func TestRotateReachesOfflineRunnerLater(t *testing.T) // b offline during rotate: old key file gone; later b admits the
	// new key and holds the old key's revocation after one connection
func TestRotatePrompts(t *testing.T)             // exactly 2 signs with a valid day key
func TestRenewAfterExpiry(t *testing.T)          // expired host cert: normal Load+call fails; Renew succeeds; then it works
func TestRemove(t *testing.T)                    // entry gone, other entries kept, nothing sent to the runner
func TestInfoNeverSigns(t *testing.T)            // 0 signs, even with an expired day key
func TestInfoReports(t *testing.T)               // fingerprints, ApprovalOK, expiries, runners from host-expiry.json, count
func TestInfoShowsRevokedActiveKey(t *testing.T) // laptop holds a revocation of its own key: ClientKeyRevoked
func TestInfoWithoutAgent(t *testing.T)          // socket missing: OwnerInAgent false, AgentErr set, rest filled
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/owner/ -run 'Revoke|Rotate|Renew|Remove|Info'`
Expected: FAIL

- [ ] **Step 3: Implement**

`Revoke`: refuse the active key and a full set; `laptopdir.UpdateRevocations` with `SignRevocation` (prompt); push with `client.Load(cfg, name, …)` and `SyncTrust` to every runner, collecting the report. `RotateClientKey`: new ed25519 key; `SignApproval` (prompt); `EnsureClientCert(ctx, true)`-style day key; sign the new certificate; replace client key, certificate and approval atomically, in that order with the old files removed last; `SignRevocation` of the old key (prompt) and push as `Revoke` does, connecting as the new key. `Renew`: `client.Load` with `RelaxHostExpiry` and `SignHost`, then `RenewHostCert`. `Remove`: `laptopdir.UpdateConfig` deleting the entry. `Info` reads files only and asks the agent only `List`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/owner/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/owner
git commit -m "owner: revoke, rotate the client key, renew, remove and report"
```

---

### Task 13: CLI — the new commands, and the old ones removed

**Files:**
- Create: `cmd/allmyram/owner.go`, `cmd/allmyram/owner_test.go`, `cmd/allmyram/join.go`, `cmd/allmyram/join_test.go`
- Modify: `cmd/allmyram/main.go`
- Delete: `cmd/allmyram/ca.go`, `cmd/allmyram/ca_test.go`, `internal/ca/` (move any helper still used, such as `createExclusive`, `writeFileAtomic`, `runnerNameRE`, into the file that uses it; point `internal/transport/tailcat_integration_test.go` at `trust`)

**Interfaces:**
- Consumes: Tasks 5, 10, 11, 12.
- Produces these commands (each `-h` gives when to use it, as the existing commands do):
  - `allmyram init --owner-key SHA256:… [--agent-socket PATH] [--new-owner]`
  - `allmyram invite [--tailnet-peer IP]` — prints the tailnet IP it chose and the invite; at a terminal asks `Approve <name> (new runner|replacement for <name>), fingerprint XXXX-XXXX? [y/N]`; without a terminal it refuses to start (nothing can approve)
  - `allmyram join --name NAME --host-key FILE --state-dir DIR` — invite on stdin, fingerprint and progress on stderr, the trust bundle on stdout; writes `host-cert.pub` and `revocations` in the state dir and creates `tailcat-key.json` there (`transport.ServerAddress`)
  - `allmyram install-step check-invite` (invite on stdin), `install-step host-key --out FILE`, `install-step write-trust --etc DIR --name NAME --host-key FILE.pub --bundle FILE [--tailnet-peer IP]` (invite on stdin; `VerifyBundle`, `Validate`, then `json.Marshal` to `DIR/trust.json` 0640), `install-step set-tailnet-peer --etc DIR IP` — the usage says they are for `install.sh`, not for direct use
  - `allmyram revoke KEY` (a `.pub` file or an authorized-key line), `rotate-client-key`, `renew RUNNER`, `remove RUNNER`, `renew-day-key`, `info`
  - `ca` and `keygen` gone from the usage text and the dispatch

- [ ] **Step 1: Write the failing tests**

```go
func TestUsageListsNewCommands(t *testing.T)         // init, invite, join, revoke, rotate-client-key, renew, remove, renew-day-key, info listed; no ca, no keygen
func TestRemovedCommandsFail(t *testing.T)           // `allmyram ca init` and `allmyram keygen` exit 2 with "unknown command"
func TestInstallStepCheckInvite(t *testing.T)        // good invite: 0; truncated: 1 with a message; nothing written anywhere
func TestInstallStepWriteTrust(t *testing.T)         // valid bundle: trust.json parses with runner.LoadConfig's reader, mode 0640
func TestInstallStepWriteTrustForged(t *testing.T)   // bundle signed by another key: 1, no trust.json
func TestInstallStepTailnetPeerOverride(t *testing.T)
func TestInviteNeedsTerminal(t *testing.T)           // stdin not a terminal: 1 before listening
func TestInfoOutput(t *testing.T)                    // one line each for owner, agent, client key, day key, client cert, each runner, revocations
func TestRevokeParsesKeyFileAndLine(t *testing.T)
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./cmd/allmyram/`
Expected: FAIL

- [ ] **Step 3: Implement** the commands as thin wrappers: parse flags, call the library, print. Prompts and the terminal check live only here.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `just test && just vet && go test -tags integration ./internal/transport/`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add -u cmd/allmyram internal/ca internal/transport
git add cmd/allmyram/owner.go cmd/allmyram/owner_test.go cmd/allmyram/join.go cmd/allmyram/join_test.go
git commit -m "cli: add init, invite, join and the owner commands; remove ca and keygen"
```

---

### Task 14: install.sh and its README

**Files:**
- Modify: `deploy/linux/install.sh`, `deploy/linux/README.md`

**Interfaces:**
- Consumes: Task 13's `join` and `install-step` commands.

- [ ] **Step 1: Change `install.sh`**

- `--join` is a plain flag and, unlike the others, is never stored for reruns. Right after argument parsing and the sudo check, before any other step: read the invite (`if [[ -t 0 ]]; then read -r -p "Invite: " invite </dev/tty; else read -r invite; fi`), then `"$bin_dir/allmyram" install-step check-invite` with the invite piped in; die on failure.
- `--ca-pub`, `--host-cert`, `--allowed`: die with "removed: join with --join instead (see README)".
- Host key: `install-step host-key --out "$host_key"` replaces `allmyram keygen`. `--host-key` stays; a different key removes `$lib/runner/state/host-cert.pub` and says the runner must rejoin.
- With `--join`, after binaries, directories and units are installed and the runner is stopped: `printf '%s\n' "$invite" | runuser -u allmyram-runner -- /usr/local/bin/allmyram join --name "$name" --host-key "$host_key" --state-dir "$lib/runner/state" >"$tmp/bundle"` (a pipe, never a here-string, so the invite is not written to a temp file); then `printf '%s\n' "$invite" | /usr/local/bin/allmyram install-step write-trust --etc "$etc" --name "$name" --host-key "$host_key.pub" --bundle "$tmp/bundle" ${peer:+--tailnet-peer "$peer"}`; `chown root:allmyram-runner "$etc/trust.json"`; remove the old `ca.pub`, `runner-host-key-cert.pub`, `allowed-clients`, `tailnet-peer` from `$etc`.
- `--tailnet-peer` without `--join`: `install-step set-tailnet-peer`.
- `runner_ready` means `$etc/trust.json` and `$lib/runner/state/host-cert.pub` exist. `runner.json` keeps `name` and the paths, adds `"trust_file": "$etc/trust.json"`, drops `egress_check_tailnet_peer`, `allowed`, `ca_public_key`, `host_cert`.
- The not-ready message: run `allmyram invite` on the laptop, then `sudo bash install.sh --join` here.
- Update the header comment (flags, exit statuses, what it changes).

- [ ] **Step 2: Check the script**

Run: `bash -n deploy/linux/install.sh && shellcheck deploy/linux/install.sh`
Expected: no output. (If `shellcheck` is not installed, say so in the report; do not skip `bash -n`.)

- [ ] **Step 3: Rewrite the setup part of `deploy/linux/README.md`**

The owner's steps become: `allmyram init` once on the laptop (with a current-biometry Secretive key), `allmyram invite` on the laptop, `sudo bash install.sh --name NAME --join` on the runner, paste, compare fingerprints, approve. Cover renewal (automatic; `allmyram renew` after a long absence), `revoke`, `rotate-client-key`, `info`, and recovery from a lost owner key. Remove every `ca`, `keygen`, `client-key`-into-`--allowed` and `.addr`-file step. Run `rg -n 'ca init|ca sign|keygen|--ca-pub|--host-cert|--allowed|tailcat-key.json.addr' deploy docs --glob '!docs/superpowers/**'` and fix every hit.

- [ ] **Step 4: Commit**

```bash
git add deploy/linux/install.sh deploy/linux/README.md
git commit -m "deploy: join a runner by invite in install.sh"
```

---

### Task 15: acceptance — init on the laptop, join smaug, use it

**Files:**
- Create: `docs/acceptance/2026-11-24-join-by-invite.md` (follow the form of the existing files in `docs/acceptance/`)

This is the end-to-end check with real hardware: the laptop's Secretive key, real tailcat, smaug. Gavin touches the sensor and compares fingerprints; ask him before each step that needs him.

- [ ] **Step 1:** Gavin makes a current-biometry key in Secretive. `allmyram init --owner-key <its fingerprint>`. Expected: two Touch ID prompts; `allmyram info` shows the owner key in the agent, the approval valid, a day key with about 24 h left, no runners.
- [ ] **Step 2:** `just build-linux`, copy `deploy/linux/` and the binaries to smaug. `allmyram invite` on the laptop; `sudo bash install.sh --name smaug --join` on smaug; paste. Expected: the same fingerprint on both screens, "new runner" (or "replacement" if smaug is in `client.json` from before the cutover); after approval, the install finishes with "egress self-check: passed", and `client.json` lists smaug with its host key.
- [ ] **Step 3:** `allmyram run --runner smaug -- <a short Transpire test command used in earlier acceptance runs>`. Expected: output and exit status as before; no Touch ID prompt.
- [ ] **Step 4:** Revocation: write a spare ed25519 key, `allmyram revoke spare.pub` (one prompt), `allmyram info` shows one revocation; on smaug, `sudo cat /var/lib/allmyram/runner/state/revocations | wc -c` is non-zero.
- [ ] **Step 5:** `allmyram rotate-client-key` (two prompts); `allmyram run` still works; `allmyram info` shows the new client key fingerprint and two revocations.
- [ ] **Step 6:** `allmyram renew smaug`. Expected: `info` shows smaug's host certificate ending about 30 days out.
- [ ] **Step 7:** Rerun `sudo bash install.sh` on smaug without `--join`. Expected: the runner restarts, keeps its trust and host certificate, and `allmyram run` works without rejoining.
- [ ] **Step 8:** Write the acceptance record (what was run, what was seen, anything surprising, including whether Secretive signed the approval and revocation blobs as plain agent signatures) and commit:

```bash
git add docs/acceptance/2026-11-24-join-by-invite.md
git commit -m "docs: record the join-by-invite acceptance run on smaug"
```
