//go:build !windows

package unbound

import (
	"fmt"
	"os"
	"path/filepath"
)

// PrepareControlDir makes dir root's alone (0700, its files 0600). Unbound reads its server key there as root,
// before it drops to its own account.
func PrepareControlDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	root := os.Geteuid() == 0
	paths := []string{dir}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if !e.Type().IsRegular() {
			if err := os.RemoveAll(p); err != nil { // nothing but our files belongs here: links go
				return err
			}
			continue
		}
		paths = append(paths, p)
	}
	for i, p := range paths {
		mode := os.FileMode(0o600)
		if i == 0 {
			mode = 0o700
		}
		if err := os.Chmod(p, mode); err != nil {
			return err
		}
		if root {
			if err := os.Chown(p, 0, 0); err != nil {
				return err
			}
		}
	}
	return nil
}
