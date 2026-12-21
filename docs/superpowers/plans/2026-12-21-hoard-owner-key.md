# The Owner Key in Hoard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Hoard makes allmyram's owner key in the Secure Enclave, serves it to the CLI as an ssh-agent for that one key, and sets the laptop up, so setup needs no Secretive and no finger on the laptop.

**Architecture:** The Go CLI keeps signing through an ssh-agent; it learns Hoard's socket path, picks Hoard's key when `init` is given none, and starts Hoard when its socket is dead. Hoard gains a key store (enclave handle files), a two-message ssh-agent on a unix socket, and an Owner Key model that drives a setup screen and a Settings section by running `allmyram setup-state` and `allmyram init --json`.

**Tech Stack:** Go (`golang.org/x/crypto/ssh`, `ssh/agent`), Swift 6.2 (CryptoKit `SecureEnclave`, LocalAuthentication, Network-free POSIX sockets, Swift Testing as the existing tests use), SwiftUI.

**Spec:** `docs/superpowers/specs/2026-12-21-hoard-owner-key-design.md`

## Global Constraints

- Hoard's files: `~/Library/Application Support/Hoard/` (mode 0700) holding `owner-key`, `owner-key.new`, `agent.sock`, `agent.lock`. Key files are mode 0600.
- The key is P-256; to allmyram it is `ecdsa-sha2-nistp256`.
- The prompt option is one Swift constant, `OwnerKeyBuild.prompts = true`. A key keeps the policy it was made with.
- With the prompt on, the access control is user presence (Touch ID, Apple Watch or password). Never a biometry-only flag.
- The agent answers ssh-agent messages 11 (list) and 13 (sign) only; everything else gets 5 (failure).
- `--owner-key` and `--agent-socket` keep working exactly as today when given.
- Go: renewal rules do not change (`EarlyRenewal`, `RefreshClientCert` never asks the owner key).
- No test may touch `~/Library/Application Support/Hoard`, `~/.config/allmyram`, or raise a prompt: every path and the launcher are injected.
- Commit subjects are `subsystem: imperative summary`. Push `wip/hoard-owner-key` after each commit and check `roborev job list`.
- Go tests: `go test ./internal/... ./cmd/...`. App tests: `just app-test`.
- User-facing text never says "Secretive" or "Touch ID" unless it is about another agent.

## Review Focus

1. **Hoard quits while a signature is waiting on a prompt.** The CLI's command should fail with the agent's error, not hang. (Task 6)
2. **`owner-key` is unreadable or from another Mac.** Hoard lists no keys, Settings says the key is lost, nothing crashes. (Tasks 4, 8)
3. **The owner cancels the macOS prompt.** The agent answers failure, `init` leaves the laptop as it was, the sheet offers Try Again. (Tasks 6, 8)
4. **An oversized or truncated agent request.** The connection is closed; the agent keeps serving others. (Task 6)
5. **A request Hoard can't classify** (a certificate with odd fields, an unknown tag). The prompt says it doesn't recognize the request; signing still works. (Task 5)

---

### Task 1: Check the enclave from a signed, hardened binary

The spec's first risk. No product code.

**Files:**
- Create: `spike/enclave-signed/main.swift`, `spike/enclave-signed/README.md`

- [ ] **Step 1:** Write `main.swift`: make a `SecureEnclave.P256.Signing.PrivateKey` with access control `[.privateKeyUsage, .userPresence]` and an `LAContext` whose `localizedReason` is `"renew allmyram's day key, good until 14:02 tomorrow"`, reload it from `dataRepresentation`, sign `"x"`, print `ok` and the signature length. A second run with argument `silent` uses no access control.
- [ ] **Step 2:** Build with `swiftc`, sign with `codesign --force --options runtime --timestamp=none --sign "Developer ID Application: Transpire LLC (NKU75CHVY2)"`, run both modes.
  Expected: `silent` prints `ok 64` with no dialog. The prompted mode shows a dialog. Record in `README.md`: the dialog's exact text, whether a password works with no Touch ID, and whether any entitlement was needed.
- [ ] **Step 3:** If the flags or the reason don't work as the spec says, stop and tell Gavin before any other task.
- [ ] **Step 4:** Commit: `spike: check the enclave key from a signed binary`.

### Task 2: The CLI knows Hoard's socket and picks Hoard's key

**Files:**
- Modify: `internal/laptopdir/laptopdir.go`, `internal/owner/init.go`, `cmd/allmyram/owner.go`
- Test: `internal/laptopdir/laptopdir_test.go`, `internal/owner/init_test.go`, `cmd/allmyram/owner_test.go` (or the file `runInit`'s tests live in)

**Interfaces:**
- Produces:
  - `laptopdir.HoardAgentSocket(home string) string` → `home + "/Library/Application Support/Hoard/agent.sock"`.
  - `owner.InitOptions.HoardSocket string`: where Hoard's agent is; empty means there is none (non-darwin, tests).
  - `owner.ErrNoHoardKey` and `owner.HoardKey(ctx, socket string) (ssh.PublicKey, error)`: the one key Hoard offers; `ErrNoHoardKey` when it offers none or two; the dial error wrapped when nobody answers.
  - `InitOptions.OwnerFingerprint == ""` means "use Hoard's key".

- [ ] **Step 1: Failing tests** in `init_test.go`, using `trusttest.StartAgent`:
  - `TestInitUsesHoardKey`: agent with one P-256 key as `HoardSocket`, no fingerprint, no `AgentSocket` → succeeds, `res.OwnerFingerprint` is that key's, and `client.json`'s `owner_agent_socket` equals the Hoard socket.
  - `TestInitHoardNoKey`: empty agent → error containing `open Hoard and choose Set Up, or pass --owner-key`.
  - `TestInitHoardTwoKeys`: two keys → error containing `Hoard is replacing its owner key; finish that in Hoard's Settings first`.
  - `TestInitAgentSocketNeedsOwnerKey`: `AgentSocket` set, no fingerprint → error containing `--owner-key`; Hoard's socket is never dialed (point `HoardSocket` at a path that doesn't exist).
  - `TestInitNewOwnerRefusesHoardCurrentKey`: laptop already set up from the Hoard agent's key; `NewOwner` with no fingerprint → error containing `already this laptop's owner key`, and `client.json` is byte-for-byte unchanged.
  - `TestInitNewOwnerSameKeyExplicit`: same, but with the fingerprint given → succeeds (today's behavior; a stopped replacement must be finishable).
  - `TestInitFinishesStoppedFirstSetup`: `owner.pub` holds the key, no `client.json` → `Init` without `NewOwner` succeeds.
  - `TestInitExistingOwnerStillRefused`: `owner.pub` and `client.json` exist → today's `already has an owner` error.
- [ ] **Step 2:** Run `go test ./internal/owner -run TestInit`; the new ones fail.
- [ ] **Step 3:** Implement. In `Init`: resolve the key first (`HoardKey` when neither is given; today's path otherwise), with a 5-second context on the listing. The existing-owner check allows the stopped first setup. `runInit` drops `requireFlags` for `owner-key`, fills `HoardSocket` from `laptopdir.HoardAgentSocket(home)` on darwin only, and gains `--json` printing `{"owner_fingerprint","client_key_fingerprint","dropped_runners":[],"dropped_sinks":[]}` (arrays never null).
- [ ] **Step 4:** Tests pass; `go vet ./...`.
- [ ] **Step 5:** Commit: `init: use Hoard's owner key when none is named`.

### Task 3: The CLI starts Hoard, and its words stop assuming Secretive

**Files:**
- Create: `internal/owner/hoard.go`, `internal/owner/hoard_test.go`
- Modify: `internal/owner/laptop.go` (`connectOwner`, `Laptop`), `internal/owner/init.go`, `internal/owner/info.go`, `cmd/allmyram/owner.go`, `internal/laptopdir/laptopdir.go` (`ErrDayKeyBusy`), `cmd/allmyram/main.go`
- Test: existing tests that quote the changed strings (`hints_test.go`, `info_test.go`, `cmd/allmyram/*_test.go`, `app/macos` fixtures that quote `ErrDayKeyBusy`)

**Interfaces:**
- Produces:
  - `owner.HoardStarter func() error`; `owner.StartHoard` is the real one: `open -g <app>` when `os.Executable()` (symlinks resolved) ends `/Contents/Helpers/allmyram`, else `open -g -b org.allmyram.hoard`.
  - `owner.reachHoard(ctx, socket, hoardSocket string, start HoardStarter, wait time.Duration) error`: nil at once when `socket != hoardSocket` or the socket answers; else `start()`, poll every 100ms for `wait`, then `ErrHoardNotRunning`.
  - `owner.ErrHoardNotRunning` = `Hoard holds the owner key and isn't running; open Hoard and try again`.
  - `owner.HoardStartWait = 10 * time.Second`.
  - `Laptop.HoardSocket string`, `Laptop.StartHoard HoardStarter` (nil means `StartHoard`), set by `owner.Open`.
  - `owner.SetupState` and `owner.ReadSetupState(configPath string) (SetupState, error)`: `{SetUp bool; OwnerFingerprint, OwnerAgentSocket string; Runners, Sinks []string}` from files alone, no agent contact. Not set up (no `client.json`) is not an error.
  - `allmyram setup-state [--config]` prints it as JSON: `{"set_up","owner_fingerprint","owner_agent_socket","runners":[],"sinks":[]}`.

- [ ] **Step 1: Failing tests** in `hoard_test.go`:
  - `TestReachHoardOtherAgent`: socket differs → nil, starter never called.
  - `TestReachHoardStartsIt`: socket dead; the starter starts a `trusttest` agent on that path → nil, starter called once.
  - `TestReachHoardGivesUp`: starter does nothing, `wait` 300ms → `errors.Is(err, ErrHoardNotRunning)`.
  - `TestReachHoardStartFails`: starter returns an error → `ErrHoardNotRunning` wrapping it.
  - `TestRenewStartsHoard`: a `Laptop` whose `owner_agent_socket` is its `HoardSocket`, agent stopped, starter restarts it → `RenewDayKey` succeeds.
  - `TestReadSetupState`: not set up; set up with two runners and a sink (names sorted).
- [ ] **Step 2:** Run; they fail.
- [ ] **Step 3:** Implement. `connectOwner` and `Info`'s agent check call `reachHoard` first; `Init` does for the Hoard path. Reword:
  - `init` help: `once on the laptop, to set it up from the owner key: Hoard's, when Hoard has made one, or one held in an ssh-agent and named by --owner-key. …` and drop `(two Touch ID prompts)` for `the owner key is asked for two signatures`.
  - `renew-day-key`, `revoke`: `(one Touch ID prompt)` → `(the owner key may ask you to approve)`.
  - `info`'s line: `does not offer the owner key (if it is lost, …)`; when the socket is Hoard's: `Hoard does not offer the owner key: it is lost (make a new one in Hoard's Settings)`, and unreachable: `Hoard isn't running`.
  - `connectOwner`'s lost hint: for Hoard, `make a new owner key in Hoard's Settings, then rejoin each runner`; otherwise `make a new key in your ssh-agent, run …`.
  - `ErrDayKeyBusy`: `…which may be waiting for you to approve a signature`.
  - `findAgentKey`'s hint drops `such as Secretive's`.
- [ ] **Step 4:** `go test ./...` and `just app-test` pass with the strings updated wherever tests and fixtures quote them.
- [ ] **Step 5:** Commit: `owner: start Hoard when it holds the owner key and isn't running`.

### Task 4: Keys in the enclave and on disk (HoardKit)

**Files:**
- Create: `app/macos/Sources/HoardKit/OwnerKey.swift`, `app/macos/Sources/HoardKit/OwnerKeyStore.swift`, `app/macos/Sources/HoardKit/SSHWire.swift`
- Test: `app/macos/Tests/HoardKitTests/OwnerKeyStoreTests.swift`, `SSHWireTests.swift`

**Interfaces:**
- Produces:
  ```swift
  public enum OwnerKeyBuild { public static let prompts = true }

  /// A key the agent can sign with. `reason` is shown by macOS when the key prompts.
  public protocol OwnerKeySigner: Sendable {
      var publicKeyX963: Data { get }          // 65 bytes, 0x04 || X || Y
      var prompts: Bool { get }
      func signature(for data: Data, reason: String) throws -> Data   // raw r || s, 64 bytes
  }
  public struct SoftwareOwnerKey: OwnerKeySigner   // CryptoKit P256, for tests; init(prompts:)
  public struct EnclaveOwnerKey: OwnerKeySigner    // init(handle: Data, prompts: Bool) throws

  /// Makes and reloads keys; the enclave in the app, software keys in tests.
  public protocol OwnerKeyMaker: Sendable {
      func make(prompts: Bool) throws -> (handle: Data, key: any OwnerKeySigner)
      func load(handle: Data, prompts: Bool) throws -> any OwnerKeySigner
  }
  public struct EnclaveKeyMaker: OwnerKeyMaker
  public struct SoftwareKeyMaker: OwnerKeyMaker    // handle is the key's raw bytes

  public enum SSHWire {
      static func publicKeyBlob(_ x963: Data) -> Data          // string "ecdsa-sha2-nistp256", string "nistp256", string Q
      static func fingerprint(_ x963: Data) -> String          // "SHA256:" + unpadded base64 of SHA-256(blob)
      static func signatureBlob(rawRS: Data) -> Data           // string "ecdsa-sha2-nistp256", string(mpint r, mpint s)
  }

  public final class OwnerKeyStore: Sendable {
      public init(directory: URL, maker: any OwnerKeyMaker)
      public var owner: (any OwnerKeySigner)? { get }           // nil: no file, or it doesn't load
      public var ownerFileExists: Bool { get }                  // true with owner nil means lost
      public var candidate: (any OwnerKeySigner)? { get }
      public func makeOwner(prompts: Bool) throws -> any OwnerKeySigner       // first setup; reuses any key that loads, whatever its policy; `prompts` is for a key it has to make
      public func makeCandidate(prompts: Bool) throws -> any OwnerKeySigner   // writes owner-key.new, replacing any there
      public func promoteCandidate() throws                     // owner-key.new → owner-key, atomically
      public func discardCandidate() throws
      public func settleLeftover(ownerFingerprint: String?)     // at launch: promote a candidate with this fingerprint, delete any other
      public var keys: [any OwnerKeySigner] { get }             // owner then candidate, those that load
  }
  ```
- Key file format: JSON `{"prompts": Bool, "handle": base64}`.
- `EnclaveOwnerKey` with `prompts` loads with an `LAContext` whose `localizedReason` is `reason`, per signature. Flags as Task 1 found them to work.

- [ ] **Step 1: Failing tests** (all with `SoftwareKeyMaker` and a temp directory):
  - `fingerprintMatchesSshKeygen`: write `SSHWire.publicKeyBlob` as an authorized-key line, run `/usr/bin/ssh-keygen -lf`, compare its `SHA256:…` with `SSHWire.fingerprint`.
  - `signatureBlobMpints`: an `r` with the top bit set gets a leading zero byte; leading zero bytes of a short `s` are trimmed.
  - `makeOwnerWritesPrivateFile`: file mode 0600, directory 0700, JSON has `prompts`.
  - `makeOwnerReusesWorkingKey`: second call returns the same public key, and so does a call with the other policy; the key keeps the policy it was made with, also after a reload from disk.
  - `ownerLostWhenHandleDoesNotLoad`: file with garbage handle → `owner == nil`, `ownerFileExists`, `keys` empty; `makeOwner` then replaces it.
  - `candidateBesideOwner`: `keys` has two; `promoteCandidate` leaves one, the candidate's; `discardCandidate` leaves the old owner.
  - `settleLeftoverPromotes` / `settleLeftoverDeletes`.
  - `enclaveRoundTrip` (enabled only if `SecureEnclave.isAvailable`, with `prompts: false`): make, reload from the handle, sign, verify with CryptoKit.
- [ ] **Step 2:** `just app-test --filter OwnerKey` fails to build.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Tests pass.
- [ ] **Step 5:** Commit: `app: keep the owner key's handle and a candidate beside it`.

### Task 5: What the prompt says

**Files:**
- Create: `app/macos/Sources/HoardKit/SigningRequest.swift`
- Create: `internal/trust/hoardfixture_test.go` (writes the fixtures when run with `-update`), `app/macos/Tests/HoardKitTests/Fixtures/signing/*.bin`
- Test: `app/macos/Tests/HoardKitTests/SigningRequestTests.swift`

**Interfaces:**
- Produces: `public enum SigningRequest { public static func reason(for data: Data, timeZone: TimeZone) -> String }`. macOS puts the app's name in front (wording as Task 1 recorded), so reasons are verb phrases:
  - day-key certificate (key type `ssh-ed25519-cert-v01@openssh.com`, key ID `allmyram day key`): `renew allmyram's day key, good from <after> until <before>`, times as `yyyy-MM-dd HH:mm`.
  - any other certificate: `sign a certificate named "<key id>", good from <after> until <before>`.
  - `allmyram-client-key-v1\0`: `approve the client key <fingerprint>`.
  - `allmyram-revoke-v1\0`: `revoke the client key <fingerprint>, for good`.
  - `allmyram-sink-record-v1\0`: `change which sink allmyram's runners report to`; with an empty or all-zero node key (what `sinkRecordMessage` gets when the sink is removed), `stop allmyram's runners reporting to a sink, deleting telemetry they hold`.
  - anything else, or a recognized shape that doesn't parse: `sign a request Hoard doesn't recognize`.
- Layouts are in `internal/trust/signed.go` (`signedMessage`, `sinkRecordMessage`) and OpenSSH's PROTOCOL.certkeys; the fingerprint is of the subject key, the second field after the tag.

- [ ] **Step 1:** Write `hoardfixture_test.go`: with `-update`, write the exact bytes handed to the owner signer for a day-key certificate (fixed times 2026-12-21T22:00:00Z to 2026-12-22T22:05:00Z), an approval, a revocation and a sink record, each for fixed keys, and a sink record that clears the sink, plus a `.txt` beside each with the subject key's fingerprint. Without `-update` it checks the files are current. Run it with `-update`.
- [ ] **Step 2: Failing Swift tests**, one per fixture asserting the exact reason string (UTC), plus: empty data, a tag with a truncated body, a certificate type string followed by garbage → the "doesn't recognize" reason; a day-key-shaped certificate dated a year ahead still says its dates.
- [ ] **Step 3:** Implement. Step 4: tests pass (`go test ./internal/trust`, `just app-test --filter SigningRequest`).
- [ ] **Step 5:** Commit: `app: word the owner key's prompt from what it is asked to sign`.

### Task 6: The agent

**Files:**
- Create: `app/macos/Sources/HoardKit/OwnerKeyAgent.swift`
- Test: `app/macos/Tests/HoardKitTests/OwnerKeyAgentTests.swift`

**Interfaces:**
- Consumes: `OwnerKeySigner`, `SSHWire`, `SigningRequest.reason`.
- Produces:
  ```swift
  public final class OwnerKeyAgent: Sendable {
      public init(socket: URL, lock: URL, keys: @escaping @Sendable () -> [any OwnerKeySigner])
      public func start() throws -> Bool     // false: another Hoard holds the lock; nothing is touched
      public func stop()                     // closes the listener and every connection, removes the socket, drops the lock
  }
  ```
- Framing: `uint32` length then body; a length over 262144 closes the connection. Identity comment: `allmyram owner key`. A signature that throws (a cancelled prompt) answers 5. Signing runs off the accept loop, so a waiting prompt doesn't stop a listing.

- [ ] **Step 1: Failing tests** with software keys and a socket in a short temp path:
  - `sshAddListsTheKey`: `SSH_AUTH_SOCK=<sock> /usr/bin/ssh-add -l` exits 0 and prints the key's fingerprint.
  - `sshKeygenSignsAndVerifies`: `ssh-keygen -Y sign -f <pub> -n test` through the agent, then `ssh-keygen -Y verify` accepts it.
  - `noKeysListsNone`: `ssh-add -l` exits 1 with `The agent has no identities.`
  - `twoKeysDuringReplacement`: both listed; each signs.
  - `otherRequestsFail`: raw message 17 (add identity) gets a one-byte body `5`; a sign request for a key the agent doesn't hold gets `5`.
  - `oversizedAndTruncatedRequests`: length 0x7fffffff, and a length with half a body then close → that connection ends and `ssh-add -l` still works.
  - `refusedSignatureIsFailure`: a signer that throws → `5`.
  - `stopEndsAWaitingSignature`: a signer that blocks; `stop()` → the client's read ends within a second.
  - `secondAgentLeavesTheFirst`: second `start()` returns false; the first still answers.
  - `leftoverSocketIsReplaced`: a stale socket file with no lock holder → `start()` is true and answers.
  - `listingWhileSigningWaits`: with one signature blocked, `ssh-add -l` on another connection answers.
- [ ] **Step 2:** fail. **Step 3:** Implement with POSIX sockets and `flock` on `lock`. **Step 4:** pass.
- [ ] **Step 5:** Commit: `app: serve the owner key to allmyram as an ssh-agent`.

### Task 7: Hoard asks the CLI about setup

**Files:**
- Create: `app/macos/Sources/HoardKit/SetupCommand.swift`
- Tests use the real `allmyram` built into `.build/test-bin`, as `RealServeTests` does.
- Test: `app/macos/Tests/HoardKitTests/SetupCommandTests.swift`

**Interfaces:**
- Consumes: `allmyram setup-state`, `allmyram init --json` (Tasks 2, 3); `LinkCommand.run`.
- Produces:
  ```swift
  public struct SetupState: Decodable, Sendable, Equatable {
      public var setUp: Bool; public var ownerFingerprint: String; public var ownerAgentSocket: String
      public var runners: [String]; public var sinks: [String]
  }
  public struct InitOutcome: Decodable, Sendable, Equatable {
      public var ownerFingerprint: String; public var clientKeyFingerprint: String
      public var droppedRunners: [String]; public var droppedSinks: [String]
  }
  public enum SetupCommand {
      public static func state(_ cli: URL, config: String?) async throws -> SetupState        // 10s timeout
      public static func initLaptop(_ cli: URL, config: String?, ownerFingerprint: String,
                                    agentSocket: String, newOwner: Bool) async throws -> InitOutcome   // 5 min: the owner may be answering two prompts
  }
  ```
  Errors are `CLILinkError` carrying `init`'s last stderr line.

- [ ] **Step 1: Failing tests** against the real binary, a temp `--config`, and an `OwnerKeyAgent` with a software key: state of a fresh directory (`setUp == false`); `initLaptop` then state shows the fingerprint and socket; `initLaptop` again without `newOwner` throws with `already has an owner`.
- [ ] **Steps 2–4:** fail, implement, pass.
- [ ] **Step 5:** Commit: `app: read the laptop's setup and run init from Hoard`.

### Task 8: The Owner Key model

**Files:**
- Create: `app/macos/Sources/HoardUI/OwnerKey.swift`
- Modify: `app/macos/Sources/HoardUI/AppModel.swift` (holds `ownerKey: OwnerKeyModel`), `app/macos/Sources/HoardFixtures/Fixtures.swift`
- Test: `app/macos/Tests/HoardUITests/OwnerKeyTests.swift`

**Interfaces:**
- Consumes: `OwnerKeyStore`, `SetupState`, `InitOutcome`, `SSHWire.fingerprint`.
- Produces:
  ```swift
  @MainActor @Observable public final class OwnerKeyModel {
      public enum Place: Equatable { case unknown, notSetUp, inHoard(prompts: Bool), lost, otherAgent(socket: String) }
      public init(store: OwnerKeyStore?, agentSocket: String, buildPrompts: Bool = OwnerKeyBuild.prompts,
                  state: @escaping @Sendable () async throws -> SetupState,
                  initLaptop: @escaping @Sendable (_ fingerprint: String, _ newOwner: Bool) async throws -> InitOutcome)
      public var onChanged: (@MainActor () -> Void)?       // setup finished: the app restarts serve
      public private(set) var place: Place
      public var needsSetup: Bool { get }                  // place == .notSetUp: the window shows the setup screen
      public var isWorking: Bool { get }
      public var lines: [NoticeLine] { get }               // Settings: where the key is, whether it prompts, whether a new one would
      public var replaceButtonTitle: String? { get }       // "Move to Hoard…" for otherAgent; "Make a New Owner Key…" for inHoard and lost; nil otherwise
      public var replaceQuestion: String { get }           // names every runner and sink to be dropped
      public var isAskingToReplace: Bool { get set }
      public var outcome: Outcome? { get }                 // .done(InitOutcome) or .failed(String); shown by the setup screen and the sheet
      public func refresh() async
      public func setUp() async                            // first setup: makeOwner, init
      public func replace() async                          // makeCandidate, init --new-owner, promote
      public var canCancelReplace: Bool { get }            // false once setup-state's owner fingerprint is the candidate's
      public func cancelReplace() async                    // after a failure: discardCandidate, when canCancelReplace
      public var rejoinSteps: [String] { get }             // after a replacement: one line per dropped runner and sink
  }
  ```
- Rules: `place` is `.lost` when the state's socket is Hoard's and the store has no key with the state's fingerprint. `setUp()` after a failed `init` reuses the key. `replace()` discards nothing on failure: Try Again calls `replace()` again and reuses the candidate; Cancel calls `cancelReplace()`.
- Copy for the setup screen is the spec's sketch, whose paragraph is `Hoard keeps allmyram's owner key in this Mac's Secure Enclave. The key never leaves this Mac. macOS asks for your password, Touch ID or Apple Watch each time it signs.` When the key it will use does not prompt (an existing key's own policy, else `buildPrompts`), the whole paragraph is `Hoard keeps allmyram's owner key in this Mac's Secure Enclave. The key never leaves this Mac, and nothing asks you to approve its use.`

- [ ] **Step 1: Failing tests** with `SoftwareKeyMaker` and closures:
  - place for each state: not set up, in Hoard (prompts on and off), lost (file garbage; file missing), other agent.
  - `setUpMakesKeyAndRunsInit`: `initLaptop` gets the store's owner fingerprint, `newOwner == false`; `outcome` is `.done`; `onChanged` called; place becomes `.inHoard`.
  - `setUpFailureKeepsKey`: `initLaptop` throws → `.failed` with its text; a second `setUp()` passes the same fingerprint.
  - `replaceQuestionNamesRunnersAndSinks`: runners `smaug`, `onyx`, sink `smaug-sink` all appear; with none, it says nothing will be dropped.
  - `replacePromotesOnSuccess`: `initLaptop` gets the candidate's fingerprint and `newOwner == true`; afterwards the store's owner is the candidate and there is no candidate; `rejoinSteps` has three lines.
  - `replaceFailureKeepsOldOwner`: store's owner unchanged, candidate still there; Try Again reuses it; `cancelReplace()` removes it.
  - `noCancelOnceOwnerPubNamesCandidate`: `initLaptop` throws and `state` now reports the candidate's fingerprint → `canCancelReplace == false`, `cancelReplace()` leaves the candidate, Try Again succeeds and promotes it.
  - `otherAgentLinesSayNothingOfPrompting`.
  - `linesSayWhetherANewKeyWouldPrompt`: key made with prompts on, build off → a line says a new key would not ask.
  - no store (no bundle): `replaceButtonTitle == nil`, setup screen's button disabled with a line saying why.
- [ ] **Steps 2–4:** fail, implement, pass.
- [ ] **Step 5:** Commit: `app: model the owner key's setup and replacement`.

### Task 9: The views and the wiring

**Files:**
- Create: `app/macos/Sources/HoardUI/Views/SetupView.swift`, `app/macos/Sources/HoardUI/Views/OwnerKeySection.swift`
- Modify: `app/macos/Sources/HoardUI/Views/SettingsView.swift`, the window's root view (where `HoardWindow` chooses its content), `app/macos/Sources/Hoard/HoardApp.swift`, `app/macos/Sources/HoardPreviews/Previews.swift`, `app/macos/UITests/HoardE2ETests.swift`
- Test: previews render (`just app-previews`), `just app-e2e-local`

**Interfaces:**
- Consumes: `OwnerKeyModel`, `OwnerKeyStore`, `OwnerKeyAgent`, `SetupCommand`, `laptopdir`'s socket path (`~/Library/Application Support/Hoard/agent.sock`).

- [ ] **Step 1:** `SetupView(model:)`: the spec's sketch; while working, a progress line; after `.done`, both fingerprints and `Add a runner: allmyram invite`; after `.failed`, the text and Try Again.
- [ ] **Step 2:** `OwnerKeySection(model:)` in Settings after the path section: `lines`, the replace button, a confirmation dialog with `replaceQuestion` and a destructive button titled as the replace button without its ellipsis, then a sheet showing progress, `.failed` with Try Again and Cancel, or `.done` with `rejoinSteps`.
- [ ] **Step 3:** The window shows `SetupView` in place of the tabs while `model.ownerKey.needsSetup`.
- [ ] **Step 4:** `AppDelegate`: build the store (`EnclaveKeyMaker`) and the agent; at launch start the agent, and only if `start()` returned true run `setup-state` and call `settleLeftover(ownerFingerprint:)`; then refresh the model; `onChanged` restarts serve; `applicationShouldTerminate` stops the agent. If `start()` returns false, log it and carry on: another Hoard is serving the key.
- [ ] **Step 5:** Previews for: setup screen (idle, working, failed, done), Settings section (each `Place`), the sheet (failed, done). An e2e test with a scratch config and `SoftwareKeyMaker` injected by a launch argument: the setup screen appears, Set Up leads to the runs.
- [ ] **Step 6:** `just app-test`, `just app-previews`, `just app-e2e-local`, `just app` all succeed.
- [ ] **Step 7:** Commit: `app: set the laptop up and replace the owner key from Hoard`.

### Task 10: Docs and acceptance

**Files:**
- Modify: `docs/how-to/set-up-the-laptop.md`, `docs/how-to/look-after-keys-and-machines.md`, `docs/how-to/install-hoard.md`, `README.md`, `CHANGELOG.md`, `docs/reference/cli.md`, `docs/index.md` if it names Secretive
- Create: `docs/acceptance/hoard-owner-key.md`, `docs/reference/setup-state.md` (beside `link-cli.md`)

- [ ] **Step 1:** Rewrite as the spec's Docs section says. The acceptance page's checks, each with the command and what to see: a new laptop set up from Hoard alone; `ssh-add -l` against Hoard's socket; a renewal answered by password with the lid closed and an external keyboard; a cancelled prompt; Hoard quit, then `allmyram renew-day-key` starts it; Make a New Owner Key with a runner joined, then rejoining it; `owner-key` deleted, then recovery; a laptop set up with Secretive still works untouched.
- [ ] **Step 2:** `just docs-build` succeeds with no warnings.
- [ ] **Step 3:** Commit: `docs: set the laptop up from Hoard`.
- [ ] **Step 4:** Run the acceptance page on the Mac mini (never the laptop's own runner), record results in the page, and report to Gavin anything that fails. Gavin's own laptop is moved only when he says so.
