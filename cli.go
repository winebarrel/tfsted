package tfsted

import (
	"fmt"
	"io"
)

// Context is what the commands write to.
type Context struct {
	Output    io.Writer
	ErrOutput io.Writer
}

// GetCmd prints a value.
type GetCmd struct {
	File string `arg:"" help:"Local tfstate file."`
	Path string `arg:"" help:"Path such as 'aws_instance.web.0.ami'."`
}

// Run executes the command.
func (cmd *GetCmd) Run(ctx *Context) error {
	st, err := Load(cmd.File)
	if err != nil {
		return err
	}

	out, err := st.Get(cmd.Path)
	if err != nil {
		return err
	}

	_, err = ctx.Output.Write(out)
	return err
}

// SetCmd sets a value.
type SetCmd struct {
	File     string `arg:"" help:"Local tfstate file."`
	Path     string `arg:"" help:"Path such as 'aws_instance.web.0.ami'."`
	Value    string `arg:"" help:"Value to set."`
	Override bool   `help:"Overwrite an existing value."`
	Type     Type   `short:"t" enum:"auto,string,number,bool,json" default:"auto" help:"Type of the value (${enum}). auto follows the existing value, then the look of the value."`
}

// Run executes the command.
func (cmd *SetCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, func(st *State) ([]string, error) {
		return st.Set(cmd.Path, cmd.Value, cmd.Type, cmd.Override)
	})
}

// AppendCmd appends an element to a list.
type AppendCmd struct {
	File  string `arg:"" help:"Local tfstate file."`
	Path  string `arg:"" help:"Path of a list such as 'aws_instance.web.0.vpc_security_group_ids'."`
	Value string `arg:"" help:"Element to append."`
	Type  Type   `short:"t" enum:"auto,string,number,bool,json" default:"auto" help:"Type of the element (${enum}). auto follows the existing elements, then the look of the value."`
}

// Run executes the command.
func (cmd *AppendCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, func(st *State) ([]string, error) {
		return st.Append(cmd.Path, cmd.Value, cmd.Type)
	})
}

// DelCmd deletes a value.
type DelCmd struct {
	File string `arg:"" help:"Local tfstate file."`
	Path string `arg:"" help:"Path such as 'aws_instance.web.0.tags.Env'."`
}

// Run executes the command.
func (cmd *DelCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, func(st *State) ([]string, error) {
		return st.Del(cmd.Path)
	})
}

func edit(ctx *Context, file string, f func(*State) ([]string, error)) error {
	st, err := Load(file)
	if err != nil {
		return err
	}

	changed, err := f(st)
	if err != nil {
		return err
	}

	if len(changed) == 0 {
		_, _ = fmt.Fprintln(ctx.ErrOutput, "no changes")
		return nil
	}

	backup, err := st.Save()
	if err != nil {
		return err
	}

	for _, path := range changed {
		_, _ = fmt.Fprintf(ctx.ErrOutput, "changed: %s\n", path)
	}
	_, _ = fmt.Fprintf(ctx.ErrOutput, "backup: %s\n", backup)

	return nil
}
