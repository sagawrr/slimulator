---
name: slimulator
description: Boot, drive, and measure slim Android emulators and iOS simulators with the slimulator CLI. Use when the user asks to boot, stop, or manage an Android emulator or iOS simulator or iPhone simulator; install an app or APK; take a screenshot; read logcat or device logs; run an APK without an emulator via apksim; run simulator tests headlessly in CI; or measure simulator memory and CPU. Profiles: android-slim, android-google, iphone-18, iphone-duo.
license: MIT
---

# slimulator

## Install

Requires Go 1.22+. Build from source or install onto your `PATH`:

```sh
make build && export PATH="$PWD/bin:$PATH"
# or:
go install github.com/sagawrr/slimulator/cmd/slimulator@latest
```

Then install the short agent stub so agents discover slimulator:

```sh
slimulator skill setup
```

If you already have the binary, the stub makes agents run `slimulator skill`,
which prints the guide below straight from the installed version.

# slimulator agent guide

`slimulator` boots and measures lightweight Android emulators and iOS simulators.
It can also run one APK via Google apksim (~200 MB, no emulator).

## Profiles

| Profile | Platform | What it runs | Footprint |
|---|---|---|---|
| `android-slim` | Android | Latest Android (API 37.2), AOSP ATD, 1024 MB RAM, 1 core, 56 packages disabled | ~2.25 GB |
| `android-google` | Android | Latest Android + Google APIs, 1280 MB RAM, 1 core, 96–97 packages disabled | ~3.2 GB |
| `iphone-18` | iOS | Latest iOS on iPhone 18 Pro, 254 daemons disabled | ~672 MB |
| `iphone-duo` | iOS | Latest iOS on iPhone Duo, 254 daemons disabled | — |
| `apksim <app.apk>` | host | One APK on host ART via Google apksim, no emulator | ~200 MB |

Groups: `android`, `ios`, `all`.

## Golden rules

- Parse stdout only. `--json` returns one envelope, including for help and usage
  errors. `logs -f --json` streams one JSON event per line. Progress goes to stderr.
- Android `up` waits for boot and the package manager, even on reused devices.
  Match `--api` and `--low-cpu` to `bake` for snapshot boots. iOS may restart
  for daemon changes.
- Setup preserves compatible AVDs. `setup --recreate` erases Android data and
  snapshots. Use it only for an explicitly requested reset after backing up.
- Headless is automatic for agents, CI, and non-terminal stdout. Do not pass
  `--headless`; pass `--window` only if the user explicitly wants to see it.
  (`SLIMULATOR_HEADLESS=1` / `0` forces it.)
- Allow time for image downloads in the runner. Only `up` and `bake` accept
  `--timeout 5m` (exit 124 on timeout).
- Avoid simultaneous changes to one profile. On macOS and Linux a conflict
  returns a retryable error. Wait for the first command to finish.
- Do not edit trim lists in the repo; use `--keep <items>` instead.
- `--json` and `-q` work on any command, before or after it. `apksim` is a raw
  passthrough: its output and flags belong to the underlying `android apksim`.

## First-time setup

```sh
slimulator doctor --json          # {"ok":true,"problems":[]} when ready
slimulator setup android-slim     # create AVD / simulator (downloads images if needed)
slimulator bake  android-slim     # Android only: cold boot, slim, save golden snapshot
slimulator up    android-slim     # restore a compatible snapshot or cold boot
```

iOS profiles need no `bake`: `slimulator setup iphone-18 && slimulator up iphone-18`.
`setup all` creates everything; `bake all` bakes every Android profile.

## JSON output

Success:

```json
{"schema_version":1,"ok":true,"command":"up","data":{"results":[{"profile":"android-slim","ok":true,"device":"emulator-5554"}]},"error":null}
```

Failure (`ok:false`, non-zero exit):

```json
{"schema_version":1,"ok":false,"command":"up","data":null,
 "error":{"code":"timeout","message":"...","hint":"...","exit_code":124,"retryable":true}}
```

Error codes: `usage_error`, `runtime_error`, `not_set_up`, `not_running`,
`timeout`, `canceled`. `error.hint` is the next command to run.

Exit codes: `0` ok · `1` runtime error · `2` usage · `3` not set up / not
running · `124` timeout · `130` interrupted.

## Recipes

```sh
# Boot and capture the device id (adb serial / iOS UDID)
SERIAL=$(slimulator up android-slim -q)     # e.g. emulator-5554
UDID=$(slimulator up iphone-18 -q)          # e.g. 8688845B-...
# With --json, read data.results[].device instead.

# Android: install, launch, screenshot, logs, open URL, uninstall
adb -s "$SERIAL" install -r app.apk
adb -s "$SERIAL" shell monkey -p com.example.app -c android.intent.category.LAUNCHER 1
adb -s "$SERIAL" exec-out screencap -p > shot.png
adb -s "$SERIAL" logcat -d -t 200
adb -s "$SERIAL" shell am start -a android.intent.action.VIEW -d "https://example.com"
adb -s "$SERIAL" uninstall com.example.app

# iOS: install, launch, screenshot, logs, open URL, uninstall
xcrun simctl install "$UDID" path/to/App.app
xcrun simctl launch "$UDID" com.example.app
xcrun simctl io "$UDID" screenshot shot.png
xcrun simctl spawn "$UDID" log show --last 1m --style compact
xcrun simctl openurl "$UDID" "https://example.com"
xcrun simctl uninstall "$UDID" com.example.app

# One APK, no emulator (~200 MB, ~0.5 s to first frame)
slimulator apksim path/to/app.apk --headless --timeout 30
slimulator apksim path/to/app.apk --headless --timeout 30 --instance demo
slimulator apksim screenshot demo shot.png
```

`apksim` flags: `--headless`, `--timeout SEC`, `--profile phone|tablet|foldable|phone-small`,
`--instance NAME`, `--fresh`, `--renderer software|gpu`, or tools like
`screenshot FILE`, `logcat`, `input`, `am`, `dumpsys`. Its exit code is the
underlying apksim exit code.

## Inspect, measure, stop

```sh
slimulator status --json                  # running / stopped / not-set-up per profile
slimulator measure --json                 # host memory/CPU + guest RAM or launchd jobs
slimulator logs android-slim -n 100       # emulator log tail (~/.slimulator/<profile>.log)
slimulator down all                       # stop everything (idempotent)
```

## Other commands

```sh
slimulator restore android-slim   # re-enable disabled packages/daemons (stock behavior)
slimulator profiles --json        # profile configuration
slimulator skill                  # print this guide
slimulator skill setup [--project] [--agent claude-code,codex,...]
slimulator skill status --json    # installed / current per target
slimulator skill remove [--project]
slimulator help <command>         # flags and examples for one command
```

## Troubleshooting

| Symptom | Fix |
|---|---|
| Snapshot ignored / stale warning | Re-run `slimulator bake <android-profile>` (snapshots are validated against API and `--low-cpu`) |
| Boot timeout (exit 124) | `slimulator logs android-slim -n 100`, retry `slimulator up <profile> --cold`, raise `--timeout` |
| `not_set_up` (exit 3) | `slimulator setup <profile>` |
| `not_running` (exit 3) | `slimulator up <profile>` |
| Need a package or daemon kept | Pass `--keep <items>` to `up` (and `bake` for Android) |
| Device panel cannot identify a running emulator | Keep `HOME` consistent across the emulator and device tools. Set `ANDROID_AVD_HOME` to isolate AVD files. Check `slimulator status --json`. |
| Blank `android-slim` screenshot | Open the app first. If the device predates the update, restart it with `slimulator down android-slim` and `slimulator up android-slim` when safe. Existing snapshots work. |
| Want stock behavior back | `slimulator restore <profile>` |
| iOS logs | `xcrun simctl spawn "$UDID" log show --last 1m --style compact` |
| Missing tools | `slimulator doctor --json`, fix `problems[].message` |
| iOS `--low-cpu` | Not applicable; `bake` and `--low-cpu` are Android-only |
