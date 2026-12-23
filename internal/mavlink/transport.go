package mavlink

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
)

// DatagramTransport is the internal 4-method bidirectional datagram I/O seam
// used by Component (`#114` Decision 3A). Production binds UDPDatagramTransport
// with best-effort DSCP EF marking at startup; package tests inject deterministic
// in-memory DatagramTransport peers directly without extra factory surface.
type DatagramTransport interface {
	ReadDatagram(buf []byte) (int, netip.AddrPort, error)
	WriteDatagram(payload []byte, peer netip.AddrPort) error
	LocalAddr() netip.AddrPort
	Close() error
}

// UDPDatagramTransport implements DatagramTransport over a bound *net.UDPConn
// with zero per-datagram heap allocations and startup DSCP EF QoS marking.
type UDPDatagramTransport struct {
	conn      *net.UDPConn
	localAddr netip.AddrPort
}

var _ DatagramTransport = (*UDPDatagramTransport)(nil)

// ListenUDPTransport resolves host:port, binds a UDP socket, and applies
// best-effort DSCP EF (`0x2E` / TOS `0xB8`) socket options once at startup.
func ListenUDPTransport(
	host string,
	port int,
	logger *slog.Logger,
	setsockoptIntFn func(fd, level, opt, value int) error,
) (*UDPDatagramTransport, error) {
	addrStr := net.JoinHostPort(host, strconv.Itoa(port))
	udpAddr, err := net.ResolveUDPAddr("udp", addrStr)
	if err != nil {
		return nil, fmt.Errorf("mavlink: resolve UDP address %q: %w", addrStr, err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("mavlink: listen UDP %q: %w", addrStr, err)
	}
	var localAP netip.AddrPort
	var boundAddr netip.Addr
	if localUDP, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		localAP = localUDP.AddrPort()
		boundAddr = localAP.Addr()
	}
	configureUDPSocketDSCPEF(conn, boundAddr, logger, setsockoptIntFn)
	return &UDPDatagramTransport{
		conn:      conn,
		localAddr: localAP,
	}, nil
}

// ReadDatagram reads one UDP datagram into buf without allocating address structs.
func (t *UDPDatagramTransport) ReadDatagram(buf []byte) (int, netip.AddrPort, error) {
	return t.conn.ReadFromUDPAddrPort(buf)
}

// WriteDatagram writes payload to peer over the bound UDP socket.
func (t *UDPDatagramTransport) WriteDatagram(payload []byte, peer netip.AddrPort) error {
	_, err := t.conn.WriteToUDPAddrPort(payload, peer)
	return err
}

// LocalAddr returns the local UDP address bound at startup.
func (t *UDPDatagramTransport) LocalAddr() netip.AddrPort {
	return t.localAddr
}

// Close closes the underlying *net.UDPConn.
func (t *UDPDatagramTransport) Close() error {
	return t.conn.Close()
}

// UDPConn returns the underlying *net.UDPConn for existing package socket option tests.
func (t *UDPDatagramTransport) UDPConn() *net.UDPConn {
	return t.conn
}
