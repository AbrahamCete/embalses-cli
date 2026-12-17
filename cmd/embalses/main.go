package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/AbrahamCete/embalses-cli/internal/cli"
	"github.com/AbrahamCete/embalses-cli/internal/embalses"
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

	app := &cli.App{
		Version:   resolveVersion(),
		Client:    embalses.NewClient(opts...),
		ConfigErr: configErr,
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
	}
	os.Exit(app.Run(ctx, os.Args[1:]))
}
