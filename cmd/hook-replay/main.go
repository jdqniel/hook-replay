// Command hook-replay records, inspects, and replays webhooks locally.
package main

import (
	"os"

	"github.com/jdqniel/hook-replay/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
