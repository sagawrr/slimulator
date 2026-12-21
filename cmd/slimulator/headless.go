package main

import (
	"os"
	"strings"
)

// agentEnvVars are set by AI coding agent harnesses in the shells they spawn.
// When any is present, `up` defaults to headless so agents never pop
// emulator/simulator windows. Names are cross-checked against the detection
// lists maintained by github.com/jehiah/agentdetection and
// github.com/sunsided/detect-coding-agent; only documented/observed vars are
// listed (e.g. the old AIDER_SESSION / AMP_SESSION / COPILOT_AGENT_ID entries
// were unverifiable and were replaced with the documented ones below).
var agentEnvVars = []string{
	// Generic, set by several agents (Claude Code, Copilot, OpenCode, ...)
	// and read by tools like gh.
	"AI_AGENT",
	"AGENT",

	// Claude Code
	"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_CHILD_SESSION",

	// OpenAI Codex CLI
	"CODEX_SANDBOX", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "CODEX_CI",
	"CODEX_SANDBOX_NETWORK_DISABLED",

	// Cursor agent/CLI
	"CURSOR_AGENT", "CURSOR_TRACE_ID",

	// Gemini CLI (and its Qwen Code fork)
	"GEMINI_CLI", "QWEN_CODE",

	// opencode / Kilo Code
	"OPENCODE", "OPENCODE_CLIENT", "OPENCODE_SESSION_ID", "KILO",

	// GitHub Copilot (cloud agent, CLI, VS Code)
	"COPILOT_AGENT", "COPILOT_CLI", "COPILOT_AGENT_SESSION_ID", "COPILOT_AGENT_JOB_ID",

	// Amp / Sourcegraph
	"AMP_CURRENT_THREAD_ID",

	// Others with documented markers
	"AUGMENT_AGENT",             // Augment / Auggie
	"CLINE_ACTIVE",              // Cline
	"ROO_ACTIVE",                // Roo Code
	"TRAE_AI_SHELL_ID",          // TRAE
	"CRUSH",                     // Crush
	"PI_CODING_AGENT",           // Pi
	"GOOSE_TERMINAL",            // Goose
	"ANTIGRAVITY_AGENT",         // Antigravity
	"WINDSURF_CASCADE_TERMINAL", // Windsurf Cascade
	"OZ_RUN_ID",                 // Warp agent mode
	"KIRO_AGENT_PATH",           // Kiro CLI
	"JUNIE_DATA",                // Junie
}

// agentMarkerFiles are filesystem markers used by agents that do not export a
// distinctive env var (e.g. Devin).
var agentMarkerFiles = []string{
	"/opt/.devin", // Devin
}

// agentEnvSet reports whether k is set to a truthy value. Falsy values
// ("0", "false", "no", "off", "") let a user explicitly disable a signal.
func agentEnvSet(k string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(k)))
	switch v {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// autoHeadlessReason returns why `up` should default to headless, or "" to
// show a window. SLIMULATOR_HEADLESS=1/0 overrides detection.
func autoHeadlessReason() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SLIMULATOR_HEADLESS"))) {
	case "1", "true", "yes", "on":
		return "SLIMULATOR_HEADLESS"
	case "0", "false", "no", "off":
		return ""
	}
	for _, k := range agentEnvVars {
		if agentEnvSet(k) {
			return "AI agent"
		}
	}
	for _, path := range agentMarkerFiles {
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() {
			return "AI agent"
		}
	}
	if agentEnvSet("CI") {
		return "CI"
	}
	if strings.TrimSpace(os.Getenv("TERM")) == "dumb" {
		return "TERM=dumb"
	}
	if !isTTY(os.Stdout) {
		return "non-terminal stdout"
	}
	return ""
}
