package android

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPatchConfig(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.ini")
	orig := "hw.ramSize=2048\nhw.ramSize=4096\nskin.path=/x\nfoo=bar\n"
	if err := os.WriteFile(p, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := patchConfig(p, Profiles[0]); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, "hw.ramSize=1024") ||
		strings.Contains(s, "skin.path") ||
		!strings.Contains(s, "foo=bar") ||
		!strings.Contains(s, "hw.audioOutput=no") ||
		!strings.Contains(s, "hw.gpu.mode="+gpuMode()) {
		t.Errorf("unexpected config:\n%s", s)
	}
	for _, want := range []string{
		"hw.gpu.enabled=yes",
		"vm.heapSize=256",
		"hw.sensors.light=no",
		"hw.accelerometer_uncalibrated=no",
		"hw.sensors.gyroscope_uncalibrated=no",
		"hw.sensors.magnetic_field_uncalibrated=no",
		"hw.sdCard=no",
		"firstboot.bootFromDownloadableSnapshot=no",
		"firstboot.bootFromLocalSnapshot=no",
		"firstboot.saveToLocalSnapshot=no",
		"disk.dataPartition.size=6G",
		"hw.cpu.ncore=1",
		"hw.lcd.width=720",
		"hw.lcd.height=1280",
		"hw.lcd.density=280",
	} {
		if !strings.Contains(s, want+"\n") {
			t.Errorf("patched config missing %q:\n%s", want, s)
		}
	}
	if got := strings.Count(s, "hw.ramSize="); got != 1 {
		t.Errorf("expected hw.ramSize= once (deduplicated), got %d:\n%s", got, s)
	}
	// Ensure atomic write left no temp files behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.ini" {
		t.Errorf("unexpected files in dir after atomic write: %v", entries)
	}
}

func TestPatchConfigLongLinesAndScannerError(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.ini")

	// Line > 64 KiB (default bufio.Scanner limit) but < 1 MiB must succeed.
	longVal := strings.Repeat("a", 128*1024)
	if err := os.WriteFile(p, []byte("custom.blob="+longVal+"\nhw.ramSize=2048\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := patchConfig(p, Profiles[0]); err != nil {
		t.Fatalf("patchConfig failed on 128 KiB line: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "custom.blob="+longVal) || !strings.Contains(string(b), "hw.ramSize=1024") {
		t.Errorf("long line or override missing after patchConfig")
	}

	// Line > 1 MiB must return scanner error and leave original file intact.
	tooLong := "custom.huge=" + strings.Repeat("b", (1<<20)+1024) + "\n"
	if err := os.WriteFile(p, []byte(tooLong), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := patchConfig(p, Profiles[0]); err == nil {
		t.Fatal("expected error for line exceeding 1 MiB scanner buffer, got nil")
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != tooLong {
		t.Errorf("original file was modified on scanner error")
	}
}

func TestSnapshotReplyOK(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"OK", true},
		{"OK\r\n", true},
		{"ok\n", true},
		{"avd snapshot save\nOK\n", true},
		{"KO:", false},
		{"KO: avd snapshot", false},
		{"KO: not ok", false},
		{"ko: failed\nOK\n", false},
		{"OK\nKO: late error\n", false},
		{"avd snapshot", false},
		{"", false},
		{"   \r\n  ", false},
	}
	for _, tc := range cases {
		if got := snapshotReplyOK(tc.in); got != tc.want {
			t.Errorf("snapshotReplyOK(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParseDisabledCount(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"empty", "", 0},
		{"blanks_and_errors", "\n  \r\nError: something\nWARNING: foo\n", 0},
		{"crlf_and_mixed", "package:com.android.camera2\r\n\r\npackage:com.android.music\r\nwarning: ignored\r\npackage:com.android.egg\n", 3},
		{"leading_spaces", "  package:com.a.b  \npackage:com.c.d\n", 2},
	}
	for _, tc := range cases {
		if got := parseDisabledCount(tc.in); got != tc.want {
			t.Errorf("%s: parseDisabledCount = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestParseMeminfo(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"malformed_no_value", "MemTotal:\nMemAvailable:\n", ""},
		{"garbage", "foo\nbar baz\n", ""},
		{"only_total", "MemTotal:       1536000 kB\n", "total 1536000 kB"},
		{"only_avail", "MemAvailable:    812345 kB\n", "available 812345 kB"},
		{"both", "MemTotal:       1536000 kB\nMemFree:        100000 kB\nMemAvailable:    812345 kB\n", "total 1536000 kB, available 812345 kB"},
	}
	for _, tc := range cases {
		if got := parseMeminfo(tc.in); got != tc.want {
			t.Errorf("%s: parseMeminfo = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestParseLinuxProcMem(t *testing.T) {
	smaps := "55a00000-7fff0000 ---p 00000000 00:00 0 [rollup]\nRss:              600000 kB\nPss:              512000 kB\n"
	if got := parseLinuxProcMem(smaps, ""); got != "512000 kB" {
		t.Errorf("got %q, want 512000 kB", got)
	}
	status := "Name:\tqemu-system-x86\nVmRSS:\t  420000 kB\n"
	if got := parseLinuxProcMem("", status); got != "420000 kB" {
		t.Errorf("got %q, want 420000 kB", got)
	}
	if got := parseLinuxProcMem("Pss:\n", "VmRSS:\n"); got != "" {
		t.Errorf("malformed proc mem should return empty, got %q", got)
	}
}

func TestMatchEmulatorPID(t *testing.T) {
	psOut := strings.Join([]string{
		"  101 /usr/bin/python3 script.py -avd slimulator-android-slim",
		"  202 /sdk/emulator/qemu/darwin-aarch64/qemu-system-aarch64 -avd slimulator-android-slim-2 -lowram",
		"  303 /sdk/emulator/qemu/darwin-aarch64/qemu-system-aarch64 -avd slimulator-android-slim -lowram",
		"  404 /sdk/emulator/qemu/darwin-aarch64/qemu-system-aarch64 -avd=slimulator-android-google -lowram",
	}, "\n")

	if got := matchEmulatorPID(psOut, "slimulator-android-slim"); got != "303" {
		t.Errorf("slim PID = %q, want 303 (must not match prefix slim-2)", got)
	}
	if got := matchEmulatorPID(psOut, "slimulator-android-slim-2"); got != "202" {
		t.Errorf("slim-2 PID = %q, want 202", got)
	}
	if got := matchEmulatorPID(psOut, "slimulator-android-google"); got != "404" {
		t.Errorf("google PID = %q, want 404", got)
	}
	if got := matchEmulatorPID(psOut, "nonexistent"); got != "" {
		t.Errorf("nonexistent PID = %q, want empty", got)
	}
}

func TestKeepDelta(t *testing.T) {
	trimPkgs := []string{"com.a.one", "com.a.two", "com.a.three", "com.a.four"}

	// Identical keep -> no delta.
	en, dis := keepDelta(trimPkgs, []string{"com.a.one"}, []string{"com.a.one"})
	if len(en) != 0 || len(dis) != 0 {
		t.Errorf("identical keep: got enable=%v disable=%v, want empty", en, dis)
	}

	// Enabled {one, two}, want {two, three, unknown} -> enable {three}, disable {one}.
	en, dis = keepDelta(trimPkgs, []string{"com.a.one", "com.a.two"}, []string{"com.a.two", "com.a.three", "com.other.pkg"})
	if strings.Join(en, ",") != "com.a.three" {
		t.Errorf("toEnable = %v, want [com.a.three]", en)
	}
	if strings.Join(dis, ",") != "com.a.one" {
		t.Errorf("toDisable = %v, want [com.a.one]", dis)
	}

	// No enabled packages -> want {one, four} -> enable {one, four}, disable empty.
	en, dis = keepDelta(trimPkgs, nil, []string{"com.a.one", "com.a.four"})
	if strings.Join(en, ",") != "com.a.one,com.a.four" || len(dis) != 0 {
		t.Errorf("legacy delta: enable=%v disable=%v", en, dis)
	}
}

func TestBakedMetaReadWriteAndHasSnapshot(t *testing.T) {
	home := t.TempDir()
	avdDir := filepath.Join(home, "avds")
	t.Setenv("HOME", home)
	t.Setenv("ANDROID_AVD_HOME", avdDir)

	p := Profiles[0]

	// Legacy plain-text marker parsing.
	m, ok := parseBakedMeta([]byte(GoldenSnapshot + "\n"))
	if !ok || m.Snapshot != GoldenSnapshot || len(m.Keep) != 0 {
		t.Fatalf("legacy parse failed: %+v ok=%v", m, ok)
	}
	if _, ok := parseBakedMeta([]byte("bogus\n")); ok {
		t.Error("expected bogus marker to fail")
	}
	if _, ok := parseBakedMeta([]byte(`{"snapshot":""}`)); ok {
		t.Error("expected empty snapshot JSON to fail")
	}

	// JSON write + read roundtrip.
	want := bakedMeta{
		Snapshot: GoldenSnapshot,
		API:      "37.2",
		Keep:     []string{"com.b.two", "com.a.one", "com.a.one"},
		LowCPU:   true,
	}
	if err := writeBakedMeta(p, want); err != nil {
		t.Fatal(err)
	}
	got, ok := readBakedMeta(p)
	if !ok {
		t.Fatal("readBakedMeta returned false")
	}
	if got.Snapshot != GoldenSnapshot || got.API != "37.2" || !got.LowCPU || strings.Join(got.Keep, ",") != "com.a.one,com.b.two" {
		t.Errorf("roundtrip mismatch: got %+v", got)
	}

	// Marker exists, but snapshot dir does not -> hasSnapshot must be false.
	if hasSnapshot(p) {
		t.Error("hasSnapshot should be false when snapshot dir is missing")
	}

	// Empty snapshot dir -> still false.
	sdir := snapshotDir(p)
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if hasSnapshot(p) {
		t.Error("hasSnapshot should be false when snapshot dir is empty")
	}

	// An interrupted save can leave ancillary files or empty metadata.
	for _, name := range []string{"hardware.ini", "snapshot.pb"} {
		if err := os.WriteFile(filepath.Join(sdir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if hasSnapshot(p) {
			t.Fatalf("incomplete snapshot accepted with %s", name)
		}
	}
	if err := os.WriteFile(filepath.Join(sdir, "snapshot.pb"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hasSnapshot(p) {
		t.Fatal("accepted snapshot metadata without RAM")
	}
	if err := os.WriteFile(filepath.Join(sdir, "ram.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !hasSnapshot(p) {
		t.Error("expected snapshot with marker, metadata and RAM")
	}
}

func TestFullStartup(t *testing.T) {
	for _, msg := range []string{
		"USER_INFO | Emulator is performing a full startup. This may take upto two minutes, or more.",
		"WARNING | Failed to load snapshot 'slimulator_clean'",
		"INFO | Boot completed in 5411 ms",
	} {
		if !fullStartup(msg) {
			t.Errorf("cold boot missed for %q", msg)
		}
	}
	if fullStartup("INFO | Successfully loaded snapshot 'slimulator_clean' using 335 ms") || fullStartup("") {
		t.Fatal("unexpected cold boot detection")
	}
}

func TestSnapshotCompatible(t *testing.T) {
	meta := bakedMeta{Snapshot: GoldenSnapshot, API: "37.2", LowCPU: false}

	if ok, _ := snapshotCompatible(meta, Options{}); !ok {
		t.Error("matching API/LowCPU should be compatible")
	}
	if ok, _ := snapshotCompatible(meta, Options{API: "37.2"}); !ok {
		t.Error("explicit matching API should be compatible")
	}
	if ok, reason := snapshotCompatible(meta, Options{API: "36"}); ok || reason == "" {
		t.Errorf("API mismatch should be incompatible, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := snapshotCompatible(meta, Options{LowCPU: true}); ok || reason == "" {
		t.Errorf("LowCPU mismatch should be incompatible, got ok=%v reason=%q", ok, reason)
	}

	// Legacy plain-text marker: no recorded API, LowCPU=false.
	legacy, ok := parseBakedMeta([]byte(GoldenSnapshot + "\n"))
	if !ok {
		t.Fatal("legacy marker parse failed")
	}
	if ok, _ := snapshotCompatible(legacy, Options{}); !ok {
		t.Error("legacy marker with default options should be compatible")
	}
	if ok, _ := snapshotCompatible(legacy, Options{LowCPU: true}); ok {
		t.Error("legacy marker with LowCPU=true should be incompatible")
	}
}

func TestTrimLists(t *testing.T) {
	lists := map[string]map[string]bool{}
	for _, p := range Profiles {
		l := trimList(p)
		if len(l) < 30 {
			t.Errorf("%s: trim list too short (%d)", p.Name, len(l))
		}
		seen := make(map[string]bool, len(l))
		for _, pkg := range l {
			if !validPkgName(pkg) {
				t.Errorf("%s: invalid package name %q", p.Name, pkg)
			}
			if seen[pkg] {
				t.Errorf("%s: duplicate package %s", p.Name, pkg)
			}
			seen[pkg] = true
			// The home screen and core UI must never be trimmed.
			for _, bad := range []string{"com.android.systemui", "com.google.android.gms", "com.android.settings", "nexuslauncher", "com.android.phone",
				"com.android.nfc", "com.google.android.nfc", "com.android.apps.tag", "com.android.appsearch.apk",
				"com.android.adservices.api", "com.android.DeviceAsWebcam", "com.android.fakesystemapp",
				"com.android.webview", "com.google.android.webview", "com.android.launcher3",
				"com.android.sdksandbox", "com.google.android.sdksandbox",
				"com.android.networkstack", "com.google.android.networkstack", "com.android.networkstack.tethering",
			} {
				if pkg == bad || strings.HasSuffix(pkg, bad) {
					t.Errorf("%s trims essential package %s", p.Name, pkg)
				}
			}
		}
		lists[p.Trim] = seen
	}
	// google must be a superset of slim.
	for pkg := range lists["slim"] {
		if !lists["google"][pkg] {
			t.Errorf("google trim list missing slim package %s", pkg)
		}
	}
}

func TestSDKAndCmdlineToolDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable bit test")
	}
	sdk := t.TempDir()
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "/ignored")
	t.Setenv("PATH", "")

	if got := SDK(); got != sdk {
		t.Fatalf("SDK() = %q, want %q", got, sdk)
	}

	// Create versioned cmdline-tools 9.0 and 12.0 (no latest) -> must pick 12.0.
	mkExec := func(rel string, mode os.FileMode) string {
		full := filepath.Join(sdk, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		return full
	}
	mkExec("cmdline-tools/9.0/bin/avdmanager", 0o755)
	p12 := mkExec("cmdline-tools/12.0/bin/avdmanager", 0o755)
	mkExec("cmdline-tools/12.0/bin/sdkmanager", 0o755)
	// Non-executable adb should fail Doctor.
	mkExec("platform-tools/adb", 0o644)
	mkExec("emulator/emulator", 0o755)

	gotAvd, ok := findCmdlineTool("avdmanager")
	if !ok || gotAvd != p12 {
		t.Errorf("findCmdlineTool(avdmanager) = %q, %v; want %q, true", gotAvd, ok, p12)
	}

	probs := Doctor()
	if len(probs) != 1 || !strings.Contains(probs[0], "adb") {
		t.Errorf("Doctor() = %v, want single problem for non-executable adb", probs)
	}

	// Make adb executable -> Doctor should report 0 problems.
	if err := os.Chmod(filepath.Join(sdk, "platform-tools/adb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if probs := Doctor(); len(probs) != 0 {
		t.Errorf("Doctor() = %v, want empty", probs)
	}
}

func TestStatusWith(t *testing.T) {
	home := t.TempDir()
	avdDir := filepath.Join(home, "avds")
	t.Setenv("HOME", home)
	t.Setenv("ANDROID_AVD_HOME", avdDir)
	p := Profiles[0]

	// adb error must be surfaced, not falsely "stopped".
	if got := StatusWith(p, nil, errors.New("adb daemon failed")); !strings.Contains(got, "adb error") {
		t.Errorf("StatusWith on adbErr = %q, want adb error surfaced", got)
	}

	// Not set up.
	if got := StatusWith(p, map[string]string{}, nil); got != "not set up" {
		t.Errorf("StatusWith not set up = %q", got)
	}

	// AVD exists, no snapshot.
	if err := os.MkdirAll(filepath.Join(avdDir, p.AVD+".avd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := StatusWith(p, map[string]string{}, nil); got != "stopped" {
		t.Errorf("StatusWith stopped = %q", got)
	}
	if got := StatusWith(p, map[string]string{p.AVD: "emulator-5554"}, nil); got != "running (emulator-5554)" {
		t.Errorf("StatusWith running = %q", got)
	}

	// Marker + metadata + RAM -> snapshot ready.
	_ = writeBakedMeta(p, bakedMeta{Snapshot: GoldenSnapshot})
	_ = os.MkdirAll(snapshotDir(p), 0o755)
	_ = os.WriteFile(filepath.Join(snapshotDir(p), "snapshot.pb"), []byte("1"), 0o644)
	_ = os.WriteFile(filepath.Join(snapshotDir(p), "ram.bin"), []byte("1"), 0o644)
	if got := StatusWith(p, map[string]string{}, nil); got != "stopped (snapshot ready)" {
		t.Errorf("StatusWith stopped snapshot = %q", got)
	}
	if got := StatusWith(p, map[string]string{p.AVD: "emulator-5554"}, nil); got != "running (emulator-5554, snapshot ready)" {
		t.Errorf("StatusWith running snapshot = %q", got)
	}
}

func TestMockAdbRunningSerialsSetupAndDown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock script test")
	}
	sdk := t.TempDir()
	home := t.TempDir()
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("HOME", home)
	t.Setenv("ANDROID_AVD_HOME", filepath.Join(home, "avds"))

	adbPath := filepath.Join(sdk, "platform-tools", "adb")
	if err := os.MkdirAll(filepath.Dir(adbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1" = "devices" ]; then
  printf "List of devices attached\nemulator-5554\tdevice\nemulator-5556\toffline\nemulator-5558\tdevice\n"
  exit 0
fi
if [ "$1" = "-s" ] && [ "$2" = "emulator-5554" ] && [ "$3" = "emu" ] && [ "$4" = "avd" ]; then
  printf "slimulator-android-slim\nOK\n"
  exit 0
fi
if [ "$1" = "-s" ] && [ "$2" = "emulator-5558" ] && [ "$3" = "emu" ] && [ "$4" = "avd" ]; then
  printf "slimulator-android-google\nOK\n"
  exit 0
fi
if [ "$1" = "-s" ] && [ "$3" = "emu" ] && [ "$4" = "kill" ]; then
  printf "KO: cannot kill\n"
  exit 0
fi
exit 1
`
	if err := os.WriteFile(adbPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	serials, err := RunningSerials(ctx)
	if err != nil {
		t.Fatalf("RunningSerials: %v", err)
	}
	if serials["slimulator-android-slim"] != "emulator-5554" || serials["slimulator-android-google"] != "emulator-5558" || len(serials) != 2 {
		t.Errorf("unexpected serials: %v", serials)
	}

	// Setup must refuse to overwrite a running AVD.
	if err := Setup(ctx, Profiles[0], Options{}); err == nil || !strings.Contains(err.Error(), "run down") {
		t.Errorf("Setup on running AVD: err=%v, want 'run down' error", err)
	}

	// Down must surface KO: reply from emu kill.
	if err := Down(ctx, Profiles[0]); err == nil || !strings.Contains(err.Error(), "KO:") {
		t.Errorf("Down on KO reply: err=%v, want KO error", err)
	}
}

func TestUpEmulatorImmediateCrashReportsLogTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock script test")
	}
	sdk := t.TempDir()
	home := t.TempDir()
	avdDir := filepath.Join(home, "avds")
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("HOME", home)
	t.Setenv("ANDROID_AVD_HOME", avdDir)

	p := Profiles[0]
	if err := os.MkdirAll(filepath.Join(avdDir, p.AVD+".avd"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(avdDir, p.AVD+".avd", "config.ini"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Mock adb: no running emulators.
	adbPath := filepath.Join(sdk, "platform-tools", "adb")
	_ = os.MkdirAll(filepath.Dir(adbPath), 0o755)
	_ = os.WriteFile(adbPath, []byte("#!/bin/sh\necho 'List of devices attached'\n"), 0o755)

	// Mock emulator: prints error and exits immediately.
	emuPath := filepath.Join(sdk, "emulator", "emulator")
	_ = os.MkdirAll(filepath.Dir(emuPath), 0o755)
	_ = os.WriteFile(emuPath, []byte("#!/bin/sh\necho 'FATAL: gpu init failed' >&2\nexit 1\n"), 0o755)

	_, err := Up(context.Background(), p, Options{Headless: true})
	if err == nil {
		t.Fatal("expected Up to fail when emulator crashes immediately")
	}
	if !strings.Contains(err.Error(), "FATAL: gpu init failed") {
		t.Errorf("expected log tail in error, got: %v", err)
	}
}

func TestSetupReusesAVDAndGuardsRecreation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mocks")
	}
	dir := t.TempDir()
	t.Setenv("ANDROID_HOME", dir)
	t.Setenv("ANDROID_AVD_HOME", filepath.Join(dir, "avds"))
	t.Setenv("HOME", dir)
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := Profiles[0]
	config := filepath.Join(avdHome(), p.AVD+".avd", "config.ini")
	write(config, "image.sysdir.1=system-images/android-"+DefaultAPI+"/"+p.Tag+"/"+abi()+"/\ncustom=yes\n")
	write(bakedMarker(p), GoldenSnapshot)
	write(emulator(), "#!/bin/sh\nexit 1\n")
	write(tool("cmdline-tools", "latest", "bin", "sdkmanager"), "#!/bin/sh\nexit 1\n")
	write(tool("cmdline-tools", "latest", "bin", "avdmanager"), "#!/bin/sh\necho \"$*\" >> \"$HOME/create\"\n")
	if err := os.MkdirAll(tool("system-images", "android-"+DefaultAPI, p.Tag, abi()), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	empty := "#!/bin/sh\necho 'List of devices attached'\n"
	write(adb(), empty)
	if err := Setup(ctx, p, Options{}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(config); err != nil || !strings.Contains(string(b), "custom=yes") {
		t.Fatal("custom AVD configuration lost")
	}
	if err := Setup(ctx, p, Options{API: "36"}); err == nil || !strings.Contains(err.Error(), "--recreate") {
		t.Fatalf("mismatched API: %v", err)
	}
	for _, script := range []string{
		"#!/bin/sh\nexit 1\n",
		"#!/bin/sh\necho unexpected\n",
		empty + "if [ \"$1\" = devices ]; then echo 'emulator-5554 offline'; else exit 1; fi\n",
		"#!/bin/sh\nif [ \"$1\" = devices ]; then printf 'List of devices attached\\nemulator-5554 device\\n'; else echo 'KO: error'; fi\n",
	} {
		write(adb(), script)
		if err := Setup(ctx, p, Options{Recreate: true}); err == nil {
			t.Fatalf("unsafe recreate with adb script %q", script)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "create")); !os.IsNotExist(err) {
		t.Fatalf("avdmanager ran without a safe opt-in: %v", err)
	}
	if !avdExists(p) {
		t.Fatal("existing device was lost")
	}
	if _, ok := readBakedMeta(p); !ok {
		t.Fatal("existing snapshot was lost")
	}
	write(adb(), empty)
	if err := Setup(ctx, p, Options{Recreate: true}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "create")); err != nil || !strings.Contains(string(b), "--force") {
		t.Fatalf("missing explicit force: %q %v", b, err)
	}
	if _, ok := readBakedMeta(p); ok {
		t.Fatal("old marker survived recreation")
	}
}

func TestDiscoveryFailureIsNotStopped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("ANDROID_HOME", dir)
	t.Setenv("ANDROID_AVD_HOME", filepath.Join(dir, "avds"))
	if err := os.MkdirAll(filepath.Dir(adb()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adb(), []byte("#!/bin/sh\necho 'adb unavailable' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, p := context.Background(), Profiles[0]
	_, upErr := Up(ctx, p, Options{})
	for _, err := range []error{upErr, Down(ctx, p), Restore(ctx, p), Bake(ctx, p, Options{})} {
		if err == nil || !strings.Contains(err.Error(), "adb unavailable") {
			t.Errorf("lost adb failure: %v", err)
		}
	}
}

func TestPackageSyntax(t *testing.T) {
	for _, s := range []string{"", "one", "a.", "a..b", "a.b;true", "a.b\n", "foo.bar'", "α.beta", "0.foo", "_x.foo", "a.$b"} {
		if validPkgName(s) {
			t.Errorf("accepted package %q", s)
		}
	}
	for _, s := range []string{"com.example.app", "com.Android.hello_1", "foo.1_x"} {
		if !validPkgName(s) {
			t.Errorf("rejected package %q", s)
		}
	}
}

func TestTrimReenablesKeptPackages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock")
	}
	dir := t.TempDir()
	t.Setenv("ANDROID_HOME", dir)
	t.Setenv("HOME", dir)
	if err := os.MkdirAll(filepath.Dir(adb()), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$4" in
  *--disabled--*) printf 'package:com.android.bluetoothmidiservice\npackage:com.unknown\n--disabled--\npackage:com.android.bips\npackage:com.android.calendar\n';;
  pm) echo 'package:com.android.calendar';;
  *) echo "$4" > "$HOME/script";;
esac
`
	if err := os.WriteFile(adb(), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Profiles[0]
	keep := "com.android.bips"
	if !ManagedPackage(keep) || ManagedPackage("com.apple.akd") {
		t.Fatal("mixed-platform keep detection")
	}
	n, err := trim(context.Background(), "emulator-5554", p, Options{Keep: []string{keep, "com.apple.akd", "com.unknown"}})
	if err != nil || n != 1 {
		t.Fatalf("disabled count %d, %v", n, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "script"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasPrefix(s, "for p in '"+keep+"'; do pm enable") || !strings.Contains(s, "for p in 'com.android.bluetoothmidiservice'; do pm disable-user") || strings.Count(s, "'") != 4 {
		t.Errorf("unexpected package script: %s", s)
	}
	if err := os.Remove(filepath.Join(dir, "script")); err != nil {
		t.Fatal(err)
	}
	// The only enabled managed package is explicitly kept.
	n, err = trim(context.Background(), "emulator-5554", p, Options{Keep: []string{"com.android.bluetoothmidiservice"}})
	if err != nil || n != 2 {
		t.Fatalf("unchanged inventory: %d, %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "script")); !os.IsNotExist(err) {
		t.Fatal("sent redundant package changes")
	}
}

func mockProfileBoot(t *testing.T, p Profile) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell mock")
	}
	dir := t.TempDir()
	t.Setenv("ANDROID_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("ANDROID_AVD_HOME", filepath.Join(dir, "avd"))
	t.Setenv("MOCK_AVD", p.AVD)
	t.Setenv("REJECT_DRAWING", "0")
	t.Setenv("REJECT_TRIM", "0")
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(avdHome(), p.AVD+".avd", "config.ini"), "")
	write(emulator(), `#!/bin/sh
: > "$HOME/started"
while [ -f "$HOME/started" ]; do sleep 0.1; done
`)
	write(adb(), `#!/bin/sh
echo "$*" >> "$HOME/calls"
case "$*" in
  devices)
    echo "List of devices attached"
    if [ -f "$HOME/started" ]; then echo "emulator-5554 device"; fi ;;
  *"emu avd name") echo "$MOCK_AVD" ;;
  *"emu kill") rm -f "$HOME/started" ;;
  *sys.boot_completed*) printf '17\npackage:/system/framework/framework-res.apk\n' ;;
  *"setprop debug.hwui.drawing_enabled 1"*"getprop debug.hwui.drawing_enabled"*) exit "$REJECT_DRAWING" ;;
  *"settings put"*) exit 0 ;;
  *--disabled--*) printf 'package:com.android.calendar\n--disabled--\n' ;;
  *"pm disable-user"*) if [ "$REJECT_TRIM" = 1 ]; then echo "com.android.calendar"; fi ;;
  *"pm list packages -d"*) exit 0 ;;
  *) exit 1 ;;
esac
`)
	return filepath.Join(dir, "calls")
}

func TestBakeRejectsIncompleteProfile(t *testing.T) {
	for _, tc := range []struct{ reject, message string }{
		{"REJECT_TRIM", "rejected changes to com.android.calendar"},
		{"REJECT_DRAWING", "could not enable ATD drawing"},
	} {
		t.Run(tc.reject, func(t *testing.T) {
			p := Profiles[0]
			calls := mockProfileBoot(t, p)
			t.Setenv(tc.reject, "1")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := Bake(ctx, p, Options{})
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected %s, got %v", tc.message, err)
			}
			b, err := os.ReadFile(calls)
			if err != nil || !strings.Contains(string(b), "emu kill") || strings.Contains(string(b), "snapshot save") || strings.Contains(string(b), "verifier_verify_adb_installs") {
				t.Fatalf("unexpected calls %q, %v", b, err)
			}
			if _, err := os.Stat(bakedMarker(p)); !os.IsNotExist(err) {
				t.Fatalf("marker for incomplete bake: %v", err)
			}
		})
	}
}

func TestSnapshotReconcilesLivePackageState(t *testing.T) {
	for _, p := range Profiles {
		t.Run(p.Name, func(t *testing.T) {
			calls := mockProfileBoot(t, p)
			if err := writeBakedMeta(p, bakedMeta{Snapshot: GoldenSnapshot}); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(snapshotDir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"snapshot.pb", "ram.bin"} {
				if err := os.WriteFile(filepath.Join(snapshotDir(p), name), []byte("data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := Up(ctx, p, Options{Headless: true}); err != nil {
				t.Fatal(err)
			}
			if err := Down(ctx, p); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(calls)
			if err != nil || !strings.Contains(string(b), "for p in 'com.android.calendar'; do pm disable-user") || strings.Contains(string(b), "settings put") {
				t.Fatalf("unexpected snapshot calls %q, %v", b, err)
			}
			if enabled := strings.Contains(string(b), "setprop debug.hwui.drawing_enabled 1"); enabled != (p.Name == "android-slim") {
				t.Fatalf("unexpected HWUI override for %s: %q", p.Name, b)
			}
		})
	}
}
