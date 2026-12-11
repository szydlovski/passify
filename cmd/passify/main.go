// passify is the command line for Passify: sign in to a server once, then
// deploy, follow logs, manage variables, or call any API operation.
package main

import (
	"os"

	"passify/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
