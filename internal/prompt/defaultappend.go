package prompt

import _ "embed"

// DefaultAppendSystem is the built-in text of the append slot: the ask-first
// gates, the workflow with execution tracing, and the shape of the final
// answer. It is emitted only while no APPEND_SYSTEM.md exists at global or
// project scope, so an authored file replaces it whole, the way SYSTEM_HEAD.md
// replaces DefaultSystemHead.
//
// The text lives in a file, not in a string literal: it quotes shell commands
// in backticks, which a raw literal cannot carry.
//
//go:embed defaultappend.md
var DefaultAppendSystem string
