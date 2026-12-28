// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/tak"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/vocabulary"
	"github.com/gorilla/websocket"
)

type hostTestPKI struct {
	caCertPEM      []byte
	serverCert     tls.Certificate
	caFile         string
	clientCertFile string
	clientKeyFile  string
	clientKeyPEM   []byte
}

func makeHostTAKPKI(t *testing.T, serverSAN string) hostTestPKI {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "bbops-host-tak-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caFile := filepath.Join(dir, "secret-tak-ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write caFile: %v", err)
	}

	issue := func(serial int64, cn string, dnsNames []string, ips []net.IP, usage x509.ExtKeyUsage) (tls.Certificate, []byte, []byte) {
		key, kErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if kErr != nil {
			t.Fatalf("generate key: %v", kErr)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now.Add(-time.Hour),
			NotAfter:     now.Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
			DNSNames:     dnsNames,
			IPAddresses:  ips,
		}
		der, cErr := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if cErr != nil {
			t.Fatalf("create cert: %v", cErr)
		}
		kDER, mErr := x509.MarshalECPrivateKey(key)
		if mErr != nil {
			t.Fatalf("marshal key: %v", mErr)
		}
		cPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		kPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kDER})
		pair, pErr := tls.X509KeyPair(cPEM, kPEM)
		if pErr != nil {
			t.Fatalf("X509KeyPair: %v", pErr)
		}
		return pair, cPEM, kPEM
	}

	srvCert, _, _ := issue(2, serverSAN, []string{serverSAN}, []net.IP{net.ParseIP("127.0.0.1")}, x509.ExtKeyUsageServerAuth)
	_, cPEM, kPEM := issue(3, "bbops-gcs-client", nil, nil, x509.ExtKeyUsageClientAuth)
	certFile := filepath.Join(dir, "secret-tak-client.pem")
	keyFile := filepath.Join(dir, "secret-tak-key.pem")
	if err := os.WriteFile(certFile, cPEM, 0o600); err != nil {
		t.Fatalf("write certFile: %v", err)
	}
	if err := os.WriteFile(keyFile, kPEM, 0o600); err != nil {
		t.Fatalf("write keyFile: %v", err)
	}

	return hostTestPKI{
		caCertPEM:      caPEM,
		serverCert:     srvCert,
		caFile:         caFile,
		clientCertFile: certFile,
		clientKeyFile:  keyFile,
		clientKeyPEM:   kPEM,
	}
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// spec: tak-interop / Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestHostTAKLoopbackMaterializationSentinelsTypeUpdateAndSecretIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pki := makeHostTAKPKI(t, "tak.lab.internal")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	// Stream the exact spec scenario: t-x-takp-v control offer, responder with dotted UID,
	// marker, track-9 marker updated in-place to responder, t-x-d-d control drop, and bbops. echo drop.
	track9UpdateCh := make(chan struct{})
	var serverClientBytes atomic.Int64
	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if hErr := conn.(*tls.Conn).Handshake(); hErr != nil {
			return
		}

		now := time.Now().UTC()
		t0 := now.Format(time.RFC3339)
		s0 := now.Add(5 * time.Minute).Format(time.RFC3339)
		initial := strings.Join([]string{
			fmt.Sprintf(`<event version="2.0" uid="srv-ctrl" type="t-x-takp-v" time="%s" stale="%s"><point lat="0" lon="0" hae="9999999" ce="9999999" le="9999999"/></event>`, t0, s0),
			fmt.Sprintf(`<event version="2.0" uid="ANDROID.resp.1" type="a-f-G-U-C" time="%s" stale="%s"><!-- </event> --><point lat="37.7749" lon="-122.4194" hae="9999998.0" ce="9999999.0" le="10000000.0"/><detail><contact callsign="RESPONDER-1"/></detail></event >`, t0, s0),
			fmt.Sprintf(`<event version="2.0" uid="marker.lz.1" type="b-m-p-s-m" time="%s" stale="%s"><point lat="37.7800" lon="-122.4100" hae="9999999.0" ce="10000000.0" le="9999998.0"/><detail><contact callsign="LZ-ALPHA"/></detail></event>`, t0, s0),
			fmt.Sprintf(`<event version="2.0" uid="track-9" type="a-u-X-custom" time="%s" stale="%s"><point lat="37.7600" lon="-122.4300" hae="10000000.0" ce="9999998.0" le="9999999.0"/><detail><contact callsign="TRACK-9"/></detail></event>`, t0, s0),
			fmt.Sprintf(`<event version="2.0" uid="ctrl-drop" type="t-x-d-d" time="%s" stale="%s"><point lat="37.7" lon="-122.4" hae="0" ce="1" le="1"/></event>`, t0, s0),
			fmt.Sprintf(`<event version="2.0" uid="bbops.boxbotix.bbops.uxs.1" type="a-f-A-M-F-Q" time="%s" stale="%s"><point lat="37.7" lon="-122.4" hae="10" ce="9999999" le="9999999"/></event>`, t0, s0),
		}, "")
		_, _ = io.WriteString(conn, initial)

		// Wait until test confirms track-9 materialized as marker, then send responder update.
		select {
		case <-track9UpdateCh:
			t1 := now.Add(2 * time.Second).Format(time.RFC3339)
			s1 := now.Add(6 * time.Minute).Format(time.RFC3339)
			update := fmt.Sprintf(`<event version="2.0" uid="track-9" type="a-f-G-U-C" time="%s" stale="%s"><point lat="37.7610" lon="-122.4310" hae="-15.0" ce="3.5" le="6.0"/><detail><contact callsign="TRACK-9-RESP"/></detail></event>`, t1, s1)
			_, _ = io.WriteString(conn, update)
		case <-ctx.Done():
			return
		}

		// Confirm client writes zero bytes on the receive-only socket.
		_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		buf := make([]byte, 32)
		n, _ := conn.Read(buf)
		serverClientBytes.Add(int64(n))
	}()

	var logBuf syncLogBuffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-tak-test",
		Logger:  logger,
		TAKConfig: &tak.Config{
			Enabled:            true,
			ServerSlug:         "lab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.lab.internal",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCertFile,
			KeyFile:            pki.clientKeyFile,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     200,
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	platform := rt.Platform()
	respID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "lab", "ANDROID.resp.1")
	markerID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "lab", "marker.lz.1")
	track9ID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "lab", "track-9")
	ctrlID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "lab", "ctrl-drop")
	echoID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "lab", "bbops.boxbotix.bbops.uxs.1")

	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"

	waitForCondition(t, 10*time.Second, "initial 3 TAK contacts materialized in GraphQL", func() bool {
		_, ok1 := queryEntityTriples(ctx, gqlURL, respID)
		_, ok2 := queryEntityTriples(ctx, gqlURL, markerID)
		tr9, ok3 := queryEntityTriples(ctx, gqlURL, track9ID)
		return ok1 && ok2 && ok3 && tr9[copvocab.PredicateContactType] == copvocab.ContactTypeMarker
	})

	// Verify independent 9999999.0 sentinel omission & preservation across all 3 contacts.
	trResp, _ := queryEntityTriples(ctx, gqlURL, respID)
	if trResp[copvocab.PredicateContactType] != copvocab.ContactTypeResponder {
		t.Fatalf("resp contact.type = %v, want responder", trResp[copvocab.PredicateContactType])
	}
	if trResp[copvocab.PredicateProvenanceNetwork] != "tak:lab" || trResp[copvocab.PredicateProvenanceSource] != "tak:lab" {
		t.Fatalf("resp provenance = (%v, %v), want tak:lab", trResp[copvocab.PredicateProvenanceNetwork], trResp[copvocab.PredicateProvenanceSource])
	}
	if trResp[copvocab.PredicateProvenanceExternalID] != "ANDROID.resp.1" {
		t.Fatalf("resp external-id = %v, want ANDROID.resp.1", trResp[copvocab.PredicateProvenanceExternalID])
	}
	if trResp[vocabulary.GeoLocationAltitude] != 9999998.0 {
		t.Fatalf("resp altitude = %v, want 9999998.0", trResp[vocabulary.GeoLocationAltitude])
	}
	if _, hasCE := trResp[copvocab.PredicateLocationUncertaintyM]; hasCE {
		t.Fatalf("resp ce leaked 9999999.0 sentinel: %v", trResp[copvocab.PredicateLocationUncertaintyM])
	}
	if trResp[copvocab.PredicateLocationVerticalUncertaintyM] != 10000000.0 {
		t.Fatalf("resp le = %v, want 10000000.0", trResp[copvocab.PredicateLocationVerticalUncertaintyM])
	}

	trMarker, _ := queryEntityTriples(ctx, gqlURL, markerID)
	if trMarker[copvocab.PredicateContactType] != copvocab.ContactTypeMarker {
		t.Fatalf("marker contact.type = %v, want marker", trMarker[copvocab.PredicateContactType])
	}
	if _, hasAlt := trMarker[vocabulary.GeoLocationAltitude]; hasAlt {
		t.Fatalf("marker altitude leaked 9999999.0 sentinel")
	}
	if trMarker[copvocab.PredicateLocationUncertaintyM] != 10000000.0 || trMarker[copvocab.PredicateLocationVerticalUncertaintyM] != 9999998.0 {
		t.Fatalf("marker uncertainties = (%v, %v), want (10000000, 9999998)", trMarker[copvocab.PredicateLocationUncertaintyM], trMarker[copvocab.PredicateLocationVerticalUncertaintyM])
	}

	tr9Init, _ := queryEntityTriples(ctx, gqlURL, track9ID)
	if tr9Init[vocabulary.GeoLocationAltitude] != 10000000.0 || tr9Init[copvocab.PredicateLocationUncertaintyM] != 9999998.0 {
		t.Fatalf("track-9 initial alt/ce = (%v, %v), want (10000000, 9999998)", tr9Init[vocabulary.GeoLocationAltitude], tr9Init[copvocab.PredicateLocationUncertaintyM])
	}
	if _, hasLE := tr9Init[copvocab.PredicateLocationVerticalUncertaintyM]; hasLE {
		t.Fatalf("track-9 initial le leaked 9999999.0 sentinel")
	}

	// Trigger same-UID update: track-9 transitions marker -> responder with hae=-15.0.
	close(track9UpdateCh)
	waitForCondition(t, 10*time.Second, "track-9 updated in-place from marker to responder", func() bool {
		tr9, ok := queryEntityTriples(ctx, gqlURL, track9ID)
		return ok && tr9[copvocab.PredicateContactType] == copvocab.ContactTypeResponder && tr9[vocabulary.GeoLocationAltitude] == -15.0
	})

	// Control and bbops. echo events must never materialize in ENTITY_STATES.
	if _, ok := queryEntityTriples(ctx, gqlURL, ctrlID); ok {
		t.Fatal("control event t-x-d-d materialized in ENTITY_STATES")
	}
	if _, ok := queryEntityTriples(ctx, gqlURL, echoID); ok {
		t.Fatal("inbound bbops. echo materialized in ENTITY_STATES")
	}
	if serverClientBytes.Load() != 0 {
		t.Fatalf("client sent %d bytes on receive-only TAK link, want 0", serverClientBytes.Load())
	}

	// Secret-surface probe: ConfigManager KV, ENTITY_STATES, and host logs must contain zero TLS paths or PEM material.
	secrets := []string{
		pki.caFile,
		pki.clientCertFile,
		pki.clientKeyFile,
		"secret-tak-ca.pem",
		"secret-tak-client.pem",
		"secret-tak-key.pem",
		"BEGIN EC PRIVATE KEY",
		"BEGIN PRIVATE KEY",
	}
	for _, bucketName := range []string{"semstreams_config", graph.BucketEntityStates} {
		bucket, bErr := rt.NATSClient().GetKeyValueBucket(ctx, bucketName)
		if bErr != nil {
			continue
		}
		keys, kErr := bucket.Keys(ctx)
		if kErr != nil {
			continue
		}
		for _, k := range keys {
			entry, gErr := bucket.Get(ctx, k)
			if gErr != nil {
				continue
			}
			val := string(entry.Value())
			for _, secret := range secrets {
				if strings.Contains(val, secret) {
					t.Fatalf("KV bucket %s key %s leaked secret %q", bucketName, k, secret)
				}
			}
		}
	}
	logged := logBuf.String()
	for _, secret := range secrets {
		if strings.Contains(logged, secret) {
			t.Fatalf("host log leaked secret %q", secret)
		}
	}
}

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestHostTAKEvictionAndUXSControlIsolationUnderFlood(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	pki := makeHostTAKPKI(t, "tak.flood.local")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var clockUnixNs atomic.Int64
	baseNow := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	clockUnixNs.Store(baseNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockUnixNs.Load()).UTC() }

	// Controlled multi-session TAK peer:
	// Session 1 sends 512 distinct contacts (uid-000 expires earliest), waits for materialization,
	// then floods 550 more contacts (triggering overflow eviction), then sends a >64 KiB element
	// to test stream drop + reconnect.
	// Session 2 sends a DOCTYPE bomb (stream drop + reconnect).
	// Session 3 stays idle while clock advances past expires + 60s grace to test post-expiry deletion.
	floodTrigger := make(chan struct{})
	var sessionNum atomic.Int32
	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			s := sessionNum.Add(1)
			go func(c net.Conn, sess int32) {
				defer func() { _ = c.Close() }()
				switch sess {
				case 1:
					// 512 initial contacts with ascending stale times (60s..571s).
					var sb strings.Builder
					for i := 0; i < tak.DefaultMaxContacts; i++ {
						stale := baseNow.Add(time.Duration(60+i) * time.Second)
						fmt.Fprintf(&sb,
							`<event version="2.0" uid="flood-%04d" type="b-m-p-s-m" time="%s" stale="%s"><point lat="37.7" lon="-122.4" hae="10" ce="5" le="5"/></event>`,
							i, baseNow.Format(time.RFC3339), stale.Format(time.RFC3339),
						)
					}
					_, _ = io.WriteString(c, sb.String())

					select {
					case <-floodTrigger:
					case <-ctx.Done():
						return
					}

					// Stream 550 additional contacts (>1,000 total) with later expiry to evict earliest-expiring incumbents.
					sb.Reset()
					for i := tak.DefaultMaxContacts; i < 1062; i++ {
						stale := baseNow.Add(time.Duration(1000+i) * time.Second)
						fmt.Fprintf(&sb,
							`<event version="2.0" uid="flood-%04d" type="a-f-G-U-C" time="%s" stale="%s"><!-- </event> --><point lat="37.8" lon="-122.3" hae="20" ce="4" le="4"/></event >`,
							i, baseNow.Format(time.RFC3339), stale.Format(time.RFC3339),
						)
					}
					_, _ = io.WriteString(c, sb.String())
					time.Sleep(150 * time.Millisecond)

					// Send oversized unclosed element (> 64 KiB) to verify bounded read + reconnect.
					_, _ = io.WriteString(c, `<event version="2.0" uid="huge" type="a-f-G"><detail>`+strings.Repeat("X", tak.DefaultMaxEventBytes+1024))
				case 2:
					// Send DOCTYPE bomb to verify directive refusal + reconnect.
					_, _ = io.WriteString(c, `<!DOCTYPE boom [<!ENTITY a "b">]><event version="2.0" uid="x" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="1" le="1"/></event>`)
				default:
					<-ctx.Done()
				}
			}(conn, s)
		}
	}()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-tak-flood",
		Now:     nowFn,
		TAKConfig: &tak.Config{
			Enabled:            true,
			ServerSlug:         "flood",
			Address:            ln.Addr().String(),
			ServerName:         "tak.flood.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCertFile,
			KeyFile:            pki.clientKeyFile,
			ReconnectInitialMs: 40,
			ReconnectMaxMs:     150,
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// Start a 20 Hz synthetic UXS vehicle concurrently alongside TAK traffic.
	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:     rt.Endpoints().MAVLinkUDPAddr,
		Vehicles:       1,
		KinematicsHz:   20,
		HeartbeatHz:    2,
		DeadmanTimeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	t.Cleanup(func() { _ = swarm.Stop(context.Background()) })

	// Connect WS #1 (telemetry) and WS #2 (graph kv-watch) to verify isolation and live delete frames.
	telConn, _, err := websocket.DefaultDialer.DialContext(ctx, rt.Endpoints().TelemetryWS, nil)
	if err != nil {
		t.Fatalf("dial telemetry WS: %v", err)
	}
	t.Cleanup(func() { _ = telConn.Close() })

	graphConn, _, err := websocket.DefaultDialer.DialContext(ctx, rt.Endpoints().GraphWS, nil)
	if err != nil {
		t.Fatalf("dial graph WS: %v", err)
	}
	t.Cleanup(func() { _ = graphConn.Close() })

	var (
		telFrames     atomic.Uint64
		leakedOnTelWS atomic.Bool
		wsDeletedMu   sync.Mutex
		wsDeletedKeys = make(map[string]struct{})
	)
	go func() {
		for {
			_, raw, rErr := telConn.ReadMessage()
			if rErr != nil {
				return
			}
			telFrames.Add(1)
			if bytes.Contains(raw, []byte("tak:flood")) || bytes.Contains(raw, []byte("cop.contact")) {
				leakedOnTelWS.Store(true)
			}
		}
	}()
	go func() {
		for {
			_, raw, rErr := graphConn.ReadMessage()
			if rErr != nil {
				return
			}
			var frame struct {
				Type string `json:"type"`
				Key  string `json:"key"`
			}
			if json.Unmarshal(raw, &frame) == nil && frame.Type == "delete" && frame.Key != "" {
				wsDeletedMu.Lock()
				wsDeletedKeys[frame.Key] = struct{}{}
				wsDeletedMu.Unlock()
			}
		}
	}()

	platform := rt.Platform()
	earliestID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "flood", "flood-0000")
	entityBucket, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketEntityStates)
	if err != nil {
		t.Fatalf("GetKeyValueBucket(ENTITY_STATES): %v", err)
	}

	// Wait until all 512 initial contacts are published to ENTITY_STATES (at <= 64/batch, <= 4 Hz).
	waitForCondition(t, 15*time.Second, "512 initial TAK contacts published", func() bool {
		return rt.TAKService().Stats().ContactsPublished >= tak.DefaultMaxContacts
	})
	waitForCondition(t, 5*time.Second, "flood-0000 materialized in ENTITY_STATES", func() bool {
		_, gErr := entityBucket.Get(ctx, earliestID)
		return gErr == nil
	})

	switchMockSITLVehicleToTeleop(t, ctx, rt.Endpoints().HTTPBaseURL, swarm, 1)

	// Unleash the >1,000 contact flood + oversized element + DOCTYPE bomb while verifying < 250ms /control/teleop.
	close(floodTrigger)

	teleopStart := time.Now()
	teleopPayload, _ := json.Marshal(map[string]any{
		"sysid": 1, "frame": control.FrameLocalNED,
		"vx": 2.5, "vy": 0.0, "vz": 0.0, "yaw_rate": 0.1, "engage": true,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoints().HTTPBaseURL+control.TeleopFrontDoorPath, bytes.NewReader(teleopPayload))
	if err != nil {
		t.Fatalf("NewRequest teleop: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /control/teleop during TAK flood: %v", err)
	}
	_ = resp.Body.Close()
	teleopLatency := time.Since(teleopStart)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /control/teleop status = %d, want 200", resp.StatusCode)
	}
	if teleopLatency >= 250*time.Millisecond {
		t.Fatalf("POST /control/teleop latency = %v under TAK flood, want < 250ms", teleopLatency)
	}

	// Confirm overflow eviction removed flood-0000 from ENTITY_STATES via MutationClient.Delete and WS #2 delete frame.
	waitForCondition(t, 15*time.Second, "overflow eviction deletes flood-0000 from ENTITY_STATES", func() bool {
		_, gErr := entityBucket.Get(ctx, earliestID)
		return gErr != nil && rt.TAKService().Stats().ContactsDeleted >= 1
	})
	waitForCondition(t, 10*time.Second, "oversized and DOCTYPE stream errors counted and recovered", func() bool {
		st := rt.TAKService().Stats()
		return st.OversizedErrors >= 1 && st.DirectiveErrors >= 1 && st.ContactsActive <= tak.DefaultMaxContacts
	})

	// Advance clock past all remaining contacts' expires + 60s grace so post-expiry sweep deletes remaining keys.
	clockUnixNs.Store(baseNow.Add(45 * time.Minute).UnixNano())
	waitForCondition(t, 15*time.Second, "post-expiry sweep deletes remaining TAK contacts", func() bool {
		st := rt.TAKService().Stats()
		return st.ContactsActive == 0
	})

	// Verify WS #2 received delete frames for evicted TAK contacts.
	waitForCondition(t, 10*time.Second, "WS #2 delivers delete frame for flood-0000", func() bool {
		wsDeletedMu.Lock()
		_, saw := wsDeletedKeys[earliestID]
		wsDeletedMu.Unlock()
		return saw
	})

	// Confirm 20 Hz UXS telemetry streamed unimpaired with zero TAK leakage.
	if telFrames.Load() < 5 {
		t.Fatalf("WS #1 received only %d UXS frames during TAK flood, want >= 5", telFrames.Load())
	}
	if leakedOnTelWS.Load() {
		t.Fatal("TAK contact payload leaked onto 20 Hz bbops.telemetry.> WebSocket")
	}
}

// spec: host-runtime / Disabled-by-default TAK client host composition and offline validation
func TestHostTAKDefaultDisabledAndUnreachablePeerReadinessDecoupling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 1. Default zero-TAK boot opens zero sockets and requires zero certs.
	rtDefault, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-default-notak",
	}, 3)
	if err != nil {
		t.Fatalf("default StartEphemeral: %v", err)
	}
	if err := rtDefault.WaitReady(ctx); err != nil {
		t.Fatalf("default WaitReady: %v", err)
	}
	if rtDefault.TAKService() == nil || rtDefault.TAKService().Enabled() {
		t.Fatalf("default boot enabled TAK unexpectedly")
	}
	if st := rtDefault.TAKService().Stats(); st.ConnectAttempts != 0 {
		t.Fatalf("default boot attempted %d TAK connections, want 0", st.ConnectAttempts)
	}
	stopCtx1, stopCancel1 := context.WithTimeout(context.Background(), 10*time.Second)
	if err := rtDefault.Stop(stopCtx1); err != nil {
		t.Fatalf("default Stop: %v", err)
	}
	stopCancel1()

	// 2. Enabled TAK config pointing at an unreachable loopback port does NOT block readiness or clean shutdown.
	deadPorts, err := host.AllocateLoopbackPorts(1)
	if err != nil {
		t.Fatalf("AllocateLoopbackPorts: %v", err)
	}
	pki := makeHostTAKPKI(t, "tak.unreachable.local")
	rtEnabled, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-tak-unreachable",
		TAKConfig: &tak.Config{
			Enabled:            true,
			ServerSlug:         "unreachable",
			Address:            fmt.Sprintf("127.0.0.1:%d", deadPorts[0]),
			ServerName:         "tak.unreachable.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCertFile,
			KeyFile:            pki.clientKeyFile,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     200,
			DialTimeoutMs:      500,
		},
	}, 3)
	if err != nil {
		t.Fatalf("unreachable-TAK StartEphemeral: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rtEnabled.WaitReady(readyCtx); err != nil {
		t.Fatalf("host WaitReady blocked by unreachable TAK server: %v", err)
	}
	if !rtEnabled.TAKService().Enabled() {
		t.Fatal("TAKService should be enabled")
	}
	stopStart := time.Now()
	stopCtx2, stopCancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer stopCancel2()
	if err := rtEnabled.Stop(stopCtx2); err != nil {
		t.Fatalf("Stop with unreachable TAK server failed: %v", err)
	}
	if time.Since(stopStart) > 8*time.Second {
		t.Fatalf("Stop took %v, expected clean shutdown within shutdown-timeout", time.Since(stopStart))
	}
}

// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestHostTAKClockCorrectionAndExpiredIncumbentMaterializeInEntityStates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pki := makeHostTAKPKI(t, "tak.clock.local")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	// Controlled monotonic host clock shared by host + TAK service.
	baseNow := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	var clockUnixNs atomic.Int64
	clockUnixNs.Store(baseNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockUnixNs.Load()).UTC() }

	sendCh := make(chan string, 16)
	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if hErr := conn.(*tls.Conn).Handshake(); hErr != nil {
			return
		}
		for {
			select {
			case frame := <-sendCh:
				if _, wErr := io.WriteString(conn, frame); wErr != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-tak-clock-b1",
		Now:     nowFn,
		TAKConfig: &tak.Config{
			Enabled:            true,
			ServerSlug:         "clocklab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.clock.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCertFile,
			KeyFile:            pki.clientKeyFile,
			ReconnectInitialMs: 40,
			ReconnectMaxMs:     150,
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	platform := rt.Platform()
	contactBID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "clocklab", "contact-B")
	contactEID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "clocklab", "contact-E")
	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"

	// Wait until mTLS client is connected.
	waitForCondition(t, 10*time.Second, "TAK client connected", func() bool {
		return rt.TAKService().Stats().Connected
	})

	// Path (a) step 1: Contact B arrives +2h future-skewed at 12:00 -> ENTITY_STATES shows degraded.
	skewObs := baseNow.Add(2 * time.Hour)
	skewStale := skewObs.Add(5 * time.Minute)
	sendCh <- fmt.Sprintf(
		`<event version="2.0" uid="contact-B" type="a-f-G-U-C" time="%s" stale="%s"><point lat="37.8000" lon="-122.4000" hae="10.0" ce="4.0" le="6.0"/><detail><contact callsign="BRAVO-SKEW"/></detail></event>`,
		skewObs.Format(time.RFC3339), skewStale.Format(time.RFC3339),
	)
	waitForCondition(t, 10*time.Second, "contact-B future-skewed materialized as degraded in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, contactBID)
		return ok && tr[copvocab.PredicateFeedStatus] == copvocab.FeedStatusDegraded && tr[copvocab.PredicateTimeObserved] == skewObs.Format(time.RFC3339Nano)
	})

	// Path (a) step 2: Host clock advances to 12:04; Contact B sends clock-corrected older raw @time (12:00..12:01, already expired).
	// ENTITY_STATES MUST apply the older raw @time, new position, and status="stale" (clearing degraded).
	t1204 := baseNow.Add(4 * time.Minute)
	clockUnixNs.Store(t1204.UnixNano())
	corrObs1 := baseNow
	corrStale1 := baseNow.Add(time.Minute)
	sendCh <- fmt.Sprintf(
		`<event version="2.0" uid="contact-B" type="a-f-G-U-C" time="%s" stale="%s"><point lat="37.8100" lon="-122.4100" hae="12.0" ce="3.0" le="5.0"/><detail><contact callsign="BRAVO-CORR-STALE"/></detail></event>`,
		corrObs1.Format(time.RFC3339), corrStale1.Format(time.RFC3339),
	)
	waitForCondition(t, 10*time.Second, "contact-B clock-corrected older @time materialized as stale in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, contactBID)
		return ok &&
			tr[copvocab.PredicateFeedStatus] == copvocab.FeedStatusStale &&
			tr[copvocab.PredicateTimeObserved] == corrObs1.Format(time.RFC3339Nano) &&
			tr[vocabulary.GeoLocationLatitude] == 37.81
	})

	// Path (d): Host clock advances to 12:04:02; subsequent timely report (12:04:00..12:06:00) still ~2h earlier
	// than the initial bogus 14:00 @time MUST materialize as live in ENTITY_STATES.
	t120402 := t1204.Add(2 * time.Second)
	clockUnixNs.Store(t120402.UnixNano())
	corrObs2 := t1204
	corrStale2 := baseNow.Add(6 * time.Minute)
	sendCh <- fmt.Sprintf(
		`<event version="2.0" uid="contact-B" type="a-f-G-U-C" time="%s" stale="%s"><point lat="37.8200" lon="-122.4200" hae="15.0" ce="2.5" le="4.0"/><detail><contact callsign="BRAVO-LIVE"/></detail></event>`,
		corrObs2.Format(time.RFC3339), corrStale2.Format(time.RFC3339),
	)
	waitForCondition(t, 10*time.Second, "contact-B subsequent timely report materialized as live in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, contactBID)
		return ok &&
			tr[copvocab.PredicateFeedStatus] == copvocab.FeedStatusLive &&
			tr[copvocab.PredicateTimeObserved] == corrObs2.Format(time.RFC3339Nano) &&
			tr[vocabulary.GeoLocationLatitude] == 37.82
	})

	// Path (c): Tick status-only republish (no new CoT packet) when host clock crosses expires (12:06:05, within 60s grace).
	t120605 := baseNow.Add(6*time.Minute + 5*time.Second)
	clockUnixNs.Store(t120605.UnixNano())
	waitForCondition(t, 10*time.Second, "contact-B Tick status-only republish transitions live -> stale in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, contactBID)
		return ok && tr[copvocab.PredicateFeedStatus] == copvocab.FeedStatusStale
	})

	// Path (b): Expired-incumbent acceptance with older raw @time.
	// Contact E arrives at 12:06:05 with time=12:06:15, stale=12:06:25 (timely, live, expires 12:06:25).
	expObs1 := baseNow.Add(6*time.Minute + 15*time.Second)
	expStale1 := baseNow.Add(6*time.Minute + 25*time.Second)
	sendCh <- fmt.Sprintf(
		`<event version="2.0" uid="contact-E" type="b-m-p-s-m" time="%s" stale="%s"><point lat="37.5000" lon="-122.5000" hae="5.0" ce="5.0" le="5.0"/><detail><contact callsign="EXP-INIT"/></detail></event>`,
		expObs1.Format(time.RFC3339), expStale1.Format(time.RFC3339),
	)
	waitForCondition(t, 10*time.Second, "contact-E initial live materialized in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, contactEID)
		return ok &&
			tr[copvocab.PredicateFeedStatus] == copvocab.FeedStatusLive &&
			tr[copvocab.PredicateTimeObserved] == expObs1.Format(time.RFC3339Nano)
	})

	// Advance clock to 12:06:30 (past contact-E's 12:06:25 expiry, before 12:07:25 grace delete),
	// then send an event with OLDER raw @time (12:06:10 < 12:06:15) and stale=12:09:00.
	t120630 := baseNow.Add(6*time.Minute + 30*time.Second)
	clockUnixNs.Store(t120630.UnixNano())
	expObs2 := baseNow.Add(6*time.Minute + 10*time.Second)
	expStale2 := baseNow.Add(9 * time.Minute)
	sendCh <- fmt.Sprintf(
		`<event version="2.0" uid="contact-E" type="b-m-p-s-m" time="%s" stale="%s"><point lat="37.5500" lon="-122.5500" hae="8.0" ce="3.0" le="4.0"/><detail><contact callsign="EXP-REPLACED"/></detail></event>`,
		expObs2.Format(time.RFC3339), expStale2.Format(time.RFC3339),
	)
	waitForCondition(t, 10*time.Second, "contact-E expired-incumbent older @time materialized as live in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, contactEID)
		return ok &&
			tr[copvocab.PredicateFeedStatus] == copvocab.FeedStatusLive &&
			tr[copvocab.PredicateTimeObserved] == expObs2.Format(time.RFC3339Nano) &&
			tr[vocabulary.GeoLocationLatitude] == 37.55
	})
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
// spec: tak-interop / Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
func TestHostTAKOptInVehicleSharingEchoSuppressionReconnectAndIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	pki := makeHostTAKPKI(t, "tak.share.internal")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	baseNow := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	var clockNs atomic.Int64
	clockNs.Store(baseNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockNs.Load()).UTC() }

	type sharedCapture struct {
		session int
		raw     tak.RawEvent
	}
	var capMu sync.Mutex
	var captured []sharedCapture
	dropSession1 := make(chan struct{})
	session1Closed := make(chan struct{})
	allowSession2 := make(chan struct{})
	session2Open := make(chan struct{})
	var sessSeq atomic.Int32

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			sess := int(sessSeq.Add(1))
			if sess == 2 {
				select {
				case <-allowSession2:
				case <-ctx.Done():
					_ = conn.Close()
					return
				}
			}
			go func(c net.Conn, s int) {
				defer func() { _ = c.Close() }()
				if hErr := c.(*tls.Conn).Handshake(); hErr != nil {
					return
				}
				if s == 1 {
					// Send an inbound responder contact so ENTITY_STATES has a tak:sharelab contact
					// that MUST NEVER be re-exported by outbound sharing.
					respEv := fmt.Sprintf(
						`<event version="2.0" uid="resp-inbound-1" type="a-f-G-U-C" time="%s" start="%s" stale="%s" how="m-g"><point lat="37.7600" lon="-122.4300" hae="12.0" ce="4.0" le="6.0"/><detail><contact callsign="RESPONDER-1"/></detail></event>`+"\n",
						baseNow.Format(time.RFC3339), baseNow.Format(time.RFC3339), baseNow.Add(10*time.Minute).Format(time.RFC3339),
					)
					_, _ = io.WriteString(c, respEv)
					go func() {
						select {
						case <-dropSession1:
							_ = c.Close()
						case <-ctx.Done():
							_ = c.Close()
						}
					}()
				}
				if s == 2 {
					select {
					case <-session2Open:
					default:
						close(session2Open)
					}
				}
				sr := tak.NewStreamReader(c, tak.DefaultMaxEventBytes)
				for {
					ev, rErr := sr.Next()
					if rErr != nil {
						if s == 1 {
							select {
							case <-session1Closed:
							default:
								close(session1Closed)
							}
						}
						return
					}
					capMu.Lock()
					captured = append(captured, sharedCapture{session: s, raw: ev})
					capMu.Unlock()
					// Echo our ownship event back on :8089 to prove echo suppression end-to-end.
					echo := fmt.Sprintf(
						`<event version="2.0" uid="%s" type="%s" time="%s" start="%s" stale="%s" how="m-g"><point lat="%s" lon="%s" hae="%s" ce="%s" le="%s"/><detail><contact callsign="%s"/></detail></event>`+"\n",
						ev.UID, ev.Type, ev.Time, ev.Start, ev.Stale,
						ev.PointLat, ev.PointLon, ev.PointHAE, ev.PointCE, ev.PointLE, ev.Callsign,
					)
					_, _ = io.WriteString(c, echo)
				}
			}(conn, sess)
		}
	}()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-tak-share",
		Now:     nowFn,
		TAKConfig: &tak.Config{
			Enabled:            true,
			ServerSlug:         "sharelab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.share.internal",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCertFile,
			KeyFile:            pki.clientKeyFile,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     150,
			Sharing: tak.SharingConfig{
				Enabled:       true,
				AllowSysIDs:   []int{1},
				MinIntervalMs: 1000,
				StaleSec:      15,
			},
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	platform := rt.Platform()
	wantOwnUID := fmt.Sprintf("bbops.%s.%s.uxs.1", platform.Org, platform.Platform)
	echoContactID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "sharelab", wantOwnUID)
	inboundContactID, _ := copvocab.ContactEntityID(platform.Org, platform.Platform, "sharelab", "resp-inbound-1")
	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"

	// Wait for TAK client mTLS connection and inbound responder materialization.
	waitForCondition(t, 10*time.Second, "inbound TAK responder materialized in ENTITY_STATES", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, inboundContactID)
		return ok && tr[copvocab.PredicateProvenanceNetwork] == "tak:sharelab"
	})

	// Send MAVLink v2 UDP frames for allowlisted UXS #1 (quadcopter) and unlisted UXS #2 (rover).
	udpConn, err := net.Dial("udp", rt.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("dial MAVLink UDP: %v", err)
	}
	defer func() { _ = udpConn.Close() }()

	var seq1, seq2 uint8
	sendMAV := func(sysid uint8, seq *uint8, msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    *seq,
			SystemID:    sysid,
			ComponentID: 1,
			Message:     msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		*seq++
		if _, wErr := udpConn.Write(raw); wErr != nil {
			t.Fatalf("udp write: %v", wErr)
		}
	}

	hb1, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: 4,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierDirectBench,
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat(1): %v", err)
	}
	hb2, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: 4,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierDirectBench,
			Domain:           mavcodec.DomainRover,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat(2): %v", err)
	}
	sendMAV(1, &seq1, hb1)
	sendMAV(2, &seq2, hb2)

	sendMAV(1, &seq1, mavcodec.GlobalPositionInt{
		TimeBootMs: 1000, Lat: 377749000, Lon: -1224194000, Alt: 45000, Hdg: 9000,
	})
	sendMAV(2, &seq2, mavcodec.GlobalPositionInt{
		TimeBootMs: 1000, Lat: 378000000, Lon: -1225000000, Alt: 10000, Hdg: 18000,
	})

	// Phase 1: Wait for UXS #1 export (heading-only GLOBAL_POSITION_INT, no LOCAL_POSITION_NED)
	// and verify hae="9999999.0" (MSL is not WGS-84 HAE) and HasTrack=false (no invented speed=0).
	waitForCondition(t, 10*time.Second, "UXS #1 initial export and echoed bbops.* event dropped", func() bool {
		st := rt.TAKService().Stats()
		return st.ShareEventsSent >= 1 && st.EchoDropped >= 1
	})
	waitForCondition(t, 5*time.Second, "capture phase 1 event", func() bool {
		capMu.Lock()
		defer capMu.Unlock()
		return len(captured) >= 1
	})
	capMu.Lock()
	phase1Ev := captured[0].raw
	capMu.Unlock()
	if phase1Ev.PointHAE != "9999999.0" || phase1Ev.PointCE != "9999999.0" || phase1Ev.PointLE != "9999999.0" {
		t.Fatalf("phase 1 hae/ce/le = (%q, %q, %q), want 9999999.0 unknown sentinels for MAVLink MSL source", phase1Ev.PointHAE, phase1Ev.PointCE, phase1Ev.PointLE)
	}
	if phase1Ev.HasTrack {
		t.Fatalf("phase 1 heading-only snapshot emitted <track course=%q speed=%q>, want omitted without measured ground velocity", phase1Ev.Course, phase1Ev.Speed)
	}

	// Verify echoed bbops.* UID never materialized as a COP external contact.
	if _, exists := queryEntityTriples(ctx, gqlURL, echoContactID); exists {
		t.Fatalf("echoed ownship UID %q materialized as external COP contact", wantOwnUID)
	}

	// Phase 2: Send fresh LOCAL_POSITION_NED (Vx=3, Vy=4 => course 53.13, speed 5.00) alongside
	// GLOBAL_POSITION_INT with conflicting body heading 180 deg; verify <track> reports ground track.
	tPhase2 := baseNow.Add(1200 * time.Millisecond)
	clockNs.Store(tPhase2.UnixNano())
	sendMAV(1, &seq1, mavcodec.LocalPositionNED{
		TimeBootMs: 2200, X: 10, Y: 20, Z: -5, Vx: 3.0, Vy: 4.0, Vz: 0.0,
	})
	sendMAV(1, &seq1, mavcodec.GlobalPositionInt{
		TimeBootMs: 2200, Lat: 377751000, Lon: -1224194000, Alt: 46000, Hdg: 18000,
	})
	waitForCondition(t, 10*time.Second, "phase 2 moving velocity export captured", func() bool {
		capMu.Lock()
		defer capMu.Unlock()
		for _, c := range captured {
			if c.session == 1 && c.raw.PointLat == "37.7751000" {
				return true
			}
		}
		return false
	})
	capMu.Lock()
	var phase2Ev tak.RawEvent
	for _, c := range captured {
		if c.session == 1 && c.raw.PointLat == "37.7751000" {
			phase2Ev = c.raw
			break
		}
	}
	capMu.Unlock()
	if !phase2Ev.HasTrack || phase2Ev.Course != "53.13" || phase2Ev.Speed != "5.00" || phase2Ev.PointHAE != "9999999.0" {
		t.Fatalf("phase 2 moving export = (hasTrack=%v course=%q speed=%q hae=%q), want (true, 53.13, 5.00, 9999999.0)", phase2Ev.HasTrack, phase2Ev.Course, phase2Ev.Speed, phase2Ev.PointHAE)
	}

	// Phase 3: Disconnect TAK session 1; advance clock past 3s from phase 2's LOCAL_POSITION_NED
	// while streaming 10 global position updates for UXS #1 so LOCAL_POSITION_NED is stale on reconnect.
	close(dropSession1)
	<-session1Closed

	for i := 1; i <= 10; i++ {
		tStep := baseNow.Add(time.Duration(4200+i*100) * time.Millisecond)
		clockNs.Store(tStep.UnixNano())
		sendMAV(1, &seq1, mavcodec.GlobalPositionInt{
			TimeBootMs: uint32(5200 + i*100),
			Lat:        377749000 + int32(i)*10000, // #10 -> 37.7849000
			Lon:        -1224194000,
			Alt:        45000 + int32(i)*1000,
			Hdg:        13500,
		})
	}
	// Wait briefly so mavlink-ingest has processed update #10 before session 2 connects.
	waitForCondition(t, 5*time.Second, "mavlink tracker applied update #10", func() bool {
		snap, _, ok := rt.MAVLinkIngest().ShareSnapshot(1)
		return ok && snap.Latitude > 37.784
	})

	// Allow session 2 to accept reconnect.
	close(allowSession2)
	select {
	case <-session2Open:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for TAK reconnect session 2")
	}

	waitForCondition(t, 10*time.Second, "session 2 received current UXS #1 position", func() bool {
		capMu.Lock()
		defer capMu.Unlock()
		for _, c := range captured {
			if c.session == 2 {
				return true
			}
		}
		return false
	})
	// Give one extra poll tick to ensure no historical updates are replayed.
	time.Sleep(300 * time.Millisecond)

	// Advance clock past 3s DefaultLinkTimeout without new GPS fixes; confirm stale suppression kicks in.
	sentBeforeStale := rt.TAKService().Stats().ShareEventsSent
	clockNs.Store(baseNow.Add(9 * time.Second).UnixNano())
	waitForCondition(t, 5*time.Second, "stale suppression increments ShareStaleSkipped", func() bool {
		return rt.TAKService().Stats().ShareStaleSkipped >= 1
	})
	if rt.TAKService().Stats().ShareEventsSent != sentBeforeStale {
		t.Fatalf("stale vehicle exported extra events: before=%d after=%d", sentBeforeStale, rt.TAKService().Stats().ShareEventsSent)
	}

	capMu.Lock()
	snapshotCaps := append([]sharedCapture(nil), captured...)
	capMu.Unlock()

	var sess2Caps []tak.RawEvent
	for _, c := range snapshotCaps {
		if c.raw.UID != wantOwnUID {
			t.Fatalf("unexpected exported UID %q, want only %q", c.raw.UID, wantOwnUID)
		}
		if c.raw.Type != tak.CoTTypeQuadcopter {
			t.Fatalf("exported CoT type = %q, want %q", c.raw.Type, tak.CoTTypeQuadcopter)
		}
		if c.raw.PointHAE != "9999999.0" || c.raw.PointCE != "9999999.0" || c.raw.PointLE != "9999999.0" {
			t.Fatalf("exported hae/ce/le = (%q, %q, %q), want 9999999.0", c.raw.PointHAE, c.raw.PointCE, c.raw.PointLE)
		}
		if c.raw.Callsign != "UXS-1" {
			t.Fatalf("exported callsign = %q, want UXS-1", c.raw.Callsign)
		}
		if c.session == 2 {
			sess2Caps = append(sess2Caps, c.raw)
		}
	}
	if len(sess2Caps) != 1 {
		t.Fatalf("session 2 received %d events, want exactly 1 current-state event (no backlog replay)", len(sess2Caps))
	}
	if sess2Caps[0].PointLat != "37.7849000" {
		t.Fatalf("session 2 lat = %q, want 37.7849000 (update #10)", sess2Caps[0].PointLat)
	}
	if sess2Caps[0].HasTrack {
		t.Fatalf("session 2 emitted stale LOCAL_POSITION_NED as <track course=%q speed=%q>, want omitted", sess2Caps[0].Course, sess2Caps[0].Speed)
	}
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestHostTAKSharingTelemetryAndControlIsolationUnderLoadAndOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)

	pki := makeHostTAKPKI(t, "tak.soak.internal")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	startInboundLoad := make(chan struct{})
	stopInboundLoad := make(chan struct{})
	dropSession1 := make(chan struct{})
	session1Closed := make(chan struct{})
	allowSession2 := make(chan struct{})
	session2Open := make(chan struct{})
	var (
		sessSeq      atomic.Int32
		shareMu      sync.Mutex
		sharedEvents []tak.RawEvent
	)

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			sess := int(sessSeq.Add(1))
			if sess == 2 {
				select {
				case <-allowSession2:
				case <-ctx.Done():
					_ = conn.Close()
					return
				}
			}
			go func(c net.Conn, s int) {
				defer func() { _ = c.Close() }()
				if hErr := c.(*tls.Conn).Handshake(); hErr != nil {
					return
				}
				if s == 1 {
					// Start inbound TAK contact load ONLY after the 20 Hz swarm and WS #1 observer
					// are already streaming so inbound processing advances inside the load window.
					go func() {
						select {
						case <-startInboundLoad:
						case <-ctx.Done():
							return
						}
						ticker := time.NewTicker(8 * time.Millisecond)
						defer ticker.Stop()
						for i := 0; ; i++ {
							select {
							case <-stopInboundLoad:
								return
							case <-ctx.Done():
								return
							case <-ticker.C:
								now := time.Now().UTC()
								ev := fmt.Sprintf(
									`<event version="2.0" uid="load-resp-%04d" type="a-f-G-U-C" time="%s" start="%s" stale="%s" how="m-g"><point lat="%.4f" lon="%.4f" hae="10.0" ce="4.0" le="6.0"/><detail><contact callsign="LOAD-%04d"/></detail></event>`+"\n",
									i, now.Format(time.RFC3339), now.Format(time.RFC3339), now.Add(5*time.Minute).Format(time.RFC3339),
									37.70+float64(i%200)*0.0001, -122.40-float64(i%200)*0.0001, i,
								)
								if _, wErr := io.WriteString(c, ev); wErr != nil {
									return
								}
							}
						}
					}()
					go func() {
						select {
						case <-dropSession1:
							_ = c.Close()
						case <-ctx.Done():
							_ = c.Close()
						}
					}()
				}
				if s == 2 {
					select {
					case <-session2Open:
					default:
						close(session2Open)
					}
				}
				sr := tak.NewStreamReader(c, tak.DefaultMaxEventBytes)
				for {
					ev, rErr := sr.Next()
					if rErr != nil {
						if s == 1 {
							select {
							case <-session1Closed:
							default:
								close(session1Closed)
							}
						}
						return
					}
					shareMu.Lock()
					sharedEvents = append(sharedEvents, ev)
					shareMu.Unlock()
					// Echo ownship event back on :8089.
					echo := fmt.Sprintf(
						`<event version="2.0" uid="%s" type="%s" time="%s" start="%s" stale="%s" how="m-g"><point lat="%s" lon="%s" hae="%s" ce="%s" le="%s"/><detail><contact callsign="%s"/></detail></event>`+"\n",
						ev.UID, ev.Type, ev.Time, ev.Start, ev.Stale,
						ev.PointLat, ev.PointLon, ev.PointHAE, ev.PointCE, ev.PointLE, ev.Callsign,
					)
					_, _ = io.WriteString(c, echo)
				}
			}(conn, sess)
		}
	}()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-tak-share-isolation",
		TAKConfig: &tak.Config{
			Enabled:            true,
			ServerSlug:         "soaklab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.soak.internal",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCertFile,
			KeyFile:            pki.clientKeyFile,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     150,
			Sharing: tak.SharingConfig{
				Enabled:       true,
				AllowSysIDs:   []int{1, 2},
				MinIntervalMs: 1000,
				StaleSec:      15,
			},
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// Connect WS #1 before starting the swarm and track per-vehicle 20 Hz GLOBAL_POSITION_INT frames.
	telConn, _, err := websocket.DefaultDialer.DialContext(ctx, rt.Endpoints().TelemetryWS, nil)
	if err != nil {
		t.Fatalf("dial telemetry WS: %v", err)
	}
	t.Cleanup(func() { _ = telConn.Close() })

	var (
		leakedOnTelWS   atomic.Bool
		globalPosBySys  [5]atomic.Uint64
		kinematicsBySys [5]atomic.Uint64
	)
	go func() {
		for {
			_, raw, rErr := telConn.ReadMessage()
			if rErr != nil {
				return
			}
			if bytes.Contains(raw, []byte("tak:soaklab")) || bytes.Contains(raw, []byte("cop.contact")) {
				leakedOnTelWS.Store(true)
			}
			var env struct {
				Type    string          `json:"type"`
				Subject string          `json:"subject"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(raw, &env) != nil || env.Type != "data" || strings.HasPrefix(env.Subject, "bbops.telemetry.events.") {
				continue
			}
			var msg struct {
				SysID uint8  `json:"sysid"`
				MsgID uint32 `json:"msg_id"`
			}
			if json.Unmarshal(env.Payload, &msg) == nil && msg.SysID >= 1 && msg.SysID <= 4 {
				switch msg.MsgID {
				case mavcodec.MsgIDGlobalPositionInt:
					globalPosBySys[msg.SysID].Add(1)
					kinematicsBySys[msg.SysID].Add(1)
				case mavcodec.MsgIDAttitudeQuaternion, mavcodec.MsgIDLocalPositionNED:
					kinematicsBySys[msg.SysID].Add(1)
				}
			}
		}
	}()

	// Start 4 synthetic 20 Hz UXS vehicles (1, 2 allowlisted for TAK sharing; 3, 4 unlisted).
	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:     rt.Endpoints().MAVLinkUDPAddr,
		Vehicles:       4,
		KinematicsHz:   20,
		HeartbeatHz:    2,
		DeadmanTimeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	t.Cleanup(func() { _ = swarm.Stop(context.Background()) })

	// Wait until TAK is connected and all 4 vehicles are actively streaming on WS #1.
	waitForCondition(t, 10*time.Second, "TAK connected and all 4 vehicles streaming on WS #1", func() bool {
		if !rt.TAKService().Stats().Connected {
			return false
		}
		for id := 1; id <= 4; id++ {
			if globalPosBySys[id].Load() < 3 {
				return false
			}
		}
		return true
	})

	snapshotRates := func() (gp [5]uint64, kin [5]uint64) {
		for id := 1; id <= 4; id++ {
			gp[id] = globalPosBySys[id].Load()
			kin[id] = kinematicsBySys[id].Load()
		}
		return gp, kin
	}
	assertPerVehicleRate := func(phase string, beforeGP, afterGP, beforeKin, afterKin [5]uint64, elapsed time.Duration, minGlobalPosHz, minKinHz float64) {
		t.Helper()
		secs := elapsed.Seconds()
		for id := 1; id <= 4; id++ {
			dGP := afterGP[id] - beforeGP[id]
			dKin := afterKin[id] - beforeKin[id]
			gpHz := float64(dGP) / secs
			kinHz := float64(dKin) / secs
			t.Logf("%s sysid=%d: global_pos=%.2f Hz (%d), total_kinematics=%.2f Hz (%d) over %v",
				phase, id, gpHz, dGP, kinHz, dKin, elapsed)
			if gpHz < minGlobalPosHz {
				t.Fatalf("%s sysid=%d GLOBAL_POSITION_INT delivery rate = %.2f Hz (%d frames in %v), want >= %.1f Hz",
					phase, id, gpHz, dGP, elapsed, minGlobalPosHz)
			}
			if kinHz < minKinHz {
				t.Fatalf("%s sysid=%d kinematic delivery rate = %.2f Hz (%d frames in %v), want >= %.1f Hz",
					phase, id, kinHz, dKin, elapsed, minKinHz)
			}
		}
	}

	sendTeleop := func(phase string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"sysid": 1, "frame": control.FrameLocalNED,
			"vx": 2.0, "vy": 0.5, "vz": 0.0, "yaw_rate": 0.0, "engage": true,
		})
		start := time.Now()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoints().HTTPBaseURL+control.TeleopFrontDoorPath, bytes.NewReader(payload))
		if reqErr != nil {
			t.Fatalf("%s NewRequest teleop: %v", phase, reqErr)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("%s POST /control/teleop: %v", phase, doErr)
		}
		_ = resp.Body.Close()
		lat := time.Since(start)
		if resp.StatusCode != http.StatusOK || lat >= 250*time.Millisecond {
			t.Fatalf("%s teleop status=%d latency=%v, want 200 and < 250ms", phase, resp.StatusCode, lat)
		}
	}

	// Switch sysid=1 from its default autonomous cruise state into CompanionTeleop before latency probes.
	switchMockSITLVehicleToTeleop(t, ctx, rt.Endpoints().HTTPBaseURL, swarm, 1)

	// Phase A: Active-load window (2.2s) — inbound TAK burst starts NOW while outbound
	// sharing writes and echoes advance concurrently alongside 20 Hz telemetry + teleop.
	stBeforeLoad := rt.TAKService().Stats()
	if stBeforeLoad.EventsParsed != 0 {
		t.Fatalf("expected EventsParsed=0 before load window starts, got %d", stBeforeLoad.EventsParsed)
	}
	gpBeforeLoad, kinBeforeLoad := snapshotRates()
	loadStart := time.Now()
	close(startInboundLoad)

	time.Sleep(1100 * time.Millisecond)
	sendTeleop("active-sharing-under-load")
	time.Sleep(1100 * time.Millisecond)

	loadElapsed := time.Since(loadStart)
	gpAfterLoad, kinAfterLoad := snapshotRates()
	stAfterLoad := rt.TAKService().Stats()
	close(stopInboundLoad)

	t.Logf("active-load window (%v): EventsParsed %d->%d (+%d), ShareEventsSent %d->%d (+%d), EchoDropped %d->%d (+%d)",
		loadElapsed,
		stBeforeLoad.EventsParsed, stAfterLoad.EventsParsed, stAfterLoad.EventsParsed-stBeforeLoad.EventsParsed,
		stBeforeLoad.ShareEventsSent, stAfterLoad.ShareEventsSent, stAfterLoad.ShareEventsSent-stBeforeLoad.ShareEventsSent,
		stBeforeLoad.EchoDropped, stAfterLoad.EchoDropped, stAfterLoad.EchoDropped-stBeforeLoad.EchoDropped,
	)
	if deltaIn := stAfterLoad.EventsParsed - stBeforeLoad.EventsParsed; deltaIn < 50 {
		t.Fatalf("inbound TAK EventsParsed advanced by only %d during active-load window, want >= 50", deltaIn)
	}
	if deltaShare := stAfterLoad.ShareEventsSent - stBeforeLoad.ShareEventsSent; deltaShare < 2 {
		t.Fatalf("outbound TAK ShareEventsSent advanced by only %d during active-load window, want >= 2", deltaShare)
	}
	if deltaEcho := stAfterLoad.EchoDropped - stBeforeLoad.EchoDropped; deltaEcho < 2 {
		t.Fatalf("outbound TAK EchoDropped advanced by only %d during active-load window, want >= 2", deltaEcho)
	}
	assertPerVehicleRate("active-sharing-under-load", gpBeforeLoad, gpAfterLoad, kinBeforeLoad, kinAfterLoad, loadElapsed, 15.0, 45.0)

	// Phase B: Outage measurement window (1.5s) with TAK session closed and reconnect held.
	close(dropSession1)
	<-session1Closed
	gpBeforeOutage, kinBeforeOutage := snapshotRates()
	outageStart := time.Now()

	time.Sleep(750 * time.Millisecond)
	sendTeleop("tak-outage")
	time.Sleep(750 * time.Millisecond)

	outageElapsed := time.Since(outageStart)
	gpAfterOutage, kinAfterOutage := snapshotRates()
	assertPerVehicleRate("tak-outage", gpBeforeOutage, gpAfterOutage, kinBeforeOutage, kinAfterOutage, outageElapsed, 15.0, 45.0)

	// Phase C: Reconnect recovery.
	close(allowSession2)
	select {
	case <-session2Open:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for TAK reconnect session 2")
	}
	sentBeforeReconnect := rt.TAKService().Stats().ShareEventsSent
	waitForCondition(t, 10*time.Second, "sharing resumes after reconnect", func() bool {
		return rt.TAKService().Stats().ShareEventsSent > sentBeforeReconnect
	})

	if leakedOnTelWS.Load() {
		t.Fatal("TAK contact payload leaked onto 20 Hz bbops.telemetry.> WebSocket")
	}

	platform := rt.Platform()
	wantUID1 := fmt.Sprintf("bbops.%s.%s.uxs.1", platform.Org, platform.Platform)
	wantUID2 := fmt.Sprintf("bbops.%s.%s.uxs.2", platform.Org, platform.Platform)
	shareMu.Lock()
	exported := append([]tak.RawEvent(nil), sharedEvents...)
	shareMu.Unlock()

	saw1, saw2 := false, false
	for _, ev := range exported {
		switch ev.UID {
		case wantUID1:
			saw1 = true
		case wantUID2:
			saw2 = true
		default:
			t.Fatalf("unexpected exported UID %q (unlisted vehicle or imported contact leaked)", ev.UID)
		}
		if ev.PointHAE != "9999999.0" || ev.PointCE != "9999999.0" || ev.PointLE != "9999999.0" {
			t.Fatalf("exported %q hae/ce/le = (%q, %q, %q), want 9999999.0", ev.UID, ev.PointHAE, ev.PointCE, ev.PointLE)
		}
	}
	if !saw1 || !saw2 {
		t.Fatalf("expected both allowlisted vehicles to export: saw1=%v saw2=%v", saw1, saw2)
	}
}

func switchMockSITLVehicleToTeleop(
	t *testing.T,
	ctx context.Context,
	baseURL string,
	swarm *mocksitl.Swarm,
	sysid uint8,
) {
	t.Helper()
	modePayload, _ := json.Marshal(control.CommandRequest{
		SysID:  sysid,
		Action: control.ActionModeTeleop,
	})
	modeReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.CommandFrontDoorPath, bytes.NewReader(modePayload))
	if err != nil {
		t.Fatalf("NewRequest mode-teleop: %v", err)
	}
	modeReq.Header.Set("Content-Type", "application/json")
	modeReq.Header.Set("Origin", baseURL)
	modeResp, err := http.DefaultClient.Do(modeReq)
	if err != nil {
		t.Fatalf("POST /control/command mode-teleop: %v", err)
	}
	_ = modeResp.Body.Close()
	if modeResp.StatusCode != http.StatusOK {
		t.Fatalf("mode-teleop status=%d, want 200", modeResp.StatusCode)
	}
	waitForCondition(t, 3*time.Second, fmt.Sprintf("sysid %d enters CompanionTeleop", sysid), func() bool {
		st, ok := swarm.VehicleState(sysid)
		if !ok || st.Authority != mavcodec.AuthorityCompanionTeleop {
			return false
		}
		probePayload, _ := json.Marshal(map[string]any{
			"sysid": sysid, "frame": control.FrameLocalNED,
			"vx": 0.0, "vy": 0.0, "vz": 0.0, "yaw_rate": 0.0, "engage": true,
		})
		probeReq, pErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.TeleopFrontDoorPath, bytes.NewReader(probePayload))
		if pErr != nil {
			return false
		}
		probeReq.Header.Set("Content-Type", "application/json")
		probeReq.Header.Set("Origin", baseURL)
		probeResp, pErr := http.DefaultClient.Do(probeReq)
		if pErr != nil {
			return false
		}
		_ = probeResp.Body.Close()
		return probeResp.StatusCode == http.StatusOK
	})
}
