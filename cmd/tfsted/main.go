package main

import (
	"os"

	"github.com/alecthomas/kong"
	"github.com/winebarrel/tfsted"
)

// version is stamped in by GoReleaser at release time.
var version string

var cli struct {
	Version kong.VersionFlag

	Get    tfsted.GetCmd    `cmd:"" help:"Print a value as JSON."`
	Set    tfsted.SetCmd    `cmd:"" help:"Set a value."`
	Append tfsted.AppendCmd `cmd:"" help:"Append an element to a list."`
	Del    tfsted.DelCmd    `cmd:"" help:"Delete a value."`
}

func main() {
	kctx := kong.Parse(&cli,
		kong.Name("tfsted"),
		kong.Description("Edit resource attributes in a local tfstate file."),
		kong.Vars{"version": resolveVersion(version)},
	)

	err := kctx.Run(&tfsted.Context{
		Output:    os.Stdout,
		ErrOutput: os.Stderr,
	})

	kctx.FatalIfErrorf(err)
}
