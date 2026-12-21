# Using slimulator from AI agents

A guide for agents (or scripts) that **use** slimulator to boot, drive, and
measure slim Android emulators and iOS simulators. For developing the repo
itself, see [AGENTS.md](../AGENTS.md). Run `slimulator skill` for the version-matched guide embedded in the binary.

## Install

```sh
# from a checkout:
make build && export PATH="$PWD/bin:$PATH"
# or, once installed onto PATH:
go install github.com/sagawrr/slimulator/cmd/slimulator@latest
```

Then install the agent skill so future sessions discover slimulator
automatically:

```sh
slimulator skill setup                  # user scope: ~/.claude/skills + ~/.agents/skills
slimulator skill setup --project        # repo scope: ./.claude/skills + ./.agents/skills
slimulator skill setup --agent claude-code,codex   # restrict targets
slimulator skill status --json          # what is installed where
```

`slimulator init` is an alias for `slimulator skill setup`. Setup and removal
leave customized files untouched and list them in `data.skipped`.

## Golden rules

1. **Parse only stdout.** `--json` returns one envelope, including for help
   and usage errors. `logs -f --json` streams NDJSON line events. `apksim`
   passes its arguments and output through.
2. **Reuse existing devices.** Android `up` waits for boot completion and
   a responsive package manager, even when reusing a running device. iOS may
   restart to apply changed daemon settings. On macOS and Linux conflicting
   writes to the same profile fail with a retryable error. Wait for the first
   command to finish before retrying.
3. **Headless is automatic.** When an agent harness env var, `CI`, or a
   non-terminal stdout is detected, `up` shows no window. Don't pass
   `--headless` yourself; pass `--window` only if the user explicitly wants
   to see the device. `SLIMULATOR_HEADLESS=1|0` forces it either way.
4. **Allow time for setup** in your runner, especially for image downloads.
   Only `up` and `bake` accept `--timeout 5m` (exit 124 on timeout).
5. **`-q` with `up` prints only the device id** — the adb serial (Android) or
   UDID (iOS), one per line, perfect for shell capture.
6. Don't edit trim lists in a repo checkout; pass `--keep pkg,label` to keep
   packages or daemons enabled.

Setup reuses compatible Android AVDs and preserves other iOS devices.
`setup --recreate` erases Android AVD data and snapshots. Use it only for an
explicitly requested reset after backing up. Ordinary retries use plain `setup`.

## JSON envelope and exit codes

Success (exit 0):

```json
{"schema_version":1,"ok":true,"command":"up","data":{"results":[{"profile":"android-slim","ok":true,"device":"emulator-5554"}]},"error":null}
```

Failure (non-zero exit):

```json
{"schema_version":1,"ok":false,"command":"up","data":null,
 "error":{"code":"timeout","message":"...","hint":"...","exit_code":124,"retryable":true}}
```

Error codes: `usage_error` · `runtime_error` · `not_set_up` · `not_running` ·
`timeout` · `canceled`. `error.hint` is the next command to run.

| Exit | Meaning |
|---|---|
| 0 | ok |
| 1 | runtime error |
| 2 | usage error |
| 3 | profile not set up / not running |
| 124 | timeout (`--timeout` or `SLIMULATOR_TIMEOUT`) |
| 130 | interrupted (Ctrl-C) |

Env vars: `SLIMULATOR_OUTPUT=json` (same as `--json` everywhere),
`SLIMULATOR_TIMEOUT=5m` (default `--timeout` for `up`/`bake`),
`SLIMULATOR_HEADLESS=1|0` (override headless detection).

## Recipes

```sh
# Check readiness
slimulator doctor --json          # {"ok":true,"problems":[]} when ready
slimulator status --json          # per-profile state (running/stopped/not-set-up)

# One-time Android setup + golden snapshot
slimulator setup android-slim
slimulator bake  android-slim     # iOS profiles need no bake
# iOS: slimulator setup iphone-18

# Boot headless and capture the device id
SERIAL=$(slimulator up android-slim -q)     # e.g. emulator-5554
UDID=$(slimulator up iphone-18 -q)          # e.g. 8688845B-...
# With --json, read data.results[].device instead.

# Drive an Android app
adb -s "$SERIAL" install -r app.apk
adb -s "$SERIAL" shell monkey -p com.example.app -c android.intent.category.LAUNCHER 1
adb -s "$SERIAL" exec-out screencap -p > shot.png
adb -s "$SERIAL" logcat -d -t 200
adb -s "$SERIAL" shell am start -a android.intent.action.VIEW -d "https://example.com"

# Drive an iOS app
xcrun simctl install "$UDID" path/to/App.app
xcrun simctl launch "$UDID" com.example.app
xcrun simctl io "$UDID" screenshot shot.png
xcrun simctl openurl "$UDID" "https://example.com"

# One APK, no emulator (~200 MB, ~0.5 s to first frame)
slimulator apksim path/to/app.apk --headless --timeout 30
slimulator apksim screenshot demo shot.png   # tool passthrough

# Inspect and stop
slimulator measure --json                 # host memory/CPU + guest RAM or launchd jobs
slimulator logs android-slim -n 100       # emulator log tail; -f follows
slimulator down all                       # idempotent
```

Profiles: `android-slim`, `android-google`, `iphone-18`, `iphone-duo`;
groups: `android`, `ios`, `all`.

## CI (GitHub Actions)

Android works on macOS and Linux runners; iOS profiles need macOS + Xcode.
Use the same API and `--low-cpu` setting for `bake` and `up`. An incompatible
snapshot triggers a slower cold boot. Keep the default refresh rate for UI tests.

```yaml
jobs:
  android:
    runs-on: ubuntu-latest   # or macos-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-java@v4
        with: { distribution: temurin, java-version: '21' }
      - run: go install github.com/sagawrr/slimulator/cmd/slimulator@latest
      - name: Set up slimulator
        run: |
          slimulator setup android-slim
          slimulator bake  android-slim
      - name: Boot
        run: SERIAL=$(slimulator up android-slim -q) && echo "SERIAL=$SERIAL" >> "$GITHUB_ENV"
      - run: adb -s "$SERIAL" install -r app/build/outputs/apk/debug/app-debug.apk
      - run: adb -s "$SERIAL" shell monkey -p com.example.app -c android.intent.category.LAUNCHER 1
      - if: always()
        run: slimulator down android-slim

  ios:
    runs-on: macos-latest
    steps:
      - uses: actions/checkout@v4
      - run: go install github.com/sagawrr/slimulator/cmd/slimulator@latest
      - run: slimulator setup iphone-18
      - run: UDID=$(slimulator up iphone-18 -q) && echo "UDID=$UDID" >> "$GITHUB_ENV"
      - run: xcrun simctl install "$UDID" Build/Products/App.app
      - run: xcrun simctl launch "$UDID" com.example.app
      - if: always()
        run: slimulator down iphone-18
```

`up` is already headless in CI (the `CI` env var is set), and JSON output can
be forced for the whole job with `SLIMULATOR_OUTPUT=json`.

## Troubleshooting

| Symptom | Fix |
|---|---|
| Snapshot ignored / stale warning | Re-run `slimulator bake <android-profile>` (snapshots are validated against API and `--low-cpu`) |
| Boot timeout (exit 124) | `slimulator logs android-slim -n 100`, retry `up <profile> --cold`, raise `--timeout` |
| `not_set_up` (exit 3) | `slimulator setup <profile>` |
| `not_running` (exit 3) | `slimulator up <profile>` |
| Need a package or daemon kept | `--keep <items>` on `up` (and `bake` for Android) |
| Device panel cannot identify a running emulator | Keep `HOME` consistent across the emulator and device tools. Set `ANDROID_AVD_HOME` to isolate AVD files. Check `slimulator status --json`. |
| Blank `android-slim` screenshot | Open the app first. If the device predates the update, restart it with `slimulator down android-slim` and `slimulator up android-slim` when safe. Existing snapshots work. |
| Want stock behavior back | `slimulator restore <profile>` |
| iOS logs | `xcrun simctl spawn "$UDID" log show --last 1m --style compact` (`logs` covers Android only) |
| Missing tools | `slimulator doctor --json`, fix `problems[].message` |
| A window popped up unexpectedly | An env var beat detection — set `SLIMULATOR_HEADLESS=1` |
