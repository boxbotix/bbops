// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build !unix

package copfeeds

import "os"

// openRegularFileInRoot fails closed on non-Unix targets rather than falling
// back to a symlink-following open. No file descriptor is opened and no bytes
// are read.
func openRegularFileInRoot(_, _ string) (*os.File, error) {
	return nil, ErrAtomicNoFollowUnsupported
}
