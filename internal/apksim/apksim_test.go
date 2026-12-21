package apksim

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArgs(t *testing.T) {
	dir := t.TempDir()
	validAPK := filepath.Join(dir, "app.apk")
	if err := os.WriteFile(validAPK, []byte("apk"), 0o644); err != nil {
		t.Fatal(err)
	}
	upperAPK := filepath.Join(dir, "APP.APK")
	if err := os.WriteFile(upperAPK, []byte("apk"), 0o644); err != nil {
		t.Fatal(err)
	}
	apkDir := filepath.Join(dir, "foo.apk")
	if err := os.Mkdir(apkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	missingAPK := filepath.Join(dir, "missing.apk")

	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
			want string
		}{
			{"nil", nil, "an .apk path or subcommand is required"},
			{"empty", []string{}, "an .apk path or subcommand is required"},
			{"flag_only", []string{"--headless"}, "an .apk path or subcommand is required"},
			{"value_flag_only", []string{"--profile", "foo.apk"}, "an .apk path or subcommand is required"},
			{"dangling_value_flag", []string{"--profile"}, "an .apk path or subcommand is required"},
			{"only_after_double_dash", []string{"--headless", "--", validAPK}, "an .apk path or subcommand is required"},
			{"missing_apk", []string{missingAPK}, "no such file"},
			{"directory_apk", []string{apkDir}, "is a directory"},
			{"subcommand_missing_apk", []string{"install", missingAPK}, "no such file"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := Args(tc.args)
				if err == nil {
					t.Fatalf("Args(%v): expected error, got nil", tc.args)
				}
				if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
					t.Fatalf("Args(%v): error %q does not contain %q", tc.args, err.Error(), tc.want)
				}
			})
		}
	})

	t.Run("valid", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
		}{
			{"apk_only", []string{validAPK}},
			{"apk_uppercase", []string{upperAPK}},
			{"apk_with_flags_and_intent_extras", []string{validAPK, "--headless", "--timeout", "30", "--", "--es", "key", missingAPK}},
			{"value_flag_apk_name", []string{"--profile", "missing.apk", validAPK}},
			{"value_flag_equals_apk_name", []string{"--profile=missing.apk", validAPK}},
			{"short_value_flag_apk_name", []string{"-p", "missing.apk", "-o", "out.apk", validAPK}},
			{"help_long", []string{"--help"}},
			{"help_short", []string{"-h"}},
			{"version_long", []string{"--version"}},
			{"version_short", []string{"-V"}},
			{"help_with_missing_apk", []string{missingAPK, "--help"}},
			{"subcommand_help", []string{"help", "screenshot"}},
			{"subcommand_profiles", []string{"profiles"}},
			{"subcommand_version", []string{"version"}},
			{"subcommand_screenshot", []string{"screenshot", "out.png"}},
			{"subcommand_run", []string{"run", "com.example.app"}},
			{"subcommand_ctl", []string{"ctl", "status"}},
			{"subcommand_install_valid_apk", []string{"install", validAPK}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := Args(tc.args)
				if err != nil {
					t.Fatalf("Args(%v): unexpected error: %v", tc.args, err)
				}
				if len(got) != len(tc.args) {
					t.Fatalf("Args(%v): got %v", tc.args, got)
				}
			})
		}
	})
}

func TestBinaryFallbackChecksExecutable(t *testing.T) {
	home := t.TempDir()
	emptyPath := t.TempDir()
	t.Setenv("PATH", emptyPath)
	t.Setenv("HOME", home)

	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(binDir, "android")

	// Missing file -> empty
	if got := Binary(); got != "" {
		t.Fatalf("expected empty Binary(), got %q", got)
	}

	// Directory named android -> skipped
	if err := os.Mkdir(fallback, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Binary(); got != "" {
		t.Fatalf("expected directory to be skipped, got %q", got)
	}
	if err := os.Remove(fallback); err != nil {
		t.Fatal(err)
	}

	// Non-executable regular file -> skipped
	if err := os.WriteFile(fallback, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Binary(); got != "" {
		t.Fatalf("expected non-executable file to be skipped, got %q", got)
	}

	// Executable regular file -> returned
	if err := os.Chmod(fallback, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Binary(); got != fallback {
		t.Fatalf("expected %q, got %q", fallback, got)
	}
}

func writeFakeAndroid(t *testing.T, script string) string {
	t.Helper()
	binDir := t.TempDir()
	p := filepath.Join(binDir, "android")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("HOME", t.TempDir())
	return p
}

func TestDoctor(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		probs := Doctor()
		if len(probs) != 1 || !strings.Contains(probs[0], "not found") {
			t.Fatalf("expected missing problem, got %v", probs)
		}
	})

	t.Run("supported", func(t *testing.T) {
		writeFakeAndroid(t, `
if [ "$ANDROID_CLI_APKSIM" != "1" ]; then
  echo "missing ANDROID_CLI_APKSIM" >&2
  exit 1
fi
if [ "$1" = "apksim" ] && [ "$2" = "--" ] && [ "$3" = "--version" ]; then
  echo "apksim 1.0.0"
  exit 0
fi
exit 2
`)
		if probs := Doctor(); len(probs) != 0 {
			t.Fatalf("expected nil problems, got %v", probs)
		}
	})

	t.Run("unsupported_command", func(t *testing.T) {
		writeFakeAndroid(t, `
echo "Error: 'apksim' is not a valid command." >&2
exit 1
`)
		probs := Doctor()
		if len(probs) != 1 || !strings.Contains(probs[0], "does not support") {
			t.Fatalf("expected unsupported problem, got %v", probs)
		}
	})
}

func TestRunExitCodesAndCancel(t *testing.T) {
	t.Run("exit_0", func(t *testing.T) {
		writeFakeAndroid(t, `
if [ "$ANDROID_CLI_APKSIM" != "1" ]; then exit 9; fi
if [ "$1" != "apksim" ] || [ "$2" != "--" ] || [ "$3" != "profiles" ]; then exit 8; fi
exit 0
`)
		if err := Run(context.Background(), []string{"profiles"}); err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	})

	t.Run("exit_124_with_timeout_is_nil", func(t *testing.T) {
		writeFakeAndroid(t, "exit 124\n")
		for _, args := range [][]string{
			{"profiles", "--timeout", "30"},
			{"profiles", "-t", "30"},
			{"profiles", "--timeout=30"},
		} {
			if err := Run(context.Background(), args); err != nil {
				t.Fatalf("Run(%v): expected nil on exit 124 with timeout flag, got %v", args, err)
			}
		}
	})

	t.Run("exit_124_without_timeout_is_ExitError", func(t *testing.T) {
		writeFakeAndroid(t, "exit 124\n")
		err := Run(context.Background(), []string{"profiles"})
		var ee *ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("expected *ExitError for exit 124 without --timeout, got %T: %v", err, err)
		}
		if ee.Code != 124 {
			t.Fatalf("expected Code 124, got %d", ee.Code)
		}
	})

	t.Run("exit_3_returns_ExitError", func(t *testing.T) {
		writeFakeAndroid(t, "exit 3\n")
		err := Run(context.Background(), []string{"profiles"})
		if err == nil {
			t.Fatal("expected error on exit 3, got nil")
		}
		var ee *ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("expected *ExitError, got %T: %v", err, err)
		}
		if ee.Code != 3 {
			t.Fatalf("expected Code 3, got %d", ee.Code)
		}
		if ee.Unwrap() == nil {
			t.Fatal("expected non-nil Unwrap()")
		}
		if ee.Error() == "" {
			t.Fatal("expected non-empty Error()")
		}
	})

	t.Run("context_deadline_exceeded", func(t *testing.T) {
		writeFakeAndroid(t, "sleep 10\n")
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := Run(ctx, []string{"profiles"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("context_canceled", func(t *testing.T) {
		writeFakeAndroid(t, "sleep 10\n")
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()
		err := Run(ctx, []string{"profiles"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("missing_binary", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		err := Run(context.Background(), []string{"profiles"})
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("expected not found error, got %v", err)
		}
	})
}
