// Command clx runs Claude Code on several accounts and moves a running
// session to another account without logging out.
package main

import (
	"os"

	"github.com/weibeu/clx/internal/clx"
)

// version is set at build time: -ldflags "-X main.version=…".
var version = "dev"

func main() {
	os.Exit(clx.Main(os.Args[1:], version))
}
