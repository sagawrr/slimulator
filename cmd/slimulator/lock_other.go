//go:build !darwin && !linux

package main

func lockProfiles([]string) (func(), error) { return func() {}, nil }
