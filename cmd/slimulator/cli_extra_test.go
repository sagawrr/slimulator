package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func decodeEnvelope(t *testing.T, b []byte) envelope {
	t.Helper()
	var env envelope
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatalf("invalid JSON envelope: %v\n%s", err, b)
	}
	if env.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", env.SchemaVersion)
	}
	return env
}

func TestGlobalFlagsAnywhere(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "status"},
		{"status", "--json"},
		{"status", "--json", "android-slim"},
		{"-q", "up", "android-slim"},
		{"up", "android-slim", "-q"},
	} {
		p, err := parseArgs(args)
		if err != nil {
			t.Fatalf("parseArgs(%v): %v", args, err)
		}
		if args[0] == "--json" || args[1] == "--json" || (len(args) > 2 && args[2] == "--json") {
			if !p.jsonOut {
				t.Errorf("parseArgs(%v): jsonOut not set", args)
			}
		}
		if strings.Contains(strings.Join(args, " "), "-q") && !p.quiet {
			t.Errorf("parseArgs(%v): quiet not set", args)
		}
	}
}

func TestNewFlagsAndCommands(t *testing.T) {
	p, err := parseArgs([]string{"up", "android-slim", "--timeout", "90s"})
	if err != nil || p.timeout != 90*time.Second {
		t.Fatalf("timeout: %+v %v", p, err)
	}
	if _, err := parseArgs([]string{"up", "--timeout", "nope"}); err == nil {
		t.Error("invalid --timeout accepted")
	}
	if _, err := parseArgs([]string{"down", "--timeout", "5s"}); err == nil {
		t.Error("--timeout accepted on down")
	}
	p, err = parseArgs([]string{"logs", "android-slim", "-n", "20", "-f"})
	if err != nil || p.logLines != 20 || !p.follow {
		t.Fatalf("logs: %+v %v", p, err)
	}
	if _, err := parseArgs([]string{"logs", "android-slim", "-n", "0"}); err == nil {
		t.Error("-n 0 accepted")
	}
	p, err = parseArgs([]string{"init", "--project"})
	if err != nil || !p.project {
		t.Fatalf("init: %+v %v", p, err)
	}
	if _, err := parseArgs([]string{"init", "extra"}); err == nil {
		t.Error("init accepted an argument")
	}
	if p, err := parseArgs([]string{"version"}); err != nil || p.cmd != "version" {
		t.Errorf("version: %+v %v", p, err)
	}
	if p, err := parseArgs([]string{"--version"}); err != nil || p.cmd != "version" {
		t.Errorf("--version: %+v %v", p, err)
	}
}

func TestHelpAndHints(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run(context.Background(), []string{"help", "up"}, &out, &errBuf); code != 0 {
		t.Fatalf("help up exit %d", code)
	}
	for _, want := range []string{"usage: slimulator up", "--timeout", "examples:", "iOS categories:"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help up missing %q", want)
		}
	}
	out.Reset()
	errBuf.Reset()
	if code := run(context.Background(), []string{"up", "--help"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "usage: slimulator up") {
		t.Errorf("up --help: exit %d, out %q", code, out.String())
	}
	// did-you-mean for commands
	out.Reset()
	errBuf.Reset()
	if code := run(context.Background(), []string{"bak"}, &out, &errBuf); code != 2 {
		t.Fatalf("bak exit %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), `did you mean "bake"`) {
		t.Errorf("stderr = %q, want did-you-mean hint", errBuf.String())
	}
	// valid flags listed for unknown flag
	errBuf.Reset()
	if code := run(context.Background(), []string{"up", "--nope"}, &out, &errBuf); code != 2 {
		t.Fatalf("bad flag exit %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), "valid:") || !strings.Contains(errBuf.String(), "--timeout") {
		t.Errorf("stderr = %q, want valid flags list", errBuf.String())
	}
	// unknown help topic
	errBuf.Reset()
	if code := run(context.Background(), []string{"help", "nope"}, &out, &errBuf); code != 2 {
		t.Errorf("help nope exit %d, want 2", code)
	}
}

func TestJSONOutputs(t *testing.T) {
	// version --json
	var out, errBuf bytes.Buffer
	if code := run(context.Background(), []string{"version", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("version exit %d: %s", code, errBuf.String())
	}
	env := decodeEnvelope(t, out.Bytes())
	if !env.OK || env.Command != "version" || env.Error != nil {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	// profiles --json
	out.Reset()
	if code := run(context.Background(), []string{"--json", "profiles"}, &out, &errBuf); code != 0 {
		t.Fatalf("profiles exit %d", code)
	}
	env = decodeEnvelope(t, out.Bytes())
	data, _ := env.Data.(map[string]any)
	profs, _ := data["profiles"].([]any)
	if len(profs) != 4 {
		t.Fatalf("profiles len = %d, want 4", len(profs))
	}
	// usage error in JSON mode: stdout gets exactly one JSON document, exit 2
	out.Reset()
	if code := run(context.Background(), []string{"up", "--bogus", "--json"}, &out, &errBuf); code != 2 {
		t.Fatalf("json usage error exit %d, want 2", code)
	}
	env = decodeEnvelope(t, out.Bytes())
	if env.OK || env.Error == nil || env.Error.Code != "usage_error" || env.Error.ExitCode != 2 {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
}

func TestMeasureRowParsing(t *testing.T) {
	row := measureRow("android-slim", "android", true, "2.25 GB", "4.5%", "total 988940 kB, available 317428 kB")
	if row["host_mem_bytes"].(int64) != int64(2.25*(1<<30)) {
		t.Errorf("host_mem_bytes = %v", row["host_mem_bytes"])
	}
	if row["host_cpu_pct"].(float64) != 4.5 {
		t.Errorf("host_cpu_pct = %v", row["host_cpu_pct"])
	}
	if row["guest_mem_total_kb"].(int64) != 988940 || row["guest_mem_available_kb"].(int64) != 317428 {
		t.Errorf("guest mem = %v / %v", row["guest_mem_total_kb"], row["guest_mem_available_kb"])
	}
	row = measureRow("iphone-18", "ios", true, "672 MB", "1.2%", "49 active jobs, 254 disabled")
	if row["launchd_active"].(int) != 49 || row["launchd_disabled"].(int) != 254 {
		t.Errorf("launchd = %v / %v", row["launchd_active"], row["launchd_disabled"])
	}
	row = measureRow("x", "ios", false, "", "", "")
	if row["running"].(bool) {
		t.Error("not-running row has running=true")
	}
	if _, ok := row["host_mem_bytes"]; ok {
		t.Error("not-running row has host_mem_bytes")
	}
}

func TestInitProjectInstallsSkill(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(old) }()
	var out, errBuf bytes.Buffer
	if code := run(context.Background(), []string{"init", "--project", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("init exit %d: %s", code, errBuf.String())
	}
	env := decodeEnvelope(t, out.Bytes())
	if !env.OK {
		t.Fatalf("init envelope: %+v", env)
	}
	data, _ := env.Data.(map[string]any)
	if data["scope"] != "project" {
		t.Errorf("scope = %v, want project", data["scope"])
	}
	installed, _ := data["installed"].([]any)
	if len(installed) != 2 {
		t.Errorf("installed = %v, want 2 paths", data["installed"])
	}
	for _, rel := range []string{".claude/skills/slimulator/SKILL.md", ".agents/skills/slimulator/SKILL.md"} {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Errorf("%s not installed: %v", rel, err)
			continue
		}
		s := string(b)
		if !strings.Contains(s, "name: slimulator") {
			t.Errorf("%s missing skill frontmatter", rel)
		}
		if !strings.Contains(s, "slimulator-stub:") {
			t.Errorf("%s missing stub marker", rel)
		}
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		err  error
		code string
		exit int
	}{
		{context.DeadlineExceeded, "timeout", exitTimeout},
		{context.Canceled, "canceled", exitCanceled},
		{usageError{"bad"}, "usage_error", exitUsage},
		{os.ErrNotExist, "runtime_error", exitRuntime},
	}
	for _, c := range cases {
		ae := classifyError(c.err)
		if ae.Code != c.code || ae.ExitCode != c.exit {
			t.Errorf("classifyError(%v) = %s/%d, want %s/%d", c.err, ae.Code, ae.ExitCode, c.code, c.exit)
		}
	}
	if ae := classifyError(usageError{"x"}); !strings.Contains(ae.Message, "x") {
		t.Error("message lost")
	}
}
