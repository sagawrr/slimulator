# AGENTS.md — working on the slimulator repo

slimulator is a zero-dependency (stdlib-only) Go CLI that boots pre-tuned,
slim Android emulators and iOS simulators: Android with the 4 GB QEMU memory
floor bypassed, debloated, and restored from a golden snapshot in ~4 s; iOS
with ~250 background launchd daemons disabled; plus a wrapper that runs a
single APK natively via Google's experimental apksim (no emulator at all).
This file is for coding agents working **on** the repo. To **use** slimulator
from an agent, see `docs/agents.md` or run `slimulator skill`.

## Commands

```sh
make build     # go build -o bin/slimulator ./cmd/slimulator
make test      # go test ./...
make vet       # go vet ./...
make fmt       # gofmt -w .
make check     # fmt + vet + test + build
```

Tests are pure Go — no emulator, simulator or SDK is needed to run them. They
cover config patching, trim-list invariants (`TestTrimLists`), the iOS disable
store, label/category rules, version parsing, apksim argument handling and CLI
parsing. Add a test for behavioural changes; keep gofmt clean.

Never boot emulators/simulators from a coding session unless the user asks —
measurements in the README were taken by hand on real hardware.

## Architecture

```
cmd/slimulator/
  main.go        argument parsing, command dispatch, exit codes
  cli_extra.go   JSON envelope, error classification, version/profiles/logs,
                 commandHelp (the help text for every command lives here)
  headless.go    auto-headless detection (agent env vars, CI, non-TTY stdout)
  skill.go       `skill` / `init` subsystem: embedded agent guide + stub installer
  main_test.go, cli_extra_test.go
internal/
  android/       emulator lifecycle, AVD config patching, pm trim, snapshots
    trim/*.txt   package disable lists, one package per line
                 (google.txt must be a superset of slim.txt)
  ios/           simulator lifecycle, launchd disable store (disabled.plist)
    profile.go   daemon labels per category + the keep/exclude rules
  apksim/        wrapper around `android apksim --` (raw passthrough)
  sh/            command runner used by the platform packages
skills/          embedded SKILL.md + agent guide (skills/embed.go)
```

## CLI contract (for contributors)

- **stdout is the result.** Progress and notes go to stderr. Never print
  prompts; never print anything non-deterministic to stdout.
- **`--json`** prints exactly one envelope document:
  `{"schema_version":1,"ok":bool,"command":"...","data":{...},"error":null|{...}}`.
  Changes to `data` must be *additive-only* — never remove or rename fields,
  never bump `schema_version` for additive changes. `logs -f --json` is the
  documented exception (NDJSON `{"line":"..."}` events, no envelope).
- **Errors** carry `code`, `message`, `hint` (the next command to run),
  `exit_code`, and `retryable` where applicable. Always provide a useful hint.
- **Exit codes:** 0 ok · 1 runtime · 2 usage · 3 not set up / not running ·
  124 timeout (`--timeout`) · 130 interrupted. Add new codes to the table in
  `cli_extra.go` and the help text together.
- Help text for each command lives in `commandHelp` in `cli_extra.go` — when
  you add or change a flag, update both the parser (`main.go`:
  `knownFlags`/`allowedFlags`) and `commandHelp`, or `help <cmd>` lies.
- Global flags (`--json`, `-q`, `--no-color`, `-h`) may appear before or after
  the command. `apksim` is a raw passthrough and must stay one.

## Hard-won gotchas (do not regress these)

**Android trim lists** — these packages hang or break cold boot when disabled;
they must never enter `internal/android/trim/*.txt`: `com.android.nfc`,
`com.google.android.nfc`, `com.android.apps.tag`, `com.android.appsearch.apk`,
`com.android.adservices.api`, `com.android.DeviceAsWebcam`,
`com.android.fakesystemapp` (the ATD home app), plus WebView/GMS core/
SystemUI/launcher/settings/network stack. Any trim-list change must be
verified with a real `slimulator up android-slim --cold` before merging.

**Emulator flags** (`internal/android/android.go`):

- Never add `-feature -BluetoothEmulation`. Without the emulated BT chip the
  *guest* Bluetooth HAL spins at 100% CPU forever.
- Keep `-lowram` together with `-memory 1024` (android-slim) / `1280`
  (android-google) and `-cores 1`. Changing memory means re-measuring; 768 MB
  boots but leaves ~100 MB free in guest RAM.
- `disk.dataPartition.size` must stay `6G` — other values cause snapshot
  hardware mismatch. `disk.cachePartition` must stay `yes`.
- Snapshot load requires *identical* `-feature` flags and hardware config to
  the bake. After changing flags or AVD config, re-run `bake`, otherwise
  snapshot boots silently misbehave.
- `bake` waits 12 s after trimming for `pm` writes to flush before saving the
  snapshot; don't shorten this.

**iOS daemons** (`internal/ios/profile.go`): never disable `assistantd`,
`gamed`, `sharingd` (leaks memory or breaks UI). `nanoregistryd` and `sleepd`
are excluded because they hang `simctl bootstatus` or spin CPU — found by
bisection; if you touch labels, re-verify bootstatus completes and idle CPU
stays ~1%.

## Pointers

- Usage from agents: `docs/agents.md`, `slimulator skill` (the same guide,
  embedded in the binary).
- Project README with measured numbers: `README.md`.
- Contributing guide: `CONTRIBUTING.md`.
- Agent skill source: `skills/slimulator/SKILL.md`.
