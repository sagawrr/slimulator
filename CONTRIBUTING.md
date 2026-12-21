# Contributing to slimulator

Thanks for helping make simulators lighter!

## Development

Requirements: Go 1.22+. No third-party dependencies — please keep it that way.

```sh
make build      # stripped, path-trimmed bin/slimulator
make tiny       # bin/slimulator-tiny, inlining disabled
make debug      # bin/slimulator-debug, symbols retained
make bench      # byte size, CLI timings and allocation counts
make vet        # go vet ./...
make test       # go test ./...
make check      # fmt + vet + test + build
```

For repeatable comparisons, use the same Go toolchain, host and build flags. The log benchmark reads the last 50 lines of an 8 MiB file. CLI benchmarks run in-process and exclude process startup. Run `go test -race ./...` to check concurrent profile handling.

The unit tests are pure Go (no simulator or emulator needed). They cover config
patching, trim-list invariants, the iOS disable store, label/category rules,
version parsing, apksim argument handling and CLI parsing.

## CLI contract

- stdout carries only the command result; progress and hints go to stderr.
  Never prompt.
- `--json` prints exactly one envelope on stdout
  (`{"schema_version":1,"ok":...,"command":...,"data":...,"error":...}`).
  Changes to `data` are **additive-only** — don't remove or rename fields.
- Every command's help text lives in `commandHelp` in
  `cmd/slimulator/cli_extra.go`; when you add a flag, update the parser in
  `main.go` (`knownFlags`/`allowedFlags`) and `commandHelp` together.
- Errors should carry a `hint` naming the next command to run, and use the
  shared exit codes (0 ok, 1 runtime, 2 usage, 3 not set up / not running,
  124 timeout, 130 interrupted).
- Add tests for behavioural changes; keep `gofmt` clean.

See [AGENTS.md](AGENTS.md) for the architecture map and the full list of
hard-won gotchas (boot-critical packages, emulator flags, snapshot rules, iOS
daemon exclusions) before touching trim lists or emulator flags.

## Making changes

- **Android trim lists** live in `internal/android/trim/*.txt` (one package per
  line; `google.txt` must be a superset of `slim.txt` — enforced by
  `TestTrimLists`). Before adding a package, verify it does not hang cold boot
  (`slimulator up android-slim --cold`). Packages that `system_server` or
  WindowManager bind to during boot must stay enabled.
- **iOS daemon labels** live in `internal/ios/profile.go`. After adding labels,
  verify `simctl bootstatus` still completes and idle CPU stays low — a label
  that hangs boot or spins CPU must be excluded (document it in a comment).
- **Emulator flags** are in `internal/android/android.go` (`Up`). Measure before
  and after with `slimulator measure`; avoid flags known to cause guest spins
  (e.g. `-feature -BluetoothEmulation`).
- Keep `gofmt` clean and add a test for behavioural changes.

## Reporting bugs

Please include: macOS version and chip, `slimulator doctor` output,
`slimulator status`, the profile and flags used, and the relevant log from
`~/.slimulator/<profile>.log` (Android) or `simctl` output (iOS).

## Pull requests

- One logical change per PR, with a short description of the measured effect if
  it is a performance change.
- By contributing you agree your work is licensed under the MIT License.
