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
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sagawrr/slimulator/internal/sh"
)

//go:embed trim/*.txt
var trimFS embed.FS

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

var (
	physFootprintRe = regexp.MustCompile(`phys_footprint:\s+([^\n]+)`)
	pkgNameRe       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`)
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
	Headless bool
	Cold     bool     // skip snapshot load
	LowCPU   bool     // 30 fps + GuestAngle: lowest CPU, less smooth rendering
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
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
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
	m, ok := readBakedMeta(p)
	if !ok || m.Snapshot != GoldenSnapshot {
		return false
	}
	entries, err := os.ReadDir(snapshotDir(p))
	return err == nil && len(entries) > 0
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

func warnf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "warning: "+format+"\n", args...)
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

// Setup installs the profile's system image if needed and (re)creates its AVD.
func Setup(ctx context.Context, p Profile, o Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s := serialContext(ctx, p); s != "" {
		return fmt.Errorf("%s: already running as %s; run down before setup", p.Name, s)
	}
	if pr := Doctor(); len(pr) > 0 {
		return fmt.Errorf("%s", strings.Join(pr, "\n"))
	}
	pkg := imagePkg(p, o.api())
	if _, err := os.Stat(tool("system-images", "android-"+o.api(), p.Tag, abi())); err != nil {
		sdkm, _ := findCmdlineTool("sdkmanager")
		fmt.Println("android: installing", pkg)
		cmd := exec.CommandContext(ctx, sdkm, pkg)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("install %s: %w", pkg, err)
		}
	}
	avdm, _ := findCmdlineTool("avdmanager")
	fmt.Println("android: creating", p.AVD, "from", pkg)
	cmd := exec.CommandContext(ctx, avdm,
		"create", "avd", "--force", "-n", p.AVD, "-k", pkg, "-d", "pixel_2")
	cmd.Stdin = strings.NewReader("no\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("avdmanager: %w: %s", err, out)
	}
	_ = os.Remove(bakedMarker(p)) // new AVD: no snapshot yet
	return patchConfig(filepath.Join(avdHome(), p.AVD+".avd", "config.ini"), p)
}

func patchConfig(path string, p Profile) error {
	ov := effectiveOverrides(p)
	lines, err := readAndPatchConfigLines(path, ov)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func readAndPatchConfigLines(path string, ov map[string]string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var lines []string
	seen := make(map[string]bool, len(ov))
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20) // 1 MiB max line size
	for sc.Scan() {
		line := sc.Text()
		k, _, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if ok && k == "skin.path" {
			continue // a fixed skin path would override our resolution
		}
		if v, hit := ov[k]; ok && hit {
			if seen[k] {
				continue // deduplicate override keys
			}
			line, seen[k] = k+"="+v, true
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(ov))
	for k := range ov {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !seen[k] {
			lines = append(lines, k+"="+ov[k])
		}
	}
	return lines, nil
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

// adbDeviceSerials returns the serials of attached `emulator-*` devices in
// `device` state from a single `adb devices` call (no per-device queries).
func adbDeviceSerials(ctx context.Context) ([]string, error) {
	out, err := outWithTimeout(ctx, quickTimeout, adb(), "devices")
	if err != nil {
		return nil, err
	}
	var serials []string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.HasPrefix(f[0], "emulator-") && f[1] == "device" {
			serials = append(serials, f[0])
		}
	}
	return serials, nil
}

// RunningSerials queries `adb devices` once and concurrently resolves AVD names
// for all attached `emulator-*` devices in `device` state, returning avdName -> serial.
func RunningSerials(ctx context.Context) (map[string]string, error) {
	serials, err := adbDeviceSerials(ctx)
	if err != nil {
		return nil, err
	}
	res := make(map[string]string, len(serials))
	if len(serials) == 0 {
		return res, nil
	}
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for _, s := range serials {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", s, "emu", "avd", "name")
			if err != nil {
				return
			}
			first, _, _ := strings.Cut(n, "\n")
			name := strings.TrimSpace(first)
			upper := strings.ToUpper(name)
			if name == "" || upper == "OK" || strings.HasPrefix(upper, "KO:") {
				return
			}
			mu.Lock()
			res[name] = s
			mu.Unlock()
		}()
	}
	wg.Wait()
	return res, nil
}

func serialContext(ctx context.Context, p Profile) string {
	serials, err := RunningSerials(ctx)
	if err != nil {
		return ""
	}
	return serials[p.AVD]
}

// Serial returns the adb serial of the running emulator for p, or "".
func Serial(p Profile) string {
	return serialContext(context.Background(), p)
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
func Up(ctx context.Context, p Profile, o Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s := serialContext(ctx, p); s != "" {
		fmt.Printf("%s: already running as %s\n", p.Name, s)
		return nil
	}
	if !avdExists(p) {
		fmt.Printf("%s: AVD missing, running setup\n", p.Name)
		if err := Setup(ctx, p, o); err != nil {
			return err
		}
	}
	// Re-apply config.ini overrides on every launch so drift in existing AVDs
	// (e.g. hw.gpu.enabled=no, oversized data partition) is fixed automatically.
	if err := patchConfig(filepath.Join(avdHome(), p.AVD+".avd", "config.ini"), p); err != nil {
		warnf("%s: could not patch config.ini: %v", p.Name, err)
	}
	snapReady := false
	if !o.Cold && hasSnapshot(p) {
		if meta, ok := readBakedMeta(p); !ok {
			warnf("%s: baked snapshot marker unreadable; cold booting (re-run bake)", p.Name)
		} else if ok, reason := snapshotCompatible(meta, o); !ok {
			warnf("%s: ignoring baked snapshot (%s); cold booting (re-run bake to refresh it)", p.Name, reason)
		} else {
			snapReady = true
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
		// 30 fps guest display + guest-side GLES: lowest CPU, slightly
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
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(stateDir(), p.Name+".log")
	lf, err := os.Create(logPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(emulator(), args...)
	cmd.Stdout, cmd.Stderr = lf, lf
	detachProcess(cmd) // outlive this process
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return err
	}
	_ = lf.Close()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	if snapReady {
		fmt.Printf("%s: booting from golden snapshot (log: ~/.slimulator/%s.log)\n", p.Name, p.Name)
	} else {
		fmt.Printf("%s: booting (log: ~/.slimulator/%s.log)\n", p.Name, p.Name)
	}

	deadline := time.Now().Add(4 * time.Minute)
	delay := 250 * time.Millisecond
	const maxDelay = 2 * time.Second
	timer := time.NewTimer(0)
	defer timer.Stop()

	var serial string
	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return ctx.Err()
		case err := <-waitCh:
			tail := tailLines(logPath, 15)
			if tail != "" {
				return fmt.Errorf("%s: emulator exited during boot (%v):\n%s", p.Name, err, tail)
			}
			return fmt.Errorf("%s: emulator exited during boot (%v), see %s", p.Name, err, logPath)
		case <-timer.C:
			if ctx.Err() != nil {
				_ = cmd.Process.Kill()
				return ctx.Err()
			}
			if serial == "" {
				serial = serialContext(ctx, p)
			}
			if serial != "" {
				if v, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", "getprop", "sys.boot_completed"); err == nil && strings.TrimSpace(v) == "1" {
					var n int
					if snapReady {
						meta, _ := readBakedMeta(p)
						var err error
						n, err = applyKeepDelta(ctx, serial, p, meta.Keep, o.Keep)
						if err != nil {
							warnf("%s: applying keep delta failed: %v", p.Name, err)
						}
					} else {
						if err := tune(ctx, serial); err != nil {
							warnf("%s: guest tuning failed: %v", p.Name, err)
						}
						var err error
						n, err = trim(ctx, serial, p, o)
						if err != nil {
							warnf("%s: trimming packages failed: %v", p.Name, err)
						}
					}
					rel, _ := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", "getprop", "ro.build.version.release")
					fmt.Printf("%s: ready — Android %s on %s, %d packages disabled\n", p.Name, rel, serial, n)
					return nil
				}
			}
			remaining := time.Until(deadline)
			if remaining <= 0 {
				_ = cmd.Process.Kill()
				return fmt.Errorf("%s: timed out waiting for boot, see ~/.slimulator/%s.log", p.Name, p.Name)
			}
			if delay > remaining {
				delay = remaining
			}
			timer.Reset(delay)
			if delay < maxDelay {
				delay *= 2
				if delay > maxDelay {
					delay = maxDelay
				}
			}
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
		"settings put global verifier_verify_adb_installs 0",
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
	b, err := trimFS.ReadFile("trim/" + p.Trim + ".txt")
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

func validPkgName(pkg string) bool {
	return pkgNameRe.MatchString(pkg)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func filterValidPkgs(pkgs []string) []string {
	var out []string
	for _, pkg := range pkgs {
		if validPkgName(pkg) {
			out = append(out, pkg)
		}
	}
	return out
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

func disabledCount(ctx context.Context, serial string) int {
	out, err := outWithTimeout(ctx, quickTimeout, adb(), "-s", serial, "shell", "pm", "list", "packages", "-d")
	if err != nil {
		return 0
	}
	return parseDisabledCount(out)
}

// keepDelta computes packages in trimPkgs that need enabling or disabling when
// transitioning from bakedKeep (state inside the snapshot) to wantKeep.
func keepDelta(trimPkgs, bakedKeep, wantKeep []string) (toEnable, toDisable []string) {
	baked := make(map[string]bool, len(bakedKeep))
	for _, k := range bakedKeep {
		baked[k] = true
	}
	want := make(map[string]bool, len(wantKeep))
	for _, k := range wantKeep {
		want[k] = true
	}
	for _, pkg := range trimPkgs {
		if !validPkgName(pkg) {
			continue
		}
		if want[pkg] && !baked[pkg] {
			toEnable = append(toEnable, pkg)
		} else if !want[pkg] && baked[pkg] {
			toDisable = append(toDisable, pkg)
		}
	}
	return toEnable, toDisable
}

func applyKeepDelta(ctx context.Context, serial string, p Profile, bakedKeep, wantKeep []string) (int, error) {
	toEnable, toDisable := keepDelta(trimList(p), bakedKeep, wantKeep)
	var parts []string
	if len(toEnable) > 0 {
		parts = append(parts, `for p in `+quotedPkgList(toEnable)+`; do pm enable --user 0 "$p" >/dev/null 2>&1; done`)
	}
	if len(toDisable) > 0 {
		parts = append(parts, `for p in `+quotedPkgList(toDisable)+`; do pm disable-user --user 0 "$p" >/dev/null 2>&1; done`)
	}
	var err error
	if len(parts) > 0 {
		_, err = outWithTimeout(ctx, longTimeout, adb(), "-s", serial, "shell", strings.Join(parts, "; "))
	}
	return disabledCount(ctx, serial), err
}

// trim disables unneeded packages. Idempotent; persists in /data, so the
// saving shows fully on the next boot (measured: -16..19% host footprint).
func trim(ctx context.Context, serial string, p Profile, o Options) (int, error) {
	keep := make(map[string]bool, len(o.Keep))
	for _, k := range o.Keep {
		keep[k] = true
	}
	var pkgs []string
	for _, pkg := range trimList(p) {
		if !keep[pkg] && validPkgName(pkg) {
			pkgs = append(pkgs, pkg)
		}
	}
	var err error
	if len(pkgs) > 0 {
		script := `for p in ` + quotedPkgList(pkgs) + `; do pm disable-user --user 0 "$p" >/dev/null 2>&1; done`
		_, err = outWithTimeout(ctx, longTimeout, adb(), "-s", serial, "shell", script)
	}
	return disabledCount(ctx, serial), err
}

// Restore re-enables every package the profile would trim (undo of trim).
func Restore(ctx context.Context, p Profile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s := serialContext(ctx, p)
	if s == "" {
		return fmt.Errorf("%s: not running (restore works on a running emulator)", p.Name)
	}
	pkgs := filterValidPkgs(trimList(p))
	if len(pkgs) > 0 {
		script := `for p in ` + quotedPkgList(pkgs) + `; do pm enable --user 0 "$p" >/dev/null 2>&1; done`
		if _, err := outWithTimeout(ctx, longTimeout, adb(), "-s", s, "shell", script); err != nil {
			return fmt.Errorf("%s: restore packages: %w", p.Name, err)
		}
	}
	fmt.Printf("%s: re-enabled %d packages\n", p.Name, len(pkgs))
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
	if serialContext(ctx, p) != "" {
		if err := Down(ctx, p); err != nil {
			return fmt.Errorf("%s: stop running emulator before bake: %w", p.Name, err)
		}
	}
	fmt.Printf("%s: baking golden snapshot (cold boot + slim + save)\n", p.Name)
	// Drop the old marker before saving: a failed cold boot or snapshot save
	// must not leave a stale marker pointing at the previous snapshot.
	_ = os.Remove(bakedMarker(p))
	if err := Up(ctx, p, Options{Headless: true, Cold: true, LowCPU: o.LowCPU, API: o.API, Keep: o.Keep}); err != nil {
		return err
	}
	stopped := false
	defer func() {
		if !stopped {
			cleanCtx, cancel := context.WithTimeout(context.Background(), downTimeout+quickTimeout)
			defer cancel()
			_ = Down(cleanCtx, p)
		}
	}()

	s := serialContext(ctx, p)
	if s == "" {
		return fmt.Errorf("%s: emulator serial disappeared after boot", p.Name)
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
	fmt.Printf("%s: snapshot saved (%s)\n", p.Name, GoldenSnapshot)
	meta := bakedMeta{
		Snapshot: GoldenSnapshot,
		API:      o.api(),
		Keep:     normalizeKeep(o.Keep),
		LowCPU:   o.LowCPU,
	}
	if err := writeBakedMeta(p, meta); err != nil {
		return err
	}
	stopped = true
	return Down(ctx, p)
}

func Down(ctx context.Context, p Profile) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s := serialContext(ctx, p)
	if s == "" {
		fmt.Printf("%s: not running\n", p.Name)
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
		if serials, err := adbDeviceSerials(ctx); err == nil {
			for _, x := range serials {
				if x == s {
					present = true
					break
				}
			}
		}
		if !present {
			fmt.Printf("%s: stopped\n", p.Name)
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
	if adbErr != nil {
		return fmt.Sprintf("unknown (adb error: %v)", adbErr)
	}
	if s := serials[p.AVD]; s != "" {
		suffix := ""
		if hasSnapshot(p) {
			suffix = ", snapshot ready"
		}
		return "running (" + s + suffix + ")"
	}
	if !avdExists(p) {
		return "not set up"
	}
	if hasSnapshot(p) {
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
							if m := physFootprintRe.FindStringSubmatch(out); m != nil {
								mem = strings.TrimSpace(m[1])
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
