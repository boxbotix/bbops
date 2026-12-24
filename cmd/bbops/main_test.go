package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/host"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// spec: host-runtime / Host CLI version and flag entrypoint
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
func TestRunCLIEntrypoint(t *testing.T) {
	t.Run("version flag prints deterministic banner and exits zero", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"-version"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		if got, want := stdout.String(), "bbops v0.1.0-dev (abc1234)\n"; got != want {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("validate flag checks embedded SemEngine composition offline and exits zero", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"-validate"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		if got, want := stdout.String(), "bbops configuration valid\n"; got != want {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("validate flag rejects privileged port override with exit code one", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"-validate", "-http-port", "80"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if !strings.Contains(stderr.String(), "http-port") {
			t.Fatalf("stderr = %q, want diagnostic naming http-port", stderr.String())
		}

		stdout.Reset()
		stderr.Reset()
		code = run([]string{"-validate", "-mavlink-udp-port", "80"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "mavlink-udp-port") {
			t.Fatalf("mavlink-udp-port=80: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("validate flag rejects disabled mandatory component-manager or missing graph-gateway", func(t *testing.T) {
		disabledCompMgr := writeMutatedFlowFile(t, func(doc map[string]any) {
			services := doc["services"].(map[string]any)
			services["component-manager"] = map[string]any{"enabled": false, "config": map[string]any{}}
		})
		var stdout, stderr bytes.Buffer
		code := run([]string{"-validate", "-config", disabledCompMgr}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if !strings.Contains(stderr.String(), "mandatory service component-manager cannot be disabled") {
			t.Fatalf("stderr = %q, want mandatory service diagnostic", stderr.String())
		}

		disabledGateway := writeMutatedFlowFile(t, func(doc map[string]any) {
			components := doc["components"].(map[string]any)
			gw := components["graph-gateway"].(map[string]any)
			gw["enabled"] = false
		})
		stdout.Reset()
		stderr.Reset()
		code = run([]string{"-validate", "-config", disabledGateway}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if !strings.Contains(stderr.String(), "graph-gateway") {
			t.Fatalf("stderr = %q, want graph-gateway diagnostic", stderr.String())
		}
	})

	t.Run("validate and boot preserve valid operator flow files while failing closed on stale files missing mavlink-ingest", func(t *testing.T) {
		customPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			components := doc["components"].(map[string]any)
			telWS := components[host.TelemetryWSComponent].(map[string]any)
			telWS["config"].(map[string]any)["path"] = "/operator-file-ws"
		})
		diskBefore, err := os.ReadFile(customPath)
		if err != nil {
			t.Fatalf("ReadFile before: %v", err)
		}

		var valStdout, valStderr bytes.Buffer
		if code := run([]string{"-validate", "-config", customPath}, &valStdout, &valStderr, "v0.3.0", "abc1234"); code != 0 || valStdout.String() != "bbops configuration valid\n" {
			t.Fatalf("custom -validate: code=%d stdout=%q stderr=%q", code, valStdout.String(), valStderr.String())
		}

		// Customized valid files (bumped operator version 1.0.1, and extra disabled graph-index instance) also pass -validate.
		bumpedPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			doc["version"] = "1.0.1"
		})
		valStdout.Reset()
		valStderr.Reset()
		if code := run([]string{"-validate", "-config", bumpedPath}, &valStdout, &valStderr, "v0.3.0", "abc1234"); code != 0 || valStdout.String() != "bbops configuration valid\n" {
			t.Fatalf("bumped 1.0.1 -validate: code=%d stdout=%q stderr=%q", code, valStdout.String(), valStderr.String())
		}

		extraDisabledPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			components := doc["components"].(map[string]any)
			components["graph-index-canary"] = map[string]any{
				"type":    "processor",
				"name":    "graph-index",
				"enabled": false,
				"config":  map[string]any{},
			}
		})
		valStdout.Reset()
		valStderr.Reset()
		if code := run([]string{"-validate", "-config", extraDisabledPath}, &valStdout, &valStderr, "v0.3.0", "abc1234"); code != 0 || valStdout.String() != "bbops configuration valid\n" {
			t.Fatalf("extra disabled -validate: code=%d stdout=%q stderr=%q", code, valStdout.String(), valStderr.String())
		}

		// Stale legacy flow missing required mavlink-ingest fails closed without altering disk.
		staleLegacyPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			components := doc["components"].(map[string]any)
			delete(components, host.MAVLinkIngestComponent)
		})
		staleBefore, err := os.ReadFile(staleLegacyPath)
		if err != nil {
			t.Fatalf("ReadFile stale before: %v", err)
		}
		var badStdout, badStderr bytes.Buffer
		if code := run([]string{"-validate", "-config", staleLegacyPath}, &badStdout, &badStderr, "v0.3.0", "abc1234"); code != 1 || !strings.Contains(badStderr.String(), host.MAVLinkIngestComponent) {
			t.Fatalf("stale legacy -validate: code=%d stdout=%q stderr=%q, want exit 1 naming %s", code, badStdout.String(), badStderr.String(), host.MAVLinkIngestComponent)
		}
		if staleAfter, readErr := os.ReadFile(staleLegacyPath); readErr != nil || !bytes.Equal(staleAfter, staleBefore) {
			t.Fatalf("stale legacy flow file on disk was modified (err=%v)", readErr)
		}

		// Malformed flows (missing graph-ingest, or rogue enabled component) fail closed.
		malformedPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			components := doc["components"].(map[string]any)
			delete(components, "graph-ingest")
		})
		badStdout.Reset()
		badStderr.Reset()
		if code := run([]string{"-validate", "-config", malformedPath}, &badStdout, &badStderr, "v0.3.0", "abc1234"); code != 1 || !strings.Contains(badStderr.String(), "graph-ingest") {
			t.Fatalf("malformed -validate: code=%d stdout=%q stderr=%q, want exit 1 naming graph-ingest", code, badStdout.String(), badStderr.String())
		}

		roguePath := writeMutatedFlowFile(t, func(doc map[string]any) {
			components := doc["components"].(map[string]any)
			components["rogue-extra"] = map[string]any{"type": "input", "name": "websocket", "enabled": true, "config": map[string]any{}}
		})
		badStdout.Reset()
		badStderr.Reset()
		if code := run([]string{"-validate", "-config", roguePath}, &badStdout, &badStderr, "v0.3.0", "abc1234"); code != 1 || !strings.Contains(badStderr.String(), "rogue-extra") {
			t.Fatalf("rogue -validate: code=%d stdout=%q stderr=%q, want exit 1 naming rogue-extra", code, badStdout.String(), badStderr.String())
		}

		uiDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>custom-cfg</html>"), 0o600); err != nil {
			t.Fatalf("write index.html: %v", err)
		}
		d := startCLIDaemonEphemeral(t, cliDaemonSpec{
			includeMetrics: true,
			version:        "v0.3.0",
			commit:         "abc1234",
			buildArgs: func(ports []int, udpPort int) []string {
				return []string{
					"-config", customPath,
					"-data-dir", filepath.Join(t.TempDir(), "data"),
					"-ui-dir", uiDir,
					"-bind-host", "127.0.0.1",
					"-http-port", strconv.Itoa(ports[0]),
					"-telemetry-ws-port", strconv.Itoa(ports[1]),
					"-graph-ws-port", strconv.Itoa(ports[2]),
					"-metrics-port", strconv.Itoa(ports[3]),
					"-mavlink-udp-port", strconv.Itoa(udpPort),
				}
			},
		})
		if !strings.Contains(d.stderr.String(), "/operator-file-ws") ||
			!strings.Contains(d.stderr.String(), "mavlink_udp=127.0.0.1:"+strconv.Itoa(d.udpPort)) {
			d.stop(t)
			t.Fatalf("custom -config ready log missing preserved /operator-file-ws or mavlink_udp: %s", d.stderr.String())
		}
		resp, getErr := http.Get("http://127.0.0.1:" + strconv.Itoa(d.ports[0]) + "/readyz") //nolint:noctx
		if getErr != nil {
			d.stop(t)
			t.Fatalf("GET /readyz: %v", getErr)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			d.stop(t)
			t.Fatalf("/readyz status = %d, want 200", resp.StatusCode)
		}
		d.stop(t)

		diskAfter, err := os.ReadFile(customPath)
		if err != nil {
			t.Fatalf("ReadFile after: %v", err)
		}
		if !bytes.Equal(diskAfter, diskBefore) {
			t.Fatal("explicit flow file on disk was modified")
		}
	})

	t.Run("validate flag accepts null service configs with CLI port overrides without panicking", func(t *testing.T) {
		nullSvcPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			services := doc["services"].(map[string]any)
			services["service-manager"] = map[string]any{"enabled": true, "config": nil}
			services["metrics"] = map[string]any{"enabled": true, "config": nil}
		})
		var stdout, stderr bytes.Buffer
		code := run([]string{
			"-validate",
			"-config", nullSvcPath,
			"-http-port", "18080",
			"-metrics-port", "19090",
		}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		if got, want := stdout.String(), "bbops configuration valid\n"; got != want {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
	})

	t.Run("validate and startup share identical decision and diagnostic when override masks base-config error", func(t *testing.T) {
		maskedCollisionPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			services := doc["services"].(map[string]any)
			metrics := services["metrics"].(map[string]any)
			metrics["enabled"] = true
			metricsCfg := metrics["config"].(map[string]any)
			metricsCfg["port"] = 8080
		})
		dataDir := filepath.Join(t.TempDir(), "data")

		var valStdout, valStderr bytes.Buffer
		valCode := run([]string{
			"-validate",
			"-config", maskedCollisionPath,
			"-metrics-port", "19090",
		}, &valStdout, &valStderr, "v0.1.0-dev", "abc1234")

		startCtx, startCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer startCancel()
		var startStdout, startStderr bytes.Buffer
		startCode := runContext(startCtx, []string{
			"-config", maskedCollisionPath,
			"-data-dir", dataDir,
			"-metrics-port", "19090",
		}, &startStdout, &startStderr, "v0.1.0-dev", "abc1234")

		if valCode != 1 || startCode != 1 {
			t.Fatalf("codes = (validate=%d, startup=%d), want (1, 1) (valStderr=%q startStderr=%q)",
				valCode, startCode, valStderr.String(), startStderr.String())
		}
		if valStdout.Len() != 0 || startStdout.Len() != 0 {
			t.Fatalf("stdout = (validate=%q, startup=%q), want both empty", valStdout.String(), startStdout.String())
		}
		valDiag := strings.TrimPrefix(valStderr.String(), "validation error: ")
		startDiag := strings.TrimPrefix(startStderr.String(), "startup failed: ")
		if valDiag != startDiag {
			t.Fatalf("underlying diagnostics diverged: validate=%q vs startup=%q", valDiag, startDiag)
		}
		if !strings.Contains(valDiag, "port 8080 claimed by both service-manager and metrics") {
			t.Fatalf("diagnostic = %q, want base-config port collision message", valDiag)
		}
		if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
			t.Fatalf("startup touched dataDir %q despite offline base-config rejection (statErr=%v)", dataDir, statErr)
		}
	})

	t.Run("validate accepts SemEngine day-duration ENTITY max_age and rejects zero or negative durations", func(t *testing.T) {
		oneDayPath := writeMutatedFlowFile(t, func(doc map[string]any) {
			streams := doc["streams"].(map[string]any)
			entity := streams["ENTITY"].(map[string]any)
			entity["max_age"] = "1d"
		})
		var stdout, stderr bytes.Buffer
		code := run([]string{"-validate", "-config", oneDayPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 0 || stdout.String() != "bbops configuration valid\n" {
			t.Fatalf("1d max_age: code=%d stdout=%q stderr=%q, want 0 valid", code, stdout.String(), stderr.String())
		}

		for _, badMaxAge := range []string{"0d", "-1d", "bogus"} {
			badPath := writeMutatedFlowFile(t, func(doc map[string]any) {
				streams := doc["streams"].(map[string]any)
				entity := streams["ENTITY"].(map[string]any)
				entity["max_age"] = badMaxAge
			})
			stdout.Reset()
			stderr.Reset()
			code = run([]string{"-validate", "-config", badPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
			if code != 1 || stdout.Len() != 0 {
				t.Fatalf("max_age=%q: code=%d stdout=%q stderr=%q, want exit 1", badMaxAge, code, stdout.String(), stderr.String())
			}
		}
	})

	t.Run("unknown flag writes diagnostic to stderr and exits two", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"-bogus"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if !strings.Contains(stderr.String(), "bogus") {
			t.Fatalf("stderr = %q, want diagnostic naming unknown flag", stderr.String())
		}
	})

	t.Run("unexpected positional argument writes diagnostic to stderr and exits two", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"extra"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		if !strings.Contains(stderr.String(), "extra") {
			t.Fatalf("stderr = %q, want diagnostic naming unexpected argument", stderr.String())
		}
	})

	t.Run("daemon mode gates UI admission and ready log on actual ADR-109 readiness", func(t *testing.T) {
		uiDir := t.TempDir()
		const wantIndex = "<html>cli-cop</html>"
		if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte(wantIndex), 0o600); err != nil {
			t.Fatalf("write index.html: %v", err)
		}

		d := startCLIDaemonEphemeral(t, cliDaemonSpec{
			includeMetrics: true,
			waitHealthOnly: true,
			version:        "v0.1.0-dev",
			commit:         "abc1234",
			buildArgs: func(ports []int, udpPort int) []string {
				return []string{
					"-data-dir", t.TempDir(),
					"-ui-dir", uiDir,
					"-bind-host", "127.0.0.1",
					"-http-port", strconv.Itoa(ports[0]),
					"-telemetry-ws-port", strconv.Itoa(ports[1]),
					"-graph-ws-port", strconv.Itoa(ports[2]),
					"-metrics-port", strconv.Itoa(ports[3]),
					"-mavlink-udp-port", strconv.Itoa(udpPort),
				}
			},
		})
		t.Cleanup(d.cancel)
		baseURL := "http://127.0.0.1:" + strconv.Itoa(d.ports[0])
		stderr := d.stderr
		done := d.done
		cancel := d.cancel
		udpPorts := []int{d.udpPort}

		// During cold-start interval before graph-websocket catches up on ENTITY_STATES,
		// /readyz is 503, / is 503 NOT READY, and "bbops host ready" must not be logged yet.
		readyResp, err := http.Get(baseURL + "/readyz") //nolint:noctx
		if err != nil {
			t.Fatalf("GET /readyz: %v", err)
		}
		_ = readyResp.Body.Close()
		if readyResp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("cold-start /readyz status = %d, want 503", readyResp.StatusCode)
		}
		rootResp, err := http.Get(baseURL + "/") //nolint:noctx
		if err != nil {
			t.Fatalf("GET /: %v", err)
		}
		rootBody, _ := io.ReadAll(rootResp.Body)
		_ = rootResp.Body.Close()
		if rootResp.StatusCode != http.StatusServiceUnavailable || string(rootBody) != "NOT READY" {
			t.Fatalf("cold-start GET / = %d %q, want 503 NOT READY", rootResp.StatusCode, string(rootBody))
		}
		if strings.Contains(stderr.String(), "bbops host ready") {
			t.Fatalf("CLI logged 'bbops host ready' before /readyz reached 200: %s", stderr.String())
		}

		// Wait with a bounded check for transition to 200 READY, SPA admission, and ready log.
		deadline := time.Now().Add(15 * time.Second)
		ready := false
		for time.Now().Before(deadline) {
			select {
			case code := <-done:
				t.Fatalf("CLI daemon exited early with code %d (stderr=%s)", code, stderr.String())
			default:
			}
			resp, reqErr := http.Get(baseURL + "/readyz") //nolint:noctx
			if reqErr == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK && strings.Contains(stderr.String(), "bbops host ready") {
					ready = true
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !ready {
			cancel()
			t.Fatalf("CLI daemon never transitioned to /readyz 200 + ready log (stderr=%s)", stderr.String())
		}
		wantUDPField := "mavlink_udp=127.0.0.1:" + strconv.Itoa(udpPorts[0])
		if !strings.Contains(stderr.String(), wantUDPField) {
			t.Fatalf("expected %s in ready stderr, got:\n%s", wantUDPField, stderr.String())
		}

		rootResp2, err := http.Get(baseURL + "/") //nolint:noctx
		if err != nil {
			t.Fatalf("post-ready GET /: %v", err)
		}
		rootBody2, _ := io.ReadAll(rootResp2.Body)
		_ = rootResp2.Body.Close()
		if rootResp2.StatusCode != http.StatusOK || string(rootBody2) != wantIndex {
			t.Fatalf("post-ready GET / = %d %q, want 200 %q", rootResp2.StatusCode, string(rootBody2), wantIndex)
		}

		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr=%s)", code, stderr.String())
			}
		case <-time.After(15 * time.Second):
			t.Fatal("CLI daemon did not stop after context cancellation")
		}
	})

	t.Run("external nats-url credentials never leak to stderr for token or user-password auth", func(t *testing.T) {
		const (
			tokenFixture = "tok_secret_fixture_918273"
			userFixture  = "op_user_fixture_4411"
			passFixture  = "op_pass_fixture_8822"
		)

		authCases := []struct {
			name      string
			srvOpts   *natsserver.Options
			buildURL  func(hostPort string) string
			forbidden []string
		}{
			{
				name: "token-only userinfo",
				srvOpts: &natsserver.Options{
					Host:          "127.0.0.1",
					Port:          -1,
					NoLog:         true,
					NoSigs:        true,
					JetStream:     true,
					Authorization: tokenFixture,
				},
				buildURL: func(hostPort string) string {
					return "nats://" + tokenFixture + "@" + hostPort
				},
				forbidden: []string{tokenFixture},
			},
			{
				name: "username and password userinfo",
				srvOpts: &natsserver.Options{
					Host:      "127.0.0.1",
					Port:      -1,
					NoLog:     true,
					NoSigs:    true,
					JetStream: true,
					Username:  userFixture,
					Password:  passFixture,
				},
				buildURL: func(hostPort string) string {
					return "nats://" + userFixture + ":" + passFixture + "@" + hostPort
				},
				forbidden: []string{userFixture, passFixture},
			},
		}

		for _, tc := range authCases {
			t.Run(tc.name, func(t *testing.T) {
				tc.srvOpts.StoreDir = t.TempDir()
				srv, err := natsserver.NewServer(tc.srvOpts)
				if err != nil {
					t.Fatalf("new external NATS server: %v", err)
				}
				srv.Start()
				t.Cleanup(func() {
					srv.Shutdown()
					srv.WaitForShutdown()
				})
				if !srv.ReadyForConnections(10 * time.Second) {
					t.Fatal("external NATS server not ready")
				}

				hostPort := strings.TrimPrefix(srv.ClientURL(), "nats://")
				credURL := tc.buildURL(hostPort)
				wantRedacted := "nats://" + hostPort

				d := startCLIDaemonEphemeral(t, cliDaemonSpec{
					includeMetrics: false,
					version:        "v0.1.0-dev",
					commit:         "abc1234",
					buildArgs: func(ports []int, udpPort int) []string {
						return []string{
							"-nats-url", credURL,
							"-ui-dir", t.TempDir(),
							"-bind-host", "127.0.0.1",
							"-http-port", strconv.Itoa(ports[0]),
							"-telemetry-ws-port", strconv.Itoa(ports[1]),
							"-graph-ws-port", strconv.Itoa(ports[2]),
							"-mavlink-udp-port", strconv.Itoa(udpPort),
						}
					},
				})
				d.stop(t)

				combined := d.stdout.String() + "\n" + d.stderr.String()
				if !strings.Contains(d.stderr.String(), "nats="+wantRedacted) {
					t.Fatalf("expected redacted nats=%s in stderr, got:\n%s", wantRedacted, d.stderr.String())
				}
				for _, secret := range tc.forbidden {
					if strings.Contains(combined, secret) {
						t.Fatalf("credential fixture %q leaked into CLI output:\n%s", secret, combined)
					}
				}
			})
		}
	})

	t.Run("help documents opt-in metrics-port and default daemon boot keeps metrics disabled", func(t *testing.T) {
		var helpOut, helpErr bytes.Buffer
		if code := run([]string{"-h"}, &helpOut, &helpErr, "v0.1.0-dev", "abc1234"); code != 2 {
			t.Fatalf("-h exit = %d, want 2", code)
		}
		if !strings.Contains(helpErr.String(), "enable and override Prometheus metrics port (1024..65535; <0 disables)") {
			t.Fatalf("-h stderr missing updated -metrics-port usage:\n%s", helpErr.String())
		}

		d := startCLIDaemonEphemeral(t, cliDaemonSpec{
			includeMetrics: false,
			version:        "v0.1.0-dev",
			commit:         "abc1234",
			buildArgs: func(ports []int, udpPort int) []string {
				return []string{
					"-data-dir", t.TempDir(),
					"-ui-dir", t.TempDir(),
					"-http-port", strconv.Itoa(ports[0]),
					"-telemetry-ws-port", strconv.Itoa(ports[1]),
					"-graph-ws-port", strconv.Itoa(ports[2]),
					"-mavlink-udp-port", strconv.Itoa(udpPort),
				}
			},
		})
		d.stop(t)
		if strings.Contains(d.stderr.String(), "Metrics service started") {
			t.Fatalf("default daemon unexpectedly started Metrics service when -metrics-port was omitted:\n%s", d.stderr.String())
		}
		if !strings.Contains(d.stderr.String(), "telemetry_ws=ws://127.0.0.1:"+strconv.Itoa(d.ports[1])+"/ws") ||
			!strings.Contains(d.stderr.String(), "graph_ws=ws://127.0.0.1:"+strconv.Itoa(d.ports[2])+"/ws") {
			t.Fatalf("expected loopback telemetry_ws and graph_ws in ready stderr, got:\n%s", d.stderr.String())
		}
	})
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestRunCLITilesDirValidation(t *testing.T) {
	validDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-validate", "-tiles-dir", validDir}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 || stdout.String() != "bbops configuration valid\n" {
		t.Fatalf("valid -tiles-dir -validate: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	missingDir := filepath.Join(t.TempDir(), "missing-tiles")
	dataDir := filepath.Join(t.TempDir(), "untouched-data")
	stdout.Reset()
	stderr.Reset()
	valCode := run([]string{"-validate", "-tiles-dir", missingDir}, &stdout, &stderr, "v0.1.0-dev", "abc1234")

	startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var startOut, startErr bytes.Buffer
	startCode := runContext(startCtx, []string{"-tiles-dir", missingDir, "-data-dir", dataDir}, &startOut, &startErr, "v0.1.0-dev", "abc1234")

	if valCode != 1 || startCode != 1 {
		t.Fatalf("codes = (validate=%d, startup=%d), want (1, 1)", valCode, startCode)
	}
	if !strings.Contains(stderr.String(), "tiles-dir") || !strings.Contains(startErr.String(), "tiles-dir") {
		t.Fatalf("missing tiles-dir diagnostic: val=%q start=%q", stderr.String(), startErr.String())
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("startup created dataDir %q despite invalid -tiles-dir (err=%v)", dataDir, err)
	}

	// Startup and -validate refuse a vector OGC source in sources.json lacking mandatory vector_layers.
	missingVecLayersDir := t.TempDir()
	badSourcesJSON := `{"ogc_sources":[{"id":"contours","protocol":"ogc-tiles","kind":"vector","upstream_url":"https://maps.example.org/tiles/{z}/{x}/{y}.mlt"}]}`
	if err := os.WriteFile(filepath.Join(missingVecLayersDir, "sources.json"), []byte(badSourcesJSON), 0o600); err != nil {
		t.Fatalf("write sources.json: %v", err)
	}
	vecDataDir := filepath.Join(t.TempDir(), "untouched-vec-data")
	stdout.Reset()
	stderr.Reset()
	vecValCode := run([]string{"-validate", "-tiles-dir", missingVecLayersDir}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
	vecStartOut := bytes.Buffer{}
	vecStartErr := bytes.Buffer{}
	vecStartCode := runContext(startCtx, []string{"-tiles-dir", missingVecLayersDir, "-data-dir", vecDataDir}, &vecStartOut, &vecStartErr, "v0.1.0-dev", "abc1234")
	if vecValCode != 1 || vecStartCode != 1 {
		t.Fatalf("missing vector_layers codes = (validate=%d, startup=%d), want (1, 1)", vecValCode, vecStartCode)
	}
	if !strings.Contains(stderr.String(), "vector_layers") || !strings.Contains(vecStartErr.String(), "vector_layers") {
		t.Fatalf("missing vector_layers diagnostic: val=%q start=%q", stderr.String(), vecStartErr.String())
	}
	if _, err := os.Stat(vecDataDir); !os.IsNotExist(err) {
		t.Fatalf("startup created dataDir %q despite invalid vector OGC source (err=%v)", vecDataDir, err)
	}
}

// spec: host-runtime / Optional host COP feed configuration validation, vocabulary registration, and lifecycle management
func TestRunCLICOPFeedsValidation(t *testing.T) {
	// 1. Zero-flag -validate succeeds cleanly.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-validate"}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 {
		t.Fatalf("zero-flag -validate code = %d, stderr=%q", code, stderr.String())
	}

	// 2. Disallowed remote host in -cop-feeds fails both -validate and startup before creating dataDir.
	dir := t.TempDir()
	badFeedsPath := filepath.Join(dir, "bad-feeds.json")
	if err := os.WriteFile(badFeedsPath, []byte(`{"feeds":[{"id":"remote","type":"csapi","url":"https://unlisted.example/csapi"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(dir, "untouched-data")
	stdout.Reset()
	stderr.Reset()
	valCode := run([]string{"-validate", "-cop-feeds", badFeedsPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
	startCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var startOut, startErr bytes.Buffer
	startCode := runContext(startCtx, []string{"-cop-feeds", badFeedsPath, "-data-dir", dataDir}, &startOut, &startErr, "v0.1.0-dev", "abc1234")
	if valCode != 1 || startCode != 1 {
		t.Fatalf("invalid -cop-feeds codes = (validate=%d, startup=%d), want (1, 1)", valCode, startCode)
	}
	if !strings.Contains(stderr.String(), "allowed_hosts") || !strings.Contains(startErr.String(), "allowed_hosts") {
		t.Fatalf("missing allowed_hosts diagnostic: val=%q start=%q", stderr.String(), startErr.String())
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("startup created dataDir %q despite invalid -cop-feeds", dataDir)
	}

	// 3. Valid loopback CS API -cop-feeds file passes offline -validate without dialing.
	okFeedsPath := filepath.Join(dir, "ok-feeds.json")
	if err := os.WriteFile(okFeedsPath, []byte(`{"feeds":[{"id":"local-csapi","type":"csapi","url":"http://127.0.0.1:18090","poll_interval":"1s"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-cop-feeds", okFeedsPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 {
		t.Fatalf("valid -cop-feeds -validate code = %d, stderr=%q", code, stderr.String())
	}
}

// spec: host-runtime / Disabled-by-default TAK client host composition and offline validation
func TestRunCLITAKValidateOffline(t *testing.T) {
	dir := t.TempDir()

	// 1. Disabled TAK config passes offline -validate without certs or endpoints.
	disabledPath := filepath.Join(dir, "tak-disabled.json")
	if err := os.WriteFile(disabledPath, []byte(`{"enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-validate", "-tak-config", disabledPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 {
		t.Fatalf("disabled -tak-config -validate code=%d stderr=%q", code, stderr.String())
	}

	// 2. Generate self-signed test PEMs to validate an enabled config pointing at an unlistening port offline (no TCP dial).
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "cli-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(dir, "cli-secret-ca.pem")
	certPath := filepath.Join(dir, "cli-secret-cert.pem")
	keyPath := filepath.Join(dir, "cli-secret-key.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	validCfg, _ := json.Marshal(map[string]any{
		"enabled":     true,
		"server_slug": "lab",
		"address":     "127.0.0.1:18089",
		"server_name": "tak.lab.internal",
		"ca_file":     caPath,
		"cert_file":   certPath,
		"key_file":    keyPath,
	})
	validPath := filepath.Join(dir, "tak-valid.json")
	if err := os.WriteFile(validPath, validCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-tak-config", validPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 {
		t.Fatalf("valid enabled -tak-config -validate code=%d stderr=%q", code, stderr.String())
	}

	// 3. Invalid bounds and missing PEM fail offline -validate with exit 1 without leaking credential paths.
	badCfg, _ := json.Marshal(map[string]any{
		"enabled":      true,
		"server_slug":  "lab",
		"address":      "127.0.0.1:8089",
		"ca_file":      caPath,
		"cert_file":    certPath,
		"key_file":     filepath.Join(dir, "never-echo-missing-key.pem"),
		"max_contacts": 512,
	})
	badPath := filepath.Join(dir, "tak-bad.json")
	if err := os.WriteFile(badPath, badCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-tak-config", badPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 1 {
		t.Fatalf("invalid -tak-config -validate code=%d, want 1", code)
	}
	if strings.Contains(stderr.String(), "never-echo-missing-key.pem") {
		t.Fatalf("stderr leaked credential path: %q", stderr.String())
	}

	// 4. Opt-in sharing config validates offline (valid allow_sysids passes; invalid sysid/rate fails closed).
	validShareCfg, _ := json.Marshal(map[string]any{
		"enabled":     true,
		"server_slug": "lab",
		"address":     "127.0.0.1:18089",
		"server_name": "tak.lab.internal",
		"ca_file":     caPath,
		"cert_file":   certPath,
		"key_file":    keyPath,
		"sharing": map[string]any{
			"enabled":         true,
			"allow_sysids":    []int{1, 3},
			"min_interval_ms": 1000,
			"stale_sec":       15,
		},
	})
	validSharePath := filepath.Join(dir, "tak-share-valid.json")
	if err := os.WriteFile(validSharePath, validShareCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-tak-config", validSharePath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 {
		t.Fatalf("valid sharing -tak-config -validate code=%d stderr=%q", code, stderr.String())
	}

	badShareCfg, _ := json.Marshal(map[string]any{
		"enabled":     true,
		"server_slug": "lab",
		"address":     "127.0.0.1:18089",
		"server_name": "tak.lab.internal",
		"ca_file":     caPath,
		"cert_file":   certPath,
		"key_file":    keyPath,
		"sharing": map[string]any{
			"enabled":         true,
			"allow_sysids":    []int{0},
			"min_interval_ms": 500,
		},
	})
	badSharePath := filepath.Join(dir, "tak-share-bad.json")
	if err := os.WriteFile(badSharePath, badShareCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-tak-config", badSharePath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 1 {
		t.Fatalf("invalid sharing -tak-config -validate code=%d, want 1", code)
	}

	// 5. Overflowing integer duration tokens must fail offline -validate on both 32-bit and 64-bit Go builds
	// (using json.Number so 64-bit literals stay portable on 32-bit Go while emitting exact JSON integer tokens).
	for _, tc := range []struct {
		name    string
		sharing map[string]any
	}{
		{name: "min_interval_ms overflow", sharing: map[string]any{"enabled": true, "min_interval_ms": json.Number("18446744074710")}},
		{name: "max_export_age_ms overflow", sharing: map[string]any{"enabled": true, "max_export_age_ms": json.Number("18446744074710")}},
		{name: "stale_sec overflow", sharing: map[string]any{"enabled": true, "stale_sec": json.Number("18446744089")}},
	} {
		ovCfg, _ := json.Marshal(map[string]any{
			"enabled":     true,
			"server_slug": "lab",
			"address":     "127.0.0.1:18089",
			"server_name": "tak.lab.internal",
			"ca_file":     caPath,
			"cert_file":   certPath,
			"key_file":    keyPath,
			"sharing":     tc.sharing,
		})
		ovPath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".json")
		if err := os.WriteFile(ovPath, ovCfg, 0o600); err != nil {
			t.Fatal(err)
		}
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{"-validate", "-tak-config", ovPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 1 {
			t.Fatalf("%s -validate code=%d, want 1", tc.name, code)
		}
	}
}

// spec: host-runtime / Optional Copilot configuration validation, annotation projection wiring, and COP director HTTP routes
func TestCopilotConfigOfflineValidate(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "copilot-valid.json")
	if err := os.WriteFile(validPath, []byte(`{
		"enabled": true,
		"mode": "openai-compatible-http",
		"endpoint_url": "http://127.0.0.1:11434/v1/chat/completions",
		"model": "local-analyst",
		"session_ttl_sec": 300
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-validate", "-copilot-config", validPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 0 {
		t.Fatalf("valid -copilot-config -validate code=%d stderr=%q", code, stderr.String())
	}

	badPath := filepath.Join(dir, "copilot-bad.json")
	if err := os.WriteFile(badPath, []byte(`{
		"enabled": true,
		"mode": "openai-compatible-http",
		"endpoint_url": "https://unlisted.example.com/v1/chat/completions",
		"model": "remote-analyst"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-copilot-config", badPath}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); code != 1 {
		t.Fatalf("invalid -copilot-config -validate code=%d, want 1 (stderr=%q)", code, stderr.String())
	}
}

// spec: host-runtime / Decoupled MAVLink UDP LAN bind host, loopback HTTP default, and repeatable peer allowlist CLI overrides
func TestRunCLIMAVLinkLANBindAndRepeatablePeerAllowlistValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer

	// Valid pinned LAN bind with repeatable single-value -mavlink-allow-peer exits 0.
	code := run([]string{
		"-validate",
		"-mavlink-bind-host", "192.168.50.10",
		"-mavlink-allow-peer", "192.168.50.2",
		"-mavlink-allow-peer", "10.42.0.0/24",
	}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
	if code != 0 || stdout.String() != "bbops configuration valid\n" {
		t.Fatalf("pinned LAN -validate: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// Loopback bind preserves explicit /0 allowlists across IPv4, IPv6, and IPv4-mapped IPv6 (exit 0).
	for _, loopArgs := range [][]string{
		{"-validate", "-mavlink-allow-peer", "0.0.0.0/0"},
		{"-validate", "-mavlink-allow-peer", "::/0"},
		{"-validate", "-mavlink-allow-peer", "::ffff:0.0.0.0/96"},
	} {
		stdout.Reset()
		stderr.Reset()
		if got := run(loopArgs, &stdout, &stderr, "v0.1.0-dev", "abc1234"); got != 0 || stdout.String() != "bbops configuration valid\n" {
			t.Fatalf("loopback args %v: code=%d stdout=%q stderr=%q, want 0 valid", loopArgs, got, stdout.String(), stderr.String())
		}
	}

	// Unpinned non-loopback bind, catch-all /0 on LAN, IPv4-mapped /96 on LAN, and comma-joined syntax fail validation (exit 1).
	for _, args := range [][]string{
		{"-validate", "-mavlink-bind-host", "192.168.50.10"},
		{"-validate", "-mavlink-bind-host", "0.0.0.0"},
		{"-validate", "-mavlink-bind-host", "192.168.50.10", "-mavlink-allow-peer", "0.0.0.0/0"},
		{"-validate", "-mavlink-bind-host", "192.168.50.10", "-mavlink-allow-peer", "::/0"},
		{"-validate", "-mavlink-bind-host", "192.168.50.10", "-mavlink-allow-peer", "::ffff:0.0.0.0/96"},
		{"-validate", "-mavlink-bind-host", "192.168.50.10", "-mavlink-allow-peer", "192.168.50.2,10.42.0.0/24"},
	} {
		stdout.Reset()
		stderr.Reset()
		if got := run(args, &stdout, &stderr, "v0.1.0-dev", "abc1234"); got != 1 {
			t.Fatalf("args %v: code=%d, want 1 (stdout=%q stderr=%q)", args, got, stdout.String(), stderr.String())
		}
	}

	// Empty -mavlink-allow-peer value fails flag parsing with exit 2.
	stdout.Reset()
	stderr.Reset()
	if got := run([]string{"-validate", "-mavlink-allow-peer", "   "}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); got != 2 {
		t.Fatalf("empty -mavlink-allow-peer: code=%d, want 2 (stderr=%q)", got, stderr.String())
	}
}

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func TestAllowedHostCLIFlagValidationAndRuntime(t *testing.T) {
	// 1. Repeatable -allowed-host HOST (including valid hex-looking DNS label under ordinary suffix) passes offline -validate.
	var stdout, stderr bytes.Buffer
	code := run([]string{"-validate", "-allowed-host", "gcs.boxbotix.local", "-allowed-host", "192.168.1.50", "-allowed-host", "0x1.boxbotix.local"}, &stdout, &stderr, "v0.1.0-dev", "abc1234")
	if code != 0 || stdout.String() != "bbops configuration valid\n" {
		t.Fatalf("valid repeatable -allowed-host -validate: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// Wildcard -bind-host continues mapping to loopback and passes offline -validate.
	stdout.Reset()
	stderr.Reset()
	if c := run([]string{"-validate", "-bind-host", "0.0.0.0", "-mavlink-udp-port=-1"}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 0 || stdout.String() != "bbops configuration valid\n" {
		t.Fatalf("wildcard -bind-host 0.0.0.0 -validate: code=%d stdout=%q stderr=%q", c, stdout.String(), stderr.String())
	}

	// Invalid -bind-host and invalid WS hosts in file config fail offline -validate and startup before initializing JetStream
	// and never disclose raw rejected host strings or synthetic credentials in stdout/stderr.
	const syntheticSecret = "s3cr3t_cli_pw_106"
	for _, badBind := range []string{"localhost.", "0x0", "0x7f000001", "gcs.boxbotix.local:80", "ws://op:" + syntheticSecret + "@127.0.0.1:8081/ws"} {
		stdout.Reset()
		stderr.Reset()
		if c := run([]string{"-validate", "-bind-host", badBind, "-mavlink-udp-port=-1"}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 1 || stderr.Len() == 0 {
			t.Fatalf("-validate -bind-host %q: code=%d stderr=%q, want 1", badBind, c, stderr.String())
		}
		if strings.Contains(stdout.String(), syntheticSecret) || strings.Contains(stderr.String(), syntheticSecret) {
			t.Fatalf("-validate -bind-host disclosed synthetic credential in output: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		dataDir := filepath.Join(t.TempDir(), "untouched-data")
		stdout.Reset()
		stderr.Reset()
		if c := run([]string{"-data-dir", dataDir, "-bind-host", badBind, "-mavlink-udp-port=-1"}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 1 || stderr.Len() == 0 {
			t.Fatalf("startup -bind-host %q: code=%d stderr=%q, want 1", badBind, c, stderr.String())
		}
		if strings.Contains(stdout.String(), syntheticSecret) || strings.Contains(stderr.String(), syntheticSecret) {
			t.Fatalf("startup -bind-host disclosed synthetic credential in output: stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
			t.Fatalf("startup -bind-host %q created data dir %q before failing validation", badBind, dataDir)
		}
	}
	for _, wsComp := range []string{host.TelemetryWSComponent, host.GraphWSComponent} {
		for _, badVal := range []string{"0x0", "ws://op:" + syntheticSecret + "@127.0.0.1:8081/ws"} {
			badCfg := writeMutatedFlowFile(t, func(doc map[string]any) {
				comps := doc["components"].(map[string]any)
				comp := comps[wsComp].(map[string]any)
				cfg := comp["config"].(map[string]any)
				ports := cfg["ports"].(map[string]any)
				outputs := ports["outputs"].([]any)
				out := outputs[0].(map[string]any)
				out["config"].(map[string]any)["host"] = badVal
			})
			stdout.Reset()
			stderr.Reset()
			if c := run([]string{"-validate", "-config", badCfg, "-mavlink-udp-port=-1"}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 1 || !strings.Contains(stderr.String(), wsComp) {
				t.Fatalf("-validate -config (%s): code=%d stderr=%q, want 1 naming %s", wsComp, c, stderr.String(), wsComp)
			}
			if strings.Contains(stdout.String(), syntheticSecret) || strings.Contains(stderr.String(), syntheticSecret) {
				t.Fatalf("-validate -config (%s) disclosed synthetic credential: stderr=%q", wsComp, stderr.String())
			}
			dataDir := filepath.Join(t.TempDir(), "untouched-cfg-data")
			stdout.Reset()
			stderr.Reset()
			if c := run([]string{"-data-dir", dataDir, "-config", badCfg, "-mavlink-udp-port=-1"}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 1 || !strings.Contains(stderr.String(), wsComp) {
				t.Fatalf("startup -config (%s): code=%d stderr=%q, want 1 naming %s", wsComp, c, stderr.String(), wsComp)
			}
			if strings.Contains(stdout.String(), syntheticSecret) || strings.Contains(stderr.String(), syntheticSecret) {
				t.Fatalf("startup -config (%s) disclosed synthetic credential: stderr=%q", wsComp, stderr.String())
			}
			if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
				t.Fatalf("startup -config (%s) created data dir %q before failing validation", wsComp, dataDir)
			}
		}
	}

	// 2. Port-bearing, wildcard, hex-IPv4, credential-bearing, comma-separated, and malformed -allowed-host values fail both -validate and startup before bind without echoing credentials.
	for _, bad := range []string{
		"gcs.boxbotix.local:80",
		"0.0.0.0",
		"::",
		"0x0",
		"0x7f000001",
		"127.0.0.0x1",
		"*.boxbotix.local",
		"a.local,b.local",
		"http://gcs.boxbotix.local",
		"http://op:" + syntheticSecret + "@127.0.0.1:8080",
		"",
	} {
		stdout.Reset()
		stderr.Reset()
		if c := run([]string{"-validate", "-allowed-host", bad}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 1 || !strings.Contains(stderr.String(), "allowed-host") {
			t.Fatalf("-validate -allowed-host %q: code=%d stderr=%q, want 1 naming allowed-host", bad, c, stderr.String())
		}
		if strings.Contains(stdout.String(), syntheticSecret) || strings.Contains(stderr.String(), syntheticSecret) {
			t.Fatalf("-validate -allowed-host disclosed synthetic credential: stderr=%q", stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if c := run([]string{"-data-dir", filepath.Join(t.TempDir(), "data"), "-allowed-host", bad}, &stdout, &stderr, "v0.1.0-dev", "abc1234"); c != 1 || !strings.Contains(stderr.String(), "allowed-host") {
			t.Fatalf("startup -allowed-host %q: code=%d stderr=%q, want 1 naming allowed-host", bad, c, stderr.String())
		}
		if strings.Contains(stdout.String(), syntheticSecret) || strings.Contains(stderr.String(), syntheticSecret) {
			t.Fatalf("startup -allowed-host disclosed synthetic credential: stderr=%q", stderr.String())
		}
	}

	// 3. Live daemon with -allowed-host gcs.boxbotix.local admits Host gcs.boxbotix.local + Origin http://GCS.BOXBOTIX.LOCAL:80
	// while rejecting DNS-rebinding evil.example with 403.
	d := startCLIDaemonEphemeral(t, cliDaemonSpec{
		includeMetrics: false,
		version:        "v0.1.0-dev",
		commit:         "abc1234",
		buildArgs: func(ports []int, udpPort int) []string {
			return []string{
				"-data-dir", filepath.Join(t.TempDir(), "data"),
				"-ui-dir", t.TempDir(),
				"-bind-host", "127.0.0.1",
				"-http-port", strconv.Itoa(ports[0]),
				"-telemetry-ws-port", strconv.Itoa(ports[1]),
				"-graph-ws-port", strconv.Itoa(ports[2]),
				"-mavlink-udp-port", strconv.Itoa(udpPort),
				"-allowed-host", "gcs.boxbotix.local",
			}
		},
	})
	defer d.cancel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	baseURL := "http://127.0.0.1:" + strconv.Itoa(d.ports[0])
	client := &http.Client{Timeout: 5 * time.Second}

	okReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/cop/copilot/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	okReq.Host = "gcs.boxbotix.local"
	okReq.Header.Set("Origin", "http://GCS.BOXBOTIX.LOCAL:80")
	okResp, err := client.Do(okReq)
	if err != nil {
		d.stop(t)
		t.Fatalf("allowlisted GET /cop/copilot/status: %v", err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		d.stop(t)
		t.Fatalf("allowlisted GET /cop/copilot/status = %d, want 200", okResp.StatusCode)
	}

	badReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/cop/copilot/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	badReq.Host = "evil.example"
	badReq.Header.Set("Origin", "http://evil.example")
	badResp, err := client.Do(badReq)
	if err != nil {
		d.stop(t)
		t.Fatalf("DNS-rebinding GET /cop/copilot/status: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		d.stop(t)
		t.Fatalf("DNS-rebinding GET /cop/copilot/status = %d, want 403", badResp.StatusCode)
	}

	d.stop(t)
}

type cliDaemonSpec struct {
	includeMetrics bool
	waitHealthOnly bool
	version        string
	commit         string
	buildArgs      func(ports []int, udpPort int) []string
}

type cliDaemonHandle struct {
	ports   []int
	udpPort int
	stdout  *syncBuffer
	stderr  *syncBuffer
	cancel  context.CancelFunc
	done    <-chan int
}

func (h *cliDaemonHandle) stop(t *testing.T) {
	t.Helper()
	h.cancel()
	select {
	case code := <-h.done:
		if code != 0 {
			t.Fatalf("CLI daemon exit code = %d, want 0 (stderr=%s)", code, h.stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("CLI daemon did not exit within 15s after cancel (stderr=%s)", h.stderr.String())
	}
}

func startCLIDaemonEphemeral(t *testing.T, spec cliDaemonSpec) *cliDaemonHandle {
	t.Helper()
	const maxAttempts = 4
	tcpCount := 3
	if spec.includeMetrics {
		tcpCount = 4
	}
	var lastStderr string
	for attempt := range maxAttempts {
		ports, err := host.AllocateLoopbackPorts(tcpCount)
		if err != nil {
			t.Fatalf("AllocateLoopbackPorts(%d): %v", tcpCount, err)
		}
		udpPorts, err := host.AllocateLoopbackUDPPorts(1)
		if err != nil {
			t.Fatalf("AllocateLoopbackUDPPorts(1): %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		stdout := &syncBuffer{}
		stderr := &syncBuffer{}
		done := make(chan int, 1)
		args := spec.buildArgs(ports, udpPorts[0])
		go func() {
			done <- runContext(ctx, args, stdout, stderr, spec.version, spec.commit)
		}()

		baseURL := "http://127.0.0.1:" + strconv.Itoa(ports[0])
		deadline := time.Now().Add(15 * time.Second)
		if spec.waitHealthOnly {
			deadline = time.Now().Add(10 * time.Second)
		}
		ready := false
		exited := false
		exitCode := 0
		for time.Now().Before(deadline) {
			select {
			case exitCode = <-done:
				exited = true
			default:
			}
			if exited {
				break
			}
			if spec.waitHealthOnly {
				resp, reqErr := http.Get(baseURL + "/healthz") //nolint:noctx
				if reqErr == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						ready = true
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
			} else {
				if strings.Contains(stderr.String(), "bbops host ready") {
					ready = true
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
		if ready {
			return &cliDaemonHandle{
				ports:   ports,
				udpPort: udpPorts[0],
				stdout:  stdout,
				stderr:  stderr,
				cancel:  cancel,
				done:    done,
			}
		}
		cancel()
		if !exited {
			select {
			case exitCode = <-done:
			case <-time.After(15 * time.Second):
				t.Fatalf("CLI daemon did not exit after timeout (stderr=%s)", stderr.String())
			}
		}
		lastStderr = stderr.String()
		if exited && strings.Contains(strings.ToLower(lastStderr), "address already in use") && attempt+1 < maxAttempts {
			continue
		}
		t.Fatalf("CLI daemon failed on attempt %d/%d (exit=%d): stderr=%s", attempt+1, maxAttempts, exitCode, lastStderr)
	}
	t.Fatalf("CLI daemon exhausted %d ephemeral port attempts: stderr=%s", maxAttempts, lastStderr)
	return nil
}

func writeMutatedFlowFile(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
		t.Fatalf("unmarshal default flow: %v", err)
	}
	mutate(doc)
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal mutated flow: %v", err)
	}
	path := filepath.Join(t.TempDir(), "flow.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// spec: host-runtime / Local-only MAVLink signing key file provisioning, offline validation, and runtime secret redaction
func TestCLIValidateMAVLinkSigningKeyFile(t *testing.T) {
	dir := t.TempDir()
	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	writeKey := func(name string, data []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, mode); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatalf("chmod %s: %v", p, err)
		}
		return p
	}

	validKey := writeKey("valid.key", rawKey, 0o600)
	badPermKey := writeKey("badperm.key", rawKey, 0o644)
	shortKey := writeKey("short.key", rawKey[:31], 0o600)

	var stdout, stderr bytes.Buffer
	// Normal omission of -mavlink-signing-key-file remains valid (unsigned mode).
	if code := run([]string{"-validate"}, &stdout, &stderr, "dev", "sha"); code != 0 || stdout.String() != "bbops configuration valid\n" {
		t.Fatalf("-validate omitted signing key exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-mavlink-signing-key-file", validKey}, &stdout, &stderr, "dev", "sha"); code != 0 {
		t.Fatalf("-validate valid key exit=%d stderr=%s", code, stderr.String())
	}
	for name, path := range map[string]string{
		"empty":      "",
		"whitespace": "   ",
		"badperm":    badPermKey,
		"short":      shortKey,
		"missing":    filepath.Join(dir, "missing.key"),
	} {
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{"-validate", "-mavlink-signing-key-file", path}, &stdout, &stderr, "dev", "sha"); code == 0 {
			t.Fatalf("-validate %s key unexpectedly exited 0", name)
		}
		if name == "empty" || name == "whitespace" {
			stdout.Reset()
			stderr.Reset()
			dataDir := filepath.Join(t.TempDir(), "unused-data")
			if code := run([]string{"-data-dir", dataDir, "-mavlink-signing-key-file", path}, &stdout, &stderr, "dev", "sha"); code == 0 {
				t.Fatalf("startup %s key unexpectedly exited 0", name)
			}
			if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
				t.Fatalf("startup touched dataDir %q despite invalid %s signing key flag", dataDir, name)
			}
		}
	}
}

// spec: host-runtime / Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
func TestRunCLIMAVLinkStationIdentityValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer

	// 1. Valid CLI overrides: default omission, link-only 0, and paired (-mavlink-gcs-sysid 250 -mavlink-signing-link-id 7).
	validFlagSets := [][]string{
		{"-validate"},
		{"-validate", "-mavlink-signing-link-id", "0"},
		{"-validate", "-mavlink-gcs-sysid", "250", "-mavlink-signing-link-id", "7"},
		{"-validate", "-mavlink-gcs-sysid", "1", "-mavlink-signing-link-id", "255"},
	}
	for _, args := range validFlagSets {
		stdout.Reset()
		stderr.Reset()
		if code := run(args, &stdout, &stderr, "dev", "sha"); code != 0 || stdout.String() != "bbops configuration valid\n" {
			t.Fatalf("args=%v: exit=%d stdout=%q stderr=%q, want 0 valid", args, code, stdout.String(), stderr.String())
		}
	}

	// Valid -config JSON equivalents also pass offline -validate.
	validJSONCfg := writeMutatedFlowFile(t, func(doc map[string]any) {
		mav := doc["components"].(map[string]any)[host.MAVLinkIngestComponent].(map[string]any)["config"].(map[string]any)
		mav["gcs_sysid"] = 250
		mav["signing_link_id"] = 7
	})
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-validate", "-config", validJSONCfg}, &stdout, &stderr, "dev", "sha"); code != 0 {
		t.Fatalf("valid JSON station identity -validate: code=%d stderr=%q", code, stderr.String())
	}

	// 2. Out-of-range and malformed CLI flags and -config JSON values fail closed offline before creating dataDir or binding sockets.
	badFlagSets := []struct {
		args     []string
		wantCode int
	}{
		{args: []string{"-mavlink-gcs-sysid", "0"}, wantCode: 1},
		{args: []string{"-mavlink-gcs-sysid", "-1"}, wantCode: 1},
		{args: []string{"-mavlink-gcs-sysid", "256"}, wantCode: 1},
		{args: []string{"-mavlink-signing-link-id", "-1"}, wantCode: 1},
		{args: []string{"-mavlink-signing-link-id", "256"}, wantCode: 1},
		{args: []string{"-mavlink-gcs-sysid", "abc"}, wantCode: 2},
		{args: []string{"-mavlink-signing-link-id", "1.5"}, wantCode: 2},
	}
	for _, tc := range badFlagSets {
		stdout.Reset()
		stderr.Reset()
		valArgs := append([]string{"-validate"}, tc.args...)
		if code := run(valArgs, &stdout, &stderr, "dev", "sha"); code != tc.wantCode || stdout.Len() != 0 {
			t.Fatalf("validate args=%v: code=%d stdout=%q stderr=%q, want %d", valArgs, code, stdout.String(), stderr.String(), tc.wantCode)
		}

		dataDir := filepath.Join(t.TempDir(), "untouched-data")
		startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		stdout.Reset()
		stderr.Reset()
		startArgs := append([]string{"-data-dir", dataDir}, tc.args...)
		startCode := runContext(startCtx, startArgs, &stdout, &stderr, "dev", "sha")
		cancel()
		if startCode != tc.wantCode {
			t.Fatalf("startup args=%v: code=%d stderr=%q, want %d", startArgs, startCode, stderr.String(), tc.wantCode)
		}
		if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
			t.Fatalf("startup args=%v touched dataDir %q despite offline rejection", startArgs, dataDir)
		}
	}

	for _, badMutate := range []func(map[string]any){
		func(mav map[string]any) { mav["gcs_sysid"] = nil },
		func(mav map[string]any) { mav["signing_link_id"] = nil },
		func(mav map[string]any) { mav["gcs_sysid"] = "250" },
		func(mav map[string]any) { mav["signing_link_id"] = "1" },
		func(mav map[string]any) { mav["gcs_sysid"] = true },
		func(mav map[string]any) { mav["signing_link_id"] = false },
		func(mav map[string]any) { mav["gcs_sysid"] = 0 },
		func(mav map[string]any) { mav["gcs_sysid"] = 256 },
		func(mav map[string]any) { mav["signing_link_id"] = -1 },
		func(mav map[string]any) { mav["signing_link_id"] = 256 },
	} {
		badCfg := writeMutatedFlowFile(t, func(doc map[string]any) {
			mav := doc["components"].(map[string]any)[host.MAVLinkIngestComponent].(map[string]any)["config"].(map[string]any)
			badMutate(mav)
		})
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{"-validate", "-config", badCfg}, &stdout, &stderr, "dev", "sha"); code != 1 || stdout.Len() != 0 {
			t.Fatalf("bad JSON -validate (%s): code=%d stdout=%q stderr=%q, want 1", badCfg, code, stdout.String(), stderr.String())
		}

		dataDir := filepath.Join(t.TempDir(), "untouched-json-data")
		startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		stdout.Reset()
		stderr.Reset()
		startCode := runContext(startCtx, []string{"-config", badCfg, "-data-dir", dataDir}, &stdout, &stderr, "dev", "sha")
		cancel()
		if startCode != 1 {
			t.Fatalf("bad JSON startup (%s): code=%d stderr=%q, want 1", badCfg, startCode, stderr.String())
		}
		if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
			t.Fatalf("bad JSON startup (%s) touched dataDir %q despite offline rejection", badCfg, dataDir)
		}
	}
}

// spec: host-runtime / Optional per-vehicle WHEP stream configuration, offline URL and origin validation, and same-origin metadata route
func TestRunCLIVideoConfigValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer

	validCfg := filepath.Join(t.TempDir(), "video.json")
	if err := os.WriteFile(validCfg, []byte(`{
  "allowed_origins": ["http://10.42.0.11:8889"],
  "streams": [
    {"vehicle_id": "v4-127-0-0-1-p14561-s1", "name": "Quad EO", "whep_url": "http://127.0.0.1:8889/quad/whep"},
    {"vehicle_id": "v4-10-42-0-11-p14550-s2", "whep_url": "http://10.42.0.11:8889/rover/whep"}
  ]
}`), 0o600); err != nil {
		t.Fatalf("WriteFile(validCfg): %v", err)
	}

	if code := run([]string{"-validate", "-video-config", validCfg}, &stdout, &stderr, "dev", "sha"); code != 0 || stdout.String() != "bbops configuration valid\n" {
		t.Fatalf("valid -video-config -validate: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	const secret = "s3cr3t_cli_whep_123"
	unallowlistedCfg := filepath.Join(t.TempDir(), "unallowlisted.json")
	if err := os.WriteFile(unallowlistedCfg, []byte(`{"streams":[{"vehicle_id":"1","whep_url":"http://10.42.0.11:8889/whep"}]}`), 0o600); err != nil {
		t.Fatalf("WriteFile(unallowlistedCfg): %v", err)
	}
	credentialCfg := filepath.Join(t.TempDir(), "cred.json")
	if err := os.WriteFile(credentialCfg, []byte(`{"streams":[{"vehicle_id":"1","whep_url":"http://op:`+secret+`@127.0.0.1:8889/whep"}]}`), 0o600); err != nil {
		t.Fatalf("WriteFile(credentialCfg): %v", err)
	}

	for _, badPath := range []string{"", "   ", unallowlistedCfg, credentialCfg} {
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{"-validate", "-video-config", badPath}, &stdout, &stderr, "dev", "sha"); code != 1 || stdout.Len() != 0 {
			t.Fatalf("validate -video-config %q: code=%d stdout=%q stderr=%q, want 1", badPath, code, stdout.String(), stderr.String())
		}
		if strings.Contains(stderr.String(), secret) {
			t.Fatalf("validate stderr leaked secret %q: %s", secret, stderr.String())
		}

		dataDir := filepath.Join(t.TempDir(), "untouched-video-data")
		startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		stdout.Reset()
		stderr.Reset()
		startCode := runContext(startCtx, []string{"-data-dir", dataDir, "-video-config", badPath}, &stdout, &stderr, "dev", "sha")
		cancel()
		if startCode != 1 {
			t.Fatalf("startup -video-config %q: code=%d stderr=%q, want 1", badPath, startCode, stderr.String())
		}
		if strings.Contains(stderr.String(), secret) {
			t.Fatalf("startup stderr leaked secret %q: %s", secret, stderr.String())
		}
		if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
			t.Fatalf("startup -video-config %q touched dataDir %q despite offline rejection", badPath, dataDir)
		}
	}
}
