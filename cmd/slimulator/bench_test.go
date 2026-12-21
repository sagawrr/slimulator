package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkCLI(b *testing.B) {
	for _, args := range [][]string{{"version", "--json"}, {"profiles", "--json"}, {"skill", "--json"}, {"help", "up"}, {"statuz", "--json"}} {
		b.Run(args[0], func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				run(context.Background(), args, io.Discard, io.Discard)
			}
		})
	}
}

func BenchmarkLogTail(b *testing.B) {
	path := filepath.Join(b.TempDir(), "emulator.log")
	if err := os.WriteFile(path, []byte(strings.Repeat(strings.Repeat("x", 127)+"\n", 65536)), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if lines, _, err := readLogTail(path, 50, false); err != nil || len(lines) != 50 {
			b.Fatalf("got %d lines, err %v", len(lines), err)
		}
	}
}
