---
search:
  exclude: true
---

# Test deletions from the test-suite audit

Branch wip/test-audit, commits 126c06b..1b2570e. Source: docs/research/test-suite-audit.md (117 findings).

Each entry gives the finding number, the test, what changed, and the mutation that decided it. "PASSED" means the test still passed with the production code mutated; "FAILS" means the test caught it. Every mutation was applied, run against only that test, and reverted; linux-only tests ran on smaug.

Totals: 22 tests deleted whole (4 of them on reading alone), 22 tests trimmed (rows, subtests or assertions), 28 renamed (5 of them also trimmed), 4 comments narrowed, 46 kept unchanged because the audit was wrong. `go test ./... -v | grep -c '^=== RUN'` went from 1793 to 1759.

## Deleted whole (mutation run)

- #8 TestExecAfterRevocationRefused (sshsrv): dropping the revoked-key reason from closeReasonLocked PASSED 5/5; AddRevocations closes the connection first, which TestRevocationClosesOpenConnection checks.
- #23 TestSendPackIgnoresGPGSignConfig (client): dropping --no-signed PASSED; git send-pack does not read push.gpgSign.
- #24 TestDecideRefusesZonedLinkLocal (egress): dropping .WithZone("") in Decide PASSED.
- #30 TestUntarRefusesEscapes (runner): deleting extractor.add's path check PASSED (os.Root refuses the escapes anyway). Its hardlink and char-device rows were deleted on reading: they reach only add's default branch, which extractListing never feeds.
- #32 TestRemoveDeletesDirectory (cgroup): breaking Remove's cgroupfs branch PASSED on smaug; the test takes the test-only plain-directory branch.
- #35 TestJoinSendsPreviousRevocations (cmd/allmyram), with the laptopSide.runnerRevs field only it read: joinByInvite skipping previousTrust PASSED; the test calls joinOver with the trust already filled in. internal/join TestRevocationsUnioned covers the forwarding.
- #46 TestSpillOnAddAfterAge (shipper): ignoring the configured SpillAfter PASSED; dropping the age trigger fails TestSpillOnAge and TestConfirmAfterSpillRemovesSentRecords too.
- #50 TestGVisorPinMatchesExperiments (components): the audit mutation (no Undecoded check, no validate) PASSED; every decoding mutation that fails it also fails TestEmbeddedFileParses, TestParseAccepts or TestParseRefuses.
- #59 TestJoinRenewsShortDayKeyOnlyAtTerminal (owner), with runJoin's now unused notAtTerminal option: joinHooks renewing as if at a terminal fails TestWaitPassesAtTerminal too (duplicate).
- #63 TestExpiredRenewsWithoutTerminal (owner): renewing an expired day key only at a terminal fails TestClientCertFollowsDayKey and TestConcurrentEnsureSignsOnce too (duplicate).
- #66 TestRunEndedBeforeTheFirstPollKeepsItsLog (runner): skipping learnLogPath fails TestAttachShowsOutputOfARunEndedBeforeItsFirstPoll too, which repeats its setup and checks more (duplicate).
- #67 TestPadsPublishedWhenTheJobsStartReplyIsLost (runner): Stop never reporting the job started fails the matching TestPadsPublishedExactlyWhenTheJobStarted row too (duplicate).
- #70 TestPodSpecPadMountsAreDirectlyInWorkspaceRoot (warden): moving HostsFile under a subdirectory fails TestHostsFile and TestPodSpecMountsPads too (duplicate).
- #71 TestHostCertVerifiedByClient (sshsrv): CheckHostCert ignoring the expected name fails TestHostCertRules, TestHostCertIgnoreExpiry and TestNewServerHostCert too (duplicate).
- #74 TestPlanIsDeterministic (hostinstall): PlanInstall returning Plan{}, nil PASSED; PlanInstall has no map iteration, clock or randomness.
- #98 TestWardenConfigNamesOwnContainerd (vmpayload): changing WardenConfig's CRISocket fails TestWardenConfigMatchesImageCheck too (duplicate).
- #99 TestAddWardenConfig (vmpayload): dropping warden.json from SHA256SUMS fails TestAssembleWritesPayload and TestAssembleKeepsRegistries too; skipping missing binaries fails only this test, but only test callers reach that branch.
- #107 TestStopWhenVMRunning (limavm): Stop skipping the warden fails TestStopPassesTheWardensAnswer too; Stop also stopping the VM fails TestStopCountsEachRunOnce too (duplicate).

## Deleted whole, on reading alone

- #33 TestInstallRefusesUnknownDieAfterStep (allmyram-warden): it checks the argument check of --test-die-after, a fault-injection hook used only in manual acceptance runs. The hook stays.
- #73 TestProcessComposeFileIgnoredWithEnv (compose): it covers only Options.Env != nil, which the one production caller never sets.
- #105 TestConcatenatedRecordsParseAsOne (telemetry): protobuf parses concatenated messages as one by definition; the single-record tests check RunEndLog's shape.
- #106 TestConcatenatedMetricsParseAsOne (telemetry): the same, for HeartbeatMetrics.

## Trimmed (rows, subtests or assertions deleted; the rest kept)

- #1 TestUnpackGVisorRefusesEscape (hostinstall): deleted the dotdot, absolute, symlink and hardlink subtests, plus tarMember's link field; renamed TestUnpackGVisorRefusesIncomplete. Deleting the escape check and the default refusal PASSED the original test.
- #2 TestSSHOverTailcat (transport): deleted the "client whose key is not allowed" block (stranger.key never existed). Emptying AllowedClients (tailcat then admits all) PASSED.
- #9 TestRefusalsReachClientThatKeepsSending (egress): deleted the "malformed request" row. The ReadRequest-error branch returning without answering PASSED it (HTTP/9.9 parses, and target() refuses it).
- #11 TestParseBannerRefusesOthers (skew): deleted the "allmyram-time x" and "allmyram-time -5" rows. Ignoring ParseInt's error and secs < 0 PASSED (both fail the field count first).
- #13 TestRAMModeNoDisk (shipper): deleted the no-files-in-Dir check; renamed TestAddNextConfirmInTurn. Spilling on every Add PASSED (Confirm removes the files first); a Confirm that does nothing FAILS the rest.
- #17 TestPortClash (compose): deleted the "ports within a range" subtest. No range splitting in exposed() PASSED (the parse failure is also a RefusalError).
- #19 TestRunIDArgumentsAreChecked (runner): deleted the run-ID, attach-count and negative-offset rows (deleting the run-ID pattern check and n < 0 PASSED; any attach arg count PASSED); renamed TestStatusNeedsAKnownRun. The kept rows FAIL their mutations.
- #31 TestUntarNeverWritesThroughAParent (runner): deleted the "relative symlink then paths beneath" case. Dropping the madeDirs parent check PASSED it; the other four cases FAIL.
- #64 TestStoreRoundTripAndAtomic (runner): deleted the temp-file checks; renamed TestStoreRoundTrip. os.WriteFile in place of renameio PASSED; List reading every file PASSED; changing what Put writes FAILS.
- #68 TestPadsPublishedExactlyWhenTheJobStarted (runner): deleted three time-limit rows. Handling every Start error alike PASSED them; the fake errors only after ctx is done.
- #79 TestJSONFollowsOTLPRules (sink): deleted the traceId/spanId checks. EmitUnpopulated: true PASSED. The enum check FAILS without UseEnumNumbers.
- #90 TestFetchUsage (cmd/allmyram): deleted the bare "fetch" row and the row without --max-bytes. Skipping the --url/--out check PASSED every row; the two rows took the same branch as --max-bytes 0.
- #109 TestStartFailureReasonReachesTheClient (client): deleted the "pull failure" row. The runner dropping the warden's Detail fails "registry refusal" too (duplicate).
- #110 TestRunErrors (selfcheck): deleted the "probe died after a partial log" row. Returning an empty report on a non-zero exit PASSED it; TestRunKeepsAPartialReportWhenTheProbeDies catches that.
- #114 TestJobOutputUnreadableLogDropsPosition (shipper): cut the log checks to the level. Rewording the message now PASSES; logging at ERROR instead of WARN FAILS.

### Trimmed on reading alone

- #36 TestStartFailureDetail (warden): deleted 2 of 3 input rows. startFailure ignores its input, so every mutation fails all rows alike. The kept row FAILS if startFailure passes err.Error() through.
- #42 TestWardenViewOnlyCallsWarden (limavm): deleted the sleep and the VM-state check (WardenView holds no reference to the fixture's VM); comment narrowed.
- #75 TestUsageListsNewCommands (cmd/allmyram): deleted the check that usage omits ca and keygen, commands long gone; renamed TestUsageListsTheOwnerCommands. Dropping the sync-sink line from usage FAILS the kept check.
- #88 TestExitIsRecordedWhileTeardownFails (runner): deleted the final "ended run after retrying" check; the waitLog for the same text just before it calls t.Fatalf.
- #115 TestInviteAndJoinOverTailcat (cmd/allmyram): deleted the "chosen for the new address" log-text check; tailcat-key.json is checked on disk. Passes over real tailcat/DERP.
- #116 TestInviteRefusedOverTailcat (cmd/allmyram): the same log-text check deleted; the state-directory check still requires tailcat-key.json. Passes over real tailcat/DERP.
- #117 TestNTPServerSetting (skew): deleted the DefaultNTPServer == "pool.ntp.org" pin, a constant documented as a placeholder.

## Renamed (kept; the name said more than the test checks)

- #3 TestCreateUndoesOnFailure -> TestCreateWithAMissingImageChangesNothing (warden): skipping the undo loop PASSED on smaug; skipping the pre-pull FAILS.
- #4 TestOwnerPubRejectsUnsupportedKeyType -> TestOwnerPubAcceptsEd25519AndRefusesGarbage (laptopdir): dropping CheckOwnerKeyType PASSED; refusing every key FAILS.
- #5 TestAttachAfterARecordFailureFollowsTheOutput -> TestAttachAfterARecordFailureWarnsOutputMayBeIncomplete (runner): skipping the output-following block PASSED; forcing mayBeIncomplete false FAILS.
- #6 TestAssembleCleansOnlyItsOwnLeftovers -> TestAssembleMatchesLeftoversByNameNotGlob (vmpayload): matching leftovers with filepath.Glob FAILS.
- #7 TestRotateRefusedApprovalChangesNothing -> TestRotateWithALockedAgentChangesNothing (owner): writing the new key before connecting to the owner FAILS.
- #10 TestWriteTrustSetsGroup -> TestWriteTrustModeAndContents (hosttrust): skipping the Chown PASSED (the gid is the process's own); writing 0644 FAILS.
- #14 TestRunnerClockDisagreedRunsInTheBackground -> TestRunnerClockDisagreedMeasures (skew): dropping the go PASSED; Disagreed calling check(false) FAILS.
- #21 TestInstallRejoin -> TestInstallRejoinReplacesTheOwner (cmd/allmyram), comment narrowed: sending the laptop no previous trust PASSED; skipping the trust write on a rejoin FAILS.
- #22 TestDialDefaultsToTransport -> TestDialDefaultsToThePackageDialer (client): TestMain swaps the dialer for TCP, so transport.Dial never runs; removing Load's default FAILS.
- #38 TestHaveGVisorNeedsAllThree -> TestHaveGVisorNeedsRunsc (hostinstall): dropping runsc FAILS.
- #40 TestWritesArePrivate -> TestRevocationsAndHostExpiryWritesArePrivate (laptopdir): UpdateSinkRecord via renameio.WriteFile PASSED; the same for RecordHostExpiry FAILS.
- #41 TestConcurrentLifecycleCallsDoNotInterleave -> TestConcurrentRebuildsDoNotInterleave (limavm): removing Rebuild's lock FAILS 3/3.
- #44 TestReadSinkJoinState -> TestReadSinkJoinStateReadsTrust (hostinstall): dropping trust.json FAILS on smaug.
- #48 TestRunRefusesOverlongBranchBeforeSending -> TestRunRefusesOverlongBranch (client): moving the check after sendSnapshot PASSED; removing it FAILS.
- #49 TestIDIsStable -> TestIDIsTheComponentsFileHash (components): hardcoding today's ID PASSED; hashing nil FAILS.
- #53 TestBareWardenStillServes -> TestConfigFlagReachesServe (allmyram-warden): serving the default path whatever -config says FAILS on smaug.
- #58 TestRenewCommandReportsUnreachableRunner -> TestRenewCommandFailureNamesTheRunner (cmd/allmyram): replacing laptop.Renew with a fixed error PASSED; exiting 0 on failure FAILS.
- #62 TestUnreachableAgentFailsAtOnce -> TestUnreachableAgentFails (owner): swallowing a failed renewal FAILS.
- #65 TestCloneTreeStopsWhenCancelled -> TestCloneTreeRefusesACancelledContext (runner): Skip ignoring ctx FAILS.
- #100 TestPadsCloneOnTheDevHost -> TestPadStoreRoundTripOnTheDevHost (runner): a cloneTree that skips every file FAILS on smaug.
- #101 TestServicesBeforeMain -> TestPodSpecMetadataAndLogPaths (warden): changing the sandbox LogDirectory FAILS.
- #102 TestWaitDefaultsTo15Minutes -> TestPrepareInviteDefaultWait (owner): changing the default FAILS.
- #103 TestStartInviteDetectsTailnetIP -> TestPrepareInviteDetectsTailnetIP (owner): discarding the detected IP FAILS.

(#1, #13, #19, #64 and #75 were also renamed; they are listed under Trimmed.)

## Kept with the comment narrowed

- #12 TestPoolSetStartsAndStops (sink): ignoring address changes PASSED; never stopping dropped runners FAILS.
- #25 TestCapText (warden): removing ToValidUTF8 FAILS.
- #39 TestHelloClientNodeKeyFollowsRole (join): deleting the laptop's runner-side refusal PASSED; ignoring a sink's bad client node key FAILS.
- #57 TestInviteOutputNamesSink (cmd/allmyram): skipping reportSinkSet after a lost ack PASSED; reportSinkSet exiting 0 on failure FAILS.

## Kept unchanged: audit wrong (the test caught a mutation)

- #15 TestDueHealthcheckWinsOverAStalledSample (runner): priority check deleted FAILS 4 of 20 runs (0 of 20 unmutated). Weak, but it catches it.
- #16 TestUnhealthyDetail/capped (runner): a capTail that never cuts FAILS.
- #18 TestStartable (compose): letting main start before every service FAILS.
- #20 TestDryRun (cmd/allmyram): printing a job with only the image FAILS; the audit mutation PASSES.
- #26 TestServiceReadyTCPPortGone (compose): a Service field tagged ready_tcp_port FAILS. It only guards a removed field against coming back.
- #27 TestExpectedChecks (selfcheck): swapping two expected checks FAILS only this test.
- #28 TestReportSinkSync (cmd/allmyram): the printer exiting 1 on failure FAILS; dropping the SyncNewSink call PASSES.
- #29 TestReportRunnerSinkRecord (cmd/allmyram): the same pair, same results.
- #34 TestVerboseFlag (cmd/allmyram): runCommandFlags dropping --verbose FAILS.
- #37 TestInviteAcceptsOneConnection (transport): accepting every connection FAILS.
- #43 TestEveryInstallToolHasPackages (hostinstall): deleting toolPackages["useradd"] FAILS.
- #45 TestHeartbeatNamesAndValues (telemetry): changing the hoardable value FAILS; swapping runner and warden memory PASSES.
- #47 TestSpillKeepsOrder (shipper): spilling RAM records reversed FAILS.
- #51 TestMacImagePins (components): swapping the garden_linux_tag and garden_linux_commit tags FAILS only this test.
- #52 TestWatchEgressTracksEachCheck (cmd/allmyram): leaving the gate open when the check cannot run FAILS.
- #54 TestRemoveCommand (cmd/allmyram): owner.Remove keeping the runner FAILS the info check.
- #55 TestRemoveSinkCommand (cmd/allmyram): owner.Remove keeping the sink FAILS only the info check.
- #56 TestOwnerCommandsUsageErrors (cmd/allmyram): a wrong operand count exiting 1 FAILS.
- #60 TestFinishErrorReleasesLock (owner): a release that never unlocks FAILS.
- #61 TestStartInviteNeedsApprove (owner): deleting the Approve check FAILS, but only when DERP is reachable.
- #69 TestCloseDuringCreateStillStops (runner): Submit returning nil after Close FAILS only this test.
- #72 TestKernelSyncedReads (skew): an Adjtimex that asks to change the clock FAILS on smaug.
- #76 TestRunUsageDescribesCompose (cmd/allmyram): deleting the Compose paragraph from run -h FAILS.
- #77 TestRemoveTreeLeavesWhatASymlinkPointsTo (hostinstall): a removeTree that deletes symlink targets FAILS on smaug.
- #78 TestReadFixture (hostmetrics): leaving softirq out of the CPU total FAILS on smaug; counting guest columns PASSES (zeros in the fixture).
- #80 TestParseRunnersRefusals (sink): echoing the address in the duplicate error FAILS.
- #81 TestInfoNeverSigns (owner): Info renewing the day key FAILS.
- #82 TestInitRejectsRSAOwner (owner): CheckOwnerKeyType accepting RSA FAILS.
- #83 TestCheckInvite (hosttrust): a 64-byte invite read limit FAILS.
- #84 TestParseReport (selfcheck): missing checks without the "missing" outcome FAILS.
- #85 TestIdempotencyKey (runner): the empty key matching earlier runs FAILS.
- #86 TestSubmitAndStatusCommands (runner): removing the egress gate from Submit FAILS.
- #87 TestHealthcheckOutputOrder (warden): swapping stdout and stderr FAILS on smaug.
- #89 TestFetchAcceptsExactlyMaxBytes (cmd/allmyram): refusing a body of exactly --max-bytes FAILS.
- #91 TestInstallStateDirLength (cmd/allmyram): moving the socket-length limit a byte either way FAILS.
- #92 TestInfoShowsLaptopClock (cmd/allmyram): info skipping the failed-check case FAILS.
- #93 TestNewRunnerClock (cmd/allmyram): dropping KernelSynced FAILS on smaug; passing ntp_server through unmapped FAILS.
- #94 TestInviteDrainDeliversLastBytes (transport): a Drain that skips DrainTCP hangs it to timeout.
- #95 TestOtherLimaUntouched (limavm): not run (needs the Lima integration suite). In the default order it runs last, so it does compare; it is blind only under -run or -shuffle.
- #96 TestLoadRefusesWhatValidateWould/"mixed-case service with its own hostname" (compose): counting a service's own hostname as a collision FAILS.
- #97 TestReportInvite (cmd/allmyram): leaving the error out of the lost-ack message FAILS the echoed substrings.
- #104 TestPlanRefusals (hostinstall): disabling the sink-rename refusal FAILS; the legacy-helper rows are not duplicates.
- #108 TestSendLogs (otlplink): an exporter posting logs to /v1/metrics FAILS only this test.
- #111 TestAttachToRunThatNeverStarted (runner): clamping ExitCode to 0 FAILS only this test.
- #112 TestPrintNotices (cmd/allmyram): printing the notice for the wrong jobs FAILS; deleting the call from run PASSES.
- #113 TestServiceWithoutImage (compose): removing the compose-go error rewrite FAILS.

Many kept tests still miss the audit's own mutation (noted "PASSES" above); those gaps are dyhb's.
