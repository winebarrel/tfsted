package main

import (
	"os"

	"github.com/alecthomas/kong"
	"github.com/winebarrel/tfsted"
	"github.com/winebarrel/tfsted/lock"
)

// version is stamped in by GoReleaser at release time.
var version string

var cli struct {
	Version kong.VersionFlag

	Get    tfsted.GetCmd    `cmd:"" help:"Print a value as JSON."`
	Set    tfsted.SetCmd    `cmd:"" help:"Set a value."`
	Append tfsted.AppendCmd `cmd:"" help:"Append an element to a list."`
	Delete tfsted.DeleteCmd `cmd:"" help:"Delete a value."`
	Rename tfsted.RenameCmd `cmd:"" help:"Rename a map key."`
	Lock   lock.Cmd         `cmd:"" help:"Lock the remote state of the current directory."`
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
