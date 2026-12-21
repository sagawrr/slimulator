# slimulator

[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![Zero dependencies](https://img.shields.io/badge/dependencies-0-brightgreen)](go.mod)
[![Platform](https://img.shields.io/badge/platform-macOS%20(Apple%20silicon)%20%7C%20Linux-lightgrey)](#requirements)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)
[![PRs welcome](https://img.shields.io/badge/PRs-welcome-brightgreen)](CONTRIBUTING.md)

Slim Android **and** iOS simulators from one CLI. Boot the lightest usable
emulator, measure it, and keep it lean.

One command per profile: Android with the 4 GB floor removed, host GPU, debloated
and restored from a golden snapshot in seconds; iOS with ~250 background launchd
daemons disabled; or a single APK run natively through Google's experimental
apksim with no emulator at all.

Every command speaks JSON, `up` boots headless automatically when it detects an
AI agent, CI, or a non-terminal stdout, and `up -q` prints just the device id —
built for agents and pipelines as much as for people. See
[Using with AI agents](#using-with-ai-agents).

## Profiles and measured results

Measured on an Apple Silicon Mac (M4 Pro, 24 GB), headless, idle after boot.
`phys_footprint` of the emulator / simulator processes.

| Profile | What it runs | Footprint | Idle CPU | Snapshot boot | Cold boot |
|---|---|---|---|---|---|
| `android-slim` | Android 17 (API 37.2), AOSP ATD image, 1024 MB RAM, 1 core, 56 packages disabled | **2.25 GB** | 4–5% | 4 s | 7 s |
| `android-google` | Android 17 + Google APIs, 1280 MB RAM, 1 core, 96 packages disabled | **3.2 GB** | 10–14% | 4 s | 11 s |
| `iphone-18` | iOS 27.3 on iPhone 18 Pro, 254 daemons disabled | 672 MB | 1–2% | — | 2 s |
| `iphone-duo` | iOS 27.3 on iPhone Duo, 254 daemons disabled | — | — | — | — |
| `apksim <app.apk>` | Google apksim: one APK on host ART, no emulator, no boot | **203 MB** (155 MB `--renderer software`) | 0% | ~0.5 s to first frame | — |

For reference on the same machine: a stock Android 17 Google-APIs emulator
starts around 7.8 GB; a stock iOS 27.3 simulator runs 176 launchd jobs
(387 loaded, 272 processes, 34% idle CPU) versus 49 / 138 / ~1% for the slim
`iphone-18`.

## Requirements

- **Go 1.22+** (no third-party dependencies).
- **Android** profiles: Android SDK with `emulator`, `platform-tools` and
  `cmdline-tools` (`avdmanager`, `sdkmanager`), plus the `aosp_atd` and/or
  `google_apis` system image for the target API. Set `ANDROID_HOME` (defaults to
  `~/Library/Android/sdk`).
- **iOS** profiles: macOS with Xcode and an iOS simulator runtime installed.
  `slimulator` falls back to `/Applications/Xcode.app` when `xcode-select`
  points at the Command Line Tools.
- **apksim**: the [Android CLI](https://developer.android.com/tools/agents/android-cli)
  (`android` on `PATH`, `~/.local/bin/android` or `ANDROID_HOME`).

## Install

```sh
go install github.com/sagawrr/slimulator/cmd/slimulator@latest
# or from a checkout:
go build -o bin/slimulator ./cmd/slimulator   # or: make build
```

## Quick start

```sh
slimulator setup android-slim android-google   # install image if needed, create AVDs
slimulator bake  android-slim android-google   # cold boot + slim + save golden snapshot
slimulator up    all                           # boot every profile (headless by default for agents/CI)
SERIAL=$(slimulator up android-slim -q)        # -q prints only the device id
slimulator measure                             # memory, CPU, guest RAM / launchd jobs
slimulator status                              # per-profile state
slimulator logs android-slim -n 100            # emulator log tail
slimulator down  all
```

iOS profiles need no bake: `slimulator setup iphone-18 && slimulator up iphone-18`.

Run a single APK without an emulator:

```sh
slimulator apksim examples/hello/hello.apk --headless --timeout 30
```

## CLI

```
slimulator up      <profile...> [--headless|--window] [--cold] [--low-cpu] [--timeout DUR] [--api 37.2] [--except ...] [--keep ...]
slimulator down    <profile...>
slimulator setup   <profile...> [--api 37.2]
slimulator bake    <android-profile...> [--api 37.2] [--low-cpu] [--timeout DUR] [--keep ...]
slimulator restore <profile...>       undo Android package or iOS daemon disabling
slimulator apksim  <app.apk|cmd> [flags]     one APK natively, no emulator
slimulator measure [profile...]       memory + CPU of running profiles
slimulator status   [profile...]      per-profile state
slimulator logs     <android-profile> [-n N] [-f]
slimulator profiles                 list profiles, configuration and measured footprint
slimulator skill    [setup|remove|status] [--project] [--agent ...]
slimulator init                     alias for skill setup
slimulator doctor                   check prerequisites
slimulator version                  version, commit, platform
```

`slimulator help <command>` documents every flag for each command.

- Profiles: `android-slim`, `android-google`, `iphone-18`, `iphone-duo`; groups
  `android`, `ios`, `all`.
- `--keep` takes comma-separated Android packages or iOS launchd labels (may be
  repeated). `--except` takes iOS daemon categories (`siri,photos,...`; see
  `slimulator help up`).
- `--cold` skips the golden snapshot; `--low-cpu` adds `-vsync-rate 30
  -feature GuestAngle -feature VulkanSnapshots` (lowest CPU, 30 fps display,
  must match bake).
- `--timeout DUR` (e.g. `90s`, `5m`) applies to `up` and `bake`; exit code 124
  on timeout.

### Global flags, exit codes and environment

Global flags work before or after the command: `--json`, `-q/--quiet`,
`--no-color`, `-h/--help`; `--version` prints the version.

- `--json` — stdout is exactly one JSON document
  `{"schema_version":1,"ok":bool,"command":"...","data":{...},"error":null|{"code","message","hint","exit_code","retryable"}}`;
  progress goes to stderr. With `up -q`, stdout is only the device ids (adb
  serial or iOS UDID, one per line).
- Exit codes: `0` ok · `1` runtime error · `2` usage · `3` not set up / not
  running · `124` timeout · `130` interrupted.
- `SLIMULATOR_OUTPUT=json` — like `--json` everywhere.
- `SLIMULATOR_TIMEOUT=5m` — default timeout for `up`/`bake`.
- `SLIMULATOR_HEADLESS=1|0` — force headless / windowed boots.

### Headless by default for agents

`up` shows no emulator/simulator window when any of these hold: an AI-agent
harness env var is set (Claude Code, Codex, Cursor, Gemini CLI, opencode,
Copilot coding agent, aider, Amp), `CI` is set, or stdout is not a terminal.
`--window` forces a window, `--headless` forces headless, and
`SLIMULATOR_HEADLESS=1|0` overrides detection. `apksim` takes `--headless`
itself.

## Using with AI agents

slimulator is designed to be driven by coding agents and CI, not just people:

```sh
slimulator skill setup      # install the agent skill (~/.claude/skills + ~/.agents/skills)
slimulator skill            # print the full version-matched agent guide
slimulator skill status     # where the skill is installed
```

The installed stub points agents at `slimulator skill`, which always prints a
guide matching the binary's actual commands. `--project` installs into the
current repo instead; `slimulator init` is an alias for `skill setup`.

When driving slimulator from an agent or script:

- pass `--json` (or set `SLIMULATOR_OUTPUT=json`) and parse the single JSON
  envelope on stdout; `error.hint` is the next command to run;
- `up -q` prints only device ids for `$(...)` capture;
- headless is automatic (see above);
- use the documented exit codes for control flow.

Full recipes (install, bake, adb/simctl driving, apksim, measuring, GitHub
Actions examples, troubleshooting) live in
[docs/agents.md](docs/agents.md). The repo skill is also available via
`npx skills add <owner>/slimulator` and Claude Code plugin marketplaces
(`.claude-plugin/`).

## How it gets slim

### Android (`internal/android`)

- **`-lowram` + `-memory 1024` (slim) / `1280` (google) + `-cores 1`** bypasses the
  4 GB floor the latest images otherwise force. Measured against 1536 MB / 2 cores:
  footprint −35%, idle CPU −50%. 768 MB also boots (1.70 GB) but leaves ~100 MB
  free in guest RAM.
- **`-gpu host`** (Metal) avoids the software rasterizer's host buffers
  (`swiftshader_indirect` on headless Linux).
- **`-crash-report-mode disabled`**, **`-feature -GLPipeChecksum -Uwb`**,
  **`-netsim-args "--no-cli-ui --no-web-ui"`**. `-feature -BluetoothEmulation` is
  deliberately *not* used: without the emulated BT chip the guest Bluetooth HAL
  spins at 100% CPU.
- **Google APIs images**, not Play Store (~40% more RAM) and not 16 KB `ps16k`
  images (4 GB QEMU floor).
- **Debloat** with `pm disable-user`: camera, gallery, music, print, health, ads,
  telephony extras, and on `android-google` the consumer Google apps. `--keep`
  opts out. Never disabled: WebView, GMS core, SystemUI, launcher, settings,
  network stack, and the packages that hang cold boot (NFC app + Tags, AppSearch,
  AdServices, DeviceAsWebcam, the ATD home app `fakesystemapp`).
- **Guest settings**: animations off, Bluetooth off at runtime (`bluetooth_on 0`
  + `cmd bluetooth_manager disable`), location off, captive-portal / netstats /
  logging off, `am kill-all` + `am trim-memory` before the snapshot is saved.
- **Golden snapshot** (`bake`): cold-boots once, applies the profile, waits for
  package writes to flush, saves `slimulator_clean`; later `up` restores it in
  ~4 s. Snapshots are validated against API and `--low-cpu` state; stale ones
  are ignored with a warning.

### iOS (`internal/ios`)

- Picks the newest installed iOS runtime and the profile's device type.
- Writes ~254 labels into the simulator's own launchd disable store
  (`disabled.plist`) before boot, the technique simslim pioneered. iOS 18.5+
  persists it; older runtimes fall back to live `launchctl bootout`.
- `assistantd`, `gamed` and `sharingd` are never disabled. `nanoregistryd` and
  `sleepd` are excluded because disabling them hangs `bootstatus` or spins CPU
  (found by bisection).
- `restore` re-enables all managed daemons; `measure` reports host memory
  footprint, CPU and active/disabled launchd job counts.

### apksim (`internal/apksim`)

- `slimulator apksim <app.apk|subcommand> [flags]` wraps
  `ANDROID_CLI_APKSIM=1 android apksim -- ...`.
- Flags pass through: `--headless`, `--timeout N`, `--profile phone|tablet|...`,
  `--instance NAME`, `--fresh`, `--renderer software|gpu`, plus droidsim tools
  such as `screenshot FILE`.
- No Play services, no camera; API 37; macOS arm64 / Linux x86_64.
- `examples/hello/hello.apk` is an 8.6 KB demo app built with
  `examples/hello/build.sh` (SDK build-tools only, no Gradle).

## Limitations

- Tested on macOS 27.3 / Apple silicon with Android 17 (API 37.2) and iOS 27.3.
  Linux is untested (headless Linux selects `swiftshader_indirect`); Windows is
  not supported for the iOS profiles.
- The iOS profiles need Xcode + an iOS runtime; Android profiles need the SDK
  images (downloaded on `setup` if missing).
- `android-google` is inherently heavier than `android-slim` because Play
  services runs.
- Package names and daemon lists are tied to current Android 17 / iOS 27.3
  images; unknown entries are no-ops.

## Contributing

Issues and PRs are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md), and
[AGENTS.md](AGENTS.md) for the architecture and the hard-won gotchas. CI runs
`gofmt`, `go vet` and `go test ./...` on Linux and macOS.

## Credits

Ideas and numbers from these projects shaped slimulator:

- [MobAI-App/simslim](https://github.com/MobAI-App/simslim) — iOS launchd disable
  store technique and daemon profile.
- [kdbhalala/avdslim](https://github.com/kdbhalala/avdslim) — Android `-lowram`,
  host GPU, golden snapshot, `--low-cpu`.
- [mrmike/slimemu](https://github.com/mrmike/slimemu) — snapshot-first boots.

## License

[MIT](LICENSE)
