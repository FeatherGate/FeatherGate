// Command feathergate runs the gateway and its local management commands.
package main

import "github.com/FeatherGate/FeatherGate/internal/gatewaycmd"

var version = "dev"
var commit = "unknown"

func main() {
	gatewaycmd.Main(version, commit)
}
