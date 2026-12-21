# Copilot instructions

- This repo follows [AGENTS.md](../AGENTS.md) — read it first: architecture,
  CLI contract, and hard-won gotchas (boot-critical packages, emulator flags,
  snapshot rules, iOS daemon exclusions).
- To use the slimulator CLI rather than develop it, run `slimulator skill`
  (or see [docs/agents.md](../docs/agents.md)).
- Tests are pure Go and need no emulator: `make check`.
