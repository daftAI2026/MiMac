# MiMac build and permission SOP

## Choose the lane first

| Lane | App / Bundle ID | Configuration | Permission identity |
| --- | --- | --- | --- |
| Daily / Beta | `MiMac.app` / `dev.mimac.app` | `~/Library/Application Support/MiMac` | MiMac |
| Development | `MiMac Dev.app` / `dev.mimac.app.dev` | `~/Library/Application Support/MiMac Dev` | MiMac Dev |

Dev remains a local `.app` bundle so macOS can identify its permissions; it is not a distributed DMG or release artifact. Only the daily/Beta lane is packaged for users.

When a checkout is under `~/Desktop`, `~/Documents`, or `~/Downloads`, Dev output is redirected to `~/Library/Caches/MiMac/dev-builds/<sha256-of-canonical-checkout-root>/.mygo/dev`. The architecture and `MiMac Dev.app` remain below that suffix. This path is stable for the same checkout; build, Launch Services registration, stale-record inspection, and fixed-Dev voice acceptance all resolve it through `script/dev_bundle_path.py`. Other checkout locations keep the local `.mygo/dev` output.

To move an existing Dev bundle into that cache path, copy the bundle without changing its contents or signature, then run `script/verify_app_bundle.py` against the cache bundle and save the resulting receipt beside it. The app bytes and SHA values remain unchanged; a pre-migration receipt whose `bundle` field exactly names this checkout's former `.mygo/dev` path remains usable after its payload hashes match the cache bundle. New builds write a receipt with the cache path. Do not re-sign solely because the bundle moved.

Beta uses the daily identity so its preferences and permissions carry across upgrades when macOS accepts the code identity. It is not a third testing identity. Dev launches select the fixed checkout bundle as the Launch Services default for `dev.mimac.app.dev`, so system Quit & Reopen cannot select a retired worktree copy. The builder removes only known local duplicate Dev registrations, preserves their files and the daily identity, and verifies that only the selected URL is registered before launch. An inactive duplicate from another canonical worktree listed by the same Git repository can also be unregistered. An active Dev or an out-of-scope duplicate stops the handoff with its exact path.

Dev permissions do not authorize the daily app, or vice versa; an ad-hoc rebuild may require revalidation even when the Bundle ID stays the same. Never rename a Dev bundle to make it a daily package.

## Optional MLX in an arm64 Dev build

The local build checks for `~/Library/Developer/MiMac/OfflineMLX`. An absent directory keeps the normal bundled path. A supplied tree must match the SHA-256 pin in [mlx_runtime.py](mlx_runtime.py), including the signed interpreter, offline packages and Qwen 0.6B weights. Never put it in the shared production resources tree. MyGo seals it inside the arm64 Dev application. Verification hashes the payload again and binds every file to the fixed receipt. An unexpected tree fails the build. Standard release verification rejects these optional resources.

For a minimal local Preview or fixed Dev containing only the signed MLX runtime, use `script/package_preview.sh --mlx-runtime` or `script/build_dev.py --mlx-runtime build`. Both read the same `~/Library/Developer/MiMac/OfflineMLX` input and verify its complete pinned file map before staging. They omit `OfflineMLX/model`, `OfflineDraft` and `OfflineVAD`; the staged manifest retains only the full source paths and SHA-256 values, not weight bytes. The bundle verifier checks the runtime file map, arm64 slices and nested code signatures again. The full tracked `OfflineMLXLicenses` set remains in the bundle. This profile is local, arm64 and core-only. It verifies packaging and signatures; the absent model means it cannot verify MLX inference.

For a paired local Dev build, place only the reviewed config and weights in `~/Library/Developer/MiMac/OfflineDraft`. The optional resource requires OfflineMLX. Both stages check each file against `DRAFT_FILES` and the bundle verification receipt records both identities. A plain target build has no draft directory. The optional Preview profile requires an exact draft pair.

For local MLX hints, provide the pinned Silero v6 files in `OfflineVAD` next to `OfflineMLX`. Both hashes are sealed in the receipt. Without this detector MLX continues without hints.

The optional 1.7B target lives alongside OfflineMLX in `OfflineMLXLarge`. Its paired draft goes in `OfflineDraftLarge` and requires the matching target. The two sizes have separate file manifests. Missing or unknown physical memory and machines with at most 8 GiB skip MLX for the 1.7B model. Test first inference and memory pressure separately on each supported machine.

Native Apple Silicon running macOS 15 or later prefers packaged MLX when the matching managed Qwen plugin is selected. The standard GGUF plugin must remain installed and valid for fallback. Other systems, an absent payload and other models use their regular backends. Startup can fall back to GGUF only before any PCM is sent. A press keeps its chosen backend for recovery.

## Build, test and package

1. For independent development, run `script/build_and_run.sh --dev --verify`. This builds and checks the Dev identity before a smoke launch. The default Dev lane does not acquire the remote, send keys, switch the input method or prepare live audio; it can coexist with the daily app.
2. Inspect the Dev UI with `script/build_and_run.sh --dev run -- --show-settings`. Its permission guide identifies the Dev app and manages only that bundle’s own TCC permissions. A read-only probe, an explicit grant request or opening the matching System Settings page does not acquire a device, send keys or record audio, so those actions may coexist with daily use. Do not refresh daily permissions to make a Dev test pass.
3. Hardware testing is a serial handoff: finish the daily session and stop the daily app, then use `script/build_and_run.sh --dev run -- --device-access`. The launcher and app check the daily process and recovery ownership. After a test, release the remote and quit Dev before returning to daily use. Separate Bundle IDs do not isolate the same Bluetooth device, global input source or audio route.
4. For a daily source build, use `script/build_and_run.sh`. Its identity check must pass before building and its bundle verification must pass before launch. Do not bypass a same-ID duplicate warning by resetting permissions.
5. Use a dedicated Python environment installed from `script/requirements-packaging.txt` for DMG packaging; the selected interpreter must provide both metadata dependencies before any image is created or mounted. For a Beta artifact, freeze a clean source commit and verify that same commit and dependency selection in the Dev bundle first. Check affected native UI in a real Dev window, save the source and dependency identities in the evidence, and then prepare the frozen channel identity and shared numeric version with `release_version.py`, build through MyGo, then run `verify_release.py` for the chosen component profile. Package only that verified daily `MiMac.app` with `package_dmg.py`, keeping the JSON manifest and SHA256 alongside the DMG. The single centered app is the double-click installation entry; no Applications drag target is shown. Do not package a Dev app as Beta or replace `/Applications/MiMac.app` merely to verify an archive.
6. Before any live test, bind the actual PID, canonical bundle path, Bundle ID, executable and native-library hashes. Use `live_acceptance.py prepare --installed-beta-manifest /path/to/release.json` for the installed Beta. It checks `/Applications/MiMac.app` against the release manifest and strict signature before launch, and uses the saved audio configuration. The default source-build lane can build `dist/.../MiMac.app`. For Dev, bind the exact Dev path and configuration separately. Notify a tester only after the selected lane has verified current permissions, route, target and focus. A green System Settings toggle or a different build’s earlier result is not current capability evidence. Launch GUI permission checks through Launch Services (`open -a /exact/App.app --args ...`), as the builders do. Executing the bundle’s Mach-O from a terminal can attribute TCC checks to the terminal host; a successful result from that launch is not proof that the app has its own grant. When an ad-hoc build is rejected despite a checked row, compare the row’s code requirement with the frozen app before removing and re-adding only that lane’s stale entry.

Keep candidate images and their manifests in the verification directory until every acceptance item in the agreed scope has passed. Record each result against the fixed image SHA, executable SHA, source revision and dependency selection. Verify affected native UI in Dev before building the candidate. Before handoff, verify actual installation and all changed permission and voice paths on the frozen candidate. Keep each pending or failed result open, including an observed product behavior when its reference remains unconfirmed. A candidate can be mounted or installed expressly for validation; moving it into Downloads or calling it a Beta handoff requires the completed acceptance record.

Before handing off a Beta, run the native first-install query gate (`MIMAC_APPINSTALL_NATIVE_FIXTURE=1 go test ./internal/platform/appinstall -run "^TestAppinstallNative(FreshTransactionQueriesMissingTarget|MissingDestinationIsNotRunning)$" -count=1 -timeout=30s`). This read-only AppKit gate exercises the real process query with a missing destination; mocked transaction tests and a mounted-package hash check do not cover first installation. Verify an actual DMG launch through copy, installed-path startup, source exit and disk detach, and check update/rollback separately. For an ordinary fresh mount, require detachment on the first request. If the image stays mounted or needs a retry, save the exact eject log, source exit time and system disk events, and keep the gate open. Do not remove a user’s installed app to create an empty test target.

The build host uses CMake and Ninja to stage the pinned offline ASR workers under the platform's `OfflineASR` resources. Dev and Preview verify the worker architectures, signatures, bundled libraries, and license files. Release receipts hash the files in the signed bundle. The plugin catalog downloads the selected weights on the user's request.

Dev and Preview share the verified pre-sign ASR cache in `~/Library/Caches/MiMac/offline-asr/prebuilt/`. Changes to the native inputs, pins, architecture, or compiler/SDK select a new entry. To force a cold build for a release run, set `MIMAC_ASR_NO_PREBUILT_CACHE=1` on the enclosing build command or pass `--no-prebuilt-cache` to `script/build_offline_asr.py`. A successful cold build refreshes the cache.

## Preserve privacy grants across Beta updates

Use the same daily Bundle ID and stable Developer ID Application signing identity across builds intended to inherit permissions. Use the MyGo build's `-sign` option with that identity, verify the nested signature, and pass the previous signed App to `verify_release.py --previous-signed-bundle`. The gate checks both designated requirements against the opposite bundle. A failed check prevents a continuity claim. Keep the ordinary ad-hoc Beta lane explicitly local. Its designated requirement is bound to the individual build hash.

When moving the daily identity from an ad-hoc build to the signed lane, refresh the affected permissions once if macOS rejects the existing grant. The exact-app helper below can remove and re-add the matching stale row after the current App exits. If System Settings requests authentication, let the user enter it in the system window. Verify input monitoring and key output before and after a signed-to-signed update on macOS prior to promising permission continuity.

## Inspect first-use UI

Use the isolated Dev bundle with `--show-onboarding` to reopen the welcome page followed by the three-step guide. Explicit display does not reset or create the saved first-use marker; the final action records completion. An unfinished automatic first run resumes even if tool settings were saved during the guide. Existing installations without a marker keep their normal launch behavior. `--show-settings` remains the explicit settings-only diagnostic entry.

Opening or navigating the guide does not enable a remote or begin recording. Choosing a voice tool uses the existing plugin and Current selection action; downloading its model or opening its download page is explicit. UI verification can navigate pages without choosing a tool, changing system input sources, or acquiring shared hardware.

First-use “授权…” and General “管理权限…” show a standalone card when System Settings is closed. Check that no follow or drag illustration starts until a row action opens a page. With Settings already running, both entries use the explicit pre-open check below and navigate to the first pending list permission before following. Check the first frame with Settings on a different page. The card reserves space beside a visible window when a list route exists. A Bluetooth-only or fully granted card stays independent. Granted row titles can still open their pages for review. Automatic relaunch can route a pending list in running Settings without initiating a reset.

## A single drag from the permission guide

When the guide appears, selects another pending list permission, or detects a pointer over the app icon, it starts a read-only check in the background. It targets the exact running app path and supports installed, mounted or registered copies with the same Bundle ID. The live `tccd` stream must be ready before a fresh process checks that permission. Proof requires a denied result and an exact mismatch from an older CDHash to the running app's current CDHash. The stream invalidates the proof if that app and service's record changes. The stream allows up to 900 ms after the probe for delayed evidence and returns immediately on a match. Signing failures are logged as errors.

Checks for the same row and guide generation share a running probe or a valid proof younger than 30 seconds. Passive checks and synchronous native drag delivery reuse a completed `no_proof` result so a clean install does not block AppKit's drag start. Explicit permission clicks retry `no_proof` off the main thread while the row is denied or not granted and no reset has succeeded or is underway, including once within the remaining pre-open budget when a joined in-flight passive probe finishes with `no_proof`.

Click the guide's permission button or row title to open the destination page. The guide waits up to 1.5 seconds for proof in the background. If proof is ready, it attempts a scoped reset on a worker and opens the page after the reset returns. Missing proof, errors and timeouts still lead to the same Settings page. A timeout ends only the wait for navigation. A subsequent drag can use the still-running probe.

For a direct drag to an already visible matching page, the native drag threshold retains the proof-based fallback before AppKit can prefetch the URL without launching a cold blocking probe over a completed `no_proof`. After a successful reset, retrying or canceling a drag leaves that permission alone for the rest of the guide generation. System Settings handles the new grant.

For an upgrade regression, start with a known legitimately granted Dev, build the candidate once and keep its signature fixed. Record preflight, the explicit action and scoped reset, the native drag, system registration and actual capability. Check the direct-drag fallback and a clean registration separately. The automation uses the guide's permission buttons and leaves navigation to the product. A posted mouse-up records input delivery by the runner. Check AppKit’s drop result and read back the actual permission before counting a grant. If Settings reports that its privacy extension exited, record the failed attempt and preserve the extension PID for correlation with the macOS crash report.

## Inspect or repair a stale Dev registration

For repeated Dev tests, the permission-record repair command checks whether
macOS recently rejected the fixed Dev bundle's code signature for one service.
After a native drop and a permission check, run it from the checkout that
built the bundle:

```sh
python3 script/permission_record_repair.py --permission input-monitoring
python3 script/permission_record_repair.py --permission accessibility
```

If the result is `stale_registration`, quit the exact Dev app and rerun that
command with `--apply`. It verifies the selected bundle, confirms it is the
only registered Dev URL and the Launch Services default, then resets only that service. Open the same Dev bundle
again, drag it from the guide, complete authorization in System Settings, and
check the app's actual permission after reopening. `no_stale_evidence` leaves
the registration alone. An explicit reset is separate from authorization.

To test speech with the same Dev app after both grants, pass its existing
`bundle-verification.json` to `live_acceptance.py prepare --fixed-dev-receipt`.
The runner validates that bundle and its hashes, performs the usual serial
device handoff, and uses the Dev tool selection. It leaves the verified
executable in place.

## Refresh one exact privacy identity

This helper accepts only two exact app identities. It reads `CFBundleIdentifier` from the selected app’s `Info.plist` and uses that value to choose the matching Settings row:

| Lane | Bundle ID | Settings row label | AX identifiers |
|---|---|---|---|
| Daily / Beta | `dev.mimac.app` | `MiMac` | `MiMac_Title`, `MiMac_Toggle` |
| Dev | `dev.mimac.app.dev` | `MiMac Dev` | `MiMac Dev_Title`, `MiMac Dev_Toggle` |

Every other Bundle ID is rejected before Settings UI actions. There is no command-line override for the row identity. Only the later hardware test requires an explicit device handoff. Never pass a daily path as a workaround for a Dev denial.

From the repository root, pass the canonical `.app` path for the lane being refreshed:

```sh
script/refresh_macos_permissions.swift \
  --bundle /absolute/path/to/MiMac.app \
  --permission accessibility \
  --apply
```

For Dev, use its own canonical bundle path instead (for example, `/absolute/path/to/MiMac Dev.app`). The app’s verified `CFBundleIdentifier`, rather than the path’s display name, selects the row identity.

Use `--permission input-monitoring`, `accessibility`, or `both`. `--inspect` only reads the currently visible recognized page. Applying requires the selected target app to be stopped and the runner to already have Accessibility trust; its verified Return action also requires the separate Post Event preflight to pass. The helper does not terminate apps, enter credentials, request its own trust, or press system Allow.

The helper discovers System Settings by bundle identity. It navigates from one ordinary Settings window to the known privacy URL, then checks the exact page title and unique row label and AX identifiers for the selected lane. Unknown windows or sheets stop the run before refresh actions. macOS may call the Accessibility page Device Control and Data Access.

If a run is pending, inspect its journal and stage log under `~/Library/Caches/MiMac/permissions-refresh/`, then resume with `--resume /path/to/journal.json`. Resume is bound to the canonical bundle path, executable SHA256, and requested permissions. Completed pages are read again; an externally disabled or missing row stops the run instead of reporting an old grant.

An existing Open panel or Go To sheet can be resumed. The helper sets and reads back the absolute path through AX, waits for the exact canonical path suggestion, then sends one unmodified Return to the verified foreground sheet. It checks that the sheet closes before pressing Open. Journaled actions are not blindly repeated.

`ui_grant_requested` means the exact selected-lane System Settings row read its matching toggle identifier as `1` (`MiMac_Toggle` for Daily/Beta or `MiMac Dev_Toggle` for Dev). Verify actual input monitoring and key output using the same fixed App binary afterward; the UI result is not an independent TCC capability check.

Keep permission refresh journals tied to the same lane, canonical bundle and executable hash. Never use a broad `tccutil reset` to switch lanes. Record actual query results and any pending system authentication in the current task evidence; do not claim a grant until the fixed target binary confirms it.

## Native first-use acceptance

The ordinary General page lists each permission and its current status, then
offers one `管理权限…` action. It opens the shared permission guide at the
first permission that is not granted; when all listed permissions are granted,
it opens the guide's default overview. The acceptance reader requires those
status-only rows and exactly one shared action. The action itself does not
grant access; the guide and macOS handle each authorization separately.
General rows expose only `已授权` or `未授权`; detailed denied, restricted, and
unavailable states remain in the guide. The ordinary General AX fixtures in
`script/fixtures` are owned by `test_permission_acceptance.py` and follow the
closed AX-node schema read by `permission_acceptance.py`.

To verify a cold re-entry from an already-granted ordinary permission title, use an isolated verification bundle whose three ordinary rows are already granted and give this run a new output directory:

~~~sh
python3 script/permission_acceptance.py \
  --bundle "$verification_app" --sha256 "$frozen_executable_sha" \
  --output "$cold_reattach_output" --interact --cold-settings-reattach
~~~

The QA process and System Settings must both be closed at preflight. The runner opens the app's General page and permission card, confirms Input Monitoring, Device Control and Bluetooth are all granted, presses the exact Device Control row title, and reads back the Settings process, destination page, foreground and attached-window geometry. It verifies the three row states did not change, then closes only that QA process and the System Settings process whose exact Device Control page was verified after this run's title press, and restores the recorded foreground app. If a Settings process appears before ownership is verified, the run stops, preserves Settings and the current foreground, and may close only its exact QA process. This scope performs no permission request, native drop or authentication action; it is isolated QA only.

Run the first-use flow with a frozen verification bundle under `~/Library/Caches/MiMac`. Give the bundle a fresh `dev.mimac.verification.*` identity and a unique `MiMac …` display and configuration name. Use the same product source and native libraries. Only the verification identity should differ. The app must use actual system permission queries.

```sh
python3 script/permission_acceptance.py \
  --bundle "$verification_app" --sha256 "$frozen_executable_sha" \
  --output "$new_cache_directory" --interact
```

This first-use regression covers a system-requested restart after the first grant and completion in the resumed process after the final required grant. The runner records native drops, actual PIDs and Settings window order. Enter passwords only in the macOS dialog. A separate read-only observer records when the two tested windows expose each change in their accessibility trees, including each scan's start and end time. Compare these observations with the system grant before reporting a latency. Sampling, authentication and process launch each have distinct timing. After checking the final grant, automatic foreground handoff and saved first-use progress, the runner closes its own app. Use an exclusive foreground test period.

If the run stops after recording the second drag, pass `--finish` with the same identity and output directory. It verifies the existing handoff and finishes the same onboarding session. It never repeats a recorded drag. Keep the evidence and use a fresh diagnostic identity if an earlier phase must be run again. For the canonical Dev, pass its verified bundle receipt with `--fixed-dev-receipt` and use a fresh Dev test profile. Complete this run before freezing the Dev source for a user-installed Preview. Keep Preview authorization with the user.

For the frozen Dev, pass its canonical `--fixed-dev-receipt`. The full first-use route follows the five-screen setup (welcome, devices, voice tool, permissions, completion) and accepts `--onboarding-devices keyboard|remote|dual` (defaulting to the app's own fresh-install keyboard draft, or `remote` for `--bluetooth-deny`). Both full first-use and `--general-permissions` cover Input Monitoring, Device Control, and then any present Bluetooth and Microphone rows in order (`待授权 N 项` / `已授权 M/N` / `全部已授权`). A single runner reads the first two grants and immediately continues to Bluetooth and/or Microphone in the same permission card. Its journal records `list_permissions_ready_for_bluetooth` / `list_permissions_ready_for_microphone` and the native row press time. The full General route can resume with the first two grants already present. The Bluetooth step requires the exact request heading `Allow “<app display name>” to use Bluetooth?` and the Microphone step requires `Allow “<app display name>” to access your microphone?` as the window title or a single AX line under the Apple-signed UserNotificationCenter process. The runner presses only the unique enabled `Allow` button and verifies the grant on the same app. When the last first-use grant closes the card, the runner checks the transition to the complete onboarding summary (`全部已授权`) before continuing to the completion page. An already-authorized row is read back without a click. Unrecognized or localized prompt wording stops before Allow; only exact English headings are currently verified. `--two-list-permissions-only` remains limited to the two native file drops and records Bluetooth separately; `--existing-input` keeps its existing preconditions.

Start full `--general-permissions` with System Settings closed. After the two list grants, the default `runner` handles Bluetooth and then microphone when those rows are present. The microphone heading must match `Allow “MiMac Dev” to access your microphone?`. Both requests require the same verified Dev process, the frontmost Apple-signed UserNotificationCenter and one enabled `Allow` button. The runner checks immediately, retries pending observations at 50 ms intervals and reads back both Dev surfaces. Only password or Touch ID authentication requires the user. Pass `--bluetooth-allow-actor user` to handle both Allow prompts manually.

After `GENERAL_PERMISSIONS_PASS`, the full General route closes the exact Dev permission card and quits only the unique System Settings process on the permission page opened by this run. Require `GENERAL_PERMISSIONS_CLEANUP_PASS` for completion. It confirms that the card is gone and no Settings process remains. The Dev app stays open. A preexisting Settings process blocks the run, and a changed page or ambiguous window blocks cleanup.

The ordinary runner opens General in the unified workspace and verifies one “管理权限…” action with status-only rows. Fixed legacy builds with a separate Settings window can still expose a dedicated Permissions tab.

For a **remote-only** fixed Dev run, start with System Settings closed. Use one invocation to verify Input Monitoring, Device Control and Bluetooth on the same card. This also resumes when the list grants are already present. Missing Bluetooth stops before any grant. Microphone stays outside this scope even if its row is pending.

```sh
python3 script/permission_acceptance.py \
  --bundle "$dev_app" --sha256 "$frozen_executable_sha" \
  --fixed-dev-receipt "$dev_receipt" --output "$new_cache_directory" \
  --interact --general-permissions --remote-only
```

Require `GENERAL_REMOTE_PASS` and `GENERAL_PERMISSIONS_CLEANUP_PASS`. The app stays open as in the full General route. Retire the exact verified Dev process before the next live preparation. Use the full General route when also testing the system microphone. Keep `--two-list-permissions-only` for isolated list tests. Switching between those and a separate Bluetooth run adds a second build and setup interval.

To run only the Bluetooth stage after another scope, keep the exact Dev permission card open and pass the fixed Dev receipt. This entry reads the current full-first-use or ordinary-General card, then calls the same Bluetooth helper used by both full routes; it does not reopen or reset any permission. The default `runner` actor presses Allow only after all request checks pass. Use `--bluetooth-allow-actor user` when the user performed this turn's Allow; the journal records that declaration separately, and if the row is already authorized the stage performs readback only.

For an explicit Bluetooth denial experiment, use `--bluetooth-deny` with a fresh isolated verification bundle on the default full first-use route. The runner reaches Bluetooth only after the ordinary Input Monitoring and Device Control steps, verifies the exact frontmost Apple UserNotificationCenter request and the unique enabled `Don't Allow`/localized denial control, then presses that control once. It records denial when the same app's `permission_guide` capability trace reports a `not_determined` → `denied` Bluetooth transition for the tested PID within that action's verification window, and rejects a later Bluetooth transition before readback. The first-use card can still show `授权…` with `已授权 2/3`: that row remains actionable there, and the summary counts grants rather than denied rows. A non-active ordinary General surface reports the denied status separately. The run stops before marking first-use complete. This option is isolated QA only; it cannot run against Dev/daily identities, reuse an already-authorized row, or alter TCC records. A subsequent denial run needs another unused verification identity.

Add `--capture-device-control-frames` to that fresh isolated full-first-use command when measuring the Device Control grant. The runner starts a read-only ScreenCaptureKit observer on the exact QA permission-card window immediately before the automatic Device Control drop; it records no audio, microphone, or cursor, and scans only the Device Control action/status area using the row's AX bounds for geometry. `mouse_up_posted_at` marks the native release call; the first green ROI frame is detected live in the ScreenCaptureKit sample callback and paired with that same callback's wall time. Its preceding non-green sample and the saved green PNG bracket the observed change. OCR is restricted to that same row, so an earlier Input Monitoring green badge cannot satisfy the Device Control observation. The observer runs until the runner has read back the final permission state, so a delayed system authentication does not turn a capture timeout into a permission failure. It requires existing Screen Recording access and does not request or change that access.

```sh
python3 script/permission_acceptance.py \
  --bundle "$dev_app" --sha256 "$frozen_executable_sha" \
  --fixed-dev-receipt "$dev_receipt" --output "$bluetooth_output" \
  --interact --bluetooth-only --bluetooth-allow-actor user
```

The Bluetooth helper refuses unrelated or ambiguous system requests, credential sheets, a changed Dev process, and unreadable or inconsistent permission rows. It never resets TCC or presses another authentication control. Use a new output directory for each invocation.

If another app takes focus before a drop, the runner can reactivate the exact Settings page opened by the permission action once per visit. It checks for authentication or restart UI and verifies the page and foreground again before dragging. For a focus-only readback on an existing visible card and Settings page, use `--focus-check` with a fresh output directory.

## Clean Finder first install

Run this gate in a clean arm64 macOS guest or on a clean test Mac with an active Finder session. Both installation paths and the test account's MiMac preferences must be absent. Use the same frozen image and executable hashes as the release receipt.

```sh
xcrun swiftc -swift-version 5 script/first_install_acceptance.swift -o first-install-acceptance
./first-install-acceptance --check "$dmg" "$dmg_sha256" "$executable_sha256"
./first-install-acceptance --wait-for-double-click "$dmg" "$dmg_sha256" "$executable_sha256" "$new_output_directory"
```

The test selects the mounted App in Finder. Double-click that App. Use `--finder-open` to send the corresponding Finder open event through macOS Automation when available. The receipt distinguishes the two entry modes. A pass requires the mounted installer PID, the different installed PID with a visible first-use window, matching code and executable identity, automatic detach and the native helper's first-attempt success receipt. The test closes the verified installed process after saving the outcome.

## Dev, Preview and Stable packaging

| Channel | Entry | Version identity and output |
| --- | --- | --- |
| Dev | `script/build_and_run.sh --dev --build-only` | `v0.YYYY.MM.DD.HH.MM.dev_00` in the local `MiMac Dev.app` |
| Preview | `script/package_preview.sh` or the single manually dispatched Preview workflow | `v0.YYYY.MM.DD.HH.MM.preview_NN/MiMacPreview-arm64.dmg` or `MiMacPreview-x86_64.dmg` |
| Stable | Read-only release planning | `v0.YYYY.MM.DD.HH.MM.stable_NN/MiMac-arm64.dmg` or `MiMac-x86_64.dmg` |

Freeze one Shanghai-local minute for the batch. The package identity is `v0.YYYY.MM.DD.HH.MM.channel_NN`. Both `CFBundleShortVersionString` and `CFBundleVersion` use the same numeric value derived from that identity: `0.YYYY.MM.DD.HH.MM.NN`. No separate build number is allocated. Reuse `MIMAC_RELEASE_TRAIN=YYYY.MM.DD.HH.MM` to reproduce a batch. Dev uses candidate `00` and creates only a local app.

### Preview

For a local arm64 candidate with offline MLX, use `script/package_preview.sh --offline-mlx` at step 2. Use the same pinned 0.6B runtime, draft and VAD inputs as the fixed Dev above, along with the tracked [license inventory](../OfflineMLXLicenses/manifest.json). Require the same file hashes and signatures on the mounted image. This option applies only to local core-only Preview builds. For a local runtime-only package, use `script/package_preview.sh --mlx-runtime`; its receipt identifies the `mlx-runtime-only` profile and confirms that model weights, draft and VAD are absent. The unflagged build, CI and Stable do not import developer payloads. Verify `worker_backend` and `worker_mlx_fallback` from the actual session before reporting the selected backend.

1. Run permission acceptance on the fixed Dev identity, including one native drop, actual capability readback and any system-requested reopen. Freeze that verified source and dependency selection. For an ad-hoc Preview upgrade, include a stale Dev signature in this check. Correlate the scoped reset with the subsequent native file submission and post-relaunch capability on the same fixed Dev. A clean grant alone does not cover an upgrade.
2. Run `script/package_preview.sh` to use the Shanghai minute and next local candidate. Use `script/package_preview.sh --output DIRECTORY` to choose the output root. Set `MIMAC_RELEASE_TRAIN` to reproduce a batch and optionally set `MIMAC_PREVIEW_REVISION=NN` to reserve a particular candidate. New candidates begin at `00`, increment from the largest existing candidate without filling gaps, and stop at `99`. Candidate directories are reserved atomically; existing candidates and package files are never replaced. The script does not accept a positional build number.
3. Verify both matching version fields, the full commit, architecture, bundle contents and image. Keep the JSON receipt and SHA-256 alongside the image. Deliver the local Preview DMG to the user for installation. A packaging request leaves the installed daily app, configuration and macOS permission grants in place. Automated permission E2E uses Dev. Record any open acceptance gates in the handoff.

The script freezes the source in a temporary checkout, uses the standard native and app build steps, and verifies bundle identity and the image before publishing it into the reserved version directory. Local and CI builds resolve MyGo from the checked-in `go.mod` and `go.sum`, unless the documented development-only `MIMAC_PREVIEW_MYGO_SOURCE` override is selected; its clean revision is recorded in the receipt. Use `MIMAC_PACKAGING_PYTHON` for the locked packaging dependencies. `MIMAC_PREVIEW_PROFILE=siri-glass` includes the optional arm64 display component and retains its private ABI host gate and native capability checks.

The single GitHub Actions release workflow serializes Preview runs, checks existing tags and drafts, and uses the same identity for its bundle fields, DMGs, ZIPs, checksums, receipts and optional draft prerelease. It keeps the same private component validation. No second CI release workflow is used. Local and CI previews are ad-hoc signed; Stable remains a separate planned channel.

### Stable

Plan from a clean checkout of the Dev-verified commit. Refresh remote tags and list all releases, including drafts, with a token that can read them. Freeze the Shanghai minute and use a fresh output file outside the checkout.

```sh
git fetch origin --tags
gh api --paginate --slurp 'repos/{owner}/{repo}/releases?per_page=100' > "$release_history"
MIMAC_RELEASE_TRAIN=2026.11.21.19.45 python3 script/release_version.py \
  --stable-revision 00 \
  --source-revision "$(git rev-parse HEAD)" --existing-releases "$release_history" \
  --output "$stable_plan"
```

The planner rejects duplicate or older Stable identities, including tags and drafts. Historical date-only and date-plus-counter package records remain ordered before new minute-based identities on the same date; the new numeric version therefore compares later than those legacy records. Planning is read-only: it does not change app metadata, build an artifact, create a tag or create a release.

Stable distribution is pending. It must build from the planned source, sign the app and bundled installer for distribution, notarize and verify the image, then verify the actual installation and upgrade. Use the short Stable filenames and match the draft tag to the embedded identity and checksums. The first Stable release uses manual updates. Only published Stable builds belong in the formal update feed.
