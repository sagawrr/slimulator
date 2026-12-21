package main

import (
	"os"
	"testing"
)

// TestAutoHeadlessReason exercises the detection table. Note that under
// `go test` stdout is not a TTY, so any case that does not match an earlier
// rule falls through to the "non-terminal stdout" reason. Every test clears
// ambient agent/CI/TERM variables first (the test runner itself may be
// running inside an AI agent shell with CLAUDECODE=1 set).
func TestAutoHeadlessReason(t *testing.T) {
	// Ambient vars to neutralise before each case.
	clear := append([]string{"SLIMULATOR_HEADLESS", "CI", "TERM"}, agentEnvVars...)

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "override 1",
			env:  map[string]string{"SLIMULATOR_HEADLESS": "1"},
			want: "SLIMULATOR_HEADLESS",
		},
		{
			name: "override true",
			env:  map[string]string{"SLIMULATOR_HEADLESS": "true"},
			want: "SLIMULATOR_HEADLESS",
		},
		{
			name: "override 0",
			env:  map[string]string{"SLIMULATOR_HEADLESS": "0"},
			want: "",
		},
		{
			name: "override false with spaces",
			env:  map[string]string{"SLIMULATOR_HEADLESS": " false "},
			want: "",
		},
		{
			name: "override 0 beats agent env",
			env:  map[string]string{"SLIMULATOR_HEADLESS": "0", "CLAUDECODE": "1", "CI": "true"},
			want: "",
		},
		{
			name: "override 1 beats agent env",
			env:  map[string]string{"SLIMULATOR_HEADLESS": "1", "CLAUDECODE": "1"},
			want: "SLIMULATOR_HEADLESS",
		},
		{
			name: "CLAUDECODE",
			env:  map[string]string{"CLAUDECODE": "1"},
			want: "AI agent",
		},
		{
			name: "CLAUDECODE=0 is ignored",
			env:  map[string]string{"CLAUDECODE": "0"},
			want: "non-terminal stdout",
		},
		{
			name: "CLAUDE_CODE_ENTRYPOINT",
			env:  map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"},
			want: "AI agent",
		},
		{
			name: "AI_AGENT generic",
			env:  map[string]string{"AI_AGENT": "claude-code_2-1-312_agent"},
			want: "AI agent",
		},
		{
			name: "AGENT=amp",
			env:  map[string]string{"AGENT": "amp"},
			want: "AI agent",
		},
		{
			name: "CODEX_SANDBOX",
			env:  map[string]string{"CODEX_SANDBOX": "seatbelt"},
			want: "AI agent",
		},
		{
			name: "CODEX_THREAD_ID",
			env:  map[string]string{"CODEX_THREAD_ID": "0199"},
			want: "AI agent",
		},
		{
			name: "CURSOR_AGENT",
			env:  map[string]string{"CURSOR_AGENT": "1"},
			want: "AI agent",
		},
		{
			name: "CURSOR_TRACE_ID",
			env:  map[string]string{"CURSOR_TRACE_ID": "abc"},
			want: "AI agent",
		},
		{
			name: "GEMINI_CLI",
			env:  map[string]string{"GEMINI_CLI": "1"},
			want: "AI agent",
		},
		{
			name: "OPENCODE_CLIENT",
			env:  map[string]string{"OPENCODE_CLIENT": "1"},
			want: "AI agent",
		},
		{
			name: "COPILOT_AGENT_SESSION_ID",
			env:  map[string]string{"COPILOT_AGENT_SESSION_ID": "x"},
			want: "AI agent",
		},
		{
			name: "COPILOT_CLI",
			env:  map[string]string{"COPILOT_CLI": "1"},
			want: "AI agent",
		},
		{
			name: "AMP_CURRENT_THREAD_ID",
			env:  map[string]string{"AMP_CURRENT_THREAD_ID": "T-1"},
			want: "AI agent",
		},
		{
			name: "WINDSURF_CASCADE_TERMINAL",
			env:  map[string]string{"WINDSURF_CASCADE_TERMINAL": "1"},
			want: "AI agent",
		},
		{
			name: "CI=true",
			env:  map[string]string{"CI": "true"},
			want: "CI",
		},
		{
			name: "CI=1",
			env:  map[string]string{"CI": "1"},
			want: "CI",
		},
		{
			name: "CI=false is ignored",
			env:  map[string]string{"CI": "false"},
			want: "non-terminal stdout",
		},
		{
			name: "CI=0 is ignored",
			env:  map[string]string{"CI": "0"},
			want: "non-terminal stdout",
		},
		{
			name: "TERM=dumb",
			env:  map[string]string{"TERM": "dumb"},
			want: "TERM=dumb",
		},
		{
			name: "agent beats CI and TERM",
			env:  map[string]string{"TERM": "dumb", "CI": "true", "GEMINI_CLI": "1"},
			want: "AI agent",
		},
		{
			name: "nothing set falls back to non-terminal stdout",
			env:  nil,
			want: "non-terminal stdout",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range clear {
				t.Setenv(k, "")
			}
			// CI is not in agentEnvVars, so ensure it is cleared above.
			t.Setenv("CI", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := autoHeadlessReason(); got != tc.want {
				t.Fatalf("autoHeadlessReason() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAutoHeadlessReasonTTYGuard documents the assumption behind the table:
// go test's stdout is never a terminal, so the fallback is always reachable.
func TestAutoHeadlessReasonTTYGuard(t *testing.T) {
	if isTTY(os.Stdout) {
		t.Skip("stdout is a TTY; fallback tests assume non-terminal stdout")
	}
}
