// Package lock locks a remote state in the way Terraform does, so that
// Terraform refuses to change the state until it is unlocked.
package lock

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/winebarrel/tfsted"
)

// Cmd locks the remote state of the current directory.
type Cmd struct {
	Backend string `enum:"s3" default:"s3" help:"Backend that holds the state (${enum})."`
}

// Run executes the command.
func (cmd *Cmd) Run(ctx *tfsted.Context) error {
	wd, err := loadWorkingDir(".")
	if err != nil {
		return err
	}

	if wd.backend != cmd.Backend {
		return fmt.Errorf("the working directory uses the backend %q, not %q", wd.backend, cmd.Backend)
	}

	b, err := newS3Backend(context.Background(), wd)
	if err != nil {
		return err
	}

	info, err := newInfo(wd.terraformVersion, b.statePath())
	if err != nil {
		return err
	}

	if err := b.lock(context.Background(), info); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(ctx.ErrOutput, "locked: s3://%s\nunlock with: terraform force-unlock %s\n", b.statePath(), info.ID)
	_, err = fmt.Fprintln(ctx.Output, info.ID)
	return err
}

// workingDir is what `terraform init` and `terraform workspace` left behind.
type workingDir struct {
	terraformVersion string
	backend          string
	config           json.RawMessage
	workspace        string
}

func loadWorkingDir(dir string) (*workingDir, error) {
	dataDir := os.Getenv("TF_DATA_DIR")
	if dataDir == "" {
		dataDir = ".terraform"
	}
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(dir, dataDir)
	}

	file := filepath.Join(dataDir, "terraform.tfstate")
	src, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s not found: run `terraform init` in a directory with a remote backend first", file)
	} else if err != nil {
		return nil, err
	}

	var f struct {
		TerraformVersion string `json:"terraform_version"`
		Backend          *struct {
			Type   string          `json:"type"`
			Config json.RawMessage `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(src, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if f.Backend == nil {
		return nil, fmt.Errorf("%s: no backend is configured", file)
	}

	workspace, err := currentWorkspace(dataDir)
	if err != nil {
		return nil, err
	}

	return &workingDir{
		terraformVersion: f.TerraformVersion,
		backend:          f.Backend.Type,
		config:           f.Backend.Config,
		workspace:        workspace,
	}, nil
}

const defaultWorkspace = "default"

func currentWorkspace(dataDir string) (string, error) {
	if name := os.Getenv("TF_WORKSPACE"); name != "" {
		return name, nil
	}

	src, err := os.ReadFile(filepath.Join(dataDir, "environment"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if name := strings.TrimSpace(string(src)); name != "" {
		return name, nil
	}
	return defaultWorkspace, nil
}

// info is the content of a lock. Terraform reads it to show who holds the
// lock and to check the ID given to force-unlock.
type info struct {
	ID        string
	Operation string
	Info      string
	Who       string
	Version   string
	Created   time.Time
	Path      string
}

func newInfo(terraformVersion, path string) (*info, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}

	var name string
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	host, _ := os.Hostname()

	return &info{
		ID:        fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]),
		Operation: "tfsted lock",
		Who:       name + "@" + host,
		Version:   terraformVersion,
		Created:   time.Now().UTC(),
		Path:      path,
	}, nil
}

// lockedError reports that someone else holds the lock.
type lockedError struct {
	holder []byte
}

func (e *lockedError) Error() string {
	var i info
	if err := json.Unmarshal(e.holder, &i); err != nil {
		return "the state is already locked"
	}
	return fmt.Sprintf("the state is already locked\n  ID:        %s\n  Operation: %s\n  Who:       %s\n  Created:   %s",
		i.ID, i.Operation, i.Who, i.Created)
}

// checkHolder returns nil if holder is the lock of i itself: when a response
// is lost, the request is sent again and meets the lock it has just made.
func (i *info) checkHolder(holder []byte) error {
	var h info
	if err := json.Unmarshal(holder, &h); err == nil && h.ID == i.ID {
		return nil
	}
	return &lockedError{holder}
}
