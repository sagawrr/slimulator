package main

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sagawrr/slimulator/internal/android"
	"github.com/sagawrr/slimulator/internal/ios"
)

func TestParseArgs(t *testing.T) {
	t.Run("repeated keep and except append with trimming", func(t *testing.T) {
		p, err := parseArgs([]string{
			"up",
			"--headless",
			"--cold",
			"--low-cpu",
			"--api=37.2",
			"--keep", " com.foo , , com.bar ",
			"--keep=com.baz",
			"--except", "widgets, siri",
			"--except=search, ",
			"all",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.cmd != "up" || !p.headless || !p.cold || !p.lowCPU || p.api != "37.2" {
			t.Fatalf("unexpected parsed flags: %+v", p)
		}
		wantKeep := []string{"com.foo", "com.bar", "com.baz"}
		if !reflect.DeepEqual(p.keep, wantKeep) {
			t.Fatalf("keep = %v, want %v", p.keep, wantKeep)
		}
		wantExcept := []string{"widgets", "siri", "search"}
		if !reflect.DeepEqual(p.except, wantExcept) {
			t.Fatalf("except = %v, want %v", p.except, wantExcept)
		}
		if !reflect.DeepEqual(p.names, []string{"all"}) {
			t.Fatalf("names = %v, want [all]", p.names)
		}
	})

	t.Run("flag=value and space syntax", func(t *testing.T) {
		p, err := parseArgs([]string{"bake", "--api", "36.0", "--keep=com.a,com.b", "--low-cpu", "android-slim"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p.api != "36.0" || !p.lowCPU || !reflect.DeepEqual(p.keep, []string{"com.a", "com.b"}) {
			t.Fatalf("unexpected parsed bake args: %+v", p)
		}
		if !reflect.DeepEqual(p.names, []string{"android-slim"}) {
			t.Fatalf("names = %v, want [android-slim]", p.names)
		}
	})

	t.Run("double dash ends options", func(t *testing.T) {
		p, err := parseArgs([]string{"up", "--headless", "--", "--cold", "android-slim"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !p.headless || p.cold {
			t.Fatalf("expected headless=true cold=false, got %+v", p)
		}
		wantNames := []string{"--cold", "android-slim"}
		if !reflect.DeepEqual(p.names, wantNames) {
			t.Fatalf("names = %v, want %v", p.names, wantNames)
		}
	})

	t.Run("help flags", func(t *testing.T) {
		cases := [][]string{
			{"-h"},
			{"--help"},
			{"help"},
			{"up", "-h"},
			{"up", "--help"},
			{"status", "--help"},
			{"doctor", "-h"},
			{"bake", "--api=37.2", "--help"},
		}
		for _, args := range cases {
			p, err := parseArgs(args)
			if err != nil {
				t.Fatalf("parseArgs(%v): unexpected error: %v", args, err)
			}
			if !p.help {
				t.Fatalf("parseArgs(%v): expected help=true, got %+v", args, p)
			}
		}
	})

	t.Run("no args and unknown command", func(t *testing.T) {
		if _, err := parseArgs(nil); !errors.Is(err, errNoArgs) {
			t.Fatalf("expected errNoArgs, got %v", err)
		}
		var uce unknownCommandError
		if _, err := parseArgs([]string{"bogus"}); !errors.As(err, &uce) || uce.cmd != "bogus" {
			t.Fatalf("expected unknownCommandError(bogus), got %v", err)
		}
	})

	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
			want string
		}{
			{"missing keep value at end", []string{"up", "--keep"}, "--keep needs a value"},
			{"missing api value at end", []string{"setup", "--api"}, "--api needs a value"},
			{"flag consumed as keep value", []string{"up", "--keep", "--headless"}, "--keep needs a value"},
			{"flag consumed as except value", []string{"up", "--except", "--cold"}, "--except needs a value"},
			{"flag consumed as api value", []string{"up", "--api", "--headless"}, "--api needs a value"},
			{"empty keep string", []string{"up", "--keep", ""}, "--keep needs a non-empty value"},
			{"empty keep commas", []string{"up", "--keep", " , , "}, "--keep needs a non-empty value"},
			{"empty keep equals", []string{"up", "--keep="}, "--keep needs a non-empty value"},
			{"empty except commas", []string{"up", "--except= , "}, "--except needs a non-empty value"},
			{"empty api equals", []string{"setup", "--api="}, "--api needs a value"},
			{"empty api spaces", []string{"setup", "--api", "   "}, "--api needs a value"},
			{"bool flag with value", []string{"up", "--headless=true"}, "does not take a value"},
			{"unknown flag", []string{"up", "--nope"}, "unknown flag"},
			{"status rejects --cold", []string{"status", "--cold"}, "not valid for status"},
			{"doctor rejects --headless", []string{"doctor", "--headless"}, "not valid for doctor"},
			{"down rejects --keep", []string{"down", "--keep", "foo"}, "not valid for down"},
			{"restore rejects --low-cpu", []string{"restore", "--low-cpu"}, "not valid for restore"},
			{"measure rejects --api", []string{"measure", "--api", "37.2"}, "not valid for measure"},
			{"bake rejects --headless", []string{"bake", "--headless", "android-slim"}, "not valid for bake"},
			{"bake rejects --except", []string{"bake", "--except", "widgets", "android-slim"}, "not valid for bake"},
			{"setup rejects --keep", []string{"setup", "--keep", "com.foo", "android-slim"}, "not valid for setup"},
			{"doctor rejects positional", []string{"doctor", "android-slim"}, "doctor does not accept arguments"},
			{"doctor rejects positional after --", []string{"doctor", "--", "all"}, "doctor does not accept arguments"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := parseArgs(tc.args)
				if err == nil {
					t.Fatalf("parseArgs(%v): expected error containing %q, got nil", tc.args, tc.want)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("parseArgs(%v): error %q does not contain %q", tc.args, err.Error(), tc.want)
				}
			})
		}
	})
}

func TestExpand(t *testing.T) {
	t.Run("deduplicates preserving order", func(t *testing.T) {
		got, err := expand([]string{"all", "android-slim", "iphone-18"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"android-slim", "android-google", "iphone-18", "iphone-duo"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("expand = %v, want %v", got, want)
		}
	})

	t.Run("preserves first seen order across groups", func(t *testing.T) {
		got, err := expand([]string{"iphone-duo", "android", "ios"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"iphone-duo", "android-slim", "android-google", "iphone-18"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("expand = %v, want %v", got, want)
		}
	})

	t.Run("groups", func(t *testing.T) {
		gotA, err := expand([]string{"android"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !reflect.DeepEqual(gotA, []string{"android-slim", "android-google"}) {
			t.Fatalf("android = %v", gotA)
		}
		gotI, err := expand([]string{"ios"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !reflect.DeepEqual(gotI, []string{"iphone-18", "iphone-duo"}) {
			t.Fatalf("ios = %v", gotI)
		}
	})

	t.Run("unknown profile", func(t *testing.T) {
		_, err := expand([]string{"android-slim", "pixel-99"})
		if err == nil || !strings.Contains(err.Error(), `unknown profile "pixel-99"`) {
			t.Fatalf("expected unknown profile error, got %v", err)
		}
	})
}

func TestBakeTargets(t *testing.T) {
	t.Run("bake all skips iOS cleanly", func(t *testing.T) {
		targets, skipped, err := bakeTargets([]string{"all"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !skipped {
			t.Fatal("expected skippedIOS=true for bake all")
		}
		if !reflect.DeepEqual(targets, android.Profiles) {
			t.Fatalf("targets = %v, want %v", targets, android.Profiles)
		}
	})

	t.Run("bake android selects Android without skip note", func(t *testing.T) {
		targets, skipped, err := bakeTargets([]string{"android"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if skipped {
			t.Fatal("expected skippedIOS=false for bake android")
		}
		if !reflect.DeepEqual(targets, android.Profiles) {
			t.Fatalf("targets = %v, want %v", targets, android.Profiles)
		}
	})

	t.Run("bake iphone-18 errors upfront", func(t *testing.T) {
		_, _, err := bakeTargets([]string{"iphone-18"})
		if err == nil || !strings.Contains(err.Error(), "no bake") {
			t.Fatalf("expected no bake error, got %v", err)
		}
	})

	t.Run("bake ios errors upfront", func(t *testing.T) {
		_, _, err := bakeTargets([]string{"ios"})
		if err == nil || !strings.Contains(err.Error(), "no bake") {
			t.Fatalf("expected no bake error, got %v", err)
		}
	})

	t.Run("mixed android and explicit iOS errors upfront", func(t *testing.T) {
		_, _, err := bakeTargets([]string{"android-slim", "iphone-18"})
		if err == nil || !strings.Contains(err.Error(), "no bake") {
			t.Fatalf("expected no bake error, got %v", err)
		}
	})

	t.Run("empty and unknown", func(t *testing.T) {
		if _, _, err := bakeTargets(nil); err == nil {
			t.Fatal("expected error for empty bake targets")
		}
		if _, _, err := bakeTargets([]string{"nope"}); err == nil || !strings.Contains(err.Error(), "unknown profile") {
			t.Fatalf("expected unknown profile error, got %v", err)
		}
	})
}

func TestFormatMeasure(t *testing.T) {
	cases := []struct {
		name  string
		prof  string
		mem   string
		cpu   string
		guest string
		want  string
	}{
		{
			name:  "all fields present",
			prof:  "android-slim",
			mem:   "2.8 GB",
			cpu:   "4.2%",
			guest: "total 1536000 kB, available 900000 kB",
			want:  "android-slim    host 2.8 GB, host cpu 4.2%, guest total 1536000 kB, available 900000 kB",
		},
		{
			name:  "missing host mem and cpu",
			prof:  "android-slim",
			mem:   "",
			cpu:   "",
			guest: "total 1536000 kB",
			want:  "android-slim    guest total 1536000 kB",
		},
		{
			name:  "missing guest",
			prof:  "iphone-18",
			mem:   "1.42 GB",
			cpu:   "2.1%",
			guest: "",
			want:  "iphone-18       host 1.42 GB, host cpu 2.1%",
		},
		{
			name:  "missing cpu only",
			prof:  "iphone-duo",
			mem:   "980 MB",
			cpu:   "",
			guest: "67 active jobs, 172 disabled",
			want:  "iphone-duo      host 980 MB, guest 67 active jobs, 172 disabled",
		},
		{
			name:  "all empty",
			prof:  "android-slim",
			mem:   "",
			cpu:   "",
			guest: "",
			want:  "",
		},
		{
			name:  "whitespace only",
			prof:  "android-slim",
			mem:   "  ",
			cpu:   "\t",
			guest: " ",
			want:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatMeasure(tc.prof, tc.mem, tc.cpu, tc.guest)
			if got != tc.want {
				t.Fatalf("formatMeasure(%q, %q, %q, %q) = %q, want %q", tc.prof, tc.mem, tc.cpu, tc.guest, got, tc.want)
			}
			if strings.Contains(got, "host ,") || strings.Contains(got, "host cpu ,") {
				t.Fatalf("formatMeasure produced empty field artifacts: %q", got)
			}
		})
	}
}

func TestRunHelpAndValidation(t *testing.T) {
	sortedCats := strings.Join(ios.Categories(), ",")

	t.Run("help goes to stdout with exit 0", func(t *testing.T) {
		for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"up", "--help"}} {
			var out, errBuf bytes.Buffer
			code := run(context.Background(), args, &out, &errBuf)
			if code != 0 {
				t.Fatalf("run(%v): exit %d, want 0", args, code)
			}
			if errBuf.Len() != 0 {
				t.Fatalf("run(%v): unexpected stderr %q", args, errBuf.String())
			}
			if !strings.Contains(out.String(), sortedCats) {
				t.Fatalf("run(%v): stdout missing sorted categories %q", args, sortedCats)
			}
		}
	})

	t.Run("no args and unknown command print usage to stderr with exit 2", func(t *testing.T) {
		for _, args := range [][]string{nil, {"unknown-cmd"}} {
			var out, errBuf bytes.Buffer
			code := run(context.Background(), args, &out, &errBuf)
			if code != 2 {
				t.Fatalf("run(%v): exit %d, want 2", args, code)
			}
			if out.Len() != 0 {
				t.Fatalf("run(%v): unexpected stdout %q", args, out.String())
			}
			if !strings.Contains(errBuf.String(), "usage:") {
				t.Fatalf("run(%v): stderr missing usage: %q", args, errBuf.String())
			}
		}
	})

	t.Run("up validates iOS categories upfront", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run(context.Background(), []string{"up", "all", "--except", "not-a-category"}, &out, &errBuf)
		if code != 2 {
			t.Fatalf("exit %d, want 2", code)
		}
		if !strings.Contains(errBuf.String(), "unknown iOS category") {
			t.Fatalf("stderr = %q, want unknown iOS category error", errBuf.String())
		}
	})

	t.Run("bake explicit iOS fails upfront", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := run(context.Background(), []string{"bake", "android-slim", "iphone-18"}, &out, &errBuf)
		if code != 2 {
			t.Fatalf("exit %d, want 2", code)
		}
		if !strings.Contains(errBuf.String(), "no bake") {
			t.Fatalf("stderr = %q, want no bake error", errBuf.String())
		}
	})
}
