// Package shell holds the shell hooks, so the binary can install them.
package shell

import _ "embed"

//go:embed rex-restore.zsh
var Zsh string

//go:embed rex-restore.bash
var Bash string
