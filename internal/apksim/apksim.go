// Package apksim runs a single APK natively on macOS arm64 / Linux x86_64 via
// Google's experimental apksim (droidsim) engine bundled in the Android CLI:
// no emulator, no boot, no Play services. ~200 MB instead of ~2.8 GB.
package apksim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	missingBinaryMsg = "apksim: `android` CLI not found (https://developer.android.com/tools/agents/android-cli)"
	requiredArgMsg   = "apksim: an .apk path or subcommand is required, e.g. slimulator apksim app.apk --headless --timeout 30"
	doctorTimeout    = 5 * time.Second
)

// ExitError reports a non-zero exit status from the apksim subprocess.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("apksim: exit status %d", e.Code)
}

func (e *ExitError) Unwrap() error {
	return e.Err
}

// valueFlags are apksim flags that consume the following argument as their value.
var valueFlags = map[string]struct{}{
	"--profile":  {},
	"-p":         {},
	"--instance": {},
	"-i":         {},
	"--timeout":  {},
	"-t":         {},
	"--output":   {},
	"-o":         {},
	"--device":   {},
	"--abi":      {},
	"--sdk":      {},
	"--apk":      {},
}

// Binary locates the `android` CLI.
func Binary() string {
	if p, err := exec.LookPath("android"); err == nil {
		return p
	}
	if h, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(h, ".local", "bin", "android")
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// Doctor reports whether apksim is usable.
func Doctor() []string {
	bin := Binary()
	if bin == "" {
		return []string{missingBinaryMsg}
	}
	ctx, cancel := context.WithTimeout(context.Background(), doctorTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "apksim", "--", "--version")
	cmd.Env = append(os.Environ(), "ANDROID_CLI_APKSIM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "is not a valid command") || strings.Contains(msg, "unknown command") {
			return []string{fmt.Sprintf("apksim: %s does not support `apksim` (update the Android CLI: https://developer.android.com/tools/agents/android-cli)", bin)}
		}
		if ctx.Err() != nil {
			return []string{fmt.Sprintf("apksim: probe timed out running `%s apksim -- --version`", bin)}
		}
		if msg != "" {
			return []string{fmt.Sprintf("apksim: `%s apksim -- --version` failed: %s", bin, msg)}
		}
		return []string{fmt.Sprintf("apksim: `%s apksim -- --version` failed: %v", bin, err)}
	}
	return nil
}

// Args validates and builds the argument list passed to `android apksim --`.
// Either an .apk path or a droidsim subcommand/tool (or help/version flag) is required.
func Args(user []string) ([]string, error) {
	if len(user) == 0 {
		return nil, errors.New(requiredArgMsg)
	}

	var positionals []string
	skipNext := false
	for _, a := range user {
		if skipNext {
			skipNext = false
			continue
		}
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" || a == "-V" || a == "--version" {
			return user, nil
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if _, ok := valueFlags[a]; ok {
				skipNext = true
			}
			continue
		}
		positionals = append(positionals, a)
	}

	if len(positionals) == 0 {
		return nil, errors.New(requiredArgMsg)
	}

	for _, p := range positionals {
		if strings.HasSuffix(strings.ToLower(p), ".apk") {
			info, err := os.Stat(p)
			if err != nil {
				return nil, fmt.Errorf("apksim: %w", err)
			}
			if info.IsDir() {
				return nil, fmt.Errorf("apksim: %s is a directory, expected an .apk file", p)
			}
		}
	}

	return user, nil
}

// hasTimeoutFlag reports whether the user passed --timeout/-t (before any
// "--" terminator).
func hasTimeoutFlag(user []string) bool {
	for _, a := range user {
		if a == "--" {
			return false
		}
		if a == "--timeout" || a == "-t" ||
			strings.HasPrefix(a, "--timeout=") || strings.HasPrefix(a, "-t=") {
			return true
		}
	}
	return false
}

// Run executes apksim with the user's arguments (flags, subcommands, or apk path).
func Run(ctx context.Context, user []string) error {
	bin := Binary()
	if bin == "" {
		return errors.New(missingBinaryMsg)
	}
	args, err := Args(user)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"apksim", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "ANDROID_CLI_APKSIM=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() == 124 && hasTimeoutFlag(user) {
			return nil // --timeout reached: normal way to stop a headless run
		}
		return &ExitError{Code: ee.ExitCode(), Err: err}
	}
	return err
}
