package commands

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lgforsberg/bifrost/internal/cmdutil"
	"github.com/lgforsberg/bifrost/internal/config"
	"github.com/lgforsberg/bifrost/internal/output"
)

func Config(g *cmdutil.GlobalFlags, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: config <init>")
	}

	switch args[0] {
	case "init":
		return configInit(g, args[1:])
	case "help", "--help", "-h":
		return g.Usage("usage: config <init>")
	default:
		return fmt.Errorf("usage: unknown subcommand %q (init)", args[0])
	}
}

func configInit(g *cmdutil.GlobalFlags, args []string) error {
	fs := flag.NewFlagSet("config init", flag.ContinueOnError)
	// Accepted here as well as globally. Writing a config somewhere the caller
	// did not ask for is worse than taking the same flag in two places, and
	// after the command is where people reach for it.
	pathFlag := fs.String("config", "", "path to write the config to")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: config init takes no arguments, got %q", fs.Arg(0))
	}

	// Resolved the same way every other command resolves it, so `config init`
	// cannot write the template somewhere the next command will not look for
	// it. The flag after the command wins over the one before it, and both
	// win over BIFROST_CONFIG.
	override := g.ConfigPath
	if *pathFlag != "" {
		override = *pathFlag
	}
	cfgPath := config.ResolvePath(override)

	dir := filepath.Dir(cfgPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}

	// One exclusive create rather than a look followed by a write. It fails
	// if anything is at the path, a link that points nowhere included, and
	// leaves no moment between checking and writing for something to appear.
	f, err := os.OpenFile(cfgPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("config file already exists at %s", cfgPath)
	}
	if err != nil {
		return fmt.Errorf("creating config: %w", err)
	}
	_, err = f.WriteString(config.TemplateJSON())
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// Created a moment ago by this command, so it is ours to remove; a
		// half-written file would otherwise block the next attempt.
		_ = os.Remove(cfgPath)
		return fmt.Errorf("writing config: %w", err)
	}

	if g.JSON {
		return output.PrintJSON(g.Out(), map[string]string{"status": "created", "path": cfgPath})
	} else {
		fmt.Fprintf(g.Out(), "Config created at %s\nEdit it with your account details.\n", cfgPath)
	}
	return nil
}
