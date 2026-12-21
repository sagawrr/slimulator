// slimulator boots Android and iOS simulators tuned for the lowest CPU and
// memory use. Inspired by MobAI-App/simslim.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sagawrr/slimulator/internal/android"
	"github.com/sagawrr/slimulator/internal/apksim"
	"github.com/sagawrr/slimulator/internal/ios"
	"github.com/sagawrr/slimulator/internal/sh"
)

const usage = `slimulator — slim Android + iOS simulators

usage:
  slimulator <command> [profiles...] [flags]

commands:
  up       boot profiles (restores the golden snapshot; idempotent)
  down     stop profiles
  setup    create AVDs / simulators (installs missing Android images)
  bake     cold boot + slim + save golden snapshot (Android)
  restore  undo package/daemon disabling
  measure  memory + CPU of running profiles
  status   state of profiles
  logs     show an Android profile's emulator log
  apksim   run one APK natively via Google apksim (no emulator)
  profiles list profiles with configuration and measured footprint
  skill    agent guide; skill setup|status|remove installs the agent skill
  init     alias for: skill setup
  doctor   check prerequisites
  version  print version

global flags (before or after the command):
  --json        machine-readable output: one JSON document on stdout
  -q, --quiet   suppress progress (with up: print only device ids)
  --no-color    disable color (output is plain text already)
  -h, --help    help; slimulator help <command> for details

examples:
  slimulator up android-slim --headless
  slimulator bake android-slim android-google
  SERIAL=$(slimulator up android-slim --headless -q)
  slimulator measure --json
  slimulator apksim examples/hello/hello.apk --headless --timeout 30

profiles: android-slim  android-google  iphone-18  iphone-duo  (groups: android, ios, all)
exit codes: 0 ok · 1 runtime error · 2 usage · 3 not set up / not running · 124 timeout · 130 interrupted
iOS categories: %s
agents: run "slimulator skill" for the agent guide · docs: README.md · docs/agents.md
`

var (
	errNoArgs = errors.New("missing command")

	knownFlags = map[string]bool{
		"--recreate": true,
		"--headless": true,
		"--cold":     true,
		"--low-cpu":  true,
		"--api":      true,
		"--except":   true,
		"--keep":     true,
		"--timeout":  true,
		"-n":         true,
		"-f":         true,
		"--project":  true,
		"--window":   true,
		"--agent":    true,
	}

	allowedFlags = map[string]map[string]bool{
		"up": {
			"--headless": true,
			"--cold":     true,
			"--low-cpu":  true,
			"--api":      true,
			"--except":   true,
			"--keep":     true,
			"--timeout":  true,
			"--window":   true,
		},
		"bake": {
			"--api":     true,
			"--keep":    true,
			"--low-cpu": true,
			"--timeout": true,
		},
		"setup": {
			"--recreate": true,
			"--api":      true,
		},
		"down":     {},
		"restore":  {},
		"status":   {},
		"measure":  {},
		"doctor":   {},
		"profiles": {},
		"version":  {},
		"logs":     {"-n": true, "-f": true},
		"init":     {"--project": true, "--agent": true},
		"skill":    {"--project": true, "--agent": true},
	}
)

type unknownCommandError struct {
	cmd        string
	suggestion string
}

func (e unknownCommandError) Error() string {
	if e.suggestion != "" {
		return fmt.Sprintf("unknown command %q (did you mean %q?)", e.cmd, e.suggestion)
	}
	return fmt.Sprintf("unknown command %q", e.cmd)
}

type parsedArgs struct {
	cmd      string
	help     bool
	helpCmd  string
	jsonOut  bool
	quiet    bool
	timeout  time.Duration
	logLines int
	follow   bool
	project  bool
	window   bool
	agents   []string
	names    []string
	recreate bool
	headless bool
	cold     bool
	lowCPU   bool
	api      string
	except   []string
	keep     []string
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, usage, strings.Join(ios.Categories(), ","))
}

func profileNames() []string {
	n := make([]string, 0, len(android.Profiles)+len(ios.Profiles))
	for _, p := range android.Profiles {
		n = append(n, p.Name)
	}
	for _, p := range ios.Profiles {
		n = append(n, p.Name)
	}
	return n
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Split global flags once so validation failures retain the command and
// output mode. Never consume anything after apksim or the -- terminator.
func splitGlobals(args []string) (parsedArgs, []string) {
	p := parsedArgs{jsonOut: os.Getenv("SLIMULATOR_OUTPUT") == "json"}
	var rest []string
	found := false
	for i, a := range args {
		switch a {
		case "--json":
			p.jsonOut = true
		case "--quiet", "-q":
			p.quiet = true
		case "--no-color":
		default:
			if !found {
				found = true
				p.cmd = a
				if a == "apksim" {
					return parsedArgs{cmd: a}, args[i+1:]
				}
			} else if a == "--" {
				return p, append(rest, args[i:]...)
			} else {
				rest = append(rest, a)
			}
		}
	}
	return p, rest
}

func parseArgs(args []string) (parsedArgs, error) {
	g, rest := splitGlobals(args)
	cmd := g.cmd
	if cmd == "" {
		return g, errNoArgs
	}
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		p := g
		p.help = true
		if len(rest) > 0 {
			p.helpCmd = rest[0]
		}
		return p, nil
	}
	if cmd == "--version" || cmd == "-V" {
		cmd, g.cmd = "version", "version"
	}
	if cmd == "apksim" {
		return parsedArgs{cmd: "apksim", names: rest}, nil
	}
	allowed, ok := allowedFlags[cmd]
	if !ok {
		return g, unknownCommandError{cmd: cmd, suggestion: suggest(cmd, commandNames())}
	}

	p := g
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			p.names = append(p.names, rest[i+1:]...)
			break
		}
		if a == "-h" || a == "--help" {
			p.help = true
			p.helpCmd = cmd
			return p, nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			p.names = append(p.names, a)
			continue
		}

		flag, val, hasEq := strings.Cut(a, "=")
		if !knownFlags[flag] {
			return g, fmt.Errorf("unknown flag %q for %s (valid: %s)", flag, cmd, validFlags(cmd))
		}
		if !allowed[flag] {
			return g, fmt.Errorf("flag %s is not valid for %s (valid: %s)", flag, cmd, validFlags(cmd))
		}

		switch flag {
		case "--recreate", "--headless", "--cold", "--low-cpu", "-f", "--project", "--window":
			if hasEq {
				return g, fmt.Errorf("flag %s does not take a value", flag)
			}
			switch flag {
			case "--recreate":
				p.recreate = true
			case "--headless":
				p.headless = true
			case "--cold":
				p.cold = true
			case "--low-cpu":
				p.lowCPU = true
			case "-f":
				p.follow = true
			case "--project":
				p.project = true
			case "--window":
				p.window = true
			}
		case "--api", "--except", "--keep", "--timeout", "-n", "--agent":
			if !hasEq {
				if i+1 >= len(rest) || strings.HasPrefix(rest[i+1], "-") {
					return g, fmt.Errorf("%s needs a value", flag)
				}
				i++
				val = rest[i]
			}
			switch flag {
			case "--api":
				val = strings.TrimSpace(val)
				if val == "" {
					return g, fmt.Errorf("%s needs a value", flag)
				}
				if strings.ContainsAny(val, "/\\;") || strings.ContainsAny(val, " \t\r\n") {
					return g, fmt.Errorf("invalid --api %q (use a version like 37.2)", val)
				}
				p.api = val
			case "--timeout":
				d, err := time.ParseDuration(strings.TrimSpace(val))
				if err != nil || d <= 0 {
					return g, fmt.Errorf("invalid --timeout %q (use a duration like 90s or 5m)", val)
				}
				p.timeout = d
			case "-n":
				n, err := strconv.Atoi(strings.TrimSpace(val))
				if err != nil || n <= 0 {
					return g, fmt.Errorf("invalid -n %q (want a positive number of lines)", val)
				}
				p.logLines = n
			default:
				items := splitList(val)
				if len(items) == 0 {
					return g, fmt.Errorf("%s needs a non-empty value", flag)
				}
				if flag == "--except" {
					p.except = append(p.except, items...)
				} else if flag == "--agent" {
					p.agents = append(p.agents, items...)
				} else {
					p.keep = append(p.keep, items...)
				}
			}
		}
	}

	if p.headless && p.window {
		return g, fmt.Errorf("--headless and --window are mutually exclusive")
	}
	switch cmd {
	case "doctor", "init", "version", "profiles":
		if len(p.names) > 0 {
			return g, fmt.Errorf("%s does not accept arguments", cmd)
		}
	}
	return p, nil
}

func commandNames() []string {
	return []string{"up", "down", "setup", "bake", "restore", "measure", "status", "logs", "apksim", "profiles", "skill", "init", "doctor", "version", "help"}
}

func validFlags(cmd string) string {
	flags := make([]string, 0, len(allowedFlags[cmd]))
	for f := range allowedFlags[cmd] {
		flags = append(flags, f)
	}
	sort.Strings(flags)
	if len(flags) == 0 {
		return "(none)"
	}
	return strings.Join(flags, " ")
}

func expand(args []string) ([]string, error) {
	seen := make(map[string]bool)
	var out []string
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, a := range args {
		switch a {
		case "all":
			for _, n := range profileNames() {
				add(n)
			}
		case "android":
			for _, p := range android.Profiles {
				add(p.Name)
			}
		case "ios":
			for _, p := range ios.Profiles {
				add(p.Name)
			}
		default:
			if _, ok := android.Get(a); !ok {
				if _, ok := ios.Get(a); !ok {
					return nil, fmt.Errorf("unknown profile %q (have: %s)", a, strings.Join(profileNames(), ", "))
				}
			}
			add(a)
		}
	}
	return out, nil
}

func bakeTargets(args []string) ([]android.Profile, bool, error) {
	if len(args) == 0 {
		return nil, false, fmt.Errorf("bake needs at least one profile")
	}
	seen := make(map[string]bool)
	var targets []android.Profile
	add := func(p android.Profile) {
		if !seen[p.Name] {
			seen[p.Name] = true
			targets = append(targets, p)
		}
	}
	skippedIOS := false
	for _, a := range args {
		switch a {
		case "all":
			skippedIOS = true
			for _, p := range android.Profiles {
				add(p)
			}
		case "android":
			for _, p := range android.Profiles {
				add(p)
			}
		case "ios":
			return nil, false, fmt.Errorf("ios: iOS profiles need no bake")
		default:
			if p, ok := android.Get(a); ok {
				add(p)
			} else if p, ok := ios.Get(a); ok {
				return nil, false, fmt.Errorf("%s: iOS needs no bake", p.Name)
			} else {
				return nil, false, fmt.Errorf("unknown profile %q (have: %s)", a, strings.Join(profileNames(), ", "))
			}
		}
	}
	return targets, skippedIOS, nil
}

func formatMeasure(name, mem, cpu, guest string) string {
	parts := make([]string, 0, 3)
	if v := strings.TrimSpace(mem); v != "" {
		parts = append(parts, "host "+v)
	}
	if v := strings.TrimSpace(cpu); v != "" {
		parts = append(parts, "host cpu "+v)
	}
	if v := strings.TrimSpace(guest); v != "" {
		parts = append(parts, "guest "+v)
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("%-15s %s", name, strings.Join(parts, ", "))
}

func hasAndroid(profiles []string) bool {
	for _, n := range profiles {
		if _, ok := android.Get(n); ok {
			return true
		}
	}
	return false
}

func hasIOS(profiles []string) bool {
	for _, n := range profiles {
		if _, ok := ios.Get(n); ok {
			return true
		}
	}
	return false
}

func requireProfiles(cmd string, names []string) ([]string, error) {
	profiles, err := expand(names)
	if err != nil {
		return nil, err
	}
	if len(profiles) == 0 {
		return nil, fmt.Errorf("%s needs at least one profile", cmd)
	}
	return profiles, nil
}

func optionalProfiles(names []string) ([]string, error) {
	if len(names) == 0 {
		return profileNames(), nil
	}
	return expand(names)
}

func runConcurrent(profiles []string, fn func(int, string) error) []error {
	errs := make([]error, len(profiles))
	var wg sync.WaitGroup
	for i, name := range profiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fn(i, name)
		}()
	}
	wg.Wait()
	return errs
}

func fetchStates(ctx context.Context, profiles []string) (serials map[string]string, adbErr error, iosList *ios.DeviceList, iosErr error) {
	var wg sync.WaitGroup
	if hasAndroid(profiles) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			serials, adbErr = android.RunningSerials(ctx)
		}()
	}
	if hasIOS(profiles) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			iosList, iosErr = ios.ListDevices(ctx)
		}()
	}
	wg.Wait()
	return serials, adbErr, iosList, iosErr
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	p, err := parseArgs(args)
	if err != nil {
		if p.jsonOut {
			return finish(p, nil, []error{asUsage(err)}, stdout, stderr)
		}
		if errors.Is(err, errNoArgs) {
			printUsage(stderr)
			return exitUsage
		}
		var uce unknownCommandError
		if errors.As(err, &uce) {
			fmt.Fprintln(stderr, "error:", uce)
			printUsage(stderr)
			return exitUsage
		}
		fmt.Fprintln(stderr, "error:", err)
		return exitUsage
	}
	if p.help {
		var help strings.Builder
		dest := stdout
		if p.jsonOut {
			dest = &help
		}
		if p.helpCmd == "" {
			printUsage(dest)
		} else if !printCommandHelp(dest, p.helpCmd) {
			p.cmd = "help"
			return finish(p, nil, []error{usagef("unknown command %q (have: %s)", p.helpCmd, strings.Join(commandNames(), ", "))}, stdout, stderr)
		}
		if p.jsonOut {
			return emitJSON(stdout, stderr, "help", map[string]string{"topic": p.helpCmd, "help": help.String()}, nil)
		}
		return exitOK
	}
	if p.cmd == "version" {
		v := versionInfo()
		if p.jsonOut {
			return emitJSON(stdout, stderr, "version", v, nil)
		} else if !p.quiet {
			fmt.Fprintln(stdout, formatVersion(v))
		}
		return exitOK
	}
	if p.cmd == "profiles" {
		if p.jsonOut {
			return emitJSON(stdout, stderr, "profiles", map[string]any{"profiles": profileInfos()}, nil)
		} else if !p.quiet {
			fmt.Fprint(stdout, formatProfiles())
		}
		return exitOK
	}
	if p.cmd != "skill" && p.cmd != "init" && (p.cmd != "logs" || p.follow) {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	if p.cmd == "up" || p.cmd == "bake" {
		if raw := strings.TrimSpace(os.Getenv("SLIMULATOR_TIMEOUT")); raw != "" && p.timeout == 0 {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return finish(p, nil, []error{usagef("invalid SLIMULATOR_TIMEOUT %q (use a duration like 90s or 5m)", raw)}, stdout, stderr)
			}
			p.timeout = d
		}
		if p.timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, p.timeout)
			defer cancel()
		}
	}
	if p.cmd == "apksim" {
		if err := apksim.Run(ctx, p.names); err != nil {
			if errors.Is(err, context.Canceled) {
				return exitCanceled
			}
			var ee *apksim.ExitError
			if errors.As(err, &ee) {
				if ee.Code > 0 {
					return ee.Code
				}
				return exitRuntime
			}
			fmt.Fprintln(stderr, "error:", err)
			return exitRuntime
		}
		return exitOK
	}

	progress := stderr
	if p.quiet {
		progress = io.Discard
	}
	ctx = sh.WithProgress(ctx, progress)
	result := stdout
	if p.jsonOut && p.cmd != "logs" {
		result = io.Discard
	}
	data, errs := dispatch(ctx, p, result, stderr)
	if p.cmd == "logs" && p.follow && data != nil {
		// Once follow mode has started, stdout belongs to the stream.
		p.jsonOut = false
	}
	return finish(p, data, errs, stdout, stderr)
}

func finish(p parsedArgs, data any, errs []error, stdout, stderr io.Writer) int {
	if p.jsonOut {
		if !hasErrors(errs) {
			return emitJSON(stdout, stderr, p.cmd, data, nil)
		}
		ae := classifyErrors(errs)
		return emitJSON(stdout, stderr, p.cmd, data, &ae)
	}
	printed, canceled, code := 0, false, exitOK
	for _, e := range errs {
		if e == nil {
			continue
		}
		if errors.Is(e, context.Canceled) {
			canceled = true
			continue
		}
		fmt.Fprintln(stderr, "error:", e)
		ae := classifyError(e)
		if ae.Hint != "" {
			fmt.Fprintln(stderr, "hint:", ae.Hint)
		}
		if code == exitOK || severity(ae.ExitCode) > severity(code) {
			code = ae.ExitCode
		}
		printed++
	}
	if printed > 0 {
		return code
	}
	if canceled {
		return exitCanceled
	}
	return exitOK
}

func hasErrors(errs []error) bool {
	for _, e := range errs {
		if e != nil {
			return true
		}
	}
	return false
}

func asUsage(err error) error {
	var ue usageError
	if errors.As(err, &ue) {
		return err
	}
	return usageError{err.Error()}
}

// Prefer the IDs returned by up and setup. For other commands and failed
// operations, preserve any discoverable IDs in the JSON results.
func resultsData(ctx context.Context, p parsedArgs, names []string, errs []error, devices []string) any {
	if !p.jsonOut {
		return nil
	}
	lookup := devices == nil || hasErrors(errs)
	if devices == nil {
		devices = make([]string, len(names))
	}
	if lookup && ctx.Err() == nil {
		serials, _, list, _ := fetchStates(ctx, names)
		for i, n := range names {
			if devices[i] != "" {
				continue
			}
			if ap, ok := android.Get(n); ok {
				devices[i] = serials[ap.AVD]
			} else if ip, ok := ios.Get(n); ok {
				devices[i], _ = list.UDIDFor(ip)
			}
		}
	}
	results := make([]map[string]any, len(names))
	for i, n := range names {
		r := map[string]any{"profile": n, "ok": errs[i] == nil}
		if errs[i] != nil {
			r["error"] = errs[i].Error()
		}
		if devices[i] != "" {
			r["device"] = devices[i]
		}
		results[i] = r
	}
	return map[string]any{"results": results}
}

func statusCmd(ctx context.Context, profiles []string, stdout io.Writer) (any, []error) {
	serials, adbErr, iosList, iosErr := fetchStates(ctx, profiles)
	var errs []error
	if adbErr != nil && hasAndroid(profiles) {
		errs = append(errs, fmt.Errorf("android: %w", adbErr))
	}
	if iosErr != nil && hasIOS(profiles) {
		errs = append(errs, fmt.Errorf("ios: %w", iosErr))
	}
	states := make([]any, 0, len(profiles))
	for _, n := range profiles {
		if ap, ok := android.Get(n); ok {
			st := android.Describe(ap, serials, adbErr)
			states = append(states, st)
			fmt.Fprintf(stdout, "%-15s %s\n", ap.Name, st.Text())
		} else if ip, ok := ios.Get(n); ok {
			st := ios.Describe(ip, iosList, iosErr)
			states = append(states, st)
			fmt.Fprintf(stdout, "%-15s %s\n", ip.Name, iosStateText(st))
		}
	}
	return map[string]any{"profiles": states}, errs
}

func iosStateText(st ios.ProfileState) string {
	switch st.State {
	case "running":
		return "running (" + st.UDID + ")"
	case "stopped":
		if st.UDID != "" {
			return "stopped (" + st.UDID + ")"
		}
		return "stopped"
	case "not-set-up":
		return "not set up"
	}
	if st.Error != "" {
		return "unknown (" + st.Error + ")"
	}
	return st.State
}

func measureCmd(ctx context.Context, profiles []string, stdout io.Writer) (any, []error) {
	serials, adbErr, iosList, iosErr := fetchStates(ctx, profiles)
	var errs []error
	if adbErr != nil && hasAndroid(profiles) {
		errs = append(errs, fmt.Errorf("android: %w", adbErr))
	}
	if iosErr != nil && hasIOS(profiles) {
		errs = append(errs, fmt.Errorf("ios: %w", iosErr))
	}
	rows := make([]map[string]any, len(profiles))
	lines := make([]string, len(profiles))
	var wg sync.WaitGroup
	for i, n := range profiles {
		if ap, ok := android.Get(n); ok {
			if adbErr != nil {
				rows[i] = measureRow(ap.Name, "android", false, "", "", "")
				continue
			}
			s := serials[ap.AVD]
			if s == "" {
				rows[i] = measureRow(ap.Name, "android", false, "", "", "")
				continue
			}
			i, ap, s := i, ap, s
			wg.Add(1)
			go func() {
				defer wg.Done()
				mem, cpu, guest := android.MeasureWith(ctx, ap, s)
				lines[i] = formatMeasure(ap.Name, mem, cpu, guest)
				rows[i] = measureRow(ap.Name, "android", true, mem, cpu, guest)
			}()
		} else if ip, ok := ios.Get(n); ok {
			if !ios.Describe(ip, iosList, iosErr).Running {
				rows[i] = measureRow(ip.Name, "ios", false, "", "", "")
				continue
			}
			i, ip := i, ip
			wg.Add(1)
			go func() {
				defer wg.Done()
				mem, cpu, guest := ios.MeasureWith(ctx, ip, iosList)
				lines[i] = formatMeasure(ip.Name, mem, cpu, guest)
				rows[i] = measureRow(ip.Name, "ios", true, mem, cpu, guest)
			}()
		}
	}
	wg.Wait()
	for _, line := range lines {
		if line != "" {
			fmt.Fprintln(stdout, line)
		}
	}
	return map[string]any{"profiles": rows}, errs
}

func doctorCmd(stdout io.Writer) (any, []error) {
	var aProbs, iProbs, kProbs []string
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); aProbs = android.Doctor() }()
	go func() { defer wg.Done(); iProbs = ios.Doctor() }()
	go func() { defer wg.Done(); kProbs = apksim.Doctor() }()
	wg.Wait()
	type problem struct{ Area, Message string }
	var probs []problem
	add := func(area string, ls []string) {
		for _, l := range ls {
			probs = append(probs, problem{area, l})
		}
	}
	add("android", aProbs)
	add("ios", iProbs)
	add("apksim", kProbs)
	jsonProbs := make([]map[string]string, len(probs))
	for i, pr := range probs {
		jsonProbs[i] = map[string]string{"area": pr.Area, "message": pr.Message}
	}
	data := map[string]any{"ok": len(probs) == 0, "problems": jsonProbs}
	if len(probs) == 0 {
		fmt.Fprintln(stdout, "all good")
		return data, nil
	}
	for _, pr := range probs {
		fmt.Fprintln(stdout, pr.Message)
	}
	return data, []error{fmt.Errorf("doctor: %d problem(s) found", len(probs))}
}

func dispatch(ctx context.Context, p parsedArgs, stdout, stderr io.Writer) (any, []error) {
	if p.cmd == "up" && !p.headless && !p.window {
		if reason := autoHeadlessReason(); reason != "" {
			p.headless = true
			if !p.quiet && !p.jsonOut {
				fmt.Fprintf(stderr, "note: headless (%s detected; pass --window to show the emulator/simulator)\n", reason)
			}
		}
	}
	switch p.cmd {
	case "logs":
		return runLogs(ctx, p, stdout)
	case "init":
		return runSkill(ctx, p, stdout, true)
	case "skill":
		return runSkill(ctx, p, stdout, false)
	case "up", "bake", "setup", "down", "restore":
		return mutate(ctx, p, stdout, stderr)
	case "measure":
		profiles, err := optionalProfiles(p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
		return measureCmd(ctx, profiles, stdout)
	case "status":
		profiles, err := optionalProfiles(p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
		return statusCmd(ctx, profiles, stdout)
	case "doctor":
		return doctorCmd(stdout)
	}
	return nil, []error{usagef("unknown command %q", p.cmd)}
}

// Resolve and validate the whole batch before locking or touching a device.
func mutate(ctx context.Context, p parsedArgs, stdout, stderr io.Writer) (any, []error) {
	ao := android.Options{
		Recreate: p.recreate,
		Headless: p.headless,
		Cold:     p.cold,
		LowCPU:   p.lowCPU,
		API:      p.api,
		Keep:     p.keep,
	}
	ioOpts := ios.Options{
		Headless: p.headless,
		Except:   p.except,
		Keep:     p.keep,
	}

	var profiles []string
	var targets []android.Profile
	var err error
	if p.cmd == "bake" {
		var skippedIOS bool
		targets, skippedIOS, err = bakeTargets(p.names)
		if skippedIOS && !p.quiet && !p.jsonOut {
			fmt.Fprintln(stderr, "note: skipping iOS profiles (no bake needed)")
		}
		for _, ap := range targets {
			profiles = append(profiles, ap.Name)
		}
	} else {
		profiles, err = requireProfiles(p.cmd, p.names)
	}
	if err != nil {
		return nil, []error{asUsage(err)}
	}
	if p.recreate && hasIOS(profiles) {
		return nil, []error{usagef("--recreate requires Android profiles only")}
	}
	if p.cmd == "up" && hasIOS(profiles) {
		if hasAndroid(profiles) && len(p.keep) > 0 {
			ioOpts.Keep = nil
			for _, item := range p.keep {
				if !android.ManagedPackage(item) {
					ioOpts.Keep = append(ioOpts.Keep, item)
				}
			}
		}
		if err := ios.ValidateOptions(ioOpts.Except, ioOpts.Keep); err != nil {
			return nil, []error{asUsage(err)}
		}
		if err := ios.ValidateKeep(ioOpts.Keep); err != nil {
			return nil, []error{asUsage(err)}
		}
	}
	unlock, err := lockProfiles(profiles)
	if err != nil {
		return nil, []error{err}
	}
	defer unlock()

	switch p.cmd {
	case "up":
		devices := make([]string, len(profiles))
		errs := runConcurrent(profiles, func(i int, n string) error {
			var err error
			if ap, ok := android.Get(n); ok {
				devices[i], err = android.Up(ctx, ap, ao)
			} else {
				ip, _ := ios.Get(n)
				devices[i], err = ios.Up(ctx, ip, ioOpts)
			}
			return err
		})
		if !p.jsonOut && !hasErrors(errs) {
			for _, id := range devices {
				fmt.Fprintln(stdout, id)
			}
		}
		return resultsData(ctx, p, profiles, errs, devices), errs
	case "bake":
		errs := make([]error, len(targets))
		for i, ap := range targets {
			errs[i] = android.Bake(ctx, ap, ao)
		}
		return resultsData(ctx, p, profiles, errs, nil), errs
	case "down", "restore":
		fa, fi := android.Down, ios.Down
		if p.cmd == "restore" {
			fa, fi = android.Restore, ios.Restore
		}
		errs := runConcurrent(profiles, func(_ int, n string) error {
			if ap, ok := android.Get(n); ok {
				return fa(ctx, ap)
			}
			ip, _ := ios.Get(n)
			return fi(ctx, ip)
		})
		return resultsData(ctx, p, profiles, errs, nil), errs
	case "setup":
		devices := make([]string, len(profiles))
		errSlice := make([]error, len(profiles))
		var androidIdx []int
		var wg sync.WaitGroup
		for i, n := range profiles {
			if _, ok := android.Get(n); ok {
				androidIdx = append(androidIdx, i)
			} else if ip, ok := ios.Get(n); ok {
				i, ip := i, ip
				wg.Add(1)
				go func() {
					defer wg.Done()
					devices[i], errSlice[i] = ios.Setup(ctx, ip)
				}()
			}
		}
		for _, i := range androidIdx {
			ap, _ := android.Get(profiles[i])
			errSlice[i] = android.Setup(ctx, ap, ao)
		}
		wg.Wait()
		return resultsData(ctx, p, profiles, errSlice, devices), errSlice
	}
	return nil, []error{usagef("unknown command %q", p.cmd)}
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
