package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sagawrr/slimulator/skills"
)

var validAgents = []string{"claude-code", "codex", "cursor", "gemini", "copilot", "opencode", "agents"}

type skillTarget struct {
	Path string
	base string
}

// runSkill handles `slimulator skill [setup|remove|status]` and `slimulator init`
// (alias for `skill setup`).
func runSkill(ctx context.Context, p parsedArgs, stdout io.Writer, isInit bool) (any, []error) {
	_ = ctx
	if isInit {
		return skillSetup(p, stdout)
	}
	sub := ""
	if len(p.names) > 0 {
		sub = p.names[0]
	}
	switch sub {
	case "":
		return skillGuide(p, stdout)
	case "setup":
		if len(p.names) > 1 {
			return nil, []error{usagef("skill setup does not accept arguments")}
		}
		return skillSetup(p, stdout)
	case "remove":
		if len(p.names) > 1 {
			return nil, []error{usagef("skill remove does not accept arguments")}
		}
		return skillRemove(p, stdout)
	case "status":
		if len(p.names) > 1 {
			return nil, []error{usagef("skill status does not accept arguments")}
		}
		return skillStatus(p, stdout)
	default:
		return nil, []error{usagef("unknown skill subcommand %q (have: setup, remove, status)", sub)}
	}
}

func skillGuide(p parsedArgs, stdout io.Writer) (any, []error) {
	guide := skills.SlimulatorGuide
	if !p.jsonOut && !p.quiet {
		fmt.Fprint(stdout, guide)
	}
	return map[string]any{"version": versionInfo().Version, "guide": guide}, nil
}

// parseAgents maps --agent ids to whether .claude and .agents targets are wanted.
func parseAgents(agents []string) (wantClaude, wantShared bool, err error) {
	if len(agents) == 0 {
		return true, true, nil
	}
	for _, a := range agents {
		switch a {
		case "claude-code":
			wantClaude = true
		case "codex", "cursor", "gemini", "copilot", "opencode", "agents":
			wantShared = true
		default:
			return false, false, usagef("unknown agent %q (valid: %s)", a, strings.Join(validAgents, ", "))
		}
	}
	return wantClaude, wantShared, nil
}

// skillTargets resolves the SKILL.md paths for the requested scope and agents.
func skillTargets(p parsedArgs) ([]skillTarget, string, error) {
	wantClaude, wantShared, err := parseAgents(p.agents)
	if err != nil {
		return nil, "", err
	}
	explicit := len(p.agents) > 0
	scope := "user"
	var base string
	if p.project {
		scope = "project"
		base = "."
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, "", fmt.Errorf("cannot locate home directory: %w", err)
		}
		base = filepath.Clean(home)
	}

	includeClaude := wantClaude && (explicit || p.project)
	if !explicit && !p.project {
		if info, err := os.Stat(filepath.Join(base, ".claude")); err == nil && info.IsDir() {
			includeClaude = true
		}
	}

	var targets []skillTarget
	if includeClaude {
		targets = append(targets, skillTarget{
			base: base, Path: filepath.Join(base, ".claude", "skills", "slimulator", "SKILL.md"),
		})
	}
	if wantShared {
		targets = append(targets, skillTarget{
			base: base, Path: filepath.Join(base, ".agents", "skills", "slimulator", "SKILL.md"),
		})
	}
	return targets, scope, nil
}

// inspect treats anything except the exact bundled stub as user-owned.
// Check each directory below the scope root before following a project path.
func (t skillTarget) inspect() (skillTargetStatus, error) {
	row := skillTargetStatus{Path: t.Path}
	rel, err := filepath.Rel(t.base, filepath.Dir(t.Path))
	if err != nil {
		return row, err
	}
	dir := t.base
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return row, nil
		}
		if err != nil {
			return row, err
		}
		if !info.IsDir() {
			return row, fmt.Errorf("refusing skill path through symlink or non-directory %s", dir)
		}
	}
	info, err := os.Lstat(t.Path)
	if os.IsNotExist(err) {
		return row, nil
	}
	if err != nil {
		return row, err
	}
	row.Installed = true
	if info.Mode().IsRegular() && info.Size() == int64(len(skills.SlimulatorStub)) {
		b, err := os.ReadFile(t.Path)
		if err != nil {
			return row, err
		}
		row.Current = string(b) == skills.SlimulatorStub
	}
	return row, nil
}

func (t skillTarget) install() error {
	if err := os.MkdirAll(filepath.Dir(t.Path), 0o755); err != nil {
		return err
	}
	// An intervening install or a newly created link must never be truncated.
	f, err := os.OpenFile(t.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(skills.SlimulatorStub)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(t.Path)
	}
	return err
}

func skillSetup(p parsedArgs, stdout io.Writer) (any, []error) {
	targets, scope, err := skillTargets(p)
	if err != nil {
		return nil, []error{err}
	}
	installed := []string{}
	skipped := []string{}
	var errs []error
	for _, t := range targets {
		row, err := t.inspect()
		if err == nil && row.Installed && !row.Current {
			skipped = append(skipped, t.Path)
			continue
		}
		if err == nil && !row.Current {
			err = t.install()
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("install skill: %w", err))
			continue
		}
		installed = append(installed, t.Path)
	}
	if !p.jsonOut && !p.quiet {
		for _, path := range installed {
			fmt.Fprintf(stdout, "installed %s\n", path)
		}
		for _, path := range skipped {
			fmt.Fprintf(stdout, "skipped %s (existing file left unchanged)\n", path)
		}
		if len(installed) > 0 {
			fmt.Fprintln(stdout, "done: AI coding agents (Claude Code, Codex, Cursor, Gemini CLI, Copilot, opencode, ...) will discover slimulator; restart a running agent to pick it up")
		}
	}
	return map[string]any{"installed": installed, "scope": scope, "skipped": skipped}, errs
}

func skillRemove(p parsedArgs, stdout io.Writer) (any, []error) {
	targets, _, err := skillTargets(p)
	if err != nil {
		return nil, []error{err}
	}
	removed := []string{}
	skipped := []string{}
	var errs []error
	for _, t := range targets {
		row, err := t.inspect()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !row.Installed {
			continue
		}
		if !row.Current {
			skipped = append(skipped, t.Path)
			continue
		}
		if err := os.Remove(t.Path); err != nil {
			errs = append(errs, err)
			continue
		}
		_ = os.Remove(filepath.Dir(t.Path)) // removes the dir only when empty
		removed = append(removed, t.Path)
	}
	if !p.jsonOut && !p.quiet {
		for _, path := range removed {
			fmt.Fprintf(stdout, "removed %s\n", path)
		}
		for _, path := range skipped {
			fmt.Fprintf(stdout, "skipped %s (not a slimulator stub; left unchanged)\n", path)
		}
	}
	return map[string]any{"removed": removed, "skipped": skipped}, errs
}

type skillTargetStatus struct {
	Path      string `json:"path"`
	Installed bool   `json:"installed"`
	Current   bool   `json:"current"`
}

func skillStatus(p parsedArgs, stdout io.Writer) (any, []error) {
	targets, _, err := skillTargets(p)
	if err != nil {
		return nil, []error{err}
	}
	var errs []error
	rows := make([]skillTargetStatus, 0, len(targets))
	for _, t := range targets {
		row, err := t.inspect()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rows = append(rows, row)
	}
	if !p.jsonOut && !p.quiet {
		for _, r := range rows {
			switch {
			case !r.Installed:
				fmt.Fprintf(stdout, "missing   %s\n", r.Path)
			case r.Current:
				fmt.Fprintf(stdout, "installed %s (current)\n", r.Path)
			default:
				fmt.Fprintf(stdout, "installed %s (customized or outdated)\n", r.Path)
			}
		}
	}
	return map[string]any{"targets": rows}, errs
}
