// Package tfsted edits resource attributes in a local tfstate file.
package tfsted

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// State is a decoded tfstate file.
type State struct {
	file string
	src  []byte
	root *object
}

// Load reads a tfstate file.
func Load(file string) (*State, error) {
	// Saving replaces the file, which must not replace a symbolic link.
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, err
	}

	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}

	root, err := parseState(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}

	return &State{file: file, src: src, root: root}, nil
}

func parseState(src []byte) (*object, error) {
	v, err := decodeJSON(src)
	if err != nil {
		return nil, fmt.Errorf("not a tfstate file: %w", err)
	}

	root, ok := v.(*object)
	if !ok {
		return nil, errors.New("not a tfstate file: not a JSON object")
	}

	if _, ok := root.get("encrypted_data"); ok {
		return nil, errors.New("encrypted state is not supported")
	}

	version, ok := root.get("version")
	if !ok {
		return nil, errors.New("not a tfstate file: no version")
	}

	if version != json.Number("4") {
		return nil, fmt.Errorf("state version %v is not supported (only 4 is)", version)
	}

	return root, nil
}

// bumpSerial adds one to the serial, as Terraform does for every change.
func (s *State) bumpSerial() error {
	v, _ := s.root.get("serial")
	n, _ := v.(json.Number)

	serial, err := strconv.ParseUint(n.String(), 10, 64)
	if err != nil {
		return errors.New("the state has no valid serial")
	}

	s.root.set("serial", json.Number(strconv.FormatUint(serial+1, 10)))
	return nil
}

// Save increments the serial and replaces the file atomically. The previous
// content is kept in a backup file, whose name is returned.
func (s *State) Save() (string, error) {
	info, err := os.Stat(s.file)
	if err != nil {
		return "", err
	}

	if err := s.bumpSerial(); err != nil {
		return "", err
	}

	out, err := encodeJSON(s.root, true)
	if err != nil {
		return "", err
	}

	// Prepare the new file first, so that a failure leaves no backup behind.
	tmp, err := os.CreateTemp(filepath.Dir(s.file), "."+filepath.Base(s.file)+".*.tmp")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename

	if err := writeFile(tmp, out, info.Mode().Perm()); err != nil {
		return "", err
	}

	backup, err := s.writeBackup(time.Now().Unix(), info.Mode().Perm())
	if err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}

	if err := os.Rename(tmp.Name(), s.file); err != nil {
		return "", err
	}

	s.src = out
	return backup, nil
}

// writeBackup names the backup like `terraform state mv` does. It never
// overwrites a file: a number is added when the name is taken.
func (s *State) writeBackup(now int64, perm os.FileMode) (string, error) {
	for i := 0; ; i++ {
		name := fmt.Sprintf("%s.%d.backup", s.file, now)
		if i > 0 {
			name = fmt.Sprintf("%s.%d.%d.backup", s.file, now, i)
		}

		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return "", err
		}

		return name, writeFile(f, s.src, perm)
	}
}

// writeFile writes data to f and closes it.
func writeFile(f *os.File, data []byte, perm os.FileMode) error {
	_, err := f.Write(data)
	return errors.Join(err, f.Chmod(perm), f.Sync(), f.Close())
}
