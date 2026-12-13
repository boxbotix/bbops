// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build unix

package copfeeds

import (
	"os"
	"syscall"
)

const openRegularNoFollowFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
