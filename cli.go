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
	File      string `arg:"" help:"Local tfstate file."`
	Path      string `arg:"" help:"Path such as 'aws_instance.web.0.ami'."`
	Value     string `arg:"" help:"Value to set."`
	Overwrite bool   `help:"Overwrite an existing value."`
	Noop      bool   `help:"Show the changes without writing the file."`
	Type      Type   `short:"t" enum:"auto,string,number,bool,json" default:"auto" help:"Type of the value (${enum}). auto follows the existing value, then the look of the value."`
}

// Run executes the command.
func (cmd *SetCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, cmd.Noop, func(st *State) ([]Change, error) {
		return st.Set(cmd.Path, cmd.Value, cmd.Type, cmd.Overwrite)
	})
}

// AppendCmd appends an element to a list.
type AppendCmd struct {
	File  string `arg:"" help:"Local tfstate file."`
	Path  string `arg:"" help:"Path of a list such as 'aws_instance.web.0.vpc_security_group_ids'."`
	Value string `arg:"" help:"Element to append."`
	Noop  bool   `help:"Show the changes without writing the file."`
	Type  Type   `short:"t" enum:"auto,string,number,bool,json" default:"auto" help:"Type of the element (${enum}). auto follows the existing elements, then the look of the value."`
}

// Run executes the command.
func (cmd *AppendCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, cmd.Noop, func(st *State) ([]Change, error) {
		return st.Append(cmd.Path, cmd.Value, cmd.Type)
	})
}

// DeleteCmd deletes a value.
type DeleteCmd struct {
	File  string `arg:"" help:"Local tfstate file."`
	Path  string `arg:"" help:"Path such as 'aws_instance.web.0.tags.Env'."`
	Force bool   `help:"Skip a missing value instead of failing, and remove null map keys and list elements."`
	Noop  bool   `help:"Show the changes without writing the file."`
}

// Run executes the command.
func (cmd *DeleteCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, cmd.Noop, func(st *State) ([]Change, error) {
		return st.Delete(cmd.Path, cmd.Force)
	})
}

// RenameCmd renames a map key.
type RenameCmd struct {
	File      string `arg:"" help:"Local tfstate file."`
	Path      string `arg:"" help:"Path of a map key such as 'aws_instance.web.0.tags.Env'."`
	NewKey    string `arg:"" help:"New key, not a path."`
	Overwrite bool   `help:"Overwrite an existing value of the new key."`
	Force     bool   `help:"Skip a missing key instead of failing."`
	Noop      bool   `help:"Show the changes without writing the file."`
}

// Run executes the command.
func (cmd *RenameCmd) Run(ctx *Context) error {
	return edit(ctx, cmd.File, cmd.Noop, func(st *State) ([]Change, error) {
		return st.Rename(cmd.Path, cmd.NewKey, cmd.Overwrite, cmd.Force)
	})
}

func edit(ctx *Context, file string, noop bool, f func(*State) ([]Change, error)) error {
	st, err := Load(file)
	if err != nil {
		return err
	}

	changes, err := f(st)
	if err != nil {
		return err
	}

	if len(changes) == 0 {
		_, _ = fmt.Fprintln(ctx.ErrOutput, "no changes")
		return nil
	}

	if noop {
		for _, c := range changes {
			if c.NewPath != "" {
				_, _ = fmt.Fprintf(ctx.ErrOutput, "would rename: %s -> %s%s\n", c.Path, c.NewPath, overwrites(c))
				continue
			}
			_, _ = fmt.Fprintf(ctx.ErrOutput, "would change: %s: %s -> %s\n", c.Path, c.Old, c.New)
		}
		return nil
	}

	backup, err := st.Save()
	if err != nil {
		return err
	}

	for _, c := range changes {
		if c.NewPath != "" {
			_, _ = fmt.Fprintf(ctx.ErrOutput, "renamed: %s -> %s\n", c.Path, c.NewPath)
			continue
		}
		_, _ = fmt.Fprintf(ctx.ErrOutput, "changed: %s\n", c.Path)
	}
	_, _ = fmt.Fprintf(ctx.ErrOutput, "backup: %s\n", backup)

	return nil
}

// overwrites tells which value a rename would overwrite, if any.
func overwrites(c Change) string {
	if c.Old == "(none)" {
		return ""
	}
	return fmt.Sprintf(" (overwrites %s)", c.Old)
}
