## Summary

<!-- What changed and why. For performance, trim-list, or flag changes, include before/after `slimulator measure` output. -->

## Checklist

- [ ] `make check` passes (`gofmt`, `go vet`, `go test ./...`, `go build`)
- [ ] Zero third-party Go dependencies preserved
- [ ] Flag/CLI changes updated in both `cmd/slimulator/main.go` and `commandHelp` in `cmd/slimulator/cli_extra.go`
- [ ] JSON output changes (if any) are additive-only
- [ ] Trim-list / daemon changes verified with a real boot (`slimulator up <profile> --cold` or `simctl bootstatus`)
