// Command gateway retains the original build path and linker flags for upgrades.
package main

import "github.com/FeatherGate/FeatherGate/internal/gatewaycmd"

var version = "dev"
var commit = "unknown"

func main() {
	gatewaycmd.Main(version, commit)
}
