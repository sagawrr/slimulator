package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAgentEnvelope(t *testing.T) {
	for _, args := range [][]string{{"--json", "help"}, {"help", "setup", "--json"}, {"--json", "version", "-h"}, {"--help", "up", "--json"}} {
		code, env, _ := runJSON(t, args...)
		if code != 0 || env.Command != "help" || !env.OK || !strings.Contains(env.Data.(map[string]any)["help"].(string), "usage:") {
			t.Errorf("%v: %+v", args, env)
		}
	}
	t.Setenv("SLIMULATOR_TIMEOUT", "oops")
	for _, args := range [][]string{
		{"up", "--unknown"}, {"up", "android-slim"}, {"setup", "--api=../37"}, {"setup", "ios", "--recreate"},
		{"down", "--recreate"}, {"logs", "--unknown"}, {"help", "unknown"}, {"version", "--typo"}, {"profiles", "junk"},
	} {
		code, env, _ := runJSON(t, append([]string{"--json", "-q"}, args...)...)
		if code != exitUsage || env.OK || env.Command != args[0] || env.Error == nil || env.Error.Hint == "" {
			t.Errorf("%v: %+v", args, env)
		}
	}
	t.Setenv("SLIMULATOR_OUTPUT", "json")
	if code, env, _ := runJSON(t, "up", "--help"); code != 0 || env.Command != "help" {
		t.Errorf("help with SLIMULATOR_OUTPUT: %+v", env)
	}
	raw := []string{"screenshot", "--json", "-q", "--no-color", "--", "--version"}
	p, err := parseArgs(append([]string{"--quiet", "apksim"}, raw...))
	if err != nil || p.jsonOut || !reflect.DeepEqual(p.names, raw) {
		t.Fatalf("apksim passthrough: %+v %v", p, err)
	}
}

func fakeADB(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("ANDROID_HOME", dir)
	t.Setenv("ANDROID_AVD_HOME", filepath.Join(dir, "avd"))
	t.Setenv("SLIMULATOR_TIMEOUT", "")
	t.Setenv("SLIMULATOR_OUTPUT", "")
	adb := filepath.Join(dir, "platform-tools", "adb")
	if err := os.MkdirAll(filepath.Dir(adb), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adb, []byte("#!/bin/sh\necho \"$*\" >> \"$HOME/calls\"\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "calls")
}

func TestUpIDWithoutRediscovery(t *testing.T) {
	calls := fakeADB(t, `
case "$*" in
  devices) printf "List of devices attached\nemulator-5554\tdevice\n";;
  "-s emulator-"*" shell "*sys.boot_completed*) printf "17\npackage:/system/framework/framework-res.apk\n";;
  "-s emulator-5554 emu avd name") printf "slimulator-android-slim\nOK\n";;
  *) exit 1;;
esac
`)
	for _, flags := range [][]string{{"-q"}, {"--json", "-q"}, {"--json"}, {}} {
		var out, diag bytes.Buffer
		if code := run(context.Background(), append([]string{"up", "android-slim", "--headless"}, flags...), &out, &diag); code != 0 {
			t.Fatalf("exit %d: %s %s", code, out.String(), diag.String())
		}
		if len(flags) > 0 && flags[0] == "--json" {
			env := decodeEnvelope(t, out.Bytes())
			rows := env.Data.(map[string]any)["results"].([]any)
			if !env.OK || len(rows) != 1 || rows[0].(map[string]any)["device"] != "emulator-5554" {
				t.Fatalf("%+v", env)
			}
		} else if out.String() != "emulator-5554\n" {
			t.Fatalf("stdout: %q", out.String())
		}
		if quiet := strings.Contains(strings.Join(flags, " "), "-q"); quiet != (diag.Len() == 0) {
			t.Errorf("flags %v, stderr %q", flags, diag.String())
		}
		b, err := os.ReadFile(calls)
		if err != nil || !strings.HasPrefix(string(b), "devices\n-s emulator-5554 emu avd name\n-s emulator-5554 shell ") || bytes.Count(b, []byte("\n")) != 3 {
			t.Fatalf("adb calls %s, %v", b, err)
		}
		if err := os.Remove(calls); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpDeadline(t *testing.T) {
	fakeADB(t, "exec sleep 30\n")
	code, env, _ := runJSON(t, "up", "android-slim", "--json", "--timeout=100ms")
	if code != exitTimeout || env.OK || env.Error == nil || !env.Error.Retryable || env.Error.Code != "timeout" {
		t.Fatalf("exit %d: %+v", code, env)
	}
}

func TestUnidentifiedEmulatorHint(t *testing.T) {
	fakeADB(t, `case "$*" in
  devices) printf "List of devices attached\nemulator-5554\tdevice\n";;
  "-s emulator-5554 emu avd name") echo "KO: authentication required";;
  *) exit 1;;
esac
`)
	code, env, _ := runJSON(t, "status", "android-slim", "--json")
	if code != exitRuntime || env.Error == nil || !strings.Contains(env.Error.Hint, "share HOME") || !strings.Contains(env.Error.Hint, "ANDROID_AVD_HOME") {
		t.Fatalf("exit %d: %+v", code, env)
	}
}

func TestUpWaitsForPackageManager(t *testing.T) {
	for _, ready := range []bool{true, false} {
		calls := fakeADB(t, `
case "$*" in
  devices) printf "List of devices attached\nemulator-5554\tdevice\n";;
  "-s emulator-5554 emu avd name") printf "slimulator-android-slim\nOK\n";;
  "-s emulator-5554 shell "*sys.boot_completed*"pm path android"*)
    printf "17\r\n"
    if [ -f "$HOME/polled" ] && [ "$READY" = yes ]; then
      printf "package:/system/framework/framework-res.apk\r\n"
    fi
    : > "$HOME/polled";;
  *) exit 1;;
esac
`)
		t.Setenv("READY", "no")
		deadline := "500ms"
		if ready {
			t.Setenv("READY", "yes")
			deadline = "5s"
		}
		code, env, _ := runJSON(t, "up", "android-slim", "--timeout", deadline, "--json")
		if env.OK != ready || (!ready && code != exitTimeout) {
			t.Fatalf("ready %t: exit %d, %+v", ready, code, env)
		}
		b, err := os.ReadFile(calls)
		if err != nil || (ready && bytes.Count(b, []byte("pm path android")) != 2) || bytes.Contains(b, []byte("emu kill")) || bytes.Contains(b, []byte("settings put")) {
			t.Fatalf("unexpected adb calls %s %v", b, err)
		}
	}
}

func TestLogTailAndFollow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".slimulator", "android-slim.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("x", 17000)
	for _, tc := range []struct {
		input string
		n     int
		want  []string
	}{
		{"", 50, []string{}}, {"a\n\nb\n", 2, []string{"", "b"}}, {"a\nb", 1, []string{"b"}},
		{"a\r\nb\r\n", 3, []string{"a", "b"}}, {"a\n" + long + "\nb\n", 2, []string{long, "b"}},
		{long + "\n" + long + "\n", 1, []string{long}}, {"a\n\n", 2, []string{"a", ""}},
		{"pre\n" + strings.Repeat("b", 8192), 1, []string{strings.Repeat("b", 8192)}},
	} {
		write(tc.input)
		lines, _, err := readLogTail(path, tc.n, false)
		if err != nil || !reflect.DeepEqual(lines, tc.want) {
			t.Fatalf("size %d n %d: %d lines %v", len(tc.input), tc.n, len(lines), err)
		}
	}
	write("one\ntwo\n")
	data := runData(t, "logs", "android-slim", "-n=1", "--json")
	if !reflect.DeepEqual(data["lines"], []any{"two"}) {
		t.Fatalf("tail: %+v", data)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, diag bytes.Buffer
	code := run(ctx, []string{"logs", "android-slim", "-f", "--json"}, &out, &diag)
	if code != exitCanceled || out.String() != "{\"line\":\"one\"}\n{\"line\":\"two\"}\n" {
		t.Fatalf("exit %d: %q", code, out.String())
	}
	write("one\ntwo\nt")
	initial, cursor, err := readLogTail(path, 2, true)
	if !reflect.DeepEqual(initial, []string{"two"}) {
		t.Errorf("incomplete final line: %q", initial)
	}
	if err != nil {
		t.Fatal(err)
	}
	var emitted []string
	poll := func() {
		t.Helper()
		if err := cursor.poll(context.Background(), path, func(line string) error { emitted = append(emitted, line); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	write("one\ntwo\nth")
	poll()
	write("one\ntwo\nthree\n" + long + "\n")
	poll()
	write("four\n")
	poll()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	poll()
	write("five\nsix\n")
	poll()
	if !reflect.DeepEqual(emitted, []string{"three", long, "four", "five", "six"}) {
		t.Fatalf("follow emitted %d lines", len(emitted))
	}
}

func TestMetricUnitsAndInvalidNumbers(t *testing.T) {
	for s, want := range map[string]int64{"2.5GB": 2684354560, "42 kB": 43008, "1 KB": 1024, "12B": 12} {
		if n, ok := memToBytes(s); !ok || n != want {
			t.Errorf("%q: (%d,%v)", s, n, ok)
		}
	}
	for _, s := range []string{"-1", "NaN", "Inf", "1e12", ".", "1.2.3"} {
		row := measureRow("x", "android", true, s+" MB", s+"%", "available 5 kB")
		if row["host_mem_bytes"] != nil || row["host_cpu_pct"] != nil || row["guest_mem_available_kb"] != int64(5) {
			t.Errorf("%v", row)
		}
		if _, err := json.Marshal(row); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJSONWriteFailure(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var diag bytes.Buffer
	if code := run(context.Background(), []string{"--json", "profiles"}, f, &diag); code != exitRuntime || !strings.Contains(diag.String(), "write JSON") {
		t.Fatalf("exit %d, error %q", code, diag.String())
	}
}

func TestAgentResultsInProfileOrder(t *testing.T) {
	fakeADB(t, `case "$*" in
  devices) printf "List of devices attached\nemulator-5554\tdevice\nemulator-5556\tdevice\n";;
  "-s emulator-"*" shell "*sys.boot_completed*) printf "17\npackage:/system/framework/framework-res.apk\n";;
  "-s emulator-5554 emu avd name") printf "slimulator-android-slim\nOK\n";;
  "-s emulator-5556 emu avd name") printf "slimulator-android-google\nOK\n";;
  *) exit 1;;
esac
`)
	var out, diag bytes.Buffer
	code := run(context.Background(), []string{"up", "android-google", "android", "-q"}, &out, &diag)
	if code != 0 || out.String() != "emulator-5556\nemulator-5554\n" || diag.Len() != 0 {
		t.Fatalf("exit %d, stdout %q stderr %q", code, out.String(), diag.String())
	}
	// A device can be online even if all its metric probes fail.
	t.Setenv("PATH", t.TempDir())
	data := runData(t, "measure", "android-slim", "--json")
	row := data["profiles"].([]any)[0].(map[string]any)
	if row["running"] != true {
		t.Errorf("running status lost: %v", row)
	}
}
