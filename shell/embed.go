// Package shell holds the shell hooks, so the binary can install them.
package shell

import _ "embed"

//go:embed rexkeep.zsh
var Zsh string

//go:embed rexkeep.bash
var Bash string
