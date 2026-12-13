// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build !unix

package copfeeds

import "os"

const openRegularNoFollowFlags = os.O_RDONLY
