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
			"--api": true,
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

func parseArgs(args []string) (parsedArgs, error) {
	if len(args) == 0 {
		return parsedArgs{}, errNoArgs
	}
	// Global flags (--json, -q/--quiet, --no-color) may appear before or after
	// the command, up to "--". apksim is a raw passthrough and keeps its args.
	var g parsedArgs
	if args[0] != "apksim" {
		filtered := make([]string, 0, len(args))
		for i, a := range args {
			if a == "--" {
				filtered = append(filtered, args[i:]...)
				break
			}
			switch a {
			case "--json":
				g.jsonOut = true
				continue
			case "--quiet", "-q":
				g.quiet = true
				continue
			case "--no-color":
				continue
			}
			filtered = append(filtered, a)
		}
		args = filtered
		if len(args) == 0 {
			return parsedArgs{}, errNoArgs
		}
	}
	if os.Getenv("SLIMULATOR_OUTPUT") == "json" {
		g.jsonOut = true
	}
	cmd, rest := args[0], args[1:]
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		p := g
		p.help = true
		if cmd == "help" && len(rest) > 0 {
			p.helpCmd = rest[0]
		}
		return p, nil
	}
	if cmd == "--version" || cmd == "-V" || cmd == "version" {
		p := g
		p.cmd = "version"
		return p, nil
	}
	if cmd == "apksim" {
		return parsedArgs{cmd: "apksim", names: rest}, nil
	}
	allowed, ok := allowedFlags[cmd]
	if !ok {
		return parsedArgs{}, unknownCommandError{cmd: cmd, suggestion: suggest(cmd, commandNames())}
	}

	p := parsedArgs{cmd: cmd, jsonOut: g.jsonOut, quiet: g.quiet}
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
			return parsedArgs{}, fmt.Errorf("unknown flag %q for %s (valid: %s)", flag, cmd, validFlags(cmd))
		}
		if !allowed[flag] {
			return parsedArgs{}, fmt.Errorf("flag %s is not valid for %s (valid: %s)", flag, cmd, validFlags(cmd))
		}

		switch flag {
		case "--headless", "--cold", "--low-cpu", "-f", "--project", "--window":
			if hasEq {
				return parsedArgs{}, fmt.Errorf("flag %s does not take a value", flag)
			}
			switch flag {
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
					return parsedArgs{}, fmt.Errorf("%s needs a value", flag)
				}
				i++
				val = rest[i]
			}
			switch flag {
			case "--api":
				val = strings.TrimSpace(val)
				if val == "" {
					return parsedArgs{}, fmt.Errorf("%s needs a value", flag)
				}
				p.api = val
			case "--timeout":
				d, err := time.ParseDuration(strings.TrimSpace(val))
				if err != nil || d <= 0 {
					return parsedArgs{}, fmt.Errorf("invalid --timeout %q (use a duration like 90s or 5m)", val)
				}
				p.timeout = d
			case "-n":
				n, err := strconv.Atoi(strings.TrimSpace(val))
				if err != nil || n <= 0 {
					return parsedArgs{}, fmt.Errorf("invalid -n %q (want a positive number of lines)", val)
				}
				p.logLines = n
			default:
				items := splitList(val)
				if len(items) == 0 {
					return parsedArgs{}, fmt.Errorf("%s needs a non-empty value", flag)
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
		return parsedArgs{}, fmt.Errorf("--headless and --window are mutually exclusive")
	}
	switch cmd {
	case "doctor":
		if len(p.names) > 0 {
			return parsedArgs{}, fmt.Errorf("doctor does not accept arguments")
		}
	case "init":
		if len(p.names) > 0 {
			return parsedArgs{}, fmt.Errorf("init does not accept arguments")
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

func compactErrors(errs []error) []error {
	var out []error
	for _, err := range errs {
		if err != nil {
			out = append(out, err)
		}
	}
	return out
}

func runConcurrent(profiles []string, fa func(android.Profile) error, fi func(ios.Profile) error) []error {
	errs := make([]error, len(profiles))
	var wg sync.WaitGroup
	for i, n := range profiles {
		if ap, ok := android.Get(n); ok {
			i, ap := i, ap
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = fa(ap)
			}()
		} else if ip, ok := ios.Get(n); ok {
			i, ip := i, ip
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = fi(ip)
			}()
		}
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
		if jsonRequested(args) {
			cmd := ""
			if len(args) > 0 {
				cmd = args[0]
			}
			ae := apiError{Code: "usage_error", Message: err.Error(), Hint: "run: slimulator help", ExitCode: exitUsage}
			emitJSON(stdout, cmd, nil, &ae)
			return exitUsage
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
		if p.helpCmd != "" {
			if !printCommandHelp(stdout, p.helpCmd) {
				fmt.Fprintf(stderr, "error: unknown command %q (have: %s)\n", p.helpCmd, strings.Join(commandNames(), ", "))
				return exitUsage
			}
			return exitOK
		}
		printUsage(stdout)
		return exitOK
	}
	if p.cmd == "version" {
		v := versionInfo()
		if p.jsonOut {
			emitJSON(stdout, "version", v, nil)
		} else if !p.quiet {
			fmt.Fprintln(stdout, formatVersion(v))
		}
		return exitOK
	}
	if p.cmd == "profiles" {
		if p.jsonOut {
			emitJSON(stdout, "profiles", map[string]any{"profiles": profileInfos()}, nil)
		} else if !p.quiet {
			fmt.Fprint(stdout, formatProfiles())
		}
		return exitOK
	}
	if p.timeout == 0 {
		if d, e := time.ParseDuration(strings.TrimSpace(os.Getenv("SLIMULATOR_TIMEOUT"))); e == nil && d > 0 {
			p.timeout = d
		}
	}
	if p.timeout > 0 && (p.cmd == "up" || p.cmd == "bake") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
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

	var data any
	var errs []error
	if p.jsonOut || p.quiet {
		dst := stderr
		if p.quiet && !p.jsonOut {
			dst = io.Discard
		}
		// Progress from the package functions goes to os.Stdout; text output
		// written through the stdout writer is redirected too, except `logs
		// --json` which streams NDJSON to stdout by design.
		dispOut := dst
		if p.cmd == "logs" && p.jsonOut {
			dispOut = stdout
		}
		captureStdout(dst, func() { data, errs = dispatch(ctx, p, dispOut, stderr) })
	} else {
		data, errs = dispatch(ctx, p, stdout, stderr)
	}
	if p.quiet && !p.jsonOut && p.cmd == "up" && len(compactErrors(errs)) == 0 {
		for _, d := range upDevices(ctx, p.names) {
			fmt.Fprintln(stdout, d)
		}
	}
	return finish(p, data, errs, stdout, stderr)
}

func jsonRequested(args []string) bool {
	if os.Getenv("SLIMULATOR_OUTPUT") == "json" {
		return true
	}
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--json" {
			return true
		}
	}
	return false
}

func finish(p parsedArgs, data any, errs []error, stdout, stderr io.Writer) int {
	if p.jsonOut {
		if len(compactErrors(errs)) == 0 && !anyCanceled(errs) {
			emitJSON(stdout, p.cmd, data, nil)
			return exitOK
		}
		ae := classifyErrors(errs)
		emitJSON(stdout, p.cmd, data, &ae)
		return ae.ExitCode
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

func anyCanceled(errs []error) bool {
	for _, e := range errs {
		if errors.Is(e, context.Canceled) {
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

// upDevices returns the device ids (adb serial or iOS UDID) for the given
// profile names, in order, for `up -q`.
func upDevices(ctx context.Context, names []string) []string {
	profiles, err := expand(names)
	if err != nil {
		return nil
	}
	var iosList *ios.DeviceList
	if hasIOS(profiles) {
		iosList, _ = ios.ListDevices(ctx)
	}
	var out []string
	for _, n := range profiles {
		if ap, ok := android.Get(n); ok {
			if s := android.Serial(ap); s != "" {
				out = append(out, s)
			}
		} else if ip, ok := ios.Get(n); ok && iosList != nil {
			if u, ok := iosList.UDIDFor(ip); ok {
				out = append(out, u)
			}
		}
	}
	return out
}

// resultsData builds the --json payload for mutating commands.
func resultsData(ctx context.Context, names []string, errs []error) any {
	var iosList *ios.DeviceList
	if hasIOS(names) {
		iosList, _ = ios.ListDevices(ctx)
	}
	results := make([]map[string]any, len(names))
	for i, n := range names {
		r := map[string]any{"profile": n, "ok": errs[i] == nil}
		if errs[i] != nil {
			r["error"] = errs[i].Error()
		}
		if ap, ok := android.Get(n); ok {
			if s := android.Serial(ap); s != "" {
				r["device"] = s
			}
		} else if ip, ok := ios.Get(n); ok && iosList != nil {
			if u, ok := iosList.UDIDFor(ip); ok {
				r["device"] = u
			}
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
			states = append(states, android.Describe(ap, serials, adbErr))
			fmt.Fprintf(stdout, "%-15s %s\n", ap.Name, android.StatusWith(ap, serials, adbErr))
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
				rows[i] = measureRow(ap.Name, "android", mem != "" || guest != "", mem, cpu, guest)
			}()
		} else if ip, ok := ios.Get(n); ok {
			if iosErr != nil || iosList == nil {
				rows[i] = measureRow(ip.Name, "ios", false, "", "", "")
				continue
			}
			i, ip := i, ip
			wg.Add(1)
			go func() {
				defer wg.Done()
				mem, cpu, guest := ios.MeasureWith(ctx, ip, iosList)
				lines[i] = formatMeasure(ip.Name, mem, cpu, guest)
				rows[i] = measureRow(ip.Name, "ios", mem != "" || guest != "", mem, cpu, guest)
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
	ao := android.Options{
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

	switch p.cmd {
	case "logs":
		return runLogs(ctx, p, stdout)
	case "init":
		return runSkill(ctx, p, stdout, true)
	case "skill":
		return runSkill(ctx, p, stdout, false)
	case "up":
		profiles, err := requireProfiles(p.cmd, p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
		if hasIOS(profiles) {
			if err := ios.ValidateOptions(ioOpts.Except, ioOpts.Keep); err != nil {
				return nil, []error{usageError{err.Error()}}
			}
			if err := ios.ValidateKeep(ioOpts.Keep); err != nil {
				return nil, []error{usageError{err.Error()}}
			}
		}
		errs := runConcurrent(profiles,
			func(ap android.Profile) error { return android.Up(ctx, ap, ao) },
			func(ip ios.Profile) error { return ios.Up(ctx, ip, ioOpts) },
		)
		return resultsData(ctx, profiles, errs), errs
	case "bake":
		targets, skippedIOS, err := bakeTargets(p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
		if skippedIOS && !p.quiet && !p.jsonOut {
			fmt.Fprintln(stdout, "note: skipping iOS profiles (no bake needed)")
		}
		names := make([]string, len(targets))
		errs := make([]error, len(targets))
		for i, ap := range targets {
			names[i] = ap.Name
			errs[i] = android.Bake(ctx, ap, ao)
		}
		return resultsData(ctx, names, errs), errs
	case "down":
		profiles, err := requireProfiles(p.cmd, p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
		errs := runConcurrent(profiles,
			func(ap android.Profile) error { return android.Down(ctx, ap) },
			func(ip ios.Profile) error { return ios.Down(ctx, ip) },
		)
		return resultsData(ctx, profiles, errs), errs
	case "setup":
		profiles, err := requireProfiles(p.cmd, p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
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
					errSlice[i] = ios.Setup(ctx, ip)
				}()
			}
		}
		for _, i := range androidIdx {
			ap, _ := android.Get(profiles[i])
			errSlice[i] = android.Setup(ctx, ap, ao)
		}
		wg.Wait()
		return resultsData(ctx, profiles, errSlice), errSlice
	case "restore":
		profiles, err := requireProfiles(p.cmd, p.names)
		if err != nil {
			return nil, []error{asUsage(err)}
		}
		errs := runConcurrent(profiles,
			func(ap android.Profile) error { return android.Restore(ctx, ap) },
			func(ip ios.Profile) error { return ios.Restore(ctx, ip) },
		)
		return resultsData(ctx, profiles, errs), errs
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

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
