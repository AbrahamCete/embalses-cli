package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/AbrahamCete/embalses-cli/internal/cli"
	"github.com/AbrahamCete/embalses-cli/internal/embalses"
	"github.com/AbrahamCete/embalses-cli/internal/mcp"
)

var version = "dev"

func resolveVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var opts []embalses.Option
	var configErr error
	if raw := os.Getenv("EMBALSES_BASE_URL"); raw != "" {
		u, err := embalses.ValidateBaseURL("EMBALSES_BASE_URL", raw, true)
		if err != nil {
			configErr = err
		} else {
			opts = append(opts, embalses.WithBaseURL(u))
		}
	}

	resolvedVersion := resolveVersion()
	app := &cli.App{
		Version:   resolvedVersion,
		Client:    embalses.NewClient(opts...),
		ConfigErr: configErr,
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		RunMCP: func(ctx context.Context, client *embalses.Client, in io.Reader, out io.Writer) error {
			return mcp.ServeStdio(ctx, client, resolvedVersion, in, out)
		},
	}
	os.Exit(app.Run(ctx, os.Args[1:]))
}
