// Package skills embeds the slimulator agent skill files so `slimulator skill`
// and `slimulator skill setup` work without network access.
package skills

import _ "embed"

// Slimulator is the full repo skill (skills/slimulator/SKILL.md).
//
//go:embed slimulator/SKILL.md
var Slimulator string

// SlimulatorStub is the tiny stub skill installed by `slimulator skill setup`.
//
//go:embed slimulator/stub.md
var SlimulatorStub string

// SlimulatorGuide is the version-matched guide printed by `slimulator skill`.
//
//go:embed slimulator/guide.md
var SlimulatorGuide string
