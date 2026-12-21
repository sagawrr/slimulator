// Package ios boots iPhone simulators on the newest iOS runtime with
// background launchd daemons disabled (the technique simslim pioneered: write
// the simulator's own launchd disable store before boot).
package ios

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sagawrr/slimulator/internal/sh"
)

// Profile is one fixed simulator configuration. Types are device type names in
// preference order; the first one the newest runtime supports is used.
type Profile struct {
	Name   string
	Device string
	Types  []string
}

var Profiles = []Profile{
	// Xcode ships only the Pro / Pro Max in the 18 series; the Pro is the smaller.
	{"iphone-18", "slimulator-iphone-18", []string{"iPhone 18", "iPhone 18 Pro"}},
	{"iphone-duo", "slimulator-iphone-duo", []string{"iPhone Duo"}},
}

func Get(name string) (Profile, bool) {
	for _, p := range Profiles {
		if p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

type Options struct {
	Headless bool
	Except   []string // categories to keep running
	Keep     []string // individual labels to keep running
}

type runtimeInfo struct {
	Identifier           string `json:"identifier"`
	Name                 string `json:"name"`
	Version              string `json:"version"`
	IsAvailable          bool   `json:"isAvailable"`
	SupportedDeviceTypes []struct {
		Name       string `json:"name"`
		Identifier string `json:"identifier"`
	} `json:"supportedDeviceTypes"`
}

type deviceInfo struct {
	UDID                 string `json:"udid"`
	Name                 string `json:"name"`
	State                string `json:"state"`
	IsAvailable          bool   `json:"isAvailable"`
	DeviceTypeIdentifier string `json:"deviceTypeIdentifier"`
}

// DeviceList holds the parsed result of `xcrun simctl list devices -j`.
type DeviceList struct {
	devices map[string][]deviceInfo
}

var devDirOnce sync.Once

// ensureDevDir points DEVELOPER_DIR at Xcode.app when xcode-select still
// targets Command Line Tools (where simctl does not exist). Runs lazily on
// first xcrun invocation.
func ensureDevDir(ctx context.Context) {
	devDirOnce.Do(func() {
		const xcode = "/Applications/Xcode.app/Contents/Developer"
		if os.Getenv("DEVELOPER_DIR") != "" {
			return
		}
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := sh.OutContext(probe, "xcrun", "--find", "simctl"); err == nil || ctx.Err() != nil {
			return
		}
		if _, err := os.Stat(xcode); err == nil {
			_ = os.Setenv("DEVELOPER_DIR", xcode)
		}
	})
}

func xcrun(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ensureDevDir(ctx)
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return sh.OutContext(ctx, "xcrun", args...)
}

func Doctor() []string {
	ensureDevDir(context.Background())
	if _, err := sh.OutTimeout(5*time.Second, "xcrun", "--find", "simctl"); err != nil {
		return []string{"ios: simctl not found — install Xcode (and an iOS runtime)"}
	}
	return nil
}

func versionParts(v string) (maj, min, patch int) {
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) > 0 {
		maj, _ = strconv.Atoi(parts[0])
	}
	if len(parts) > 1 {
		min, _ = strconv.Atoi(parts[1])
	}
	if len(parts) > 2 {
		patch, _ = strconv.Atoi(parts[2])
	}
	return
}

// persistent reports whether the runtime honours launchd disable overrides (iOS >= 18.5).
func persistent(v string) bool {
	maj, min, _ := versionParts(v)
	return maj > 18 || (maj == 18 && min >= 5)
}

func runtimeVersionFromID(rtID string) string {
	const marker = ".iOS-"
	idx := strings.Index(rtID, marker)
	if idx < 0 {
		return ""
	}
	return strings.ReplaceAll(rtID[idx+len(marker):], "-", ".")
}

func newerRuntime(a, b runtimeInfo) bool {
	amaj, amin, apatch := versionParts(a.Version)
	bmaj, bmin, bpatch := versionParts(b.Version)
	if amaj != bmaj {
		return amaj > bmaj
	}
	if amin != bmin {
		return amin > bmin
	}
	if apatch != bpatch {
		return apatch > bpatch
	}
	return a.Identifier > b.Identifier
}

func newestRuntime(ctx context.Context) (runtimeInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := xcrun(ctx, 15*time.Second, "simctl", "list", "runtimes", "-j")
	if err != nil {
		return runtimeInfo{}, err
	}
	var r struct {
		Runtimes []runtimeInfo `json:"runtimes"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return runtimeInfo{}, err
	}
	var rts []runtimeInfo
	for _, rt := range r.Runtimes {
		if rt.IsAvailable && strings.Contains(rt.Identifier, ".iOS-") {
			rts = append(rts, rt)
		}
	}
	if len(rts) == 0 {
		return runtimeInfo{}, fmt.Errorf("no iOS runtime installed (xcodebuild -downloadPlatform iOS)")
	}
	sort.Slice(rts, func(i, j int) bool {
		return newerRuntime(rts[i], rts[j])
	})
	return rts[0], nil
}

func pickType(rt runtimeInfo, p Profile) (name, id string, err error) {
	for _, want := range p.Types {
		for _, d := range rt.SupportedDeviceTypes {
			if d.Name == want {
				return d.Name, d.Identifier, nil
			}
		}
	}
	return "", "", fmt.Errorf("%s: %s does not support any of %v", p.Name, rt.Name, p.Types)
}

// ListDevices queries `xcrun simctl list devices -j` once with a bounded timeout.
func ListDevices(ctx context.Context) (*DeviceList, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := xcrun(ctx, 15*time.Second, "simctl", "list", "devices", "-j")
	if err != nil {
		return nil, err
	}
	var r struct {
		Devices map[string][]deviceInfo `json:"devices"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("parse simctl devices: %w", err)
	}
	if r.Devices == nil {
		return nil, fmt.Errorf("parse simctl devices: missing device map")
	}
	return &DeviceList{devices: r.Devices}, nil
}

// runtimeIDNewer reports whether runtime id a is newer than b, comparing the
// iOS version embedded in the identifier (e.g. ...SimRuntime.iOS-26-0).
func runtimeIDNewer(a, b string) bool {
	amaj, amin, apatch := versionParts(runtimeVersionFromID(a))
	bmaj, bmin, bpatch := versionParts(runtimeVersionFromID(b))
	if amaj != bmaj {
		return amaj > bmaj
	}
	if amin != bmin {
		return amin > bmin
	}
	if apatch != bpatch {
		return apatch > bpatch
	}
	return a > b
}

// sortedRuntimes returns runtime identifiers ordered newest first so lookups
// prefer devices on the newest runtime.
func (l *DeviceList) sortedRuntimes() []string {
	if l == nil || len(l.devices) == 0 {
		return nil
	}
	keys := make([]string, 0, len(l.devices))
	for k := range l.devices {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return runtimeIDNewer(keys[i], keys[j])
	})
	return keys
}

// find returns the device named name, preferring a Booted device and otherwise
// the device on the newest runtime.
func (l *DeviceList) find(name string) (deviceInfo, string, bool) {
	var fallback deviceInfo
	var fallbackRT string
	found := false
	for _, rtID := range l.sortedRuntimes() {
		for _, d := range l.devices[rtID] {
			if d.Name != name || !d.IsAvailable {
				continue
			}
			if d.State == "Booted" {
				return d, rtID, true
			}
			if !found {
				fallback, fallbackRT, found = d, rtID, true
			}
		}
	}
	return fallback, fallbackRT, found
}

func (l *DeviceList) findByUDID(udid string) (deviceInfo, bool) {
	for _, rtID := range l.sortedRuntimes() {
		for _, d := range l.devices[rtID] {
			if d.UDID == udid {
				return d, true
			}
		}
	}
	return deviceInfo{}, false
}

// Setup creates or reuses a device. A shared name never authorizes deletion.
func Setup(ctx context.Context, p Profile) (string, error) {
	d, _, err := setup(ctx, p)
	return d.UDID, err
}

func setup(ctx context.Context, p Profile) (deviceInfo, runtimeInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rt, err := newestRuntime(ctx)
	if err != nil {
		return deviceInfo{}, rt, err
	}
	name, typeID, err := pickType(rt, p)
	if err != nil {
		return deviceInfo{}, rt, err
	}
	list, err := ListDevices(ctx)
	if err != nil {
		return deviceInfo{}, rt, err
	}

	var conflict error
	for _, d := range list.devices[rt.Identifier] {
		if d.Name != p.Device {
			continue
		}
		if d.UDID != "" && d.IsAvailable && (d.DeviceTypeIdentifier == "" || d.DeviceTypeIdentifier == typeID) {
			return d, rt, nil
		}
		conflict = fmt.Errorf("%s: conflicting simulator %s on %s; inspect with xcrun simctl list devices", p.Name, d.UDID, rt.Name)
	}
	if conflict != nil {
		return deviceInfo{}, rt, conflict
	}

	fmt.Fprintf(sh.Progress(ctx), "%s: creating %s (%s, %s)\n", p.Name, p.Device, name, rt.Name)
	udid, err := xcrun(ctx, 30*time.Second, "simctl", "create", p.Device, typeID, rt.Identifier)
	if err != nil {
		return deviceInfo{}, rt, err
	}
	if udid == "" {
		return deviceInfo{}, rt, fmt.Errorf("%s: simctl create returned no device ID", p.Name)
	}
	return deviceInfo{
		UDID:                 udid,
		Name:                 p.Device,
		State:                "Shutdown",
		IsAvailable:          true,
		DeviceTypeIdentifier: typeID,
	}, rt, nil
}

func storePath(udid string) string {
	return filepath.Join("/private/var/tmp", "com.apple.CoreSimulator.SimDevice."+udid, "disabled.plist")
}

func readDisableStore(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(b, []byte("bplist00")) {
		xmlStr, err := sh.OutTimeout(5*time.Second, "plutil", "-convert", "xml1", "-o", "-", path)
		if err != nil {
			return nil, fmt.Errorf("convert binary plist %s: %w", path, err)
		}
		b = []byte(xmlStr)
	}
	return parsePlistDict(b)
}

func parsePlistDict(data []byte) (map[string]bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	state := map[string]bool{}
	foundDict := false
	inDict := false
	haveKey := false
	var curKey string

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse plist: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if !inDict {
				switch t.Name.Local {
				case "plist":
					// top-level wrapper
				case "dict":
					if foundDict {
						return nil, fmt.Errorf("parse plist: unexpected second <dict>")
					}
					foundDict = true
					inDict = true
				default:
					return nil, fmt.Errorf("parse plist: unexpected element <%s>", t.Name.Local)
				}
				continue
			}
			if !haveKey {
				if t.Name.Local != "key" {
					return nil, fmt.Errorf("parse plist: expected <key>, got <%s>", t.Name.Local)
				}
				var k string
				if err := dec.DecodeElement(&k, &t); err != nil {
					return nil, fmt.Errorf("parse plist: decode key: %w", err)
				}
				curKey = k
				haveKey = true
			} else {
				switch t.Name.Local {
				case "true":
					if err := dec.Skip(); err != nil {
						return nil, fmt.Errorf("parse plist: %w", err)
					}
					state[curKey] = true
					haveKey = false
				case "false":
					if err := dec.Skip(); err != nil {
						return nil, fmt.Errorf("parse plist: %w", err)
					}
					state[curKey] = false
					haveKey = false
				default:
					return nil, fmt.Errorf("parse plist: unexpected value <%s> for key %q", t.Name.Local, curKey)
				}
			}
		case xml.EndElement:
			if inDict && t.Name.Local == "dict" {
				if haveKey {
					return nil, fmt.Errorf("parse plist: missing value for key %q", curKey)
				}
				inDict = false
			}
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return nil, fmt.Errorf("parse plist: unexpected text %q", strings.TrimSpace(string(t)))
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			// allowed
		}
	}
	if !foundDict {
		return nil, fmt.Errorf("parse plist: missing <dict>")
	}
	return state, nil
}

// writeDisableStore reconciles managed launchd labels in the disable store at
// path: keys in managed are set to true if in desired and deleted otherwise;
// unmanaged keys are preserved verbatim. Writes atomically via temp file rename.
func writeDisableStore(path string, desired, managed []string) error {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return fmt.Errorf("refusing disable store through a symlink or non-directory %s", dir)
	}
	state, err := readDisableStore(path)
	changed := false
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			changed = true
			state = map[string]bool{}
		} else {
			return err
		}
	}

	want := make(map[string]bool, len(desired))
	for _, k := range desired {
		want[k] = true
	}
	for _, k := range managed {
		if _, exists := state[k]; exists && !want[k] {
			delete(state, k)
			changed = true
		}
	}
	for _, k := range desired {
		if !state[k] {
			state[k] = true
			changed = true
		}
	}
	if !changed {
		return nil
	}

	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	for _, k := range keys {
		buf.WriteString("\t<key>")
		if err := xml.EscapeText(&buf, []byte(k)); err != nil {
			return err
		}
		if state[k] {
			buf.WriteString("</key>\n\t<true/>\n")
		} else {
			buf.WriteString("</key>\n\t<false/>\n")
		}
	}
	buf.WriteString("</dict>\n</plist>\n")

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".disabled-*.plist")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// storeMatches reports whether the disable store on disk already matches the
// desired state for all managed labels.
func storeMatches(path string, desired, managed []string) bool {
	state, err := readDisableStore(path)
	if err != nil {
		return false
	}
	want := make(map[string]bool, len(desired))
	for _, k := range desired {
		want[k] = true
	}
	for _, k := range managed {
		if want[k] {
			if !state[k] {
				return false
			}
		} else {
			if state[k] {
				return false
			}
		}
	}
	for _, k := range desired {
		if !state[k] {
			return false
		}
	}
	return true
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// liveDisable is the fallback for older runtimes: disable + bootout inside the
// booted sim in a single batched shell invocation.
func liveDisable(ctx context.Context, udid string, labels []string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(labels) == 0 {
		return
	}
	var sb strings.Builder
	sb.WriteString("for l in")
	for _, l := range labels {
		sb.WriteByte(' ')
		sb.WriteString(shellSingleQuote(l))
	}
	sb.WriteString(`; do launchctl disable "system/$l" 2>/dev/null; launchctl bootout "system/$l" 2>/dev/null; done; true`)
	_, _ = xcrun(ctx, 60*time.Second, "simctl", "spawn", udid, "/bin/sh", "-c", sb.String())
}

// liveEnable re-enables managed labels inside a booted non-persistent simulator
// in a single batched shell invocation.
func liveEnable(ctx context.Context, udid string, labels []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(labels) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteString("for l in")
	for _, l := range labels {
		sb.WriteByte(' ')
		sb.WriteString(shellSingleQuote(l))
	}
	sb.WriteString(`; do launchctl enable "system/$l" 2>/dev/null; done; true`)
	_, err := xcrun(ctx, 60*time.Second, "simctl", "spawn", udid, "/bin/sh", "-c", sb.String())
	return err
}

func shutdownAndWait(ctx context.Context, udid, currentState string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if currentState != "Shutting Down" {
		if _, err := xcrun(ctx, 30*time.Second, "simctl", "shutdown", udid); err != nil &&
			!strings.Contains(err.Error(), "current state: Shutdown") &&
			!strings.Contains(err.Error(), "current state: Shutting Down") {
			return err
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("timed out waiting for device %s to shut down", udid)
		}
		pollCtx, cancel := context.WithTimeout(ctx, remaining)
		list, err := ListDevices(pollCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("timed out waiting for device %s to shut down", udid)
			}
			return err
		}
		d, ok := list.findByUDID(udid)
		if !ok {
			return fmt.Errorf("device %s disappeared while shutting down", udid)
		}
		if d.State == "Shutdown" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for device %s to shut down (state: %s)", udid, d.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// ValidateKeep validates that every label in keep is a known managed launchd
// label (with or without the "com.apple." prefix, whitespace-trimmed).
func ValidateKeep(keep []string) error {
	if len(keep) == 0 {
		return nil
	}
	known := make(map[string]bool)
	for _, l := range AllLabels() {
		known[l] = true
	}
	var unknown []string
	for _, raw := range keep {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if !strings.HasPrefix(l, "com.apple.") {
			l = "com.apple." + l
		}
		if !known[l] {
			unknown = append(unknown, fmt.Sprintf("%q", strings.TrimSpace(raw)))
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("unknown iOS keep label(s) %s (labels are com.apple.* daemons; use --except for categories)", strings.Join(unknown, ", "))
	}
	return nil
}

// reusableDevice returns the profile's existing device and its runtime version
// (parsed from the runtime identifier) when the device is already present and
// available, letting Up skip runtime/type queries on the common path.
func reusableDevice(list *DeviceList, p Profile) (deviceInfo, string, bool) {
	d, rtID, ok := list.find(p.Device)
	if !ok || !d.IsAvailable {
		return deviceInfo{}, "", false
	}
	v := runtimeVersionFromID(rtID)
	if v == "" {
		return deviceInfo{}, "", false
	}
	return d, v, true
}

// openSimulator reveals the booted device in the simulator GUI. Current Xcode
// (27+) ships Device Hub (bundle id com.apple.dt.Devices) instead of
// Simulator.app, so Device Hub is tried first and Simulator.app is the
// fallback for older Xcode. Best effort by design: failures are ignored and
// must never fail an otherwise successful boot (the GUI is absent on CLI-only
// Xcode installs). Caveat: when the GUI is already running, `open` cannot
// switch the shown device; we still call it so a stopped app launches and
// shows the booted device.
func openSimulator(ctx context.Context, udid string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := sh.OutContext(ctx, "open", "-b", "com.apple.dt.Devices"); err == nil {
		return
	}
	_, _ = sh.OutContext(ctx, "open", "-a", "Simulator", "--args", "-CurrentDeviceUDID", udid)
}

// Up boots the profile with daemons disabled.
//
// Headless semantics: `simctl boot` itself never opens a window, and in
// headless mode we never invoke the simulator GUI (Device Hub on Xcode 27+,
// Simulator.app on older Xcode) at all. However, if the user ALREADY has
// Device Hub / Simulator.app running, it opens a window for every device
// booted in the default device set — that is Apple's behavior and cannot be
// suppressed via simctl. We deliberately do not touch (or quit/close windows
// of) the user's GUI app to work around it. Agents that must guarantee zero
// UI should not run Device Hub / Simulator.app alongside headless boots.
func Up(ctx context.Context, p Profile, o Options) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ValidateOptions(o.Except, o.Keep); err != nil {
		return "", err
	}
	if err := ValidateKeep(o.Keep); err != nil {
		return "", err
	}
	list, err := ListDevices(ctx)
	if err != nil {
		return "", err
	}
	d, version, ok := reusableDevice(list, p)
	if !ok {
		var rt runtimeInfo
		d, rt, err = setup(ctx, p)
		if err != nil {
			return "", err
		}
		version = rt.Version
	}
	if d.UDID == "" {
		return "", fmt.Errorf("%s: missing simulator ID", p.Name)
	}
	allLabels := AllLabels()
	labels := allLabels
	if len(o.Except) > 0 || len(o.Keep) > 0 {
		labels = Labels(o.Except, o.Keep)
	}
	pers := persistent(version)

	if d.State == "Booted" && pers {
		if storeMatches(storePath(d.UDID), labels, allLabels) {
			fmt.Fprintf(sh.Progress(ctx), "%s: already booted — %d daemons disabled, udid %s\n", p.Name, len(labels), d.UDID)
			if !o.Headless {
				openSimulator(ctx, d.UDID)
			}
			return d.UDID, ctx.Err()
		}
		fmt.Fprintf(sh.Progress(ctx), "%s: restarting once to apply the slim profile\n", p.Name)
		if err := shutdownAndWait(ctx, d.UDID, d.State); err != nil {
			return "", err
		}
	} else if d.State == "Booted" && !pers {
		fmt.Fprintf(sh.Progress(ctx), "%s: iOS %s predates persistent overrides, using live bootout (best effort)\n", p.Name, version)
		liveDisable(ctx, d.UDID, labels)
		if !o.Headless {
			openSimulator(ctx, d.UDID)
		}
		fmt.Fprintf(sh.Progress(ctx), "%s: ready — %d daemons disabled, udid %s\n", p.Name, len(labels), d.UDID)
		return d.UDID, ctx.Err()
	} else if d.State != "Shutdown" {
		if err := shutdownAndWait(ctx, d.UDID, d.State); err != nil {
			return "", err
		}
	}

	if pers {
		if err := writeDisableStore(storePath(d.UDID), labels, allLabels); err != nil {
			return "", fmt.Errorf("write disable store: %w", err)
		}
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: booting %s (iOS %s)\n", p.Name, p.Device, version)
	// bootstatus -b starts a shutdown device and waits for readiness in
	// one invocation, including the case where a boot is already underway.
	if _, err := xcrun(ctx, 3*time.Minute, "simctl", "bootstatus", d.UDID, "-b"); err != nil {
		return "", err
	}
	if !pers {
		fmt.Fprintf(sh.Progress(ctx), "%s: iOS %s predates persistent overrides, using live bootout (best effort)\n", p.Name, version)
		liveDisable(ctx, d.UDID, labels)
	}
	if !o.Headless {
		openSimulator(ctx, d.UDID)
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: ready — %d daemons disabled, udid %s\n", p.Name, len(labels), d.UDID)
	return d.UDID, ctx.Err()
}

// Down stops the profile's simulator if it is not already shut down.
func Down(ctx context.Context, p Profile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	list, err := ListDevices(ctx)
	if err != nil {
		return err
	}
	d, _, ok := list.find(p.Device)
	if !ok || d.State == "Shutdown" {
		fmt.Fprintf(sh.Progress(ctx), "%s: not running\n", p.Name)
		return nil
	}
	if err := shutdownAndWait(ctx, d.UDID, d.State); err != nil {
		return err
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: stopped\n", p.Name)
	return nil
}

// Restore re-enables all managed daemons for the profile's simulator while
// preserving any unmanaged disable-store entries.
func Restore(ctx context.Context, p Profile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	list, err := ListDevices(ctx)
	if err != nil {
		return err
	}
	d, rtID, ok := list.find(p.Device)
	if !ok {
		return fmt.Errorf("%s: device %s not set up", p.Name, p.Device)
	}
	path := storePath(d.UDID)
	_, statErr := os.Stat(path)
	pers := persistent(runtimeVersionFromID(rtID))

	if pers || statErr == nil {
		if d.State != "Shutdown" {
			if err := shutdownAndWait(ctx, d.UDID, d.State); err != nil {
				return err
			}
		}
		if err := writeDisableStore(path, nil, AllLabels()); err != nil {
			return fmt.Errorf("restore disable store: %w", err)
		}
		fmt.Fprintf(sh.Progress(ctx), "%s: restored all managed daemons\n", p.Name)
		return nil
	}

	if d.State == "Booted" {
		if err := liveEnable(ctx, d.UDID, AllLabels()); err != nil {
			return err
		}
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: restored all managed daemons\n", p.Name)
	return nil
}

// StatusWith formats the status for p using a pre-fetched DeviceList and error.
func StatusWith(p Profile, list *DeviceList, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	if list == nil {
		return "not set up"
	}
	d, _, ok := list.find(p.Device)
	if !ok {
		return "not set up"
	}
	return strings.ToLower(d.State)
}

func Status(p Profile) string {
	if len(Doctor()) > 0 {
		return "unavailable (Xcode / simctl not installed)"
	}
	list, err := ListDevices(context.Background())
	return StatusWith(p, list, err)
}

// Measure returns host memory, host CPU, and guest job stats for a booted
// simulator, or empty strings if not booted.
func Measure(p Profile) (mem, cpu, guest string) {
	ctx := context.Background()
	list, err := ListDevices(ctx)
	if err != nil {
		return "", "", ""
	}
	return MeasureWith(ctx, p, list)
}

// MeasureWith measures a booted simulator using a pre-fetched DeviceList.
func MeasureWith(ctx context.Context, p Profile, list *DeviceList) (mem, cpu, guest string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if list == nil {
		return "", "", ""
	}
	d, _, ok := list.find(p.Device)
	if !ok || d.State != "Booted" {
		return "", "", ""
	}

	psCtx, psCancel := context.WithTimeout(ctx, 10*time.Second)
	psOut, psErr := sh.OutContext(psCtx, "ps", "-axo", "pid=,ppid=,%cpu=,rss=,command=")
	psCancel()

	var pids []int
	if psErr == nil {
		var cpuSum float64
		pids, cpuSum = collectSimTree(psOut, d.UDID)
		if len(pids) > 0 {
			cpu = fmt.Sprintf("%.1f%%", cpuSum)
		}
	}

	var wg sync.WaitGroup
	if len(pids) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			args := make([]string, 0, len(pids)+3)
			args = append(args, "--noCategories", "-f", "bytes")
			for _, pid := range pids {
				args = append(args, strconv.Itoa(pid))
			}
			fpCtx, fpCancel := context.WithTimeout(ctx, 10*time.Second)
			defer fpCancel()
			if out, err := sh.OutContext(fpCtx, "footprint", args...); err == nil {
				if b, ok := parseFootprintBytes(out); ok {
					mem = formatBytes(b)
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		out, err := xcrun(ctx, 10*time.Second, "simctl", "spawn", d.UDID, "launchctl", "list")
		if err != nil {
			return
		}
		active := parseLaunchctlActiveCount(out)
		disabled := 0
		if state, err := readDisableStore(storePath(d.UDID)); err == nil {
			for _, v := range state {
				if v {
					disabled++
				}
			}
		}
		guest = fmt.Sprintf("%d active jobs, %d disabled", active, disabled)
	}()

	wg.Wait()
	return mem, cpu, guest
}

// collectSimTree parses `ps -axo pid=,ppid=,%cpu=,rss=,command=` output, finds
// launchd_sim for udid, and returns all descendant PIDs (including launchd_sim)
// plus their summed %CPU.
func collectSimTree(psOutput, udid string) ([]int, float64) {
	marker := "/Devices/" + udid + "/"
	children := map[int][]int{}
	cpuByPID := map[int]float64{}
	var roots []int

	for _, line := range strings.Split(psOutput, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pid, ppid, cpu, cmd, ok := parsePSLine(line)
		if !ok {
			continue
		}
		children[ppid] = append(children[ppid], pid)
		cpuByPID[pid] = cpu
		if strings.Contains(cmd, "launchd_sim") && strings.Contains(cmd, marker) {
			roots = append(roots, pid)
		}
	}
	if len(roots) == 0 {
		return nil, 0
	}

	visited := make(map[int]bool, len(roots)*4)
	queue := make([]int, 0, len(roots)*4)
	for _, r := range roots {
		if !visited[r] {
			visited[r] = true
			queue = append(queue, r)
		}
	}

	var pids []int
	var cpuSum float64
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		pids = append(pids, cur)
		cpuSum += cpuByPID[cur]
		for _, ch := range children[cur] {
			if !visited[ch] {
				visited[ch] = true
				queue = append(queue, ch)
			}
		}
	}
	sort.Ints(pids)
	return pids, cpuSum
}

func parsePSLine(line string) (pid, ppid int, cpu float64, cmd string, ok bool) {
	var fields [4]string
	s := line
	for i := range 4 {
		s = strings.TrimLeft(s, " \t")
		if s == "" {
			return 0, 0, 0, "", false
		}
		end := strings.IndexAny(s, " \t")
		if end < 0 {
			return 0, 0, 0, "", false
		}
		fields[i] = s[:end]
		s = s[end:]
	}
	cmd = strings.TrimLeft(s, " \t")
	if cmd == "" {
		return 0, 0, 0, "", false
	}
	var err error
	if pid, err = strconv.Atoi(fields[0]); err != nil {
		return 0, 0, 0, "", false
	}
	if ppid, err = strconv.Atoi(fields[1]); err != nil {
		return 0, 0, 0, "", false
	}
	if cpu, err = strconv.ParseFloat(fields[2], 64); err != nil {
		return 0, 0, 0, "", false
	}
	return pid, ppid, cpu, cmd, true
}

func parseFootprintBytes(out string) (int64, bool) {
	for _, prefix := range []string{"Summary Footprint:", "phys_footprint:"} {
		_, rest, ok := strings.Cut(out, prefix)
		if !ok {
			continue
		}
		value, _, ok := strings.Cut(rest, "B")
		if ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && n >= 0 {
				return n, true
			}
		}
	}
	return 0, false
}

func formatBytes(b int64) string {
	const (
		mib = 1024 * 1024
		gib = 1024 * mib
	)
	if b >= gib {
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gib))
	}
	return fmt.Sprintf("%.0f MB", float64(b)/float64(mib))
}

func parseLaunchctlActiveCount(out string) int {
	active := 0
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if pid, err := strconv.Atoi(fields[0]); err == nil && pid >= 0 {
			active++
		}
	}
	return active
}

// ProfileState is a structured description of an iOS profile's state, used by
// the CLI's --json output. State is one of: running, stopped, not-set-up, unknown.
type ProfileState struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	State    string `json:"state"`
	Running  bool   `json:"running"`
	SetUp    bool   `json:"set_up"`
	UDID     string `json:"udid,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Describe returns the structured state of an iOS profile using a pre-fetched
// device list (see ListDevices).
func Describe(p Profile, list *DeviceList, err error) ProfileState {
	st := ProfileState{Name: p.Name, Platform: "ios"}
	if err != nil {
		st.State = "unknown"
		st.Error = err.Error()
		return st
	}
	if list == nil {
		st.State = "not-set-up"
		return st
	}
	d, _, ok := list.find(p.Device)
	if !ok {
		st.State = "not-set-up"
		return st
	}
	st.SetUp = true
	st.UDID = d.UDID
	if strings.EqualFold(d.State, "Booted") {
		st.State, st.Running = "running", true
	} else {
		st.State = "stopped"
	}
	return st
}

// UDIDFor returns the UDID of the profile's simulator, if it exists.
func (l *DeviceList) UDIDFor(p Profile) (string, bool) {
	if l == nil {
		return "", false
	}
	d, _, ok := l.find(p.Device)
	if !ok {
		return "", false
	}
	return d.UDID, true
}
