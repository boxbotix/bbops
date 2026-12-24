// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build !unix

package host

import (
	"errors"
	"os"
)

func openRegularVideoConfigFile(_ string) (*os.File, error) {
	return nil, errors.New("atomic O_NOFOLLOW regular-file open is unsupported on non-Unix platforms")
}
