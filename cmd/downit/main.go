// Command downit downloads video and audio from the web. Without
// arguments it opens its window; with them it is the command line.
package main

import (
	"fmt"
	"os"
	"strings"

	"downit/internal/app"
	"downit/internal/cli"
)

func main() {
	args := os.Args[1:]
	// macOS hands apps opened from Finder a -psn_ argument on old systems.
	if len(args) == 1 && strings.HasPrefix(args[0], "-psn_") {
		args = nil
	}
	if opts, ok := appLaunch(args); ok {
		if err := app.Run(opts); err != nil {
			fmt.Fprintln(os.Stderr, "downit:", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(cli.Main(args))
}

func appLaunch(args []string) (app.LaunchOptions, bool) {
	if len(args) == 0 {
		return app.LaunchOptions{}, true
	}
	switch args[0] {
	case "app", "open":
		if len(args) == 1 {
			return app.LaunchOptions{}, true
		}
	case "browse":
		if len(args) <= 2 {
			u := ""
			if len(args) == 2 {
				u = args[1]
			}
			return app.LaunchOptions{Page: "browser", BrowseURL: u}, true
		}
	}
	return app.LaunchOptions{}, false
}
