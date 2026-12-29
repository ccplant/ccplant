# Experimental macOS native isolation

Production use remains unverified. **Keep admission closed until both the
GitHub Actions job and the privileged E2E test on the intended Mac pass
for the same revision.**
Use a dedicated, operator-provisioned test
Mac only. Sessions run directly on the host without a VM or container.
There is no demonstrated security or feature parity with Linux.
[Apple DTS](https://developer.apple.com/forums/thread/661939) describes
`sandbox-exec` as deprecated. The generated default-deny profile depends on
the exact OS build. Verify it on the target architecture with the intended
signed tools before admitting workloads and after every change. If the
profile or helper fails, keep admission closed. Never retry in trusted mode.

## Prepare the host

* Use a dedicated non-root manager account with no interactive login, other
  jobs or admin rights. Run both services in the system launchd domain,
  without inherited GUI sessions, user agents, Keychain access or developer
  credentials. Never install setuid or grant Full Disk Access.
* Reserve at least two consecutive unused numeric UID=GID pairs (example
  80000 and 80001). Use a first ID from 10000 through 1000000000
  and at most 256 slots. Exclude the manager, 65534, local and directory users
  and groups, dynamic allocations, other pools and existing processes.
  Check for files already owned by those IDs. Keep them unmapped and
  reserved across restarts. Cleanup can kill processes by UID.
* From `backend/`, build for the target Mac (example arm64). Cross-building
  does not validate the profile or launchd service.

```sh
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 mise x go@1.26.11 -- go build -o native-helper ./cmd/native-helper
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 mise x go@1.26.11 -- go build -o ccplant ./cmd/ccplant
```

Sign and verify both binaries and approved tools against your trusted
signing identity before installation. Install the binaries under
`/private/var/ccplant-bin` and provide `/private/var/ccplant-tools/bin`
(empty initially). Use root:wheel 0755 for these directories, executables
and a fresh dedicated helper directory `/private/var/ccplant`. Audit the
public tool tree for secrets and writable dependencies. Use canonical
absolute ASCII paths without spaces, symlinks or writable ancestors
(group, other or ACL). Startup rejects extended ACLs and unparseable system
listings. Operators must still audit paths and permissions. Give each
instance distinct paths and service labels.
Keep both `<directory>/helper.sock` and
`<directory>/native-<uid>/work/runtime/provisioner.sock` under 104 bytes
including the longest UID.

## Start a test pool

Edit [the helper template](com.ccplant.native-helper.plist) to set the
manager's numeric UID and reserved range. The system LaunchDaemon runs as
root to manage identities and scratch. It starts on load and at boot.
Install from the reviewed template directory on the test Mac.

```sh
plist=/Library/LaunchDaemons/com.ccplant.native-helper.plist
plutil -lint com.ccplant.native-helper.plist
sudo install -o root -g wheel -m 0644 com.ccplant.native-helper.plist "$plist"
sudo launchctl bootstrap system "$plist"
sudo launchctl print system/com.ccplant.native-helper
test -S /private/var/ccplant/helper.sock
```

Confirm the helper socket is manager-owned with mode 0600. Startup
replaces a stale socket and may kill surviving processes and recursively
remove scratch for recorded slots. Unowned scratch blocks startup.

Enroll a dedicated manager with the parent and restrict the test pool to
`native_isolation=darwin-v1`. Labels are operator policy, not attestation.
For manual enrollment ensure the registration carries that label. Use a
fresh manager-owned 0700 directory `/private/var/ccplant-manager` with
0600 `credentials.json` (the enrolled `connection_token` field) and
`config.json` as below. Keep secrets out of arguments and plists.

```json
{
  "manager_id": "REPLACE_MANAGER_ID",
  "upstream_url": "https://cc-api.example.com",
  "listen": "127.0.0.1:8080",
  "credentials_path": "/private/var/ccplant-manager/credentials.json",
  "state_dir": "/private/var/ccplant-manager/state",
  "labels": {"native_isolation": "darwin-v1"},
  "isolation_helper": "/private/var/ccplant/helper.sock"
}
```

Start a separate operator-managed system job with `UserName` set to the
manager account and these arguments (shown as a command).

```sh
/private/var/ccplant-bin/ccplant native-session-manager --config /private/var/ccplant-manager/config.json
```

With `--config`, set both the label and `isolation_helper` in the file.
The flag cannot supply a missing helper or override a different path.
For CLI-only operation opt in with
`--isolation-helper /private/var/ccplant/helper.sock`. Omit
`--filesystem-sandbox` and `--isolation-https-host`. Check local
`/healthz` and the parent heartbeat separately from isolation tests.

## Verify and drain

On a physical arm64 Mac running macOS 26.5.1 (build 25F80),
all 13 unprivileged `pkg/nativeisolation` tests passed three times, including
extended ACL rejection and `TestDarwinSandboxExec` verifying `EPERM` for
`kill(pid, 0)` against a live same-UID parent. Repeat from `backend/` with
Go 1.26.11 without `sudo`.

```sh
CCPLANT_TEST_DARWIN_SANDBOX=1 go test -count=1 ./pkg/nativeisolation
```

These runs do not verify the privileged helper or isolation across UIDs.

Workloads are offline. The manager still needs authenticated parent HTTPS.
Stage approved CLI tools locally. The profile limits execution to selected
system commands, ccplant and the tools bin directory. Expect writes under
per-slot home, workdir, tmp, build and runtime directories. Do not assume
GUI, Mach services, signing, Xcode, simulators, process hiding or aggregate
CPU, memory and disk limits work. The stage requests limits of 256 processes, 2048 open
files and 1 GiB per file, with core dumps and memory locking disabled.
Monitor host pressure and free space.

Check the [Native isolation on Darwin](../../../.github/workflows/native-isolation-darwin.yml)
GitHub Actions job for the exact revision you intend to run. A skipped or
missing run leaves that revision unverified. Repeat the privileged cross-UID
test with the standalone `isoprobe` from that revision on the intended Mac
while it is offline, disposable and free of credentials. Follow the
`api.session.native-isolation-darwin` procedure in
[the E2E guide](../../../e2e/README.md) before enrollment.

Verify two concurrent slots,
cross-session and host access denial, network denial, control traffic,
exhaustion, detached descendants, crash recovery and cleanup before reuse.
Record OS build, architecture, binary identities and results.

Disable scheduling, drain sessions and stop the manager job first. Then
run `sudo launchctl bootout system/com.ccplant.native-helper`. Remove the
installed plist if the job must stay disabled after reboot.

Quarantine failed slots. Preserve manager state and helper locks and
records under `/private/var/ccplant-native-locks`. Inspect all processes
for each reserved UID, including detached children, and check the original
slot paths. Restart the helper with the identical directory and range for
recovery. If cleanup fails, keep the pool offline, resolve surviving tasks
or reboot the drained host and recheck. **Never reuse an identity until
no processes remain and scratch is confirmed gone.** Recheck helper health
before restarting the manager and reopening admission.
