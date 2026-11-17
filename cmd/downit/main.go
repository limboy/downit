// Command downit downloads video and audio from the web.
package main

import (
	"os"

	"downit/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
