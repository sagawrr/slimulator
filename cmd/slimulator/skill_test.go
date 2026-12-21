package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sagawrr/slimulator/skills"
)

func chdirTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	return dir
}

func runJSON(t *testing.T, args ...string) (int, envelope, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := run(context.Background(), args, &out, &errBuf)
	env := decodeEnvelope(t, out.Bytes())
	return code, env, errBuf.String()
}

func TestSkillGuide(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run(context.Background(), []string{"skill"}, &out, &errBuf); code != 0 {
		t.Fatalf("skill exit %d: %s", code, errBuf.String())
	}
	if out.Len() == 0 {
		t.Fatal("skill printed nothing")
	}
	if out.String() != skills.SlimulatorGuide {
		t.Error("skill output does not match embedded guide.md")
	}
	for _, want := range []string{"android-slim", "iphone-18", "--json", "apksim", "$SERIAL", "$UDID", "Troubleshooting"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("guide missing %q", want)
		}
	}

	out.Reset()
	errBuf.Reset()
	if code := run(context.Background(), []string{"skill", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("skill --json exit %d: %s", code, errBuf.String())
	}
	env := decodeEnvelope(t, out.Bytes())
	if !env.OK || env.Command != "skill" {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	data, _ := env.Data.(map[string]any)
	if g, _ := data["guide"].(string); g != skills.SlimulatorGuide || g == "" {
		t.Error("json data.guide missing or mismatched")
	}
	if v, _ := data["version"].(string); v == "" {
		t.Error("json data.version empty")
	}
}

func TestSkillSetupProject(t *testing.T) {
	dir := chdirTemp(t)
	for i := 0; i < 2; i++ { // idempotent
		code, env, stderr := runJSON(t, "skill", "setup", "--project", "--json")
		if code != 0 || !env.OK {
			t.Fatalf("run %d: exit %d env %+v stderr %s", i, code, env, stderr)
		}
	}
	data := runData(t, "skill", "setup", "--project", "--json")
	if data["scope"] != "project" {
		t.Errorf("scope = %v", data["scope"])
	}
	installed, _ := data["installed"].([]any)
	if len(installed) != 2 {
		t.Fatalf("installed = %v, want 2", data["installed"])
	}
	for _, rel := range []string{".claude/skills/slimulator/SKILL.md", ".agents/skills/slimulator/SKILL.md"} {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		s := string(b)
		for _, want := range []string{
			"name: slimulator",
			"slimulator-stub:",
			`<!-- Installed by "slimulator skill setup". Remove it with "slimulator skill remove". -->`,
			"`slimulator skill`",
			"`slimulator status --json`",
			"`slimulator help`",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("%s missing %q", rel, want)
			}
		}
		if s != skills.SlimulatorStub {
			t.Errorf("%s differs from embedded stub", rel)
		}
	}
}

func runData(t *testing.T, args ...string) map[string]any {
	t.Helper()
	code, env, stderr := runJSON(t, args...)
	if code != 0 || !env.OK {
		t.Fatalf("%v: exit %d env %+v stderr %s", args, code, env, stderr)
	}
	data, _ := env.Data.(map[string]any)
	return data
}

func TestSkillSetupAgentFilter(t *testing.T) {
	dir := chdirTemp(t)
	data := runData(t, "skill", "setup", "--project", "--agent", "claude-code", "--json")
	installed, _ := data["installed"].([]any)
	if len(installed) != 1 || !strings.Contains(installed[0].(string), ".claude") {
		t.Fatalf("installed = %v, want only .claude", data["installed"])
	}
	if _, err := os.Stat(filepath.Join(dir, ".agents")); !os.IsNotExist(err) {
		t.Errorf(".agents should not exist, stat err = %v", err)
	}

	// Non-claude agent installs only the shared .agents target.
	dir2 := chdirTemp(t)
	data = runData(t, "skill", "setup", "--project", "--agent", "codex,cursor", "--json")
	installed, _ = data["installed"].([]any)
	if len(installed) != 1 || !strings.Contains(installed[0].(string), ".agents") {
		t.Fatalf("installed = %v, want only .agents", data["installed"])
	}
	if _, err := os.Stat(filepath.Join(dir2, ".claude")); !os.IsNotExist(err) {
		t.Errorf(".claude should not exist, stat err = %v", err)
	}

	// Unknown agent is a usage error (exit 2).
	code, env, _ := runJSON(t, "skill", "setup", "--project", "--agent", "bogus", "--json")
	if code != exitUsage || env.OK || env.Error == nil || env.Error.Code != "usage_error" {
		t.Fatalf("unknown agent: exit %d env %+v", code, env)
	}
	for _, a := range []string{"claude-code", "codex", "cursor", "gemini", "copilot", "opencode", "agents"} {
		if !strings.Contains(env.Error.Message, a) {
			t.Errorf("usage error missing valid agent %q: %s", a, env.Error.Message)
		}
	}
}

func TestSkillUserScope(t *testing.T) {
	chdirTemp(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	// No ~/.claude: only the shared ~/.agents target is installed.
	data := runData(t, "skill", "setup", "--json")
	if data["scope"] != "user" {
		t.Errorf("scope = %v", data["scope"])
	}
	installed, _ := data["installed"].([]any)
	if len(installed) != 1 || installed[0] != filepath.Join(home, ".agents", "skills", "slimulator", "SKILL.md") {
		t.Fatalf("installed = %v", data["installed"])
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Errorf("~/.claude should not be created by default, err = %v", err)
	}

	// When ~/.claude exists, both targets are installed.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	data = runData(t, "skill", "setup", "--json")
	installed, _ = data["installed"].([]any)
	if len(installed) != 2 {
		t.Fatalf("installed = %v, want 2", data["installed"])
	}
	for _, p := range installed {
		if !strings.HasPrefix(p.(string), home) {
			t.Errorf("path %q not under HOME %q", p, home)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "slimulator", "SKILL.md")); err != nil {
		t.Errorf("~/.claude stub missing: %v", err)
	}

	// --agent claude-code creates ~/.claude even when it does not exist.
	home2 := t.TempDir()
	t.Setenv("HOME", home2)
	data = runData(t, "skill", "setup", "--agent", "claude-code", "--json")
	installed, _ = data["installed"].([]any)
	if len(installed) != 1 || !strings.Contains(installed[0].(string), ".claude") {
		t.Fatalf("installed = %v", data["installed"])
	}
}

func TestSkillRemove(t *testing.T) {
	dir := chdirTemp(t)
	runData(t, "skill", "setup", "--project", "--json")

	// Customize the .claude file so it no longer carries the stub marker.
	custom := filepath.Join(dir, ".claude", "skills", "slimulator", "SKILL.md")
	if err := os.WriteFile(custom, []byte("# my own skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data := runData(t, "skill", "remove", "--project", "--json")
	removed, _ := data["removed"].([]any)
	skipped, _ := data["skipped"].([]any)
	if len(removed) != 1 || !strings.Contains(removed[0].(string), ".agents") {
		t.Errorf("removed = %v, want .agents stub", data["removed"])
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0].(string), ".claude") {
		t.Errorf("skipped = %v, want customized .claude file", data["skipped"])
	}
	if b, err := os.ReadFile(custom); err != nil || string(b) != "# my own skill\n" {
		t.Errorf("customized file was modified: %q %v", b, err)
	}
	// The empty slimulator/ dir under .agents is removed too.
	if _, err := os.Stat(filepath.Join(dir, ".agents", "skills", "slimulator")); !os.IsNotExist(err) {
		t.Errorf(".agents/skills/slimulator dir still exists: %v", err)
	}
	// Second remove is a no-op.
	data = runData(t, "skill", "remove", "--project", "--json")
	if r, _ := data["removed"].([]any); len(r) != 0 {
		t.Errorf("second remove removed = %v", data["removed"])
	}
}

func TestSkillStatus(t *testing.T) {
	dir := chdirTemp(t)
	data := runData(t, "skill", "status", "--project", "--json")
	targets, _ := data["targets"].([]any)
	if len(targets) != 2 {
		t.Fatalf("targets = %v, want 2", data["targets"])
	}
	for _, raw := range targets {
		row := raw.(map[string]any)
		if row["installed"] != false || row["current"] != false {
			t.Errorf("before setup: %v", row)
		}
	}

	runData(t, "skill", "setup", "--project", "--json")
	data = runData(t, "skill", "status", "--project", "--json")
	targets, _ = data["targets"].([]any)
	for _, raw := range targets {
		row := raw.(map[string]any)
		if row["installed"] != true || row["current"] != true {
			t.Errorf("after setup: %v", row)
		}
	}

	// Stale/customized content: installed but not current.
	stale := filepath.Join(dir, ".claude", "skills", "slimulator", "SKILL.md")
	if err := os.WriteFile(stale, []byte("slimulator-stub: old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data = runData(t, "skill", "status", "--project", "--json")
	targets, _ = data["targets"].([]any)
	row := targets[0].(map[string]any)
	if row["installed"] != true || row["current"] != false {
		t.Errorf("stale target: %v", row)
	}
}

func TestSkillUnknownSubcommand(t *testing.T) {
	chdirTemp(t)
	code, env, _ := runJSON(t, "skill", "frobnicate", "--json")
	if code != exitUsage || env.OK || env.Error == nil || env.Error.Code != "usage_error" {
		t.Fatalf("exit %d env %+v", code, env)
	}
	for _, want := range []string{"setup", "remove", "status"} {
		if !strings.Contains(env.Error.Message, want) {
			t.Errorf("usage error missing %q: %s", want, env.Error.Message)
		}
	}
}

func TestSkillHelpEntry(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run(context.Background(), []string{"help", "skill"}, &out, &errBuf); code != 0 {
		t.Fatalf("help skill exit %d", code)
	}
	for _, want := range []string{"usage: slimulator skill", "setup", "remove", "status", "--project", "--agent"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help skill missing %q", want)
		}
	}
}

func TestRepoSkillContainsGuide(t *testing.T) {
	if !strings.Contains(skills.Slimulator, skills.SlimulatorGuide) {
		t.Fatal("skills/slimulator/SKILL.md does not contain skills/slimulator/guide.md verbatim")
	}
	if strings.Contains(skills.Slimulator, "slimulator-stub") {
		t.Error("repo SKILL.md must not carry the stub marker")
	}
	if !strings.Contains(skills.Slimulator, "license: MIT") {
		t.Error("repo SKILL.md missing license: MIT")
	}
	// Read from disk too, so a stale embed cannot hide drift.
	disk, err := os.ReadFile(filepath.Join("..", "..", "skills", "slimulator", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile(filepath.Join("..", "..", "skills", "slimulator", "guide.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(disk, guide) {
		t.Error("on-disk SKILL.md does not contain guide.md verbatim")
	}
}

func parseFrontmatter(t *testing.T, s string) map[string]string {
	t.Helper()
	if !strings.HasPrefix(s, "---\n") {
		t.Fatal("missing frontmatter start")
	}
	rest := s[len("---\n"):]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		t.Fatal("missing frontmatter end")
	}
	fm := map[string]string{}
	for _, line := range strings.Split(rest[:end], "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, " ") {
			fm[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return fm
}

func TestStubFrontmatter(t *testing.T) {
	fm := parseFrontmatter(t, skills.SlimulatorStub)
	if fm["name"] != "slimulator" {
		t.Errorf("stub name = %q", fm["name"])
	}
	desc := fm["description"]
	if desc == "" || len(desc) > 1024 {
		t.Errorf("stub description length = %d, want 1..1024", len(desc))
	}
	for _, kw := range []string{
		"Android emulator", "iOS simulator", "iPhone", "APK", "apksim",
		"boot", "stop", "headless", "screenshot", "install an app",
		"logcat", "memory", "CPU", "CI",
		"android-slim", "android-google", "iphone-18", "iphone-duo",
	} {
		if !strings.Contains(desc, kw) {
			t.Errorf("stub description missing %q", kw)
		}
	}
	if !strings.Contains(skills.SlimulatorStub, `slimulator-stub: "1"`) {
		t.Error("stub missing metadata slimulator-stub: \"1\"")
	}
	// Repo skill has the same name and description, without the stub metadata.
	repo := parseFrontmatter(t, skills.Slimulator)
	if repo["name"] != fm["name"] {
		t.Errorf("repo name = %q, stub name = %q", repo["name"], fm["name"])
	}
	if repo["description"] != desc {
		t.Error("repo description differs from stub description")
	}
	if repo["license"] != "MIT" {
		t.Errorf("repo license = %q", repo["license"])
	}
	// name matches the directory the skill lives in.
	for _, p := range []string{
		filepath.Join("..", "..", "skills", "slimulator", "SKILL.md"),
		filepath.Join("..", "..", "skills", "slimulator", "stub.md"),
	} {
		if filepath.Base(filepath.Dir(p)) != fm["name"] {
			t.Errorf("%s: dir %q != skill name %q", p, filepath.Base(filepath.Dir(p)), fm["name"])
		}
	}
}

func TestSkillPreservesUserFilesAndLinks(t *testing.T) {
	dir := chdirTemp(t)
	target := filepath.Join(dir, ".agents", "skills", "slimulator", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	custom := skills.SlimulatorStub + "\n# local changes\n"
	if err := os.WriteFile(target, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	checkSkipped := func() {
		t.Helper()
		for _, sub := range []string{"setup", "remove"} {
			data := runData(t, "skill", sub, "--project", "--agent=codex", "--json")
			if skipped, _ := data["skipped"].([]any); len(skipped) != 1 {
				t.Fatalf("%s: %+v", sub, data)
			}
		}
		if b, err := os.ReadFile(target); err != nil || string(b) != custom {
			t.Fatalf("modified file: %q, %v", b, err)
		}
	}
	checkSkipped()
	other := filepath.Join(dir, "other")
	if err := os.Rename(target, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, target); err != nil {
		t.Fatal(err)
	}
	checkSkipped()
	external := t.TempDir()
	if err := os.Symlink(external, filepath.Join(dir, ".claude")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runJSON(t, "init", "--project", "--agent=claude-code", "--json"); code == 0 {
		t.Fatal("init followed a project directory symlink")
	}
	if entries, err := os.ReadDir(external); err != nil || len(entries) != 0 {
		t.Fatalf("external directory changed: %v %v", entries, err)
	}
}
