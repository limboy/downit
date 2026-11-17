package cli

import (
	"context"
	"fmt"
	"os"

	"downit/internal/mcp"
)

const mcpHelp = `Usage: downit mcp

Serves AI agents over the Model Context Protocol on stdio. Add it to an agent:

  {"mcpServers": {"downit": {"command": "downit", "args": ["mcp"]}}}

Tools: get_media_info, download, get_subtitles, list_downloads,
list_subscriptions, subscribe, unsubscribe. Files always go to the download
folder from settings. Links to this computer or its network are refused, and
live streams don't record.
`

func cmdMCP(ctx context.Context, args []string) error {
	f := newFlags()
	if err := helpOr(f, args, mcpHelp); err != nil {
		return err
	}
	if len(f.args) > 0 {
		return usageErr("downit mcp takes no arguments")
	}
	if err := mcp.Serve(ctx, os.Stdin, os.Stdout, Version); err != nil {
		return fmt.Errorf("mcp: %w", err)
	}
	return nil
}
