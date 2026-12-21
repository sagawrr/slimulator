# slimulator

[![CI](https://github.com/sagawrr/slimulator/actions/workflows/ci.yml/badge.svg)](https://github.com/sagawrr/slimulator/actions/workflows/ci.yml)
[![Go 1.22+](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![Zero dependencies](https://img.shields.io/badge/dependencies-0-brightgreen)](go.mod)
[![Platform](https://img.shields.io/badge/platform-macOS%20(Apple%20silicon)%20%7C%20Linux-lightgrey)](#requirements)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**Lightweight Android emulators and iOS simulators from one zero-dependency Go CLI.**

Cut Android emulator RAM from ~7.8 GB to **2.25 GB** with golden-snapshot boots, drop iOS Simulator idle CPU from 34% to **1–2%** (**672 MB** footprint) by disabling 254 background launchd daemons, or run a single APK natively in **203 MB** with Google `apksim` and no emulator at all.

For automation, `up` runs headless under AI coding agents and CI. Use `up -q` to capture device IDs or `--json` for structured results. The `apksim` passthrough keeps its own flags and output.

## Benchmarks

Measured on Apple Silicon (M4 Pro, 24 GB RAM), headless, idle after boot (`phys_footprint` of emulator/simulator processes):

| Profile / Baseline | Configuration | Footprint | Idle CPU | Snapshot boot | Cold boot |
|---|---|---:|---:|---:|---:|
| *Stock Android 17 (Google APIs)* | *Default AVD* | *~7.8 GB* | *—* | *—* | *—* |
| **`android-slim`** | Android 17 (API 37.2) AOSP ATD, 1024 MB RAM, 1 core, 56 packages disabled | **2.25 GB** | **4–5%** | **2.51 s** | 7 s |
| **`android-google`** | Android 17 + Google APIs, 1280 MB RAM, 1 core, 96–97 packages disabled | **3.2 GB** | **10–14%** | **4 s** | 11 s |
| *Stock iOS 27.3 Simulator* | *Default runtime (176 active launchd jobs, 272 procs)* | *—* | *34%* | *—* | *—* |
| **`iphone-18`** | iOS 27.3 on iPhone 18 Pro, 254 daemons disabled (49 jobs, 138 procs) | **672 MB** | **1–2%** | — | **1.41 s** |
| **`iphone-duo`** | iOS 27.3 on iPhone Duo, 254 daemons disabled | — | — | — | — |
| **`apksim <app.apk>`** | Google `apksim` on host ART (no emulator, no OS boot) | **203 MB** *(155 MB `--renderer software`)* | **0%** | **~0.5 s** *(first frame)* | — |

The `android-slim` snapshot and `iphone-18` startup times are medians of three headless `up --json` runs per build on the same Mac. Each run started Android first, started iOS second, then shut both down. With the previous startup logic the medians were 3.92 s and 1.41 s respectively. Android took 36% less time to return a usable device ID. The iOS difference was within run-to-run variation. These are CLI times with warm host caches. App rendering and first-time setup are separate.

## Install

```sh
go install github.com/sagawrr/slimulator/cmd/slimulator@latest
```

Or build from source:

```sh
git clone https://github.com/sagawrr/slimulator.git
cd slimulator && make build   # binary at ./bin/slimulator
```

`make build` trims local paths and strips debug symbols while retaining version and commit information. Use `make tiny` for a smaller build at `bin/slimulator-tiny` with inlining disabled, which can cost some speed. Use `make debug` for `bin/slimulator-debug` with symbols. Run `make bench` for binary size and offline CLI benchmarks.

## Quick start

**Android** (one-time setup + golden snapshot):

```sh
slimulator setup android-slim android-google
slimulator bake  android-slim android-google
SERIAL=$(slimulator up android-slim -q)   # boots headless in agents/CI, prints adb serial
slimulator measure                        # host RAM, CPU, guest RAM
slimulator down all
```

**iOS** (no `bake` needed):

```sh
slimulator setup iphone-18
UDID=$(slimulator up iphone-18 -q)        # prints simulator UDID
slimulator measure iphone-18
slimulator down iphone-18
```

**Single APK without an emulator (`apksim`):**

```sh
./examples/hello/build.sh                 # builds an 8.6 KB demo APK (SDK build-tools only)
slimulator apksim examples/hello/hello.apk --headless --timeout 30
```

## CLI reference

```text
slimulator up       <profile...> [--headless|--window] [--cold] [--low-cpu] [--timeout DUR] [--api 37.2] [--except ...] [--keep ...]
slimulator down     <profile...>
slimulator setup    <profile...> [--api 37.2] [--recreate]
slimulator bake     <android-profile...> [--api 37.2] [--low-cpu] [--timeout DUR] [--keep ...]
slimulator restore  <profile...>            undo Android package or iOS daemon disabling
slimulator apksim   <app.apk|cmd> [flags]   run one APK natively via Google apksim
slimulator measure  [profile...]            memory, CPU, guest RAM / launchd job counts
slimulator status   [profile...]            per-profile state (running / stopped / not-set-up)
slimulator logs     <android-profile> [-n N] [-f]
slimulator profiles                         list profiles, configuration, and footprint
slimulator skill    [setup|remove|status] [--project] [--agent ...]
slimulator init                             alias for: skill setup
slimulator doctor                           check SDK, Xcode, and apksim prerequisites
slimulator version                          version, commit, platform
```

Run `slimulator help <command>` for full per-command flag docs.

**Setup preserves existing data by default.** Android reuses a compatible stopped AVD and its snapshot. Changing the image requires an explicit reset. Back up first, then use `slimulator setup android-slim --api 37.2 --recreate` only if you intend to erase that AVD and its snapshots. This option accepts Android profiles only. iOS setup leaves older and duplicate devices intact.

- **Profiles:** `android-slim`, `android-google`, `iphone-18`, `iphone-duo` · **Groups:** `android`, `ios`, `all`
- **Customization:** `--keep pkg,label` keeps specific Android packages or iOS daemons enabled (repeatable); `--except siri,photos,...` excludes iOS daemon categories.
- **Android boot modes:** `--cold` skips the golden snapshot; `--low-cpu` adds `-vsync-rate 30 -feature GuestAngle -feature VulkanSnapshots` (30 fps, must match `bake`). Keep the default 60 Hz for smoother UI tests.

### Global flags, environment, and exit codes

Global flags `--json`, `-q`/`--quiet`, `--no-color` and `-h`/`--help` work before or after a command. Use `--version` as an alias for `version`. Arguments after `apksim` go to the Android CLI unchanged.

| Mechanism | Behavior |
|---|---|
| `--json` / `SLIMULATOR_OUTPUT=json` | Single JSON envelope on stdout: `{"schema_version":1,"ok":bool,"command":"...","data":{...},"error":null\|{...}}`; progress on stderr |
| `-q` / `--quiet` | Suppress progress; with `up`, prints only device IDs (adb serial / iOS UDID), one per line |
| `--timeout DUR` / `SLIMULATOR_TIMEOUT` | Deadline for `up` and `bake` (e.g. `90s`, `5m`); exits `124` on timeout |
| `SLIMULATOR_HEADLESS=1\|0` | Force headless or windowed boots (overrides auto-detection) |

`help --json` returns the help text in `data.help`. `logs --json` returns `data.lines`. Once `logs -f --json` starts streaming, it emits one `{"line":"..."}` event per complete line and no closing envelope. It follows truncation and log replacement.

**Exit codes:** `0` ok · `1` runtime error · `2` usage · `3` not set up / not running · `124` timeout · `130` interrupted.

## AI agents and CI

`slimulator` is designed for autonomous coding agents and CI runners out of the box:

- **Auto-headless:** `up` hides simulator windows automatically when it detects `CI`, a non-TTY stdout, or an AI agent harness (Claude Code, Codex, Cursor, Gemini CLI, opencode, GitHub Copilot, aider, Amp). Override with `--window`, `--headless`, or `SLIMULATOR_HEADLESS`.
- **Machine-readable output:** `--json` emits one stable JSON object on stdout with actionable `error.hint` next-step commands; `up -q` works cleanly with `SERIAL=$(...)` shell capture.
- **Concurrent runs:** On macOS and Linux, `up`, `setup`, `bake`, `down` and `restore` lock the selected profiles for the duration of the command. When a profile is busy, the entire new batch exits with code 1 and `error.retryable: true`. Read-only commands remain available.
- **Built-in agent skill:**

```sh
slimulator skill setup     # installs stub to ~/.claude/skills + ~/.agents/skills (alias: slimulator init)
slimulator skill           # prints the version-matched agent guide
slimulator skill status    # lists installed skill targets
```

Pass `--project` to install into the current repository instead. Setup and removal preserve customized files and skip symlinked files. Run `slimulator skill status --json` to inspect targets. The skill is also installable via `npx skills add sagawrr/slimulator` and ships with Claude Code (`.claude-plugin/`) and Codex (`.codex-plugin/`) plugin manifests.

Full agent recipes (`adb`, `simctl`, `apksim`, GitHub Actions workflows, troubleshooting) live in [docs/agents.md](docs/agents.md).

## How it works

### Android (`internal/android`)

- **Memory floor bypass:** `-lowram` with `-memory 1024` (`android-slim`) or `1280` (`android-google`) and `-cores 1` bypasses QEMU's 4 GB floor on modern system images (cutting footprint ~35% and idle CPU ~50% vs 1536 MB / 2 cores).
- **Lean emulator flags:** `-gpu host` (Metal on macOS; `swiftshader_indirect` on headless Linux), `-crash-report-mode disabled`, `-feature -GLPipeChecksum -Uwb`, `-netsim-args "--no-cli-ui --no-web-ui"`. (`-feature -BluetoothEmulation` is intentionally omitted because removing the emulated chip causes the guest Bluetooth HAL to spin at 100% CPU.)
- **Right system images:** Uses `aosp_atd` and 4 KB-page `google_apis` images — avoiding Play Store images (~40% higher RAM) and 16 KB `ps16k` images (4 GB floor).
- **Safe debloat + guest tuning:** Checks installed packages before making changes, skips packages already in the desired state and preserves the SDK Sandbox, WebView, GMS core, SystemUI, launcher, settings and networking. Leaves the guest's ADB install verification policy untouched. Disables animations, runtime Bluetooth, location, captive-portal checks, and trims memory before snapshotting.
- **Android screenshots.** When slimulator starts `android-slim`, it enables HWUI drawing for the session, including after restoring an older snapshot. Open your app before capturing a screenshot. The ATD home screen can be blank. For tests that depend on system UI or full hardware rendering, use `android-google`. See [Android's ATD limitations](https://developer.android.com/studio/test/managed-devices).
- **Golden snapshots (`bake`):** Cold-boots once, applies trims, waits for package state to flush, and saves `slimulator_clean`. Subsequent `up` calls check snapshot metadata, the RAM file, API and `--low-cpu` compatibility. After a restore, slimulator checks live package state and corrects any changes. If the emulator reports a cold start, it also reapplies guest tuning. Even when reusing a running device, `up` waits for Android to finish booting and for the package manager to respond.

### iOS (`internal/ios`)

- Selects the newest installed iOS runtime and target device type (`iPhone 18` / `iPhone 18 Pro` or `iPhone Duo`).
- Writes 254 non-essential daemon labels into the simulator's launchd disable store (`disabled.plist`) prior to boot (the technique pioneered by `simslim`), falling back to `launchctl bootout` on runtimes older than iOS 18.5.
- Explicitly keeps `assistantd`, `gamed`, `sharingd`, `nanoregistryd`, and `sleepd` enabled so `simctl bootstatus` completes cleanly and idle CPU stays ~1%.
- `slimulator restore <profile>` re-enables all managed daemons.

### apksim (`internal/apksim`)

- Raw passthrough wrapper around `ANDROID_CLI_APKSIM=1 android apksim -- ...`.
- Runs a single APK directly on host ART (API 37, macOS arm64 / Linux x86_64) in ~203 MB with ~0.5 s to first frame and 0% idle CPU. No Play services or camera.
- Supports all `apksim` flags (`--headless`, `--timeout`, `--profile`, `--instance`, `--fresh`, `--renderer software|gpu`) and tools (`screenshot`, `logcat`, `input`, `am`, `dumpsys`).

## Requirements

- **Go 1.22+** (stdlib only, zero third-party dependencies).
- **Android profiles:** Android SDK (`emulator`, `platform-tools`, `cmdline-tools`) with `ANDROID_HOME` set (defaults to `~/Library/Android/sdk`). Missing system images are downloaded automatically by `setup`.
- **iOS profiles:** macOS with Xcode and an iOS Simulator runtime (falls back to `/Applications/Xcode.app` if `xcode-select` points to Command Line Tools).
- **apksim:** [Android CLI](https://developer.android.com/tools/agents/android-cli) (`android` on `PATH`, `~/.local/bin/android`, or `ANDROID_HOME`).

**Platform notes:** Verified on macOS 27.3 (Apple Silicon) with Android 17 (API 37.2) and iOS 27.3. Linux is untested (headless Linux uses `swiftshader_indirect`); Windows does not support iOS profiles. Unknown package/daemon names on other OS versions are safely ignored.

## FAQ

**How much memory and CPU does slimulator save?**
On Apple Silicon, `android-slim` uses 2.25 GB vs ~7.8 GB for a stock Android 17 Google APIs AVD (~71% less RAM) and restored its snapshot in a median 2.51 s on the M4 Pro. `iphone-18` cuts active launchd jobs from 176 to 49 and idle CPU from 34% to 1–2% (672 MB footprint).

**Can I run an Android APK without starting an emulator?**
Yes. `slimulator apksim app.apk --headless --timeout 30` runs the APK directly on host ART via Google's `apksim` in ~203 MB (~155 MB with `--renderer software`) with ~0.5 s startup and 0% idle CPU.

**Does it work with Claude Code, Codex, Cursor, and GitHub Actions?**
Yes. `up` detects CI and agent environments to boot headlessly, the CLI reports structured results with `--json` and deterministic exit codes, and `slimulator skill setup` installs the agent skill automatically. See [docs/agents.md](docs/agents.md).

**Can I undo package or daemon disabling?**
Yes. Run `slimulator restore <profile>` to re-enable every package or launchd daemon disabled by slimulator, or pass `--keep` / `--except` on `up` (and `bake`) to preserve specific ones.

**Why does `android-google` use more RAM than `android-slim`?**
`android-google` runs Google Play services (3.2 GB footprint, 1280 MB guest RAM), whereas `android-slim` uses the lighter `aosp_atd` image without GMS (2.25 GB footprint, 1024 MB guest RAM).

## Contributing

Issues and PRs are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) and [AGENTS.md](AGENTS.md) for architecture and hard-won gotchas. CI runs `gofmt`, `go vet`, and `go test ./...` on Linux and macOS (pure Go tests, no emulator required).

## Credits

Built on techniques and benchmarks from:

- [MobAI-App/simslim](https://github.com/MobAI-App/simslim) — iOS launchd disable store and daemon profile
- [kdbhalala/avdslim](https://github.com/kdbhalala/avdslim) — Android `-lowram`, host GPU, golden snapshot, `--low-cpu`
- [mrmike/slimemu](https://github.com/mrmike/slimemu) — snapshot-first Android boots

## License

[MIT](LICENSE)
