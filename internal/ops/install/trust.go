// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// TrustedFile resolves path and reports whether only a trusted account can
// change what it names: the file is a regular file and it and every
// directory above it are owned by root (or by the effective user, who could
// change it anyway) and are not group- or world-writable. A world-writable
// directory with the sticky bit (/tmp) is accepted: other accounts cannot
// rename or remove a trusted owner's entry in it. The resolved path is
// returned; a caller that executes the file must execute that path, so a
// symlink along the original path cannot be swapped in between.
//
// This is the test root applies before executing a binary: the service
// account (APP_USER) must never be able to replace code root runs.
func TrustedFile(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	st, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", resolved)
	}
	if err := trustedEntry(resolved, st, false); err != nil {
		return "", err
	}
	if err := trustedAncestors(filepath.Dir(resolved)); err != nil {
		return "", err
	}
	return resolved, nil
}

// TrustedDir is TrustedFile for a directory: dir (resolved) and every
// directory above it are trusted-owned and not writable by other accounts
// (sticky directories excepted above dir itself).
func TrustedDir(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	st, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", resolved)
	}
	if err := trustedEntry(resolved, st, false); err != nil {
		return "", err
	}
	if err := trustedAncestors(filepath.Dir(resolved)); err != nil {
		return "", err
	}
	return resolved, nil
}

func trustedAncestors(dir string) error {
	for {
		st, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if err := trustedEntry(dir, st, true); err != nil {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func trustedEntry(path string, st os.FileInfo, stickyOK bool) error {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("no ownership information for " + path)
	}
	if sys.Uid != 0 && int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is owned by uid %d, not root", path, sys.Uid)
	}
	sticky := stickyOK && st.IsDir() && st.Mode()&os.ModeSticky != 0
	if st.Mode().Perm()&0o022 != 0 && !sticky {
		return fmt.Errorf("%s is writable by other accounts (mode %o)", path, st.Mode().Perm())
	}
	return nil
}
