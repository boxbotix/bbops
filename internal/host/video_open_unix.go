// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build unix

package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openRegularVideoConfigFile(absPath string) (*os.File, error) {
	dir := filepath.Dir(absPath)
	base := filepath.Base(absPath)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open parent directory: %w", err)
	}
	defer func() {
		_ = root.Close()
	}()

	dirFile, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open rooted directory: %w", err)
	}
	defer func() {
		_ = dirFile.Close()
	}()

	rawConn, err := dirFile.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("rooted directory syscall conn: %w", err)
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
		return nil, fmt.Errorf("control rooted directory: %w", ctrlErr)
	}
	if openErr != nil {
		return nil, openErr
	}
	if childFD < 0 {
		return nil, errors.New("invalid file descriptor from rooted openat")
	}
	return os.NewFile(uintptr(childFD), absPath), nil
}
