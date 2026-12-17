package cmd

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/nlink-jp/mcptool/serve"

	"github.com/nlink-jp/claude-usage-lens/core/platform"
	"github.com/nlink-jp/claude-usage-lens/internal/mcpserver"
)

// runMCP serves the stored usage to an agent over stdio (ADR-0002) until the
// client closes the input. It takes no flags: it reads the one store every
// other command uses, and no setting bears on what it answers.
func runMCP(args []string, version string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("mcp takes no arguments, got %q", fs.Arg(0))
	}
	dataDir, err := platform.DataDir()
	if err != nil {
		return err
	}
	s, err := mcpserver.New(filepath.Join(dataDir, dbName), version)
	if err != nil {
		return err
	}
	return serve.Run(context.Background(), s, serve.Options{})
}
