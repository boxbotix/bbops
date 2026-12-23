// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build !unix

package mavlink

import (
	"log/slog"
	"net"
	"net/netip"
)

func configureUDPSocketDSCPEF(
	conn *net.UDPConn,
	localAddr netip.Addr,
	logger *slog.Logger,
	_ func(fd, level, opt, value int) error,
) {
	if conn == nil || logger == nil {
		return
	}
	logger.Warn(
		"mavlink: UDP DSCP EF socket option unsupported on platform",
		"option", "IP_TOS/IPV6_TCLASS",
		"tos", TOSEF,
		"local_addr", localAddr.String(),
	)
}
