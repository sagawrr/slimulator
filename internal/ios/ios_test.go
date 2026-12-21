package ios

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestLabelsAndCategoriesDeterministic(t *testing.T) {
	cats := Categories()
	if len(cats) == 0 {
		t.Fatal("expected non-empty categories")
	}
	if !sort.StringsAreSorted(cats) {
		t.Fatalf("Categories() not sorted: %v", cats)
	}
	for range 5 {
		if !reflect.DeepEqual(cats, Categories()) {
			t.Fatal("Categories() is not deterministic")
		}
	}

	all := AllLabels()
	if LabelCount() != len(all) {
		t.Fatalf("profile count %d, actual %d", LabelCount(), len(all))
	}
	if len(all) < 150 {
		t.Fatalf("expected >=150 labels, got %d", len(all))
	}
	if !sort.StringsAreSorted(all) {
		t.Fatal("AllLabels() is not sorted")
	}
	if !reflect.DeepEqual(all, Labels(nil, nil)) {
		t.Fatal("AllLabels() != Labels(nil, nil)")
	}
	for range 5 {
		if !reflect.DeepEqual(all, Labels(nil, nil)) {
			t.Fatal("Labels() is not deterministic")
		}
	}

	seen := map[string]bool{}
	for _, l := range all {
		if seen[l] || !strings.HasPrefix(l, "com.apple.") {
			t.Fatalf("bad or duplicate label %q", l)
		}
		seen[l] = true
	}
	for _, keep := range []string{"assistantd", "gamed", "sharingd", "nanoregistryd", "sleepd"} {
		if seen["com.apple."+keep] {
			t.Errorf("%s must never be disabled", keep)
		}
	}

	// Case-insensitive and whitespace-trimmed --except
	noSiri := Labels([]string{"  SiRi  "}, nil)
	if len(noSiri) >= len(all) {
		t.Errorf("--except siri removed nothing")
	}
	if !reflect.DeepEqual(noSiri, Labels([]string{"siri"}, nil)) {
		t.Errorf("case-insensitive/trimmed --except mismatch")
	}

	// Whitespace-trimmed --keep with and without com.apple. prefix
	if got := Labels(nil, []string{" com.apple.akd "}); len(got) != len(all)-1 {
		t.Errorf("--keep removed %d labels, want 1", len(all)-len(got))
	}
	if got := Labels(nil, []string{" akd "}); len(got) != len(all)-1 {
		t.Errorf("--keep short name removed %d labels, want 1", len(all)-len(got))
	}
}

func TestValidateOptions(t *testing.T) {
	if err := ValidateOptions([]string{"siri", "  ICLOUD ", ""}, []string{" akd "}); err != nil {
		t.Fatalf("unexpected error for valid options: %v", err)
	}
	err := ValidateOptions([]string{"siri", "bogusCat"}, nil)
	if err == nil {
		t.Fatal("expected error for unknown category")
	}
	if !strings.Contains(err.Error(), "bogusCat") || !strings.Contains(err.Error(), "siri") {
		t.Errorf("error should mention unknown category and valid list, got: %v", err)
	}
}

func TestWriteDisableStoreReconcilesAndReEnables(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "disabled.plist")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<!-- preserve unmanaged keys -->
	<key>unmanaged.false</key>
	<false />
	<key>unmanaged.true</key>
	<true />
	<key>com.apple.akd</key>
	<true/>
</dict>
</plist>`
	if err := os.WriteFile(p, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	managed := []string{"com.apple.akd", "com.apple.bird", "com.apple.cloudd"}
	// First run: disable all 3 managed labels
	if err := writeDisableStore(p, managed, managed); err != nil {
		t.Fatal(err)
	}
	if !storeMatches(p, managed, managed) {
		t.Fatal("expected storeMatches true after first write")
	}

	// Second run: --keep akd (desired omits com.apple.akd) -> must re-enable it!
	desired2 := []string{"com.apple.bird", "com.apple.cloudd"}
	if storeMatches(p, desired2, managed) {
		t.Fatal("expected storeMatches false before updating store")
	}
	if err := writeDisableStore(p, desired2, managed); err != nil {
		t.Fatal(err)
	}
	if !storeMatches(p, desired2, managed) {
		t.Fatal("expected storeMatches true after second write")
	}

	state, err := readDisableStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := state["com.apple.akd"]; exists {
		t.Errorf("com.apple.akd should have been removed (re-enabled), got state=%v", state)
	}
	if !state["com.apple.bird"] || !state["com.apple.cloudd"] {
		t.Errorf("expected bird and cloudd disabled, got state=%v", state)
	}
	if v, ok := state["unmanaged.false"]; !ok || v {
		t.Errorf("unmanaged.false not preserved as false: ok=%v v=%v", ok, v)
	}
	if v, ok := state["unmanaged.true"]; !ok || !v {
		t.Errorf("unmanaged.true not preserved as true: ok=%v v=%v", ok, v)
	}

	// Restore: desired=nil removes all managed keys, preserves unmanaged keys
	if err := writeDisableStore(p, nil, managed); err != nil {
		t.Fatal(err)
	}
	if !storeMatches(p, nil, managed) {
		t.Fatal("expected storeMatches true after restore")
	}
	state, err = readDisableStore(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range managed {
		if _, exists := state[k]; exists {
			t.Errorf("managed key %q should be removed after restore", k)
		}
	}
	if v, ok := state["unmanaged.false"]; !ok || v {
		t.Errorf("unmanaged.false lost after restore")
	}
	if v, ok := state["unmanaged.true"]; !ok || !v {
		t.Errorf("unmanaged.true lost after restore")
	}
}

func TestWriteDisableStoreXMLEscapingAndMalformed(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "disabled.plist")

	// XML escaping roundtrip for &, <, >
	special := []string{"com.apple.a&b", "com.apple.x<y>z"}
	if err := writeDisableStore(p, special, special); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "com.apple.a&amp;b") || !strings.Contains(string(raw), "com.apple.x&lt;y&gt;z") {
		t.Errorf("expected XML-escaped keys in output:\n%s", string(raw))
	}
	state, err := readDisableStore(p)
	if err != nil {
		t.Fatalf("failed to re-read escaped plist: %v", err)
	}
	for _, k := range special {
		if !state[k] {
			t.Errorf("missing roundtripped key %q in %v", k, state)
		}
	}

	// Malformed plist must return error and NOT wipe existing file
	badPath := filepath.Join(dir, "malformed.plist")
	malformedContent := "<plist version=\"1.0\"><dict><key>broken</key><true/"
	if err := os.WriteFile(badPath, []byte(malformedContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeDisableStore(badPath, []string{"com.apple.akd"}, []string{"com.apple.akd"}); err == nil {
		t.Fatal("expected error on malformed plist, got nil")
	}
	after, err := os.ReadFile(badPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != malformedContent {
		t.Errorf("malformed plist was modified/wiped: got %q", string(after))
	}
	if storeMatches(badPath, nil, nil) {
		t.Error("storeMatches should return false for malformed plist")
	}
}

func TestWriteDisableStoreBinaryPlist(t *testing.T) {
	if _, err := exec.LookPath("plutil"); err != nil {
		t.Skip("plutil not available")
	}
	p := filepath.Join(t.TempDir(), "disabled.plist")
	managed := []string{"com.apple.akd", "com.apple.bird"}
	if err := writeDisableStore(p, []string{"com.apple.akd", "custom.unmanaged"}, managed); err != nil {
		t.Fatal(err)
	}
	// Convert to binary1 format
	if out, err := exec.Command("plutil", "-convert", "binary1", p).CombinedOutput(); err != nil {
		t.Fatalf("plutil binary1 failed: %v: %s", err, out)
	}
	// Reconcile on top of binary plist: drop akd, add bird, keep custom.unmanaged
	if err := writeDisableStore(p, []string{"com.apple.bird"}, managed); err != nil {
		t.Fatalf("writeDisableStore on binary plist failed: %v", err)
	}
	state, err := readDisableStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if state["com.apple.akd"] {
		t.Error("expected com.apple.akd removed")
	}
	if !state["com.apple.bird"] {
		t.Error("expected com.apple.bird disabled")
	}
	if !state["custom.unmanaged"] {
		t.Error("expected custom.unmanaged preserved from binary plist")
	}
}

func TestWriteDisableStoreConcurrent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disabled.plist")
	managed := []string{"com.apple.a", "com.apple.b", "com.apple.c"}
	if err := writeDisableStore(p, managed, managed); err != nil {
		t.Fatal(err)
	}

	const goroutines = 8
	const iters = 50
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines*iters)

	for g := range goroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			desired := []string{managed[id%len(managed)]}
			for range iters {
				if err := writeDisableStore(p, desired, managed); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent writeDisableStore error: %v", err)
	}
	if _, err := readDisableStore(p); err != nil {
		t.Fatalf("store corrupted after concurrent writes: %v", err)
	}
}

func TestStoreMatchesMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "does-not-exist.plist")
	if storeMatches(p, []string{"com.apple.akd"}, []string{"com.apple.akd"}) {
		t.Error("expected storeMatches false when file does not exist")
	}
}

func TestPersistentAndVersionSorting(t *testing.T) {
	for v, want := range map[string]bool{
		"18.4":   false,
		"18.4.9": false,
		"18.5":   true,
		"18.5.1": true,
		"26.0":   true,
		"27.3":   true,
		"17.5":   false,
	} {
		if persistent(v) != want {
			t.Errorf("persistent(%s) = %v, want %v", v, persistent(v), want)
		}
	}

	rts := []runtimeInfo{
		{Version: "27.3", Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-27-3"},
		{Version: "27.3.1", Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-27-3-1-a"},
		{Version: "27.3.2", Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-27-3-2"},
		{Version: "27.3.1", Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-27-3-1-b"},
		{Version: "26.9.9", Identifier: "com.apple.CoreSimulator.SimRuntime.iOS-26-9-9"},
	}
	sort.Slice(rts, func(i, j int) bool {
		return newerRuntime(rts[i], rts[j])
	})
	wantOrder := []string{
		"com.apple.CoreSimulator.SimRuntime.iOS-27-3-2",
		"com.apple.CoreSimulator.SimRuntime.iOS-27-3-1-b",
		"com.apple.CoreSimulator.SimRuntime.iOS-27-3-1-a",
		"com.apple.CoreSimulator.SimRuntime.iOS-27-3",
		"com.apple.CoreSimulator.SimRuntime.iOS-26-9-9",
	}
	for i, wantID := range wantOrder {
		if rts[i].Identifier != wantID {
			t.Errorf("index %d: got %s, want %s", i, rts[i].Identifier, wantID)
		}
	}
}

func TestParseLaunchctlActiveCount(t *testing.T) {
	out := `PID	Status	Label
-	0	com.apple.akd
1234	0	com.apple.SpringBoard
5678	-15	com.apple.backboardd
-	78	com.apple.cloudd
0	0	com.apple.zero
`
	if got := parseLaunchctlActiveCount(out); got != 3 {
		t.Errorf("parseLaunchctlActiveCount = %d, want 3", got)
	}
	if got := parseLaunchctlActiveCount("PID\tStatus\tLabel\n"); got != 0 {
		t.Errorf("expected 0 for header-only output, got %d", got)
	}
}

func TestParseFootprintBytesAndFormat(t *testing.T) {
	summary := `
======================================================================
Summary Footprint: 1610612736 B
======================================================================
`
	if b, ok := parseFootprintBytes(summary); !ok || b != 1610612736 {
		t.Errorf("summary parse: got (%d, %v), want (1610612736, true)", b, ok)
	} else if got := formatBytes(b); got != "1.50 GB" {
		t.Errorf("formatBytes(1.5 GiB) = %q, want %q", got, "1.50 GB")
	}

	single := `launchd_sim [1234]: 64-bit	Footprint: 512 MB (4096 bytes per page)
    phys_footprint: 536870912 B
`
	if b, ok := parseFootprintBytes(single); !ok || b != 536870912 {
		t.Errorf("single-process fallback: got (%d, %v), want (536870912, true)", b, ok)
	} else if got := formatBytes(b); got != "512 MB" {
		t.Errorf("formatBytes(512 MiB) = %q, want %q", got, "512 MB")
	}

	if _, ok := parseFootprintBytes("no footprint here"); ok {
		t.Error("expected false on unparseable output")
	}
}

func TestCollectSimTree(t *testing.T) {
	udid := "11111111-2222-3333-4444-555555555555"
	otherUDID := "99999999-8888-7777-6666-555555555555"
	psOutput := strings.Join([]string{
		"  100     1   0.5  10240 /Applications/Xcode.app/Contents/Developer/Platforms/iPhoneOS.platform/Library/Developer/CoreSimulator/Profiles/Runtimes/iOS.simruntime/Contents/Resources/RuntimeRoot/sbin/launchd_sim /Users/me/Library/Developer/CoreSimulator/Devices/" + udid + "/data/var/run/launchd_bootstrap.plist",
		"  200   100   1.2  20480 /System/Library/CoreServices/SpringBoard.app/SpringBoard",
		"  201   100   0.3   5120 /usr/libexec/backboardd",
		"  300   200   2.5  30720 /Applications/MobileSafari.app/MobileSafari --flag with spaces",
		"  400     1   9.9  10240 /sbin/launchd_sim /Users/me/Library/Developer/CoreSimulator/Devices/" + otherUDID + "/data/var/run/launchd_bootstrap.plist",
		"  401   400   4.4   1024 /usr/libexec/unrelated",
	}, "\n")

	pids, cpuSum := collectSimTree(psOutput, udid)
	wantPIDs := []int{100, 200, 201, 300}
	if !reflect.DeepEqual(pids, wantPIDs) {
		t.Errorf("collectSimTree pids = %v, want %v", pids, wantPIDs)
	}
	wantCPU := 0.5 + 1.2 + 0.3 + 2.5
	if math.Abs(cpuSum-wantCPU) > 1e-9 {
		t.Errorf("collectSimTree cpuSum = %v, want %v", cpuSum, wantCPU)
	}

	if none, c := collectSimTree(psOutput, "00000000-0000-0000-0000-000000000000"); len(none) != 0 || c != 0 {
		t.Errorf("expected empty result for unknown udid, got (%v, %v)", none, c)
	}
}

func TestStatusWithAndDeviceList(t *testing.T) {
	p := Profile{Name: "iphone-18", Device: "slimulator-iphone-18"}
	if got := StatusWith(p, nil, errors.New("simctl boom")); !strings.Contains(got, "simctl boom") {
		t.Errorf("StatusWith should surface error, got %q", got)
	}
	if got := StatusWith(p, nil, nil); got != "not set up" {
		t.Errorf("StatusWith(nil, nil) = %q, want %q", got, "not set up")
	}

	list := &DeviceList{
		devices: map[string][]deviceInfo{
			"com.apple.CoreSimulator.SimRuntime.iOS-26-0": {
				{UDID: "U1", Name: "slimulator-iphone-18", State: "Booted", IsAvailable: true},
			},
		},
	}
	if got := StatusWith(p, list, nil); got != "booted" {
		t.Errorf("StatusWith booted = %q, want %q", got, "booted")
	}
}

func TestOpenSimulatorPrefersDeviceHub(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "open.log")
	script := filepath.Join(dir, "open")
	// Succeeds for Device Hub; logs every invocation.
	body := "#!/bin/sh\necho \"$@\" >> " + logPath + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	openSimulator(context.Background(), "UDID-1")
	b, _ := os.ReadFile(logPath)
	if got := strings.TrimSpace(string(b)); got != "-b com.apple.dt.Devices" {
		t.Fatalf("open calls = %q, want only Device Hub", got)
	}
}

func TestOpenSimulatorFallsBackToSimulatorApp(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "open.log")
	script := filepath.Join(dir, "open")
	// Device Hub (com.apple.dt.Devices) fails -> must fall back to Simulator.app.
	body := "#!/bin/sh\necho \"$@\" >> " + logPath + "\ncase \"$*\" in *com.apple.dt.Devices*) exit 1;; esac\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	openSimulator(context.Background(), "UDID-2")
	b, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "-a Simulator") || !strings.Contains(lines[1], "UDID-2") {
		t.Fatalf("open calls = %q, want Device Hub attempt then Simulator.app fallback", lines)
	}
}

func TestSetupPreservesOtherSimulators(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DEVELOPER_DIR", dir)
	t.Setenv("PATH", dir)
	t.Setenv("CALLS", filepath.Join(dir, "calls"))
	const script = `#!/bin/sh
echo "$*" >> "$CALLS"
case "$*" in
"simctl list runtimes -j")
  echo '{"runtimes":[{"identifier":"runtime.iOS-27-3","version":"27.3","isAvailable":true,"supportedDeviceTypes":[{"name":"iPhone 18 Pro","identifier":"type"}]}]}' ;;
"simctl list devices -j")
  echo '{"devices":{"runtime.iOS-26-0":[{"name":"slimulator-iphone-18","udid":"OLD","state":"Booted","isAvailable":true}],"runtime.iOS-27-3":[{"name":"slimulator-iphone-18","udid":"NEW","state":"Shutdown","isAvailable":true},{"name":"slimulator-iphone-18","udid":"DUP","state":"Shutdown","isAvailable":true}]}}' ;;
*) exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "xcrun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d, _, err := setup(context.Background(), Profiles[0])
	if err != nil || d.UDID != "NEW" {
		t.Fatalf("setup: %+v %v", d, err)
	}
	b, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil || string(b) != "simctl list runtimes -j\nsimctl list devices -j\n" {
		t.Fatalf("unexpected calls %q %v", b, err)
	}
}

func TestUpStartsAndWaitsWithBootstatus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DEVELOPER_DIR", dir)
	t.Setenv("PATH", dir)
	t.Setenv("CALLS", filepath.Join(dir, "calls"))
	// A pre-18.5 runtime never touches the host's persistent override store.
	const script = `#!/bin/sh
echo "$1 $2 $3 $4" >> "$CALLS"
case "$*" in
"simctl list devices -j")
  echo '{"devices":{"runtime.iOS-17-1":[{"name":"slimulator-iphone-18","udid":"TEST","state":"Shutdown","isAvailable":true}]}}' ;;
"simctl bootstatus TEST -b") exit "$BOOT_RESULT" ;;
"simctl spawn TEST /bin/sh "*) exit 0 ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "xcrun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, result := range []string{"0", "1"} {
		t.Setenv("BOOT_RESULT", result)
		id, err := Up(context.Background(), Profiles[0], Options{Headless: true})
		want := "simctl list devices -j\nsimctl bootstatus TEST -b\n"
		if result == "0" {
			if err != nil || id != "TEST" {
				t.Fatalf("up: %q %v", id, err)
			}
			want += "simctl spawn TEST /bin/sh\n"
		} else if err == nil || id != "" {
			t.Fatalf("bootstatus failure ignored: %q %v", id, err)
		}
		b, err := os.ReadFile(os.Getenv("CALLS"))
		if err != nil || string(b) != want {
			t.Fatalf("unexpected calls %q %v", b, err)
		}
		if err := os.Remove(os.Getenv("CALLS")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDisableStoreNoOpAndDirectorySymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "disabled.plist")
	labels := []string{"com.apple.test"}
	if err := writeDisableStore(path, labels, labels); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeDisableStore(path, labels, labels); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unchanged store replaced: %v", err)
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := writeDisableStore(filepath.Join(link, "disabled.plist"), nil, labels); err == nil {
		t.Fatal("wrote through directory symlink")
	}
	if !storeMatches(path, labels, labels) {
		t.Fatal("target modified")
	}
}
