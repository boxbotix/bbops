package main

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"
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

	t.Run("explicit zero and out-of-range CLI values fail closed without sending packets", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		cases := []struct {
			name string
			args []string
		}{
			{"vehicles=0", []string{"-target", sink.LocalAddr().String(), "-vehicles", "0", "-duration", "15ms"}},
			{"vehicles=-1", []string{"-target", sink.LocalAddr().String(), "-vehicles", "-1"}},
			{"vehicles=26", []string{"-target", sink.LocalAddr().String(), "-vehicles", "26"}},
			{"start-sysid=0", []string{"-target", sink.LocalAddr().String(), "-start-sysid", "0"}},
			{"start-sysid=255", []string{"-target", sink.LocalAddr().String(), "-start-sysid", "255"}},
			{"hz=0", []string{"-target", sink.LocalAddr().String(), "-hz", "0", "-duration", "15ms"}},
			{"hz=51", []string{"-target", sink.LocalAddr().String(), "-hz", "51"}},
			{"heartbeat-hz=0", []string{"-target", sink.LocalAddr().String(), "-heartbeat-hz", "0", "-duration", "15ms"}},
			{"heartbeat-hz=11", []string{"-target", sink.LocalAddr().String(), "-heartbeat-hz", "11"}},
			{"deadman=0", []string{"-target", sink.LocalAddr().String(), "-deadman", "0s", "-duration", "15ms"}},
			{"deadman=-1ms", []string{"-target", sink.LocalAddr().String(), "-deadman", "-1ms"}},
		}
		for _, tc := range cases {
			var out, errBuf bytes.Buffer
			if code := runContext(context.Background(), tc.args, &out, &errBuf, "v0", "sha"); code != 1 {
				t.Errorf("%s: code = %d, want 1 (stderr=%q)", tc.name, code, errBuf.String())
			}
		}
		buf := make([]byte, 256)
		_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
		if n, _, rErr := sink.ReadFromUDP(buf); rErr == nil && n > 0 {
			t.Fatalf("rejected CLI invocations emitted %d unexpected UDP bytes", n)
		}
	})

	t.Run("omitted numeric flags keep defaults and stream cleanly", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		var out, errBuf bytes.Buffer
		code := runContext(context.Background(), []string{
			"-target", sink.LocalAddr().String(),
			"-duration", "120ms",
		}, &out, &errBuf, "v0.1.0-test", "deadbeef")
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "vehicles=3") || !strings.Contains(errBuf.String(), "bbops-mock-sitl stopped") {
			t.Fatalf("stderr missing default vehicles=3 / stop log: %q", errBuf.String())
		}
	})

	t.Run("bridge-sitl validates distinct endpoints and runs cleanly for bounded duration", func(t *testing.T) {
		sitlSock, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP sitl: %v", err)
		}
		defer func() { _ = sitlSock.Close() }()
		targetSock, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP target: %v", err)
		}
		defer func() { _ = targetSock.Close() }()

		var out, errBuf bytes.Buffer
		if code := runContext(context.Background(), []string{
			"-bridge-sitl", sitlSock.LocalAddr().String(),
			"-target", sitlSock.LocalAddr().String(),
		}, &out, &errBuf, "v0", "sha"); code != 1 {
			t.Fatalf("identical endpoints code = %d, want 1 (stderr=%q)", code, errBuf.String())
		}

		out.Reset()
		errBuf.Reset()
		if code := runContext(context.Background(), []string{
			"-bridge-sitl", sitlSock.LocalAddr().String(),
			"-target", targetSock.LocalAddr().String(),
			"-duration", "80ms",
		}, &out, &errBuf, "v0", "sha"); code != 0 {
			t.Fatalf("valid bridge run code = %d, want 0 (stderr=%q)", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "bbops-mock-sitl bridge stopped") {
			t.Fatalf("stderr missing bridge stop log: %q", errBuf.String())
		}
	})
}
