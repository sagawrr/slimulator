package sh

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestOutSuccess(t *testing.T) {
	out, err := Out("sh", "-c", "printf '  hello world \\n'")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "hello world" {
		t.Fatalf("got %q, want %q", out, "hello world")
	}
}

func TestOutErrorFormatting(t *testing.T) {
	t.Run("stderr detail", func(t *testing.T) {
		_, err := Out("sh", "-c", "echo boom >&2; exit 1")
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "boom") {
			t.Errorf("error missing stderr detail: %v", err)
		}
	})

	t.Run("stdout fallback when stderr empty", func(t *testing.T) {
		out, err := Out("sh", "-c", "echo stdout-failure; exit 1")
		if err == nil {
			t.Fatal("expected error")
		}
		if out != "stdout-failure" {
			t.Errorf("got stdout %q, want stdout-failure", out)
		}
		if !strings.Contains(err.Error(), "stdout-failure") {
			t.Errorf("error missing stdout fallback: %v", err)
		}
	})

	t.Run("no trailing colon when both outputs empty", func(t *testing.T) {
		_, err := Out("false")
		if err == nil {
			t.Fatal("expected error")
		}
		if strings.HasSuffix(err.Error(), ": ") || strings.Contains(err.Error(), "false : ") {
			t.Errorf("malformed error string: %q", err.Error())
		}
	})

	t.Run("long script truncated", func(t *testing.T) {
		longArg := strings.Repeat("a", 400)
		_, err := Out("sh", "-c", "exit 1 # "+longArg)
		if err == nil {
			t.Fatal("expected error")
		}
		if len(err.Error()) > 350 {
			t.Errorf("expected truncated command in error, got len=%d: %v", len(err.Error()), err)
		}
	})
}

func TestOutTimeoutAndCancel(t *testing.T) {
	start := time.Now()
	_, err := OutTimeout(100*time.Millisecond, "sleep", "10")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("timeout took too long: %v", elapsed)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = OutContext(ctx, "sleep", "10")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
