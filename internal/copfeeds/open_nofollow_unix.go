// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build unix

package copfeeds

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// openRegularFileInRoot scopes access to dir via os.OpenRoot and opens base
// relative to the rooted directory descriptor using unix.Openat with
// O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC so intra-directory and
// cross-directory symlinks are atomically refused, FIFOs never block, and
// parent-directory renames cannot escape the pinned root.
func openRegularFileInRoot(dir, base string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open root %q: %w", dir, err)
	}
	defer func() {
		_ = root.Close()
	}()

	dirFile, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open rooted dir %q: %w", dir, err)
	}
	defer func() {
		_ = dirFile.Close()
	}()

	rawConn, err := dirFile.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("rooted dir syscall conn %q: %w", dir, err)
	}

	var (
		childFD = -1
		openErr error
	)
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	ctrlErr := rawConn.Control(func(dirFD uintptr) {
		for {
			childFD, openErr = unix.Openat(int(dirFD), base, flags, 0)
			if !errors.Is(openErr, unix.EINTR) {
				break
			}
		}
	})
	if ctrlErr != nil {
		return nil, fmt.Errorf("control rooted dir %q: %w", dir, ctrlErr)
	}
	if openErr != nil {
		return nil, openErr
	}
	if childFD < 0 {
		return nil, errors.New("invalid file descriptor from rooted openat")
	}
	return os.NewFile(uintptr(childFD), filepath.Join(dir, base)), nil
}
