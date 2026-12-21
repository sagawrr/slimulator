// Package android runs two "latest Android" emulator profiles tuned for the
// lowest CPU/RAM that still boots to a usable home screen:
//
//	android-slim    AOSP ATD image, user apps and background services disabled
//	android-google  Google APIs image (Play services), Google apps disabled
//
// Memory techniques (measured, and following avdslim's findings):
//   - QEMU -lowram bypasses the 4 GB floor the latest images otherwise force
//   - -gpu host avoids the lavapipe/swangle software rasterizer's host buffers
//   - pm disable-user removes bloat packages from memory (idempotent)
//   - a baked "golden snapshot" restores a slimmed device in ~2 s
package android

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sagawrr/slimulator/internal/sh"
)

//go:embed trim/slim.txt
var slimPackages string

//go:embed trim/google.txt
var googlePackages string

// DefaultAPI is the newest system image slimulator targets. Google APIs (4 KB
// page) images are used on purpose: Play-store images use ~40% more RAM and
// lock out adb root, and ps16k images re-impose the 4 GB QEMU floor.
const DefaultAPI = "37.2"

// GoldenSnapshot is the name of the baked clean snapshot.
const GoldenSnapshot = "slimulator_clean"

const (
	quickTimeout = 10 * time.Second
	longTimeout  = 60 * time.Second
	downTimeout  = 20 * time.Second
	downPoll     = 300 * time.Millisecond
)

// Profile is one fixed emulator configuration.
type Profile struct {
	Name string // CLI name
	AVD  string // AVD name
	Tag  string // system image tag
	Trim string // embedded package list
	// MemoryMB and Cores are passed as -memory/-cores (with -lowram this
	// bypasses the emulator's 4 GB floor). Measured: 1024 MB + 1 core cuts
	// host footprint ~35% and idle CPU ~50% vs 1536 MB + 2 cores.
	MemoryMB int
	Cores    int
}

var Profiles = []Profile{
	{"android-slim", "slimulator-android-slim", "aosp_atd", "slim", 1024, 1},
	{"android-google", "slimulator-android-google", "google_apis", "google", 1280, 1},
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
	Recreate bool // setup only: explicitly replace existing AVD data
	Headless bool
	Cold     bool     // skip snapshot load
	LowCPU   bool     // 30 fps + GuestAngle, less smooth rendering
	API      string   // system image API, default DefaultAPI
	Keep     []string // packages to leave enabled
}

func (o Options) api() string {
	if o.API != "" {
		return o.API
	}
	return DefaultAPI
}

// Overrides written to each AVD's config.ini (hw.gpu.mode is injected dynamically via gpuMode()).
var overrides = map[string]string{
	"vm.heapSize":                            "256",
	"hw.lcd.width":                           "720",
	"hw.lcd.height":                          "1280",
	"hw.lcd.density":                         "280",
	"skin.name":                              "720x1280",
	"disk.cachePartition":                    "yes",
	"disk.dataPartition.size":                "6G",
	"hw.gpu.enabled":                         "yes",
	"hw.audioInput":                          "no",
	"hw.audioOutput":                         "no",
	"hw.camera.back":                         "none",
	"hw.camera.front":                        "none",
	"hw.gps":                                 "no",
	"hw.accelerometer":                       "no",
	"hw.accelerometer_uncalibrated":          "no",
	"hw.gyroscope":                           "no",
	"hw.sensors.gyroscope_uncalibrated":      "no",
	"hw.sensors.orientation":                 "no",
	"hw.sensors.proximity":                   "no",
	"hw.sensors.light":                       "no",
	"hw.sensors.magnetic_field":              "no",
	"hw.sensors.magnetic_field_uncalibrated": "no",
	"hw.sensors.humidity":                    "no",
	"hw.sensors.pressure":                    "no",
	"hw.sensors.temperature":                 "no",
	"hw.battery":                             "no",
	"hw.sdCard":                              "no",
	"hw.dPad":                                "no",
	"hw.trackBall":                           "no",
	"showDeviceFrame":                        "no",
	"firstboot.bootFromDownloadableSnapshot": "no",
	"firstboot.bootFromLocalSnapshot":        "no",
	"firstboot.saveToLocalSnapshot":          "no",
}

func effectiveOverrides(p Profile) map[string]string {
	m := make(map[string]string, len(overrides)+2)
	for k, v := range overrides {
		m[k] = v
	}
	m["hw.gpu.mode"] = gpuMode()
	m["hw.ramSize"] = strconv.Itoa(p.MemoryMB)
	m["hw.cpu.ncore"] = strconv.Itoa(p.Cores)
	return m
}

func outWithTimeout(ctx context.Context, d time.Duration, name string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return sh.OutContext(tctx, name, args...)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if ctx == nil {
		time.Sleep(d)
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func SDK() string {
	for _, k := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	h, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(h, "Library", "Android", "sdk")
	case "windows":
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "Android", "Sdk")
		}
		return filepath.Join(h, "AppData", "Local", "Android", "Sdk")
	default:
		return filepath.Join(h, "Android", "Sdk")
	}
}

func abi() string {
	if runtime.GOARCH == "arm64" {
		return "arm64-v8a"
	}
	return "x86_64"
}

// gpuMode picks host GPU where it exists, software rendering on headless Linux.
func gpuMode() string {
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "swiftshader_indirect"
	}
	return "host"
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func cmdlineToolNames(name string) []string {
	if runtime.GOOS == "windows" {
		return []string{name + ".bat", name + ".exe", name}
	}
	return []string{name}
}

func isExecutable(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return fi.Mode()&0o111 != 0
}

func tool(parts ...string) string { return filepath.Join(append([]string{SDK()}, parts...)...) }
func adb() string                 { return tool("platform-tools", exeName("adb")) }
func emulator() string            { return tool("emulator", exeName("emulator")) }

// findCmdlineTool locates avdmanager or sdkmanager under:
//  1. $SDK/cmdline-tools/latest/bin/<tool>
//  2. highest versioned $SDK/cmdline-tools/*/bin/<tool>
//  3. PATH via exec.LookPath
func findCmdlineTool(name string) (string, bool) {
	names := cmdlineToolNames(name)
	latestDir := tool("cmdline-tools", "latest", "bin")
	for _, n := range names {
		p := filepath.Join(latestDir, n)
		if isExecutable(p) {
			return p, true
		}
	}
	ctDir := tool("cmdline-tools")
	if entries, err := os.ReadDir(ctDir); err == nil {
		var bestVer, bestPath string
		for _, e := range entries {
			if !e.IsDir() || e.Name() == "latest" {
				continue
			}
			for _, n := range names {
				p := filepath.Join(ctDir, e.Name(), "bin", n)
				if isExecutable(p) {
					if bestPath == "" || compareVersions(e.Name(), bestVer) > 0 {
						bestVer, bestPath = e.Name(), p
					}
					break
				}
			}
		}
		if bestPath != "" {
			return bestPath, true
		}
	}
	for _, n := range names {
		if lp, err := exec.LookPath(n); err == nil && isExecutable(lp) {
			return lp, true
		}
	}
	return filepath.Join(latestDir, names[0]), false
}

// compareVersions compares dotted version strings numerically where possible (e.g. "12.0" > "9.0").
func compareVersions(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	n := len(ap)
	if len(bp) > n {
		n = len(bp)
	}
	for i := range n {
		var as, bs string
		if i < len(ap) {
			as = ap[i]
		}
		if i < len(bp) {
			bs = bp[i]
		}
		ai, aerr := strconv.Atoi(as)
		bi, berr := strconv.Atoi(bs)
		if aerr == nil && berr == nil {
			if ai != bi {
				if ai < bi {
					return -1
				}
				return 1
			}
			continue
		}
		if as != bs {
			if as < bs {
				return -1
			}
			return 1
		}
	}
	return 0
}

func avdHome() string {
	if v := os.Getenv("ANDROID_AVD_HOME"); v != "" {
		return v
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".android", "avd")
}

func stateDir() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".slimulator")
}

func bakedMarker(p Profile) string { return filepath.Join(stateDir(), p.AVD+".baked") }

func snapshotDir(p Profile) string {
	return filepath.Join(avdHome(), p.AVD+".avd", "snapshots", GoldenSnapshot)
}

type bakedMeta struct {
	Snapshot string   `json:"snapshot"`
	API      string   `json:"api"`
	Keep     []string `json:"keep"`
	LowCPU   bool     `json:"low_cpu"`
}

func normalizeKeep(keep []string) []string {
	if len(keep) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(keep))
	out := make([]string, 0, len(keep))
	for _, k := range keep {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func parseBakedMeta(data []byte) (bakedMeta, bool) {
	s := strings.TrimSpace(string(data))
	if s == "" {
		return bakedMeta{}, false
	}
	if strings.HasPrefix(s, "{") {
		var m bakedMeta
		if err := json.Unmarshal([]byte(s), &m); err != nil || m.Snapshot == "" {
			return bakedMeta{}, false
		}
		m.Keep = normalizeKeep(m.Keep)
		return m, true
	}
	// Legacy plain-text marker containing only the snapshot name.
	if s == GoldenSnapshot {
		return bakedMeta{Snapshot: GoldenSnapshot, Keep: []string{}}, true
	}
	return bakedMeta{}, false
}

func readBakedMeta(p Profile) (bakedMeta, bool) {
	b, err := os.ReadFile(bakedMarker(p))
	if err != nil {
		return bakedMeta{}, false
	}
	return parseBakedMeta(b)
}

func writeBakedMeta(p Profile, m bakedMeta) error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	m.Keep = normalizeKeep(m.Keep)
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeFileAtomic(bakedMarker(p), b, 0o644)
}

func hasSnapshot(p Profile) bool {
	_, ok := snapshotMeta(p)
	return ok
}

func snapshotMeta(p Profile) (bakedMeta, bool) {
	m, ok := readBakedMeta(p)
	if !ok || m.Snapshot != GoldenSnapshot {
		return m, false
	}
	return m, snapshotFilesPresent(p)
}

// A failed save can leave screenshots, hardware.ini or metadata without RAM.
func snapshotFilesPresent(p Profile) bool {
	dir := snapshotDir(p)
	for _, name := range []string{"snapshot.pb", "ram.bin"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}

// snapshotCompatible reports whether a baked snapshot can be loaded for the
// requested options. An empty recorded API (legacy plain-text marker) is
// treated as unknown and accepted; LowCPU must match exactly.
func snapshotCompatible(m bakedMeta, o Options) (bool, string) {
	if m.API != "" && m.API != o.api() {
		return false, fmt.Sprintf("baked for API %s, requested %s", m.API, o.api())
	}
	if m.LowCPU != o.LowCPU {
		return false, fmt.Sprintf("baked with low-cpu=%v, requested %v", m.LowCPU, o.LowCPU)
	}
	return true, ""
}

func warnf(ctx context.Context, format string, args ...any) {
	fmt.Fprintf(sh.Progress(ctx), "warning: "+format+"\n", args...)
}

func avdExists(p Profile) bool {
	_, err := os.Stat(filepath.Join(avdHome(), p.AVD+".avd"))
	return err == nil
}

// Doctor reports missing or non-executable tools.
func Doctor() []string {
	var problems []string
	check := func(name, path string, ok bool) {
		if !ok {
			problems = append(problems, fmt.Sprintf("android: %s not found at %s (set ANDROID_HOME)", name, path))
		}
	}
	em := emulator()
	check("emulator", em, isExecutable(em))
	ab := adb()
	check("adb", ab, isExecutable(ab))
	avd, ok := findCmdlineTool("avdmanager")
	check("avdmanager", avd, ok)
	sdkm, ok := findCmdlineTool("sdkmanager")
	check("sdkmanager", sdkm, ok)
	sort.Strings(problems)
	return problems
}

func imagePkg(p Profile, api string) string {
	return fmt.Sprintf("system-images;android-%s;%s;%s", api, p.Tag, abi())
}

func checkStopped(ctx context.Context, p Profile, includeOffline bool) error {
	serials, err := runningSerials(ctx, includeOffline)
	if err != nil {
		return fmt.Errorf("%s: cannot check running emulators: %w", p.Name, err)
	}
	if s := serials[p.AVD]; s != "" {
		return fmt.Errorf("%s: already running as %s; run down before setup", p.Name, s)
	}
	return nil
}

// Setup creates a missing AVD. Replacing an existing AVD requires an
// explicit opt-in and an unambiguous check that it is stopped.
func Setup(ctx context.Context, p Profile, o Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := checkStopped(ctx, p, o.Recreate); err != nil {
		return err
	}
	if !o.Recreate && avdExists(p) {
		path := filepath.Join(avdHome(), p.AVD+".avd", "config.ini")
		if err := patchConfigForAPI(path, p, o.api()); err != nil {
			return err
		}
		fmt.Fprintf(sh.Progress(ctx), "%s: reusing existing AVD\n", p.Name)
		return nil
	}
	if pr := Doctor(); len(pr) > 0 {
		return fmt.Errorf("%s", strings.Join(pr, "\n"))
	}
	pkg := imagePkg(p, o.api())
	if _, err := os.Stat(tool("system-images", "android-"+o.api(), p.Tag, abi())); err != nil {
		sdkm, _ := findCmdlineTool("sdkmanager")
		fmt.Fprintln(sh.Progress(ctx), "android: installing", pkg)
		cmd := exec.CommandContext(ctx, sdkm, pkg)
		// Do not let sdkmanager read a terminal or the caller's stdin.
		cmd.Stdout, cmd.Stderr = sh.Progress(ctx), sh.Progress(ctx)
		cmd.WaitDelay = 3 * time.Second
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("install %s: %w", pkg, err)
		}
		// A download can take minutes. Recheck before overwriting any data.
		if o.Recreate {
			if err := checkStopped(ctx, p, true); err != nil {
				return err
			}
		}
	}
	avdm, _ := findCmdlineTool("avdmanager")
	fmt.Fprintln(sh.Progress(ctx), "android: creating", p.AVD, "from", pkg)
	args := []string{"create", "avd", "-n", p.AVD, "-k", pkg, "-d", "pixel_2"}
	if o.Recreate {
		args = append(args, "--force")
	}
	cmd := exec.CommandContext(ctx, avdm, args...)
	cmd.WaitDelay = 3 * time.Second
	cmd.Stdin = strings.NewReader("no\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("avdmanager: %w: %s", err, out)
	}
	_ = os.Remove(bakedMarker(p)) // new AVD: no snapshot yet
	return patchConfig(filepath.Join(avdHome(), p.AVD+".avd", "config.ini"), p)
}

func patchConfig(path string, p Profile) error {
	return patchConfigForAPI(path, p, "")
}

func patchConfigForAPI(path string, p Profile, api string) error {
	ov := effectiveOverrides(p)
	lines, changed, err := readAndPatchConfigLines(path, ov)
	if err != nil {
		return err
	}
	if api != "" {
		for _, line := range lines {
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) != "image.sysdir.1" {
				continue
			}
			image := filepath.ToSlash(filepath.Clean(strings.TrimSpace(value)))
			want := "system-images/android-" + api + "/" + p.Tag + "/" + abi()
			if image != want && !strings.HasSuffix(image, "/"+want) {
				return fmt.Errorf("%s: existing image %q differs from %q; back up data before using setup --recreate", p.Name, image, want)
			}
		}
	}
	if !changed {
		return nil
	}
	return writeFileAtomic(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func readAndPatchConfigLines(path string, ov map[string]string) ([]string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	var lines []string
	changed := false
	seen := make(map[string]bool, len(ov))
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 1<<20) // 1 MiB max line size
	for sc.Scan() {
		line := sc.Text()
		k, _, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if ok && k == "skin.path" {
			changed = true
			continue // a fixed skin path would override our resolution
		}
		if v, hit := ov[k]; ok && hit {
			if seen[k] {
				changed = true
				continue // deduplicate override keys
			}
			want := k + "=" + v
			changed = changed || want != line
			line, seen[k] = want, true
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, false, err
	}
	if len(seen) == len(ov) {
		return lines, changed, nil
	}
	keys := make([]string, 0, len(ov)-len(seen))
	for k := range ov {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, k+"="+ov[k])
	}
	return lines, true, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// adbDeviceSerials returns the serials of attached `emulator-*` devices from a single
// `adb devices` call (no per-device queries).
func adbDeviceSerials(ctx context.Context, includeOffline bool) ([]string, error) {
	out, err := outWithTimeout(ctx, quickTimeout, adb(), "devices")
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(out, "List of devices attached") {
		return nil, fmt.Errorf("unexpected adb devices response")
	}
	var serials []string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.HasPrefix(f[0], "emulator-") && (includeOffline || f[1] == "device") {
			serials = append(serials, f[0])
		}
	}
	return serials, nil
}

// RunningSerials queries `adb devices` once and concurrently resolves AVD names
// for all attached `emulator-*` devices in `device` state, returning avdName -> serial.
func RunningSerials(ctx context.Context) (map[string]string, error) {
	return runningSerials(ctx, false)
}

func runningSerials(ctx context.Context, includeOffline bool) (map[string]string, error) {
	serials, err := adbDeviceSerials(ctx, includeOffline)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(serials))
	errs := make([]error, len(serials))
	var wg sync.WaitGroup
	for i, s := range serials {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", s, "emu", "avd", "name")
			if err != nil {
				errs[i] = err
				return
			}
			first, _, _ := strings.Cut(n, "\n")
			name := strings.TrimSpace(first)
			if name == "" || strings.EqualFold(name, "OK") || hasKOReply(n) {
				errs[i] = fmt.Errorf("cannot identify emulator %s", s)
				return
			}
			names[i] = name
		}()
	}
	wg.Wait()
	res := make(map[string]string, len(serials))
	for i, name := range names {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if _, exists := res[name]; exists {
			return nil, fmt.Errorf("multiple running emulators for AVD %s", name)
		}
		res[name] = serials[i]
	}
	return res, nil
}

func serialContext(ctx context.Context, p Profile) (string, error) {
	serials, err := RunningSerials(ctx)
	return serials[p.AVD], err
}

// Serial returns the adb serial of the running emulator for p, or "".
func Serial(p Profile) string {
	s, _ := serialContext(context.Background(), p)
	return s
}

func tailLines(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const maxRead = 64 * 1024
	if fi, err := f.Stat(); err == nil && fi.Size() > maxRead {
		_, _ = f.Seek(-maxRead, io.SeekEnd)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	text := strings.TrimRight(string(b), "\r\n")
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Up boots the profile and waits for Android to finish booting. If a golden
// snapshot exists (see Bake) it is loaded instead of a cold boot.
func Up(ctx context.Context, p Profile, o Options) (string, error) {
	return up(ctx, p, o, false)
}

func up(ctx context.Context, p Profile, o Options, baking bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s, err := serialContext(ctx, p)
	if err != nil {
		return "", err
	}
	if s != "" {
		if baking {
			return "", fmt.Errorf("%s: another emulator started before bake", p.Name)
		}
		// adb can see a device before Android is ready for installs. Only
		// wait here, never tune or kill a device started by another caller.
		serial, _, err := waitForBoot(ctx, p, s, nil)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(sh.Progress(ctx), "%s: already running as %s\n", p.Name, serial)
		return serial, nil
	}
	if !avdExists(p) {
		fmt.Fprintf(sh.Progress(ctx), "%s: AVD missing, running setup\n", p.Name)
		o.Recreate = false
		if err := Setup(ctx, p, o); err != nil {
			return "", err
		}
	} else if err := patchConfigForAPI(filepath.Join(avdHome(), p.AVD+".avd", "config.ini"), p, o.API); err != nil {
		// A snapshot is unsafe if the hardware overrides could not be applied.
		return "", fmt.Errorf("%s: patch config.ini: %w", p.Name, err)
	}
	var meta bakedMeta
	var snapReady bool
	if !o.Cold {
		meta, snapReady = snapshotMeta(p)
	}
	if snapReady {
		if ok, reason := snapshotCompatible(meta, o); !ok {
			warnf(ctx, "%s: ignoring baked snapshot (%s); cold booting (re-run bake to refresh it)", p.Name, reason)
			snapReady = false
		}
	}
	args := []string{"-avd", p.AVD, "-lowram", "-memory", strconv.Itoa(p.MemoryMB), "-cores", strconv.Itoa(p.Cores), "-gpu", gpuMode(),
		"-no-audio", "-no-boot-anim", "-no-metrics", "-no-snapshot-save",
		"-crash-report-mode", "disabled",
		"-feature", "-GLPipeChecksum",
		"-feature", "-Uwb",
		// NOTE: do NOT add "-feature -BluetoothEmulation": without the
		// emulated BT chip the guest android.hardware.bluetooth-service spins
		// at 100% CPU (measured 95% vs 16% host CPU). Bluetooth is turned off
		// at runtime instead (bluetooth_on 0 + cmd bluetooth_manager disable).
		"-netsim-args", "--no-cli-ui --no-web-ui"}
	if snapReady {
		args = append(args, "-snapshot", GoldenSnapshot)
	} else {
		args = append(args, "-no-snapshot-load")
	}
	if o.LowCPU {
		// 30 fps guest display + guest-side GLES: potentially lower CPU,
		// less smooth rendering (avdslim's --low-cpu recipe).
		// VulkanSnapshots is required so quickboot/snapshot save accepts GuestAngle.
		args = append(args, "-vsync-rate", "30", "-feature", "GuestAngle", "-feature", "VulkanSnapshots")
	}
	if o.Headless {
		// Applies to every boot that goes through Up: explicit `up
		// --headless`, auto-detected headless `up`, the auto-setup path
		// below (Setup creates the AVD; the boot happens here), and Bake
		// (which always passes Headless: true).
		args = append(args, "-no-window")
	}
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return "", err
	}
	logPath := filepath.Join(stateDir(), p.Name+".log")
	lf, err := os.CreateTemp(stateDir(), ".emulator-*.log")
	if err != nil {
		return "", err
	}
	// Publish a fresh private file without truncating a symlink or hard link.
	if err := os.Rename(lf.Name(), logPath); err != nil {
		_ = lf.Close()
		_ = os.Remove(lf.Name())
		return "", err
	}
	if err := ctx.Err(); err != nil {
		_ = lf.Close()
		return "", err
	}
	cmd := exec.Command(emulator(), args...)
	cmd.Stdout, cmd.Stderr = lf, lf
	detachProcess(cmd) // outlive this process
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return "", err
	}
	_ = lf.Close()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	if snapReady {
		fmt.Fprintf(sh.Progress(ctx), "%s: booting from golden snapshot (log: ~/.slimulator/%s.log)\n", p.Name, p.Name)
	} else {
		fmt.Fprintf(sh.Progress(ctx), "%s: booting (log: ~/.slimulator/%s.log)\n", p.Name, p.Name)
	}

	serial, release, err := waitForBoot(ctx, p, "", waitCh)
	if err != nil {
		_ = cmd.Process.Kill()
		return "", err
	}
	if snapReady && fullStartup(tailLines(logPath, 100)) {
		warnf(ctx, "%s: emulator fell back to cold boot; applying the full profile (re-run bake)", p.Name)
		snapReady = false
	}
	// AOSP ATD ships with HWUI drawing disabled. Enable it before apps
	// start, including when restoring snapshots baked with the old default.
	var drawingErr, tuneErr error
	if p.Tag == "aosp_atd" {
		_, drawingErr = outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell",
			`setprop debug.hwui.drawing_enabled 1 && [ "$(getprop debug.hwui.drawing_enabled)" = 1 ]`)
		if drawingErr != nil {
			drawingErr = fmt.Errorf("could not enable ATD drawing, screenshots may be blank: %w", drawingErr)
		}
	}
	if !snapReady {
		tuneErr = tune(ctx, serial)
	}
	// Android can re-enable packages during snapshot restore. Check the
	// live inventory on each fresh boot, even if --keep has not changed.
	n, err := trim(ctx, serial, p, o)
	err = errors.Join(drawingErr, tuneErr, err)
	if err := ctx.Err(); err != nil {
		_ = cmd.Process.Kill()
		return "", err
	}
	if err != nil {
		// Never publish a golden snapshot with a partial profile.
		if baking {
			return serial, fmt.Errorf("%s: apply profile before bake: %w", p.Name, err)
		}
		warnf(ctx, "%s: applying profile failed: %v", p.Name, err)
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: ready — Android %s on %s, %d packages disabled\n", p.Name, release, serial, n)
	return serial, nil
}

func fullStartup(log string) bool {
	return strings.Contains(log, "Emulator is performing a full startup") ||
		strings.Contains(log, "Failed to load snapshot") ||
		strings.Contains(log, "Boot completed in ")
}

// Probe both framework and package-manager readiness in one adb round trip.
// Returning the release here also avoids a separate probe after trimming.
const bootProbe = `if [ "$(getprop sys.boot_completed)" = 1 ]; then getprop ro.build.version.release; pm path android; fi`

func waitForBoot(ctx context.Context, p Profile, serial string, exited <-chan error) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	start := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", "", fmt.Errorf("%s: waiting for Android boot: %w", p.Name, ctx.Err())
		case err := <-exited:
			logPath := LogPath(p)
			if tail := tailLines(logPath, 15); tail != "" {
				return "", "", fmt.Errorf("%s: emulator exited during boot (%v):\n%s", p.Name, err, tail)
			}
			return "", "", fmt.Errorf("%s: emulator exited during boot (%v), see %s", p.Name, err, logPath)
		case <-timer.C:
			if serial == "" {
				serial, _ = serialContext(ctx, p)
			}
			if serial != "" {
				out, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", bootProbe)
				release, path, _ := strings.Cut(out, "\n")
				if err == nil && release != "" && strings.HasPrefix(path, "package:") {
					return serial, strings.TrimSpace(release), nil
				}
				if err != nil {
					// adb can reconnect on a different port while booting.
					serial = ""
				}
			}
			// Most warm boots finish in the first few seconds. Avoid a
			// multi-second blind spot here. Back off on slow cold boots.
			delay := 200 * time.Millisecond
			switch elapsed := time.Since(start); {
			case elapsed >= 30*time.Second:
				delay = 2 * time.Second
			case elapsed >= 8*time.Second:
				delay = 500 * time.Millisecond
			}
			timer.Reset(delay)
		}
	}
}

// tune applies guest settings in a single batched adb shell call: no animations,
// radios/location/scanning/telemetry off, and background apps trimmed. Only
// keys/commands that are effective on modern Android are used.
func tune(ctx context.Context, serial string) error {
	script := strings.Join([]string{
		"settings put global window_animation_scale 0",
		"settings put global transition_animation_scale 0",
		"settings put global animator_duration_scale 0",
		"settings put global device_provisioned 1",
		"settings put secure user_setup_complete 1",
		"settings put global bluetooth_on 0",
		"cmd bluetooth_manager disable",
		"cmd location set-location-enabled false",
		"settings put global captive_portal_mode 0",
		"settings put global wifi_scan_always_enabled 0",
		"settings put global ble_scan_always_enabled 0",
		"settings put global netstats_enabled 0",
		"settings put global activity_starts_logging_enabled 0",
		"settings put global foreground_service_starts_logging_enabled 0",
		"settings put global enable_automatic_system_server_heap_dumps 0",
		"device_config put activity_manager max_cached_processes 4 >/dev/null 2>&1 || true",
		"am kill-all >/dev/null 2>&1 || true",
		"am trim-memory --all COMPLETE >/dev/null 2>&1 || true",
	}, "; ")
	_, err := outWithTimeout(ctx, longTimeout, adb(), "-s", serial, "shell", script)
	return err
}

// trimList returns the package names embedded for a profile.
func trimList(p Profile) []string {
	var data string
	switch p.Trim {
	case "slim":
		data = slimPackages
	case "google":
		data = googlePackages
	default:
		return nil
	}
	lines := strings.Split(data, "\n")
	out := lines[:0]
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// ManagedPackage distinguishes Android --keep items in mixed-platform boots.
func ManagedPackage(name string) bool {
	for _, p := range Profiles {
		for _, pkg := range trimList(p) {
			if pkg == name {
				return true
			}
		}
	}
	return false
}

func validPkgName(pkg string) bool {
	// ASCII dotted package names, with no empty segments or shell syntax.
	dotted, start := false, true
	for i := 0; i < len(pkg); i++ {
		c := pkg[i]
		switch {
		case c == '.' && !start:
			dotted, start = true, true
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', i > 0 && ('0' <= c && c <= '9' || c == '_'):
			start = false
		default:
			return false
		}
	}
	return dotted && !start
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func quotedPkgList(pkgs []string) string {
	q := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		q[i] = shellSingleQuote(pkg)
	}
	return strings.Join(q, " ")
}

func parseDisabledCount(out string) int {
	n := 0
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(strings.TrimRight(l, "\r"))
		if strings.HasPrefix(l, "package:") {
			n++
		}
	}
	return n
}

func disabledCount(ctx context.Context, serial string) (int, error) {
	out, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", "pm", "list", "packages", "-d", "--user", "0")
	return parseDisabledCount(out), err
}

// keepDelta computes changes to installed managed packages in trim-list order.
func keepDelta(trimPkgs, enabled, wantKeep []string) (toEnable, toDisable []string) {
	active := make(map[string]bool, len(enabled))
	for _, k := range enabled {
		active[k] = true
	}
	want := make(map[string]bool, len(wantKeep))
	for _, k := range wantKeep {
		want[k] = true
	}
	for _, pkg := range trimPkgs {
		if !validPkgName(pkg) {
			continue
		}
		if want[pkg] && !active[pkg] {
			toEnable = append(toEnable, pkg)
		} else if !want[pkg] && active[pkg] {
			toDisable = append(toDisable, pkg)
		}
	}
	return toEnable, toDisable
}

// Query both lists in one adb shell. An image can omit managed packages,
// and cold boots preserve changes from earlier boots in /data.
const packageInventory = "pm list packages -e --user 0 && echo --disabled-- && pm list packages -d --user 0"

func pendingChanges(ctx context.Context, serial string, p Profile, keep []string) ([]string, []string, int, error) {
	out, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", packageInventory)
	if err != nil {
		return nil, nil, 0, err
	}
	enabled, disabled, ok := strings.Cut(out, "--disabled--")
	if !ok || !strings.Contains(enabled, "package:") {
		return nil, nil, 0, fmt.Errorf("unexpected package manager response")
	}
	// Restrict commands to the intersection of the installed and managed
	// packages. An empty disabled list is normal on a fresh image.
	managed := trimList(p)
	installed := listedPackages(managed, out)
	toEnable, toDisable := keepDelta(installed, listedPackages(installed, enabled), keep)
	return toEnable, toDisable, parseDisabledCount(disabled), nil
}

func listedPackages(managed []string, listing string) []string {
	present := make(map[string]bool)
	for _, line := range strings.Split(listing, "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "package:"); ok {
			present[name] = true
		}
	}
	var result []string
	for _, name := range managed {
		if present[name] {
			result = append(result, name)
		}
	}
	return result
}

func changePackages(ctx context.Context, serial string, toEnable, toDisable []string) error {
	var parts []string
	if len(toEnable) > 0 {
		parts = append(parts, `for p in `+quotedPkgList(toEnable)+`; do pm enable --user 0 "$p" >/dev/null 2>&1 || echo "$p"; done`)
	}
	if len(toDisable) > 0 {
		parts = append(parts, `for p in `+quotedPkgList(toDisable)+`; do pm disable-user --user 0 "$p" >/dev/null 2>&1 || echo "$p"; done`)
	}
	if len(parts) == 0 {
		return nil
	}
	failed, err := outWithTimeout(ctx, longTimeout, adb(), "-s", serial, "shell", strings.Join(parts, "; "))
	if err == nil && failed != "" {
		return fmt.Errorf("package manager rejected changes to %s", strings.Join(strings.Fields(failed), ", "))
	}
	return err
}

// trim disables unneeded packages. Idempotent; persists in /data, so the
// saving shows fully on the next boot (measured: -16..19% host footprint).
func trim(ctx context.Context, serial string, p Profile, o Options) (int, error) {
	toEnable, toDisable, count, err := pendingChanges(ctx, serial, p, o.Keep)
	if err != nil || len(toEnable)+len(toDisable) == 0 {
		return count, err
	}
	if err := changePackages(ctx, serial, toEnable, toDisable); err != nil {
		n, _ := disabledCount(ctx, serial)
		return n, err
	}
	return disabledCount(ctx, serial)
}

// Restore re-enables every package the profile would trim (undo of trim).
func Restore(ctx context.Context, p Profile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s, err := serialContext(ctx, p)
	if err != nil {
		return err
	}
	if s == "" {
		return fmt.Errorf("%s: not running (restore works on a running emulator)", p.Name)
	}
	pkgs, _, _, err := pendingChanges(ctx, s, p, trimList(p))
	if err == nil {
		err = changePackages(ctx, s, pkgs, nil)
	}
	if err != nil {
		return fmt.Errorf("%s: restore packages: %w", p.Name, err)
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: re-enabled %d packages\n", p.Name, len(pkgs))
	return nil
}

// snapshotReplyOK validates an `adb emu avd snapshot save` console reply:
// rejects any line starting with `KO:` (case-insensitive) and requires a line
// equal to `OK` (trimmed, case-insensitive).
func snapshotReplyOK(out string) bool {
	hasOK := false
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		upper := strings.ToUpper(l)
		if strings.HasPrefix(upper, "KO:") {
			return false
		}
		if upper == "OK" {
			hasOK = true
		}
	}
	return hasOK
}

func hasKOReply(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "KO:") {
			return true
		}
	}
	return false
}

// Bake cold-boots once, applies slimming, and saves a golden snapshot so
// later `up` runs restore a slim device in seconds instead of a cold boot.
func Bake(ctx context.Context, p Profile, o Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s, err := serialContext(ctx, p); err != nil {
		return err
	} else if s != "" {
		if err := Down(ctx, p); err != nil {
			return fmt.Errorf("%s: stop running emulator before bake: %w", p.Name, err)
		}
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: baking golden snapshot (cold boot + slim + save)\n", p.Name)
	// Drop the old marker before saving: a failed cold boot or snapshot save
	// must not leave a stale marker pointing at the previous snapshot.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(bakedMarker(p)); err != nil && !os.IsNotExist(err) {
		return err
	}
	s, err := up(ctx, p, Options{Headless: true, Cold: true, LowCPU: o.LowCPU, API: o.API, Keep: o.Keep}, true)
	// A failed profile application still owns a booted emulator.
	stopped := s == ""
	defer func() {
		if !stopped {
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), downTimeout+quickTimeout)
			defer cancel()
			_ = Down(cleanCtx, p)
		}
	}()
	if err != nil {
		return err
	}

	// Package manager persists disable/enable changes with a delayed write
	// (~10 s on Android 13+). Wait so the on-disk /data state matches the
	// snapshot, otherwise a later cold boot (--cold) sees stale packages.
	if err := sleepContext(ctx, 12*time.Second); err != nil {
		return err
	}
	_, _ = outWithTimeout(ctx, quickTimeout, adb(), "-s", s, "shell", "sync")
	out, err := outWithTimeout(ctx, longTimeout, adb(), "-s", s, "emu", "avd", "snapshot", "save", GoldenSnapshot)
	if err != nil || !snapshotReplyOK(out) {
		if err == nil {
			err = fmt.Errorf("unexpected console reply: %s", out)
		}
		return fmt.Errorf("save snapshot: %w", err)
	}
	if !snapshotFilesPresent(p) {
		return fmt.Errorf("%s: snapshot save incomplete, missing metadata or RAM", p.Name)
	}
	fmt.Fprintf(sh.Progress(ctx), "%s: snapshot saved (%s)\n", p.Name, GoldenSnapshot)
	meta := bakedMeta{
		Snapshot: GoldenSnapshot,
		API:      o.api(),
		Keep:     normalizeKeep(o.Keep),
		LowCPU:   o.LowCPU,
	}
	if err := writeBakedMeta(p, meta); err != nil {
		return err
	}
	err = Down(ctx, p)
	stopped = err == nil
	return err
}

func Down(ctx context.Context, p Profile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s, err := serialContext(ctx, p)
	if err != nil {
		return err
	}
	if s == "" {
		fmt.Fprintf(sh.Progress(ctx), "%s: not running\n", p.Name)
		return nil
	}
	out, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", s, "emu", "kill")
	if err != nil {
		return err
	}
	if hasKOReply(out) {
		return fmt.Errorf("%s: emu kill failed: %s", p.Name, out)
	}
	deadline := time.Now().Add(downTimeout)
	for {
		// Poll only `adb devices` for the known serial disappearing; no
		// per-device `emu avd name` resolution on each poll.
		present := false
		if serials, err := adbDeviceSerials(ctx, true); err != nil {
			return err
		} else {
			for _, x := range serials {
				if x == s {
					present = true
					break
				}
			}
		}
		if !present {
			fmt.Fprintf(sh.Progress(ctx), "%s: stopped\n", p.Name)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: timed out waiting for %s to stop", p.Name, s)
		}
		if err := sleepContext(ctx, downPoll); err != nil {
			return err
		}
	}
}

func Status(p Profile) string {
	serials, err := RunningSerials(context.Background())
	return StatusWith(p, serials, err)
}

func StatusWith(p Profile, serials map[string]string, adbErr error) string {
	return Describe(p, serials, adbErr).Text()
}

// Text formats the same state used in the JSON response.
func (st ProfileState) Text() string {
	switch st.State {
	case "unknown":
		return "unknown (adb error: " + st.Error + ")"
	case "running":
		if st.SnapshotReady {
			return "running (" + st.Serial + ", snapshot ready)"
		}
		return "running (" + st.Serial + ")"
	case "not-set-up":
		return "not set up"
	}
	if st.SnapshotReady {
		return "stopped (snapshot ready)"
	}
	return "stopped"
}

// matchEmulatorPID parses `ps -axo pid=,command=` output and returns the PID of
// a qemu-system process whose arguments contain exact `-avd <avd>` or `-avd=<avd>`.
func matchEmulatorPID(psOutput, avd string) string {
	for _, line := range strings.Split(psOutput, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if !strings.Contains(line, "qemu-system") {
			continue
		}
		for i := 1; i < len(f); i++ {
			if f[i] == "-avd" && i+1 < len(f) && f[i+1] == avd {
				return f[0]
			}
			if f[i] == "-avd="+avd {
				return f[0]
			}
		}
	}
	return ""
}

func parseMeminfo(out string) string {
	var total, avail string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = f[1] + " kB"
		case "MemAvailable:":
			avail = f[1] + " kB"
		}
	}
	if total == "" && avail == "" {
		return ""
	}
	if total != "" && avail != "" {
		return fmt.Sprintf("total %s, available %s", total, avail)
	}
	if total != "" {
		return "total " + total
	}
	return "available " + avail
}

func parseLinuxProcMem(smapsRollup, procStatus string) string {
	if v := parseProcKBField(smapsRollup, "Pss:"); v != "" {
		return v
	}
	if v := parseProcKBField(smapsRollup, "Rss:"); v != "" {
		return v
	}
	return parseProcKBField(procStatus, "VmRSS:")
}

func parseProcKBField(content, prefix string) string {
	for _, l := range strings.Split(content, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == prefix {
			if len(f) >= 3 {
				return f[1] + " " + f[2]
			}
			return f[1] + " kB"
		}
	}
	return ""
}

// Measure returns host memory, host CPU and guest memory for a running
// profile, best-effort (empty strings where a value is unavailable).
func Measure(p Profile) (mem, cpu, guest string) {
	s := Serial(p)
	if s == "" {
		return "", "", ""
	}
	return MeasureWith(context.Background(), p, s)
}

// MeasureWith returns host memory, host CPU and guest memory for a known
// running serial, best-effort (empty strings where a value is unavailable).
func MeasureWith(ctx context.Context, p Profile, serial string) (mem, cpu, guest string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if serial == "" {
		return "", "", ""
	}

	var wg sync.WaitGroup

	// Guest meminfo via adb.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if out, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", "cat", "/proc/meminfo"); err == nil {
			guest = parseMeminfo(out)
		}
	}()

	// Host metrics via exact PID lookup.
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if psOut, err := outWithTimeout(ctx, quickTimeout, "ps", "-axo", "pid=,command="); err == nil {
			if pid := matchEmulatorPID(psOut, p.AVD); pid != "" {
				switch runtime.GOOS {
				case "darwin":
					wg.Add(2)
					go func() {
						defer wg.Done()
						if out, err := outWithTimeout(ctx, quickTimeout, "footprint", "-p", pid); err == nil {
							if _, rest, ok := strings.Cut(out, "phys_footprint:"); ok {
								line, _, _ := strings.Cut(rest, "\n")
								mem = strings.TrimSpace(line)
							}
						}
					}()
					go func() {
						defer wg.Done()
						if out, err := outWithTimeout(ctx, quickTimeout, "top", "-l", "2", "-s", "1", "-pid", pid, "-stats", "pid,cpu"); err == nil {
							if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) > 0 {
								f := strings.Fields(lines[len(lines)-1])
								if len(f) > 1 {
									cpu = f[1] + "%"
								}
							}
						}
					}()
				case "linux":
					wg.Add(2)
					go func() {
						defer wg.Done()
						smaps, _ := os.ReadFile(filepath.Join("/proc", pid, "smaps_rollup"))
						var status []byte
						if len(smaps) == 0 {
							status, _ = os.ReadFile(filepath.Join("/proc", pid, "status"))
						}
						mem = parseLinuxProcMem(string(smaps), string(status))
					}()
					go func() {
						defer wg.Done()
						if out, err := outWithTimeout(ctx, quickTimeout, "ps", "-o", "%cpu=", "-p", pid); err == nil {
							if v := strings.TrimSpace(out); v != "" {
								cpu = v + "%"
							}
						}
					}()
				}
			}
		}
	}

	wg.Wait()
	return mem, cpu, guest
}

// ProfileState is a structured description of a profile's state, used by the
// CLI's --json output. State is one of: running, stopped, not-set-up, unknown.
type ProfileState struct {
	Name          string `json:"name"`
	Platform      string `json:"platform"`
	State         string `json:"state"`
	Running       bool   `json:"running"`
	SetUp         bool   `json:"set_up"`
	SnapshotReady bool   `json:"snapshot_ready"`
	Serial        string `json:"serial,omitempty"`
	Error         string `json:"error,omitempty"`
}

// Describe returns the structured state of an Android profile using a
// pre-fetched serial map (see RunningSerials).
func Describe(p Profile, serials map[string]string, adbErr error) ProfileState {
	st := ProfileState{Name: p.Name, Platform: "android"}
	if adbErr != nil {
		st.State = "unknown"
		st.Error = adbErr.Error()
		return st
	}
	st.SetUp = avdExists(p)
	st.SnapshotReady = hasSnapshot(p)
	if s := serials[p.AVD]; s != "" {
		st.State, st.Running, st.Serial = "running", true, s
	} else if !st.SetUp {
		st.State = "not-set-up"
	} else {
		st.State = "stopped"
	}
	return st
}

// LogPath returns the emulator log path for a profile.
func LogPath(p Profile) string {
	return filepath.Join(stateDir(), p.Name+".log")
}

// TrimCount returns the number of packages the profile disables.
func TrimCount(p Profile) int { return len(trimList(p)) }
