package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/sagawrr/slimulator/internal/android"
	"github.com/sagawrr/slimulator/internal/ios"
)

// version is overridden at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const (
	exitOK       = 0
	exitRuntime  = 1
	exitUsage    = 2
	exitNotReady = 3 // profile not set up or not running
	exitTimeout  = 124
	exitCanceled = 130
)

// apiError is the machine-readable error object in JSON output.
type apiError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Hint      string `json:"hint,omitempty"`
	ExitCode  int    `json:"exit_code"`
	Retryable bool   `json:"retryable,omitempty"`
}

// envelope is the single JSON document printed to stdout with --json.
type envelope struct {
	SchemaVersion int       `json:"schema_version"`
	OK            bool      `json:"ok"`
	Command       string    `json:"command"`
	Data          any       `json:"data"`
	Error         *apiError `json:"error"`
}

// usageError marks a validation/usage failure (exit 2).
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }
func usagef(format string, a ...any) error {
	return usageError{fmt.Sprintf(format, a...)}
}

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0 && os.Getenv("TERM") != "dumb"
}

func emitJSON(w io.Writer, cmd string, data any, aerr *apiError) {
	env := envelope{SchemaVersion: 1, OK: aerr == nil, Command: cmd, Data: data, Error: aerr}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if isTTY(w) {
		enc.SetIndent("", "  ")
	}
	_ = enc.Encode(env)
}

func classifyError(err error) apiError {
	var ue usageError
	if errors.As(err, &ue) {
		return apiError{Code: "usage_error", Message: ue.msg, Hint: "run: slimulator help", ExitCode: exitUsage}
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case errors.Is(err, context.Canceled):
		return apiError{Code: "canceled", Message: "canceled", ExitCode: exitCanceled}
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(low, "timed out") || strings.Contains(low, "deadline exceeded"):
		return apiError{Code: "timeout", Message: msg,
			Hint:     "raise --timeout, check `slimulator logs <profile>`, or retry with `slimulator up <profile> --cold`",
			ExitCode: exitTimeout, Retryable: true}
	case strings.Contains(low, "not running"):
		return apiError{Code: "not_running", Message: msg, Hint: "run: slimulator up <profile>", ExitCode: exitNotReady}
	case strings.Contains(low, "not set up"):
		return apiError{Code: "not_set_up", Message: msg, Hint: "run: slimulator setup <profile>", ExitCode: exitNotReady}
	}
	return apiError{Code: "runtime_error", Message: msg, ExitCode: exitRuntime}
}

func severity(code int) int {
	switch code {
	case exitUsage:
		return 5
	case exitTimeout:
		return 4
	case exitNotReady:
		return 3
	case exitRuntime:
		return 2
	case exitCanceled:
		return 1
	}
	return 2
}

// classifyErrors returns the most severe error of a batch.
func classifyErrors(errs []error) apiError {
	var best apiError
	found := false
	for _, e := range errs {
		if e == nil {
			continue
		}
		ae := classifyError(e)
		if !found || severity(ae.ExitCode) > severity(best.ExitCode) {
			best, found = ae, true
		}
	}
	if !found {
		return apiError{Code: "runtime_error", Message: "unknown error", ExitCode: exitRuntime}
	}
	return best
}

// captureStdout redirects os.Stdout (used by the package functions for
// progress messages) to dst while fn runs, so --json / --quiet keep stdout
// clean for the final result.
func captureStdout(dst io.Writer, fn func()) {
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		fn()
		return
	}
	os.Stdout = w
	done := make(chan struct{})
	go func() { _, _ = io.Copy(dst, r); _ = r.Close(); close(done) }()
	fn()
	_ = w.Close()
	os.Stdout = orig
	<-done
}

// ---- version ----

type versionData struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

func versionInfo() versionData {
	v := version
	commit := ""
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" {
				commit = s.Value
				if len(commit) > 7 {
					commit = commit[:7]
				}
			}
		}
	}
	return versionData{Version: v, Commit: commit, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
}

func formatVersion(v versionData) string {
	parts := []string{}
	if v.Commit != "" {
		parts = append(parts, "commit "+v.Commit)
	}
	parts = append(parts, v.Go, v.OS+"/"+v.Arch)
	return fmt.Sprintf("slimulator %s (%s)", v.Version, strings.Join(parts, ", "))
}

// ---- did-you-mean ----

func levenshtein(a, b string) int {
	la, lb := len(a), len(b)
	prev := make([]int, lb+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		cur := make([]int, lb+1)
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[lb]
}

func min3(a, b, c int) int {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}

func suggest(word string, candidates []string) string {
	best, bestD := "", 3
	for _, c := range candidates {
		if d := levenshtein(word, c); d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

// ---- profiles ----

type profileInfo struct {
	Name        string `json:"name"`
	Platform    string `json:"platform"`
	Description string `json:"description"`
	MemoryMB    int    `json:"memory_mb,omitempty"`
	Cores       int    `json:"cores,omitempty"`
	Packages    int    `json:"packages_disabled,omitempty"`
	Daemons     int    `json:"daemons_disabled,omitempty"`
}

var profileDescriptions = map[string]string{
	"android-slim":   "Latest Android (API " + android.DefaultAPI + "), AOSP ATD image, 1024 MB RAM, 1 core, ~2.25 GB",
	"android-google": "Latest Android + Google APIs, 1280 MB RAM, 1 core, ~3.2 GB",
	"iphone-18":      "Latest iOS on iPhone 18 Pro, 254 daemons disabled, ~672 MB",
	"iphone-duo":     "Latest iOS on iPhone Duo, 254 daemons disabled",
}

func profileInfos() []profileInfo {
	var out []profileInfo
	for _, p := range android.Profiles {
		out = append(out, profileInfo{
			Name: p.Name, Platform: "android", Description: profileDescriptions[p.Name],
			MemoryMB: p.MemoryMB, Cores: p.Cores, Packages: android.TrimCount(p),
		})
	}
	for _, p := range ios.Profiles {
		out = append(out, profileInfo{
			Name: p.Name, Platform: "ios", Description: profileDescriptions[p.Name],
			Daemons: len(ios.Labels(nil, nil)),
		})
	}
	return out
}

func formatProfiles() string {
	var sb strings.Builder
	for _, pi := range profileInfos() {
		fmt.Fprintf(&sb, "%-15s %-8s %s\n", pi.Name, pi.Platform, pi.Description)
	}
	sb.WriteString("\ngroups: android, ios, all\n")
	return sb.String()
}

// ---- measure JSON ----

var (
	reMemGB   = regexp.MustCompile(`^([0-9.]+)\s*(B|KB|MB|GB)$`)
	reCPU     = regexp.MustCompile(`^([0-9.]+)%$`)
	reGuestKB = regexp.MustCompile(`total\s+(\d+)\s*kB,\s*available\s+(\d+)\s*kB`)
	reJobs    = regexp.MustCompile(`(\d+)\s+active jobs,\s*(\d+)\s+disabled`)
)

func memToBytes(s string) (int64, bool) {
	m := reMemGB.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	mult := map[string]float64{"B": 1, "KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30}[m[2]]
	return int64(f * mult), true
}

func measureRow(name, platform string, running bool, mem, cpu, guest string) map[string]any {
	row := map[string]any{"name": name, "platform": platform, "running": running}
	if !running {
		return row
	}
	if b, ok := memToBytes(mem); ok {
		row["host_mem_bytes"] = b
	}
	row["host_mem"] = strings.TrimSpace(mem)
	if m := reCPU.FindStringSubmatch(strings.TrimSpace(cpu)); m != nil {
		if f, err := strconv.ParseFloat(m[1], 64); err == nil {
			row["host_cpu_pct"] = f
		}
	}
	row["host_cpu"] = strings.TrimSpace(cpu)
	row["guest"] = strings.TrimSpace(guest)
	if m := reGuestKB.FindStringSubmatch(guest); m != nil {
		if t, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			row["guest_mem_total_kb"] = t
		}
		if a, err := strconv.ParseInt(m[2], 10, 64); err == nil {
			row["guest_mem_available_kb"] = a
		}
	}
	if m := reJobs.FindStringSubmatch(guest); m != nil {
		if a, err := strconv.Atoi(m[1]); err == nil {
			row["launchd_active"] = a
		}
		if d, err := strconv.Atoi(m[2]); err == nil {
			row["launchd_disabled"] = d
		}
	}
	return row
}

// ---- logs ----

func readLastLines(path string, n int) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return []string{}, nil
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

func followFile(ctx context.Context, path string, w io.Writer, asJSON bool) {
	offset, _ := func() (int64, error) {
		fi, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		return fi.Size(), nil
	}()
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			fi, err := f.Stat()
			if err == nil && fi.Size() > offset {
				buf := make([]byte, fi.Size()-offset)
				if _, err := f.ReadAt(buf, offset); err == nil {
					offset = fi.Size()
					for _, line := range strings.Split(strings.TrimRight(string(buf), "\n"), "\n") {
						if asJSON {
							b, _ := json.Marshal(map[string]string{"line": line})
							fmt.Fprintln(w, string(b))
						} else {
							fmt.Fprintln(w, line)
						}
					}
				}
			}
			_ = f.Close()
		}
	}
}

func runLogs(ctx context.Context, p parsedArgs, stdout io.Writer) (any, []error) {
	if len(p.names) != 1 {
		return nil, []error{usagef("logs needs exactly one Android profile (have: %s)", strings.Join(androidProfileNames(), ", "))}
	}
	name := p.names[0]
	ap, ok := android.Get(name)
	if !ok {
		if _, isIOS := ios.Get(name); isIOS {
			return nil, []error{fmt.Errorf("%s: iOS logs are not managed by slimulator; use: xcrun simctl spawn booted log show --last 1m --style compact", name)}
		}
		return nil, []error{usagef("unknown profile %q (have: %s)", name, strings.Join(profileNames(), ", "))}
	}
	path := android.LogPath(ap)
	if _, err := os.Stat(path); err != nil {
		return nil, []error{fmt.Errorf("%s: log not found at %s (profile not set up or never booted)", name, path)}
	}
	n := p.logLines
	if n <= 0 {
		n = 50
	}
	lines, err := readLastLines(path, n)
	if err != nil {
		return nil, []error{err}
	}
	if p.jsonOut {
		if p.follow {
			// Streaming mode: NDJSON events only, no envelope.
			for _, l := range lines {
				b, _ := json.Marshal(map[string]string{"line": l})
				fmt.Fprintln(stdout, string(b))
			}
			followFile(ctx, path, stdout, true)
			return nil, []error{context.Canceled}
		}
		return map[string]any{"profile": name, "path": path, "lines": lines}, nil
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	if p.follow {
		followFile(ctx, path, stdout, false)
		return nil, []error{context.Canceled}
	}
	return map[string]any{"profile": name, "path": path, "lines": lines}, nil
}

func androidProfileNames() []string {
	var n []string
	for _, p := range android.Profiles {
		n = append(n, p.Name)
	}
	return n
}

// ---- command help ----

var commandHelp = map[string]string{
	"up": `usage: slimulator up <profile...> [flags]

Boot one or more profiles. Android boots from the golden snapshot when it
exists (~4 s) and falls back to a cold boot otherwise. Idempotent: a profile
that is already running is left as is.

profiles: android-slim, android-google, iphone-18, iphone-duo; groups: android, ios, all

flags:
  --headless          no emulator/simulator window (automatic for agents, CI
                      and non-terminal stdout; set SLIMULATOR_HEADLESS=0 to disable)
  --window            force a window even when headless would be automatic
  --cold              skip the golden snapshot (full boot)
  --low-cpu           30 fps display + guest GLES (lowest CPU; must match bake)
  --timeout DUR       give up after DUR (e.g. 90s, 5m); exit 124 on timeout
  --api VERSION       Android system image API level (default {{api}})
  --except CATS       iOS daemon categories to keep running (comma list)
  --keep ITEMS        Android packages or iOS launchd labels to keep enabled
  -q, --quiet         no progress output; print only device ids (serial/UDID)
  --json              machine-readable result

examples:
  slimulator up android-slim --headless
  SERIAL=$(slimulator up android-slim --headless -q)
  slimulator up all --headless --timeout 5m --json

iOS categories: {{cats}}
`,
	"down": `usage: slimulator down <profile...>

Stop profiles (idempotent: stopped profiles are fine). Groups: android, ios, all.

examples:
  slimulator down android-slim
  slimulator down all
`,
	"setup": `usage: slimulator setup <profile...> [--api VERSION]

Create AVDs / simulators for the profiles. Android system images are
downloaded automatically when missing (large, one-time). Existing AVDs are
recreated; iOS devices are reused when already present.

flags:
  --api VERSION   Android system image API level (default {{api}})

examples:
  slimulator setup android-slim android-google
  slimulator setup all
`,
	"bake": `usage: slimulator bake <android-profile...> [flags]

Cold-boot an Android profile, apply slimming and save the golden snapshot
(slimulator_clean) so later boots take ~4 s. Re-run after changing trim lists,
--api, or --low-cpu.

flags:
  --api VERSION   Android system image API level (default {{api}})
  --low-cpu       bake a 30 fps / GuestAngle snapshot (use with up --low-cpu)
  --timeout DUR   give up after DUR
  --keep ITEMS    Android packages to keep enabled in the snapshot

examples:
  slimulator bake android-slim android-google
  slimulator bake android-slim --low-cpu
`,
	"restore": `usage: slimulator restore <profile...>

Re-enable the Android packages or iOS daemons slimulator disabled (back to
stock behavior). The profile must be running.

examples:
  slimulator restore android-slim
`,
	"measure": `usage: slimulator measure [profile...]

Report host memory footprint, host CPU and guest stats for running profiles
(Android: guest RAM total/available; iOS: active/disabled launchd jobs).
Defaults to all profiles; profiles that are not running are skipped in text
mode and reported with "running": false in --json.

examples:
  slimulator measure
  slimulator measure android-slim --json
`,
	"status": `usage: slimulator status [profile...]

Show per-profile state: running, stopped, not-set-up (or unknown when the
platform tools fail). Use --json for structured output.

examples:
  slimulator status
  slimulator status --json
`,
	"logs": `usage: slimulator logs <android-profile> [-n N] [-f]

Print the tail of an Android profile's emulator log
(~/.slimulator/<profile>.log). -f follows new output (Ctrl-C to stop).
With --json each line is emitted as {"line": "..."} (NDJSON).

examples:
  slimulator logs android-slim -n 100
  slimulator logs android-slim -f
`,
	"apksim": `usage: slimulator apksim <app.apk|subcommand> [flags]

Run one APK natively with Google's apksim (no emulator, ~200 MB, ~0.5 s to
first frame). Everything after the command is passed through to
"android apksim -- ...". Exit code is the underlying apksim exit code
(124 with --timeout is treated as success).

common flags: --headless, --timeout SEC, --profile phone|tablet|foldable|phone-small,
              --instance NAME, --fresh, --renderer software|gpu,
              or tools like: screenshot FILE, logcat, input, am, dumpsys

examples:
  slimulator apksim examples/hello/hello.apk --headless --timeout 30
  slimulator apksim app.apk --headless --timeout 20 --instance demo
  slimulator apksim -- screenshot demo /tmp/shot.png
`,
	"profiles": `usage: slimulator profiles [--json]

List the available profiles with their configuration and measured footprint.
`,
	"init": `usage: slimulator init [--project] [--agent LIST]

Alias for "slimulator skill setup": install the slimulator agent skill stub
(SKILL.md) so AI coding agents (Claude Code, Codex, Cursor, Copilot, Gemini
CLI, opencode, ...) discover slimulator. Agents run "slimulator skill" for the
version-matched guide.

  (default)   install for the current user:
                ~/.claude/skills/slimulator/SKILL.md  (when ~/.claude exists)
                ~/.agents/skills/slimulator/SKILL.md
  --project   install into ./.claude/skills and ./.agents/skills
  --agent L   restrict targets: claude-code, codex, cursor, gemini, copilot,
              opencode, agents (comma list)

examples:
  slimulator init
  slimulator init --project
`,
	"skill": `usage: slimulator skill [setup|remove|status] [flags]

Print the agent guide, or manage the slimulator agent skill stub.

  (no subcommand)  print the full agent guide embedded in this binary
  setup            install the stub SKILL.md (alias: slimulator init)
  remove           remove stub SKILL.md files (customized files are skipped)
  status           show installed / current state per target path

flags:
  --project       use ./.claude/skills and ./.agents/skills instead of ~
  --agent LIST    restrict targets (comma list): claude-code, codex, cursor,
                  gemini, copilot, opencode, agents
                  claude-code -> .claude; all others -> .agents
  --json          machine-readable result

targets (default user scope):
  ~/.claude/skills/slimulator/SKILL.md   (when ~/.claude exists or --agent claude-code)
  ~/.agents/skills/slimulator/SKILL.md   (shared by Codex, Cursor, Copilot, Gemini CLI, opencode)

examples:
  slimulator skill
  slimulator skill setup
  slimulator skill setup --project --agent claude-code
  slimulator skill status --json
  slimulator skill remove --project
`,
	"doctor": `usage: slimulator doctor

Check that the Android SDK tools, Xcode/simctl and the Android CLI (apksim)
are available. Exit 0 when all good, 1 otherwise. Use --json for structured
output: {"ok":bool,"problems":[{"area","message"}]}.
`,
	"version": `usage: slimulator version

Print version, commit, Go version and platform. --json prints {"version",...}.
`,
	"help": `usage: slimulator help [command]

Show general help, or detailed help for a command.
`,
}

func printCommandHelp(w io.Writer, cmd string) bool {
	h, ok := commandHelp[cmd]
	if !ok {
		return false
	}
	h = strings.ReplaceAll(h, "{{api}}", android.DefaultAPI)
	h = strings.ReplaceAll(h, "{{cats}}", strings.Join(ios.Categories(), ","))
	fmt.Fprint(w, h)
	return true
}
