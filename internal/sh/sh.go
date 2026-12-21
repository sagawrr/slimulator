// Package sh holds tiny process helpers shared by the platform packages.
package sh

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultWaitDelay = 3 * time.Second
	maxCmdDisplay    = 200
	maxOutDisplay    = 512
)

type progressKey struct{}

type progressWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.w.Write(b)
}

// WithProgress routes concurrent platform diagnostics to a command-local writer.
func WithProgress(ctx context.Context, w io.Writer) context.Context {
	return context.WithValue(ctx, progressKey{}, &progressWriter{w: w})
}

func Progress(ctx context.Context) io.Writer {
	if w, ok := ctx.Value(progressKey{}).(io.Writer); ok {
		return w
	}
	return os.Stderr
}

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
		if ctx.Err() != nil {
			err = ctx.Err()
		}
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
