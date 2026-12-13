// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/pkg/projection"
)

type testPKI struct {
	caCertPEM     []byte
	serverCert    tls.Certificate
	wrongSANCert  tls.Certificate
	expiredCert   tls.Certificate
	untrustedCert tls.Certificate
	caFile        string
	clientCert    string
	clientKey     string
	dir           string
}

func generateTestPKI(t *testing.T, serverSAN string) testPKI {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "bbops-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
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
	caFile := filepath.Join(dir, "ca-secret-path.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write caFile: %v", err)
	}

	issueLeaf := func(serial int64, cn string, dnsNames []string, ips []net.IP, usage x509.ExtKeyUsage, notBefore, notAfter time.Time, signer *x509.Certificate, signerKey *ecdsa.PrivateKey) (tls.Certificate, []byte, []byte) {
		key, kErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if kErr != nil {
			t.Fatalf("generate leaf key: %v", kErr)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    notBefore,
			NotAfter:     notAfter,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
			DNSNames:     dnsNames,
			IPAddresses:  ips,
		}
		der, cErr := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
		if cErr != nil {
			t.Fatalf("create leaf cert: %v", cErr)
		}
		keyDER, mErr := x509.MarshalECPrivateKey(key)
		if mErr != nil {
			t.Fatalf("marshal leaf key: %v", mErr)
		}
		cPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		kPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		pair, pErr := tls.X509KeyPair(cPEM, kPEM)
		if pErr != nil {
			t.Fatalf("X509KeyPair: %v", pErr)
		}
		return pair, cPEM, kPEM
	}

	now := time.Now()
	srvCert, _, _ := issueLeaf(2, serverSAN, []string{serverSAN}, []net.IP{net.ParseIP("127.0.0.1")}, x509.ExtKeyUsageServerAuth, now.Add(-time.Hour), now.Add(24*time.Hour), caCert, caKey)
	wrongSAN, _, _ := issueLeaf(3, "wrong.example", []string{"wrong.example"}, nil, x509.ExtKeyUsageServerAuth, now.Add(-time.Hour), now.Add(24*time.Hour), caCert, caKey)
	expired, _, _ := issueLeaf(4, serverSAN, []string{serverSAN}, []net.IP{net.ParseIP("127.0.0.1")}, x509.ExtKeyUsageServerAuth, now.Add(-48*time.Hour), now.Add(-24*time.Hour), caCert, caKey)

	// Rogue untrusted CA + server cert.
	rogueKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rogueDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &rogueKey.PublicKey, rogueKey)
	rogueCA, _ := x509.ParseCertificate(rogueDER)
	untrusted, _, _ := issueLeaf(5, serverSAN, []string{serverSAN}, []net.IP{net.ParseIP("127.0.0.1")}, x509.ExtKeyUsageServerAuth, now.Add(-time.Hour), now.Add(24*time.Hour), rogueCA, rogueKey)

	_, clientCertPEM, clientKeyPEM := issueLeaf(6, "bbops-client", nil, nil, x509.ExtKeyUsageClientAuth, now.Add(-time.Hour), now.Add(24*time.Hour), caCert, caKey)
	clientCertFile := filepath.Join(dir, "client-secret-cert.pem")
	clientKeyFile := filepath.Join(dir, "client-secret-key.pem")
	if err := os.WriteFile(clientCertFile, clientCertPEM, 0o600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(clientKeyFile, clientKeyPEM, 0o600); err != nil {
		t.Fatalf("write client key: %v", err)
	}

	return testPKI{
		caCertPEM:     caPEM,
		serverCert:    srvCert,
		wrongSANCert:  wrongSAN,
		expiredCert:   expired,
		untrustedCert: untrusted,
		caFile:        caFile,
		clientCert:    clientCertFile,
		clientKey:     clientKeyFile,
		dir:           dir,
	}
}

type noopDeleter struct{}

func (noopDeleter) ReadAuthoritative(context.Context, string) (*graph.ExactEntity, error) {
	return nil, &projection.MutationError{Kind: projection.MutationNotFound}
}

func (noopDeleter) Delete(context.Context, projection.DeleteMutation) (projection.MutationReceipt, error) {
	return projection.MutationReceipt{}, nil
}

// spec: tak-interop / Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
func TestMTLSConnectionStaysInXMLPastControlOfferWithoutHeartbeats(t *testing.T) {
	pki := generateTestPKI(t, "tak.lab.local")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	srvTLS := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvTLS)
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var clientBytesWritten atomic.Int64
	var serverDone sync.WaitGroup
	serverDone.Add(1)
	go func() {
		defer serverDone.Done()
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		now := time.Now().UTC()
		frames := fmt.Sprintf(
			`<event version="2.0" uid="tak-ctrl" type="t-x-takp-v" time="%s" stale="%s"><point lat="0" lon="0" hae="9999999" ce="9999999" le="9999999"/></event>`+
				`<event version="2.0" uid="resp-1" type="a-f-G-U-C" time="%s" stale="%s"><point lat="37.77" lon="-122.41" hae="12.0" ce="4.0" le="9999999.0"/><detail><contact callsign="R1"/></detail></event>`,
			now.Format(time.RFC3339), now.Add(time.Minute).Format(time.RFC3339),
			now.Format(time.RFC3339), now.Add(5*time.Minute).Format(time.RFC3339),
		)
		_, _ = io.WriteString(conn, frames)

		// Verify client writes zero bytes (no 0xbf protobuf, no unestablished heartbeats) while idle.
		_ = conn.SetReadDeadline(time.Now().Add(450 * time.Millisecond))
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		clientBytesWritten.Add(int64(n))
	}()

	var pubMu sync.Mutex
	var published [][]byte
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:            true,
			ServerSlug:         "lab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.lab.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCert,
			KeyFile:            pki.clientKey,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     200,
		},
		PublishBatch: func(_ context.Context, subject string, msgs [][]byte) error {
			if subject != EntityUpsertSubject {
				return fmt.Errorf("unexpected subject %q", subject)
			}
			pubMu.Lock()
			published = append(published, msgs...)
			pubMu.Unlock()
			return nil
		},
		Mutations: noopDeleter{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = svc.Stop(stopCtx)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if svc.Stats().ContactsPublished >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = ln.Close()
	serverDone.Wait()

	st := svc.Stats()
	if st.ControlDropped < 1 {
		t.Fatalf("ControlDropped = %d, want >= 1 for t-x-takp-v", st.ControlDropped)
	}
	if st.ContactsPublished < 1 {
		t.Fatalf("ContactsPublished = %d, want >= 1", st.ContactsPublished)
	}
	if clientBytesWritten.Load() != 0 {
		t.Fatalf("client transmitted %d bytes on receive-only connection, want 0 (no 0xbf/heartbeats)", clientBytesWritten.Load())
	}
}

// spec: tak-interop / Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
func TestMTLSRejectsUntrustedExpiredAndWrongSANWithoutLeakingPaths(t *testing.T) {
	pki := generateTestPKI(t, "tak.lab.local")

	// Startup validation fails closed on missing PEMs without echoing file paths.
	missingPath := filepath.Join(pki.dir, "secret-missing-key-999.pem")
	_, valErr := (Config{
		Enabled:    true,
		ServerSlug: "lab",
		Address:    "127.0.0.1:8089",
		ServerName: "tak.lab.local",
		CAFile:     pki.caFile,
		CertFile:   pki.clientCert,
		KeyFile:    missingPath,
	}).Validate()
	if valErr == nil {
		t.Fatal("Validate succeeded with missing key_file")
	}
	if strings.Contains(valErr.Error(), missingPath) || strings.Contains(valErr.Error(), "secret-missing-key-999") {
		t.Fatalf("Validate error leaked credential path: %v", valErr)
	}

	// Test untrusted CA, wrong SAN, and expired server certs fail closed with zero events read and zero path leaks.
	badCerts := []struct {
		name string
		cert tls.Certificate
	}{
		{"untrusted CA", pki.untrustedCert},
		{"wrong SAN", pki.wrongSANCert},
		{"expired server cert", pki.expiredCert},
	}

	for _, tc := range badCerts {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{tc.cert},
			})
			if err != nil {
				t.Fatalf("tls.Listen: %v", err)
			}
			defer func() { _ = ln.Close() }()

			go func() {
				for {
					conn, aErr := ln.Accept()
					if aErr != nil {
						return
					}
					go func(c net.Conn) {
						defer func() { _ = c.Close() }()
						_, _ = io.WriteString(c, `<event version="2.0" uid="never" type="a-f-G" time="2026-12-13T12:00:00Z" stale="2026-12-13T12:05:00Z"><point lat="0" lon="0" hae="0" ce="1" le="1"/></event>`)
					}(conn)
				}
			}()

			var logBuf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logBuf, nil))
			svc, err := NewService(ServiceOptions{
				Org:      "boxbotix",
				Platform: "bbops",
				Config: Config{
					Enabled:            true,
					ServerSlug:         "lab",
					Address:            ln.Addr().String(),
					ServerName:         "tak.lab.local",
					CAFile:             pki.caFile,
					CertFile:           pki.clientCert,
					KeyFile:            pki.clientKey,
					ReconnectInitialMs: 30,
					ReconnectMaxMs:     100,
				},
				PublishBatch: func(context.Context, string, [][]byte) error { return nil },
				Mutations:    noopDeleter{},
				Logger:       logger,
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}
			if err := svc.Start(context.Background()); err != nil {
				t.Fatalf("Start: %v", err)
			}

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) && svc.Stats().TLSHandshakeErrors == 0 {
				time.Sleep(15 * time.Millisecond)
			}
			stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = svc.Stop(stopCtx)
			cancel()

			st := svc.Stats()
			if st.TLSHandshakeErrors == 0 {
				t.Fatalf("%s: TLSHandshakeErrors = 0, want >= 1", tc.name)
			}
			if st.EventsParsed != 0 || st.ContactsPublished != 0 {
				t.Fatalf("%s: leaked events past failed TLS handshake: %+v", tc.name, st)
			}
			logged := logBuf.String()
			for _, secret := range []string{pki.caFile, pki.clientCert, pki.clientKey, "BEGIN PRIVATE KEY", "BEGIN EC PRIVATE KEY", "BEGIN CERTIFICATE"} {
				if strings.Contains(logged, secret) {
					t.Fatalf("%s: log output leaked secret %q: %s", tc.name, secret, logged)
				}
			}
		})
	}
}

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestBoundedEventQueueDropsOldestAndReconnectsCleanly(t *testing.T) {
	// Verify bounded 256-event queue drops oldest deterministically.
	q := newBoundedEventQueue(4)
	drops := 0
	for i := 0; i < 7; i++ {
		if q.Push(queuedEvent{raw: RawEvent{UID: fmt.Sprintf("u-%d", i)}}) {
			drops++
		}
	}
	if drops != 3 {
		t.Fatalf("drops = %d, want 3", drops)
	}
	got := q.Drain(nil)
	if len(got) != 4 || got[0].raw.UID != "u-3" || got[3].raw.UID != "u-6" {
		t.Fatalf("drained UIDs = %+v, want [u-3..u-6]", got)
	}

	// Verify disconnect/reconnect picks up contacts across server drop.
	pki := generateTestPKI(t, "tak.lab.local")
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

	var connCount atomic.Int32
	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			n := connCount.Add(1)
			now := time.Now().UTC()
			uid := fmt.Sprintf("reconnect-u-%d", n)
			_, _ = io.WriteString(conn, fmt.Sprintf(
				`<event version="2.0" uid="%s" type="a-f-G-U-C" time="%s" stale="%s"><point lat="37.7" lon="-122.4" hae="10" ce="5" le="5"/></event>`,
				uid, now.Format(time.RFC3339), now.Add(5*time.Minute).Format(time.RFC3339),
			))
			_ = conn.Close()
		}
	}()

	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:            true,
			ServerSlug:         "lab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.lab.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCert,
			KeyFile:            pki.clientKey,
			ReconnectInitialMs: 25,
			ReconnectMaxMs:     100,
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
		Mutations:    noopDeleter{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = svc.Stop(stopCtx)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (connCount.Load() < 2 || svc.Stats().ContactsPublished < 2) {
		time.Sleep(25 * time.Millisecond)
	}
	if connCount.Load() < 2 || svc.Stats().ContactsPublished < 2 {
		t.Fatalf("expected reconnect across >=2 sessions, connCount=%d stats=%+v", connCount.Load(), svc.Stats())
	}
}

// spec: host-runtime / Disabled-by-default TAK client host composition and offline validation
func TestConfigValidationOfflineBounds(t *testing.T) {
	// Disabled config requires zero certs or endpoints.
	if res, err := (Config{Enabled: false}).Validate(); err != nil || res.Enabled {
		t.Fatalf("disabled Validate() = (%+v, %v), want disabled + nil", res, err)
	}

	pki := generateTestPKI(t, "tak.lab.local")
	valid := Config{
		Enabled:    true,
		ServerSlug: "Lab_Alpha",
		Address:    "tak.lab.local:8089",
		CAFile:     pki.caFile,
		CertFile:   pki.clientCert,
		KeyFile:    pki.clientKey,
	}
	res, err := valid.Validate()
	if err != nil {
		t.Fatalf("valid Validate(): %v", err)
	}
	if res.ServerSlug != "lab-alpha" || res.ServerName != "tak.lab.local" || res.MaxContacts != DefaultMaxContacts {
		t.Fatalf("unexpected resolved defaults: %+v", res)
	}

	// Reject invalid bounds offline without dialing TCP.
	badConfigs := []func(*Config){
		func(c *Config) { c.Address = "not-a-host-port" },
		func(c *Config) { c.Address = "tak.local:99999" },
		func(c *Config) { c.MaxContacts = 513 },
		func(c *Config) { c.QueueSize = 257 },
		func(c *Config) { c.MaxEventBytes = 65537 },
		func(c *Config) { c.FlushIntervalMs = 100 },      // > 4 Hz rejected
		func(c *Config) { c.PerContactIntervalMs = 500 }, // > 1 Hz rejected
		func(c *Config) { c.MaxBatchSize = 65 },
		func(c *Config) { c.ReconnectInitialMs = 5000; c.ReconnectMaxMs = 1000 },
		func(c *Config) { c.ServerSlug = "!!!" },
	}
	for i, mut := range badConfigs {
		cp := valid
		mut(&cp)
		if _, err := cp.Validate(); err == nil {
			t.Fatalf("badConfigs[%d] validated, want error", i)
		}
	}

	// LoadConfigFile rejects unknown fields.
	badJSON := filepath.Join(pki.dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte(`{"enabled":false,"unknown_field":true}`), 0o600); err != nil {
		t.Fatalf("write bad.json: %v", err)
	}
	if _, err := LoadConfigFile(badJSON); err == nil {
		t.Fatal("LoadConfigFile accepted unknown JSON field")
	}
	if err := os.WriteFile(badJSON, []byte(`{"enabled":false}`), 0o600); err != nil {
		t.Fatalf("write disabled.json: %v", err)
	}
	if loaded, err := LoadConfigFile(badJSON); err != nil || loaded.Enabled {
		t.Fatalf("LoadConfigFile(disabled) = (%+v, %v), want disabled", loaded, err)
	}
	if _, err := LoadConfigFile(filepath.Join(pki.dir, "does-not-exist.json")); err == nil {
		t.Fatal("LoadConfigFile succeeded on missing file")
	}
}

// spec: tak-interop / Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestPublishFailureRequeuesAndTLS13ClientCertRejectionBacksOff(t *testing.T) {
	// 1. N1: Failed PublishBatchToStream requeues the contact so it retries and succeeds on the next tick.
	pki := generateTestPKI(t, "tak.retry.local")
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

	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		now := time.Now().UTC()
		_, _ = io.WriteString(conn, fmt.Sprintf(
			`<event version="2.0" uid="static-marker-1" type="b-m-p-s-m" time="%s" stale="%s"><point lat="37.7" lon="-122.4" hae="10" ce="5" le="5"/></event>`,
			now.Format(time.RFC3339), now.Add(5*time.Minute).Format(time.RFC3339),
		))
		time.Sleep(2 * time.Second)
	}()

	var publishCalls atomic.Int32
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:            true,
			ServerSlug:         "retry",
			Address:            ln.Addr().String(),
			ServerName:         "tak.retry.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCert,
			KeyFile:            pki.clientKey,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     200,
		},
		PublishBatch: func(context.Context, string, [][]byte) error {
			if publishCalls.Add(1) == 1 {
				return fmt.Errorf("transient jetstream timeout")
			}
			return nil
		},
		Mutations: noopDeleter{},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && svc.Stats().ContactsPublished == 0 {
		time.Sleep(25 * time.Millisecond)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = svc.Stop(stopCtx)
	stopCancel()

	st := svc.Stats()
	if st.PublishErrors < 1 || st.ContactsPublished < 1 {
		t.Fatalf("expected retry after transient publish failure: stats=%+v", st)
	}

	// 2. N2: Under TLS 1.3, server-side client-cert rejection arrives on first Read and must grow backoff + count TLSHandshakeErrors.
	rogueCAs := x509.NewCertPool() // empty/mismatched CA rejects client cert during TLS 1.3 server verification
	ln13, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    rogueCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen(1.3): %v", err)
	}
	defer func() { _ = ln13.Close() }()

	go func() {
		for {
			c, aErr := ln13.Accept()
			if aErr != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_ = conn.(*tls.Conn).Handshake()
			}(c)
		}
	}()

	svc13, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:            true,
			ServerSlug:         "tls13rej",
			Address:            ln13.Addr().String(),
			ServerName:         "tak.retry.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCert,
			KeyFile:            pki.clientKey,
			ReconnectInitialMs: 40,
			ReconnectMaxMs:     400,
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
		Mutations:    noopDeleter{},
	})
	if err != nil {
		t.Fatalf("NewService(1.3): %v", err)
	}
	if err := svc13.Start(context.Background()); err != nil {
		t.Fatalf("Start(1.3): %v", err)
	}
	time.Sleep(450 * time.Millisecond)
	stopCtx2, stopCancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	_ = svc13.Stop(stopCtx2)
	stopCancel2()

	st13 := svc13.Stats()
	if st13.TLSHandshakeErrors == 0 {
		t.Fatalf("TLS 1.3 client-cert rejection recorded TLSHandshakeErrors=0, want >= 1 (stats=%+v)", st13)
	}
	// With exponential backoff 40ms -> 80ms -> 160ms -> 320ms over 450ms (jittered [0.5b, b]),
	// attempts stay bounded well below constant-40ms hammering (~11 attempts).
	if st13.ConnectAttempts > 8 {
		t.Fatalf("TLS 1.3 client-cert rejection defeated backoff: ConnectAttempts=%d in 450ms", st13.ConnectAttempts)
	}
}
