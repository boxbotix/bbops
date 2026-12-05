package main

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
)

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestMockSITLCLIEntrypoint(t *testing.T) {
	t.Run("version prints banner and exits zero", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runContext(context.Background(), []string{"-version"}, &out, &errBuf, "v0.1.0-dev", "abc1234")
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, errBuf.String())
		}
		if got, want := out.String(), "bbops-mock-sitl v0.1.0-dev (abc1234)\n"; got != want {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
		if errBuf.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", errBuf.String())
		}
	})

	t.Run("unknown flag or positional arg returns exit code 2", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if code := runContext(context.Background(), []string{"-bogus"}, &out, &errBuf, "v0", "sha"); code != 2 {
			t.Fatalf("unknown flag code = %d, want 2", code)
		}
		out.Reset()
		errBuf.Reset()
		if code := runContext(context.Background(), []string{"extra"}, &out, &errBuf, "v0", "sha"); code != 2 {
			t.Fatalf("positional arg code = %d, want 2", code)
		}
	})

	t.Run("invalid vehicles or start-sysid returns exit code 1", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if code := runContext(context.Background(), []string{"-vehicles", "26"}, &out, &errBuf, "v0", "sha"); code != 1 {
			t.Fatalf("vehicles=26 code = %d, want 1", code)
		}
		out.Reset()
		errBuf.Reset()
		if code := runContext(context.Background(), []string{"-start-sysid", "255"}, &out, &errBuf, "v0", "sha"); code != 1 {
			t.Fatalf("start-sysid=255 code = %d, want 1", code)
		}
	})

	t.Run("short bounded duration streams datagrams and exits cleanly", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		var out, errBuf bytes.Buffer
		code := runContext(context.Background(), []string{
			"-target", sink.LocalAddr().String(),
			"-vehicles", "3",
			"-hz", "10",
			"-duration", "120ms",
		}, &out, &errBuf, "v0.1.0-test", "deadbeef")
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "bbops-mock-sitl stopped") {
			t.Fatalf("stderr missing clean stop log: %q", errBuf.String())
		}
	})
}
