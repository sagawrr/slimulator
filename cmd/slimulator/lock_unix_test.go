//go:build darwin || linux

package main

import (
	"os"
	"testing"
)

func TestProfileLocks(t *testing.T) {
	calls := fakeADB(t, "exit 1")
	unlock, err := lockProfiles([]string{"android-google"})
	if err != nil {
		t.Fatal(err)
	}
	code, env, _ := runJSON(t, "setup", "android", "--recreate", "--json")
	unlock()
	if code != exitRuntime || env.Error == nil || !env.Error.Retryable {
		t.Fatalf("lock failure: %+v", env)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("batch ran while locked: %v", err)
	}
	// A failed batch must release every lock it took before the conflict.
	retry, err := lockProfiles([]string{"android-slim", "android-google"})
	if err != nil {
		t.Fatal(err)
	}
	retry()
}
