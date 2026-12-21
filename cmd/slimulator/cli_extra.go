package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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

type busyError struct{ profile string }

func (e busyError) Error() string {
	return e.profile + ": another slimulator operation is in progress"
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

func emitJSON(w, stderr io.Writer, cmd string, data any, aerr *apiError) int {
	env := envelope{SchemaVersion: 1, OK: aerr == nil, Command: cmd, Data: data, Error: aerr}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if isTTY(w) {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(env); err != nil {
		fmt.Fprintln(stderr, "error: write JSON:", err)
		return exitRuntime
	}
	if aerr != nil {
		return aerr.ExitCode
	}
	return exitOK
}

func classifyError(err error) apiError {
	var ue usageError
	if errors.As(err, &ue) {
		return apiError{Code: "usage_error", Message: ue.msg, Hint: "run: slimulator help", ExitCode: exitUsage}
	}
	var busy busyError
	if errors.As(err, &busy) {
		return apiError{Code: "runtime_error", Message: busy.Error(), Hint: "run: slimulator status " + busy.profile + " --json, then retry when the other command finishes", ExitCode: exitRuntime, Retryable: true}
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case errors.Is(err, context.Canceled):
		return apiError{Code: "canceled", Message: "canceled", Hint: "run: slimulator status --json", ExitCode: exitCanceled}
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(low, "timed out") || strings.Contains(low, "deadline exceeded"):
		return apiError{Code: "timeout", Message: msg,
			Hint:     "raise --timeout, check `slimulator logs <profile>`, or retry with `slimulator up <profile> --cold`",
			ExitCode: exitTimeout, Retryable: true}
	case strings.Contains(low, "not running"):
		return apiError{Code: "not_running", Message: msg, Hint: "run: slimulator up <profile>", ExitCode: exitNotReady}
	case strings.Contains(low, "not set up"):
		return apiError{Code: "not_set_up", Message: msg, Hint: "run: slimulator setup <profile>", ExitCode: exitNotReady}
	case strings.Contains(low, "cannot identify emulator"):
		return apiError{Code: "runtime_error", Message: msg, ExitCode: exitRuntime,
			Hint: "check that the emulator and device tools share HOME, then run slimulator status --json. Use ANDROID_AVD_HOME to isolate AVDs"}
	}
	return apiError{Code: "runtime_error", Message: msg, Hint: "run: slimulator doctor --json", ExitCode: exitRuntime}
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
		return classifyError(errors.New("unknown error"))
	}
	return best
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
		if v == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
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
	cur := make([]int, lb+1)
	for i := 1; i <= la; i++ {
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[lb]
}

func suggest(word string, candidates []string) string {
	best, bestD := "", 3
	for _, c := range candidates {
		if len(word) >= len(c)+bestD || len(c) >= len(word)+bestD {
			continue
		}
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
	out := make([]profileInfo, 0, len(android.Profiles)+len(ios.Profiles))
	for _, p := range android.Profiles {
		out = append(out, profileInfo{
			Name: p.Name, Platform: "android", Description: profileDescriptions[p.Name],
			MemoryMB: p.MemoryMB, Cores: p.Cores, Packages: android.TrimCount(p),
		})
	}
	daemons := ios.LabelCount()
	for _, p := range ios.Profiles {
		out = append(out, profileInfo{
			Name: p.Name, Platform: "ios", Description: profileDescriptions[p.Name],
			Daemons: daemons,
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

// Parse only the non-negative decimals emitted by platform tools. In
// particular, ParseFloat also accepts NaN and Inf, which JSON cannot encode.
func decimal(s string) (float64, bool) {
	for _, c := range s {
		if (c < '0' || c > '9') && c != '.' {
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func memToBytes(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	i := strings.IndexAny(s, "kKMG B\t")
	if i < 0 {
		return 0, false
	}
	value, ok := decimal(s[:i])
	if !ok {
		return 0, false
	}
	switch strings.TrimSpace(s[i:]) {
	case "B":
	case "KB", "kB":
		value *= 1 << 10
	case "MB":
		value *= 1 << 20
	case "GB":
		value *= 1 << 30
	default:
		return 0, false
	}
	if value >= 1<<63 {
		return 0, false
	}
	return int64(value), true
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
	if v, ok := strings.CutSuffix(strings.TrimSpace(cpu), "%"); ok {
		if f, ok := decimal(v); ok {
			row["host_cpu_pct"] = f
		}
	}
	row["host_cpu"] = strings.TrimSpace(cpu)
	row["guest"] = strings.TrimSpace(guest)
	// The platform packages format guest stats as "total N kB, available
	// N kB" (either field can be missing) or "N active jobs, N disabled".
	for _, field := range strings.Split(guest, ",") {
		f := strings.Fields(field)
		switch {
		case len(f) == 3 && f[2] == "kB" && (f[0] == "total" || f[0] == "available"):
			if n, err := strconv.ParseInt(f[1], 10, 64); err == nil && n >= 0 {
				row["guest_mem_"+f[0]+"_kb"] = n
			}
		case len(f) == 3 && f[1] == "active" && f[2] == "jobs":
			if n, err := strconv.Atoi(f[0]); err == nil && n >= 0 {
				row["launchd_active"] = n
			}
		case len(f) == 2 && f[1] == "disabled":
			if n, err := strconv.Atoi(f[0]); err == nil && n >= 0 {
				row["launchd_disabled"] = n
			}
		}
	}
	return row
}

// ---- logs ----

// logCursor ties the tail to the exact file and offset we read so writes
// between the initial read and the first follow poll cannot be lost.
type logCursor struct {
	info    os.FileInfo
	offset  int64
	partial strings.Builder
}

func readLogTail(path string, n int, follow bool) ([]string, *logCursor, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular log", path)
	}
	end := fi.Size()
	cursor := &logCursor{info: fi, offset: end}
	if end == 0 {
		return []string{}, cursor, nil
	}

	// Find the start of the requested tail in fixed-size blocks. Skip a
	// final newline, which ends the last line rather than starting a new one.
	var block [8192]byte
	start, blockEnd := end, end
	for start > 0 && n > 0 {
		blockEnd = start
		size := min(start, int64(len(block)))
		start -= size
		b := block[:size]
		if _, err := f.ReadAt(b, start); err != nil {
			return nil, nil, err
		}
		if blockEnd == end && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		for n > 0 {
			i := bytes.LastIndexByte(b, '\n')
			if i < 0 {
				break
			}
			n--
			if n == 0 {
				start += int64(i + 1)
				break
			}
			b = b[:i]
		}
	}
	// Most tails fit in the first block, already at the end of the file.
	var tail []byte
	if blockEnd == end {
		size := min(end, int64(len(block)))
		tail = block[size-(end-start) : size]
	} else {
		tail, err = io.ReadAll(io.NewSectionReader(f, start, end-start))
		if err != nil {
			return nil, nil, err
		}
	}
	if follow && len(tail) > 0 && tail[len(tail)-1] != '\n' {
		last := bytes.LastIndexByte(tail, '\n') + 1
		cursor.partial.Write(tail[last:])
		tail = tail[:last]
	}
	if len(tail) == 0 {
		return []string{}, cursor, nil
	}
	lines := strings.Split(strings.TrimSuffix(string(tail), "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines, cursor, nil
}

func (c *logCursor) poll(ctx context.Context, path string, emit func(string) error) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular log", path)
	}
	if fi.Size() < c.offset || !os.SameFile(c.info, fi) {
		c.info, c.offset = fi, 0
		c.partial.Reset()
	}
	if fi.Size() == c.offset {
		return nil
	}
	reader := bufio.NewReader(io.NewSectionReader(f, c.offset, fi.Size()-c.offset))
	for ctx.Err() == nil {
		b, err := reader.ReadSlice('\n')
		c.offset += int64(len(b))
		c.partial.Write(b)
		switch err {
		case nil:
			line := strings.TrimSuffix(c.partial.String(), "\n")
			if err := emit(strings.TrimSuffix(line, "\r")); err != nil {
				return err
			}
			c.partial.Reset()
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			return nil
		default:
			return err
		}
	}
	return ctx.Err()
}

func (c *logCursor) follow(ctx context.Context, path string, emit func(string) error) error {
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			if err := c.poll(ctx, path, emit); err != nil {
				return err
			}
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
			return nil, []error{usagef("%s: iOS logs are not managed by slimulator; use: xcrun simctl spawn booted log show --last 1m --style compact", name)}
		}
		return nil, []error{usagef("unknown profile %q (have: %s)", name, strings.Join(profileNames(), ", "))}
	}
	path := android.LogPath(ap)
	n := p.logLines
	if n <= 0 {
		n = 50
	}
	lines, cursor, err := readLogTail(path, n, p.follow)
	if os.IsNotExist(err) {
		return nil, []error{fmt.Errorf("%s: log not found at %s (profile not set up or never booted)", name, path)}
	}
	if err != nil {
		return nil, []error{err}
	}
	if p.jsonOut && !p.follow {
		return map[string]any{"profile": name, "path": path, "lines": lines}, nil
	}
	enc := json.NewEncoder(stdout)
	emit := func(line string) error {
		if p.jsonOut {
			return enc.Encode(struct {
				Line string `json:"line"`
			}{line})
		}
		_, err := fmt.Fprintln(stdout, line)
		return err
	}
	for _, line := range lines {
		if err := emit(line); err != nil {
			return true, []error{err}
		}
	}
	if p.follow {
		return true, []error{cursor.follow(ctx, path, emit)}
	}
	return nil, nil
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

Boot one or more profiles. Android reuses running devices, restores compatible
snapshots or cold boots. It waits for boot completion and a responsive package
manager. iOS may restart to apply changed daemon overrides. Device IDs are
printed in profile order after all requested boots succeed.

profiles: android-slim, android-google, iphone-18, iphone-duo; groups: android, ios, all

flags:
  --headless          no emulator/simulator window (automatic for agents, CI
                      and non-terminal stdout; set SLIMULATOR_HEADLESS=0 to disable)
  --window            force a window even when headless would be automatic
  --cold              skip the golden snapshot (full boot)
  --low-cpu           30 fps display + guest GLES (must match bake)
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
	"setup": `usage: slimulator setup <profile...> [--api VERSION] [--recreate]

Create AVDs / simulators for the profiles. Android system images are
downloaded automatically when missing (large, one-time). Existing devices are
reused. Setup leaves other iOS devices intact.

flags:
  --api VERSION   Android system image API level (default {{api}})
  --recreate      replace stopped Android AVDs, erasing data and snapshots
                  (Android profiles only, back up first)

examples:
  slimulator setup android-slim android-google
  slimulator setup all
`,
	"bake": `usage: slimulator bake <android-profile...> [flags]

Cold-boot an Android profile, apply slimming and save the golden snapshot
(slimulator_clean) for faster boots. Re-run after changing trim lists,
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

Re-enable managed Android packages on a running emulator. On modern iOS
runtimes this shuts down the simulator and removes managed daemon overrides.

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
With --json the envelope contains data.lines. With -f --json each line
is emitted as {"line": "..."} (NDJSON), without a final envelope.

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
  slimulator apksim screenshot demo /tmp/shot.png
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
Setup and removal leave customized files and symlinks unchanged.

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
