// Package sh holds tiny process helpers shared by the platform packages.
package sh

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	defaultWaitDelay = 3 * time.Second
	maxCmdDisplay    = 200
	maxOutDisplay    = 512
)

// Out runs a command and returns trimmed stdout. stderr (or stdout fallback)
// is folded into the error.
func Out(name string, args ...string) (string, error) {
	return OutContext(context.Background(), name, args...)
}

// OutTimeout runs a command bounded by timeout d.
func OutTimeout(d time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return OutContext(ctx, name, args...)
}

// OutContext runs a command bound to ctx and returns trimmed stdout.
func OutContext(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = defaultWaitDelay
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		out := strings.TrimSpace(so.String())
		detail := strings.TrimSpace(se.String())
		if detail == "" {
			detail = out
		}
		label := formatCmd(name, args)
		if detail != "" {
			return out, fmt.Errorf("%s: %w: %s", label, err, truncate(detail, maxOutDisplay))
		}
		return out, fmt.Errorf("%s: %w", label, err)
	}
	return strings.TrimSpace(so.String()), nil
}

func formatCmd(name string, args []string) string {
	if len(args) == 0 {
		return name
	}
	return truncate(name+" "+strings.Join(args, " "), maxCmdDisplay)
}

func truncate(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
