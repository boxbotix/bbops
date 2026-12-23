// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build unix

package mavlink

import (
	"log/slog"
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

type dscpSocketOption struct {
	name  string
	level int
	opt   int
}

func applicableDSCPOptions(localAddr netip.Addr) []dscpSocketOption {
	if localAddr.Is6() && !localAddr.Is4In6() {
		if localAddr.IsUnspecified() {
			return []dscpSocketOption{
				{name: "IPV6_TCLASS", level: unix.IPPROTO_IPV6, opt: unix.IPV6_TCLASS},
				{name: "IP_TOS", level: unix.IPPROTO_IP, opt: unix.IP_TOS},
			}
		}
		return []dscpSocketOption{
			{name: "IPV6_TCLASS", level: unix.IPPROTO_IPV6, opt: unix.IPV6_TCLASS},
		}
	}
	return []dscpSocketOption{
		{name: "IP_TOS", level: unix.IPPROTO_IP, opt: unix.IP_TOS},
	}
}

func configureUDPSocketDSCPEF(
	conn *net.UDPConn,
	localAddr netip.Addr,
	logger *slog.Logger,
	setOpt func(fd, level, opt, value int) error,
) {
	if conn == nil {
		return
	}
	if setOpt == nil {
		setOpt = unix.SetsockoptInt
	}
	rawConn, err := conn.SyscallConn()
	if err != nil {
		if logger != nil {
			logger.Warn(
				"mavlink: failed to access raw UDP socket for DSCP EF marking",
				"option", "SyscallConn",
				"tos", TOSEF,
				"local_addr", localAddr.String(),
				"error", err,
			)
		}
		return
	}
	opts := applicableDSCPOptions(localAddr)
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		for _, o := range opts {
			if setErr := setOpt(int(fd), o.level, o.opt, TOSEF); setErr != nil && logger != nil {
				logger.Warn(
					"mavlink: failed to set UDP DSCP EF socket option",
					"option", o.name,
					"tos", TOSEF,
					"local_addr", localAddr.String(),
					"error", setErr,
				)
			}
		}
	}); ctrlErr != nil && logger != nil {
		logger.Warn(
			"mavlink: failed to control raw UDP socket for DSCP EF marking",
			"option", "RawConn.Control",
			"tos", TOSEF,
			"local_addr", localAddr.String(),
			"error", ctrlErr,
		)
	}
}
