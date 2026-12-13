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

	"github.com/boxbotix/bbops/internal/uxsvocab"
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

type fakeVehicleSource struct {
	mu    sync.RWMutex
	cands map[uint8]ShareCandidate
}

func (f *fakeVehicleSource) Set(sysid uint8, c ShareCandidate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cands == nil {
		f.cands = make(map[uint8]ShareCandidate)
	}
	f.cands[sysid] = c
}

func (f *fakeVehicleSource) ShareCandidate(sysid uint8) (ShareCandidate, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	c, ok := f.cands[sysid]
	return c, ok
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestServiceOutboundSharingAllowlistEchoReconnectAndOptOut(t *testing.T) {
	pki := generateTestPKI(t, "tak.share.local")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	// Verify NewService fails closed when sharing is enabled without Vehicles source.
	if _, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:    true,
			ServerSlug: "sharelab",
			Address:    "127.0.0.1:8089",
			ServerName: "tak.share.local",
			CAFile:     pki.caFile,
			CertFile:   pki.clientCert,
			KeyFile:    pki.clientKey,
			Sharing:    SharingConfig{Enabled: true, AllowSysIDs: []int{1}},
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
		Mutations:    noopDeleter{},
	}); err == nil {
		t.Fatal("expected NewService error when sharing.enabled=true and Vehicles=nil")
	}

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

	type receivedShare struct {
		session int
		raw     RawEvent
	}
	var recMu sync.Mutex
	var received []receivedShare
	session1DropCh := make(chan struct{})
	session1DoneCh := make(chan struct{})
	session2ReadyCh := make(chan struct{})
	var sessionNum atomic.Int32

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			sess := int(sessionNum.Add(1))
			go func(c net.Conn, s int) {
				defer func() { _ = c.Close() }()
				if hErr := c.(*tls.Conn).Handshake(); hErr != nil {
					return
				}
				if s == 2 {
					select {
					case <-session2ReadyCh:
					default:
						close(session2ReadyCh)
					}
				}
				if s == 1 {
					go func() {
						<-session1DropCh
						_ = c.Close()
					}()
				}
				sr := NewStreamReader(c, DefaultMaxEventBytes)
				for {
					ev, rErr := sr.Next()
					if rErr != nil {
						if s == 1 {
							select {
							case <-session1DoneCh:
							default:
								close(session1DoneCh)
							}
						}
						return
					}
					recMu.Lock()
					received = append(received, receivedShare{session: s, raw: ev})
					recMu.Unlock()
					// Echo our own bbops.* event right back to verify echo suppression.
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

	baseNow := time.Date(2026, 12, 13, 19, 0, 0, 0, time.UTC)
	var clockNs atomic.Int64
	clockNs.Store(baseNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockNs.Load()).UTC() }

	vehicles := &fakeVehicleSource{}
	vehicles.Set(1, ShareCandidate{
		Org:                     "boxbotix",
		Platform:                "bbops",
		SysID:                   1,
		Domain:                  uxsvocab.DomainQuadcopter,
		Title:                   "UXS-1",
		LinkTier:                uxsvocab.LinkTierDirectBench,
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: baseNow.UnixNano(),
		Latitude:                37.7000000,
		Longitude:               -122.4000000,
		HasLocalPos:             true,
		LocalPosObservedUnixNs:  baseNow.UnixNano(),
		Vx:                      3.0,
		Vy:                      4.0,
	})
	// Unlisted vehicle #2 MUST never export.
	vehicles.Set(2, ShareCandidate{
		Org:                     "boxbotix",
		Platform:                "bbops",
		SysID:                   2,
		Domain:                  uxsvocab.DomainRover,
		Title:                   "UXS-2",
		LinkTier:                uxsvocab.LinkTierDirectBench,
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: baseNow.UnixNano(),
		Latitude:                37.8000000,
		Longitude:               -122.5000000,
	})
	// Allowlisted slot #3 carrying cop.provenance.network MUST be blocked by split-horizon guard.
	vehicles.Set(3, ShareCandidate{
		Org:                     "boxbotix",
		Platform:                "bbops",
		SysID:                   3,
		Domain:                  uxsvocab.DomainSurfaceBoat,
		Title:                   "IMPORTED-3",
		LinkTier:                uxsvocab.LinkTierDirectBench,
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: baseNow.UnixNano(),
		Latitude:                37.8500000,
		Longitude:               -122.5500000,
		ProvenanceNetwork:       "tak:upstream",
	})

	var publishedCount atomic.Int64
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:            true,
			ServerSlug:         "sharelab",
			Address:            ln.Addr().String(),
			ServerName:         "tak.share.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCert,
			KeyFile:            pki.clientKey,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     100,
			Sharing: SharingConfig{
				Enabled:       true,
				AllowSysIDs:   []int{1, 3},
				MinIntervalMs: 1000,
				StaleSec:      15,
			},
		},
		PublishBatch: func(context.Context, string, [][]byte) error {
			publishedCount.Add(1)
			return nil
		},
		Mutations: noopDeleter{},
		Vehicles:  vehicles,
		Now:       nowFn,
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

	// Wait for session 1 export + server echo drop.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st := svc.Stats()
		if st.ShareEventsSent >= 1 && st.EchoDropped >= 1 && st.ShareImportedBlocked >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	st1 := svc.Stats()
	if st1.ShareEventsSent < 1 || st1.EchoDropped < 1 || st1.ShareImportedBlocked < 1 {
		t.Fatalf("session 1 stats = %+v, want ShareEventsSent>=1 EchoDropped>=1 ShareImportedBlocked>=1", st1)
	}
	if publishedCount.Load() != 0 {
		t.Fatalf("echoed bbops.* event leaked into PublishBatch: count=%d", publishedCount.Load())
	}

	// Disconnect session 1, advance through 10 position updates while disconnected, then let session 2 connect.
	close(session1DropCh)
	<-session1DoneCh

	for i := 1; i <= 10; i++ {
		tStep := baseNow.Add(time.Duration(1000+i*100) * time.Millisecond)
		clockNs.Store(tStep.UnixNano())
		vehicles.Set(1, ShareCandidate{
			Org:                     "boxbotix",
			Platform:                "bbops",
			SysID:                   1,
			Domain:                  uxsvocab.DomainQuadcopter,
			Title:                   "UXS-1",
			LinkTier:                uxsvocab.LinkTierDirectBench,
			HasGlobalPos:            true,
			GlobalPosObservedUnixNs: tStep.UnixNano(),
			Latitude:                37.7000000 + float64(i)*0.001,
			Longitude:               -122.4000000,
			HasLocalPos:             true,
			LocalPosObservedUnixNs:  tStep.UnixNano(),
			Vx:                      2.0,
			Vy:                      0.0,
		})
	}

	select {
	case <-session2ReadyCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for TAK reconnect session 2")
	}

	// Wait for session 2 to receive the current eligible state (update #10 -> lat 37.7100000).
	deadline2 := time.Now().Add(4 * time.Second)
	var sess2 []RawEvent
	for time.Now().Before(deadline2) {
		recMu.Lock()
		sess2 = sess2[:0]
		for _, r := range received {
			if r.session == 2 {
				sess2 = append(sess2, r.raw)
			}
		}
		recMu.Unlock()
		if len(sess2) >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	recMu.Lock()
	allReceived := append([]receivedShare(nil), received...)
	recMu.Unlock()

	var sess2Final []RawEvent
	for _, r := range allReceived {
		if r.raw.UID != "bbops.boxbotix.bbops.uxs.1" {
			t.Fatalf("unexpected exported UID %q (unlisted or imported leaked)", r.raw.UID)
		}
		if r.raw.PointCE != "9999999.0" || r.raw.PointLE != "9999999.0" {
			t.Fatalf("unexpected ce/le = (%q, %q)", r.raw.PointCE, r.raw.PointLE)
		}
		if r.session == 2 {
			sess2Final = append(sess2Final, r.raw)
		}
	}
	if len(sess2Final) != 1 {
		t.Fatalf("session 2 received %d events, want exactly 1 current-state event (no backlog replay)", len(sess2Final))
	}
	if sess2Final[0].PointLat != "37.7100000" {
		t.Fatalf("session 2 lat = %q, want 37.7100000 (update #10, not stale backlog)", sess2Final[0].PointLat)
	}

	// Verify opt-out: sharing.enabled=false with non-empty allow_sysids writes zero bytes on the wire.
	var optOutBytes atomic.Int64
	lnOptOut, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen(opt-out): %v", err)
	}
	defer func() { _ = lnOptOut.Close() }()
	go func() {
		conn, aErr := lnOptOut.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if hErr := conn.(*tls.Conn).Handshake(); hErr != nil {
			return
		}
		buf := make([]byte, 256)
		for {
			n, rErr := conn.Read(buf)
			if n > 0 {
				optOutBytes.Add(int64(n))
			}
			if rErr != nil {
				return
			}
		}
	}()

	svcOptOut, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:            true,
			ServerSlug:         "optout",
			Address:            lnOptOut.Addr().String(),
			ServerName:         "tak.share.local",
			CAFile:             pki.caFile,
			CertFile:           pki.clientCert,
			KeyFile:            pki.clientKey,
			ReconnectInitialMs: 50,
			ReconnectMaxMs:     100,
			Sharing:            SharingConfig{Enabled: false, AllowSysIDs: []int{1}},
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
		Mutations:    noopDeleter{},
		Vehicles:     vehicles,
		Now:          nowFn,
	})
	if err != nil {
		t.Fatalf("NewService(opt-out): %v", err)
	}
	if err := svcOptOut.Start(context.Background()); err != nil {
		t.Fatalf("Start(opt-out): %v", err)
	}
	deadlineOptOut := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadlineOptOut) && !svcOptOut.Stats().Connected {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	stopOptOutCtx, stopOptOutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = svcOptOut.Stop(stopOptOutCtx)
	stopOptOutCancel()
	if optOutBytes.Load() != 0 || svcOptOut.Stats().ShareEventsSent != 0 {
		t.Fatalf("sharing.enabled=false wrote %d bytes (ShareEventsSent=%d), want 0", optOutBytes.Load(), svcOptOut.Stats().ShareEventsSent)
	}
}

type delayedTLSWriteConn struct {
	net.Conn
	onWrite func(p []byte)
}

func (d *delayedTLSWriteConn) Write(p []byte) (int, error) {
	if d.onWrite != nil {
		d.onWrite(p)
	}
	return d.Conn.Write(p)
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestServiceSharePassDelayedWriteClockAndCompletionRateLimit(t *testing.T) {
	pki := generateTestPKI(t, "tak.delay.local")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)

	baseNow := time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC)
	var clockNs atomic.Int64
	clockNs.Store(baseNow.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, clockNs.Load()).UTC() }

	vehicles := &fakeVehicleSource{}
	// Vehicle 1 has a fresh fix at t0; Vehicle 2 enters the pass with a 2s-old fix (t0 - 2s).
	vehicles.Set(1, ShareCandidate{
		Org:                     "boxbotix",
		Platform:                "bbops",
		SysID:                   1,
		Domain:                  uxsvocab.DomainQuadcopter,
		Title:                   "UXS-1",
		LinkTier:                uxsvocab.LinkTierDirectBench,
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: baseNow.UnixNano(),
		Latitude:                37.70,
		Longitude:               -122.40,
	})
	vehicles.Set(2, ShareCandidate{
		Org:                     "boxbotix",
		Platform:                "bbops",
		SysID:                   2,
		Domain:                  uxsvocab.DomainRover,
		Title:                   "UXS-2",
		LinkTier:                uxsvocab.LinkTierDirectBench,
		HasGlobalPos:            true,
		GlobalPosObservedUnixNs: baseNow.Add(-2 * time.Second).UnixNano(),
		Latitude:                37.71,
		Longitude:               -122.41,
	})

	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Config: Config{
			Enabled:    true,
			ServerSlug: "delaylab",
			Address:    "127.0.0.1:8089",
			ServerName: "tak.delay.local",
			CAFile:     pki.caFile,
			CertFile:   pki.clientCert,
			KeyFile:    pki.clientKey,
			Sharing: SharingConfig{
				Enabled:       true,
				AllowSysIDs:   []int{1, 2},
				MinIntervalMs: 1000,
				StaleSec:      15,
			},
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
		Mutations:    noopDeleter{},
		Vehicles:     vehicles,
		Now:          nowFn,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Build a real in-memory TLS pipe (net.Pipe + tls.Client/tls.Server) so sharePassWithConn
	// exercises TLS framing while advancing the controlled clock by 2s during vehicle 1's write.
	cPipe, sPipe := net.Pipe()
	serverTLS := tls.Server(sPipe, &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	clientTLS := tls.Client(cPipe, svc.tlsCfg.Clone())

	var readMu sync.Mutex
	var wireEvents []RawEvent
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		defer func() { _ = serverTLS.Close() }()
		if hErr := serverTLS.Handshake(); hErr != nil {
			return
		}
		sr := NewStreamReader(serverTLS, DefaultMaxEventBytes)
		for {
			ev, rErr := sr.Next()
			if rErr != nil {
				return
			}
			readMu.Lock()
			wireEvents = append(wireEvents, ev)
			readMu.Unlock()
		}
	}()
	if err := clientTLS.Handshake(); err != nil {
		t.Fatalf("client TLS pipe handshake: %v", err)
	}

	var firstWriteDelayed atomic.Bool
	wrapped := &delayedTLSWriteConn{
		Conn: clientTLS,
		onWrite: func([]byte) {
			if firstWriteDelayed.CompareAndSwap(false, true) {
				// Simulate a 2-second blocking socket write on vehicle 1.
				clockNs.Store(baseNow.Add(2 * time.Second).UnixNano())
			}
		},
	}

	// Pass 1 starts at t0. Vehicle 1 writes and completes at t0+2s.
	// Vehicle 2 must be evaluated at t0+2s (age 4s >= 3s) and MUST NOT be written.
	if ok := svc.sharePassWithConn(context.Background(), wrapped); !ok {
		t.Fatal("pass 1 returned false")
	}
	if st := svc.Stats(); st.ShareEventsSent != 1 || st.ShareStaleSkipped != 1 {
		t.Fatalf("after pass 1: stats = (sent=%d stale=%d), want (1, 1)", st.ShareEventsSent, st.ShareStaleSkipped)
	}

	// Pass 2 at t0+2.25s (only 250ms after vehicle 1's write completed at t0+2s):
	// Vehicle 1 gets a brand-new fix, MUST be rate-limited; Vehicle 2 gets a fresh fix and MUST emit.
	t225 := baseNow.Add(2250 * time.Millisecond)
	clockNs.Store(t225.UnixNano())
	vehicles.Set(1, ShareCandidate{
		Org: "boxbotix", Platform: "bbops", SysID: 1, Domain: uxsvocab.DomainQuadcopter, Title: "UXS-1",
		LinkTier: uxsvocab.LinkTierDirectBench, HasGlobalPos: true, GlobalPosObservedUnixNs: t225.UnixNano(),
		Latitude: 37.705, Longitude: -122.405,
	})
	vehicles.Set(2, ShareCandidate{
		Org: "boxbotix", Platform: "bbops", SysID: 2, Domain: uxsvocab.DomainRover, Title: "UXS-2",
		LinkTier: uxsvocab.LinkTierDirectBench, HasGlobalPos: true, GlobalPosObservedUnixNs: t225.UnixNano(),
		Latitude: 37.715, Longitude: -122.415,
	})
	if ok := svc.sharePassWithConn(context.Background(), wrapped); !ok {
		t.Fatal("pass 2 returned false")
	}
	if st := svc.Stats(); st.ShareEventsSent != 2 {
		t.Fatalf("after pass 2 (+250ms post-completion): sent=%d, want 2 (v1 rate-limited, v2 emitted)", st.ShareEventsSent)
	}

	// Simulate reconnect at t0+2.5s (500ms after v1 completion): ResetSession must NOT defeat v1's 1 Hz completion cap.
	t250 := baseNow.Add(2500 * time.Millisecond)
	clockNs.Store(t250.UnixNano())
	svc.exporter.ResetSession()
	if ok := svc.sharePassWithConn(context.Background(), wrapped); !ok {
		t.Fatal("pass 3 (reconnect +500ms) returned false")
	}
	if st := svc.Stats(); st.ShareEventsSent != 2 {
		t.Fatalf("after pass 3 (reconnect +500ms): sent=%d, want 2 (both v1 and v2 still < 1s from completion)", st.ShareEventsSent)
	}

	// Pass 4 at t0+3.0s (exactly 1000ms after v1 write completion at t0+2s): v1 emits cleanly.
	t300 := baseNow.Add(3 * time.Second)
	clockNs.Store(t300.UnixNano())
	if ok := svc.sharePassWithConn(context.Background(), wrapped); !ok {
		t.Fatal("pass 4 (+1000ms) returned false")
	}
	if st := svc.Stats(); st.ShareEventsSent != 3 {
		t.Fatalf("after pass 4 (+1000ms): sent=%d, want 3 (v1 emitted after 1s completion gap)", st.ShareEventsSent)
	}

	_ = clientTLS.Close()
	<-serverDone

	readMu.Lock()
	defer readMu.Unlock()
	if len(wireEvents) != 3 {
		t.Fatalf("wireEvents len = %d, want 3", len(wireEvents))
	}
	if wireEvents[0].UID != "bbops.boxbotix.bbops.uxs.1" || wireEvents[0].PointLat != "37.7000000" {
		t.Fatalf("wireEvents[0] = %+v, want v1 at 37.70", wireEvents[0])
	}
	if wireEvents[1].UID != "bbops.boxbotix.bbops.uxs.2" || wireEvents[1].PointLat != "37.7150000" {
		t.Fatalf("wireEvents[1] = %+v, want fresh v2 at 37.715 (not expired 37.71)", wireEvents[1])
	}
	if wireEvents[2].UID != "bbops.boxbotix.bbops.uxs.1" || wireEvents[2].PointLat != "37.7050000" {
		t.Fatalf("wireEvents[2] = %+v, want v1 at 37.705 after 1s post-completion", wireEvents[2])
	}
}

// spec: tak-interop / Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
func TestSelectPendingDeletesBoundedAndFair(t *testing.T) {
	if got := selectPendingDeletes(nil, 64); got != nil {
		t.Fatalf("empty map returned %v, want nil", got)
	}
	pending := map[string]int{
		"c-retry-1": 1,
		"a-retry-2": 2,
		"z-fresh":   0,
		"b-fresh":   0,
		"m-fresh":   0,
	}
	if got := selectPendingDeletes(pending, 0); got != nil {
		t.Fatalf("zero limit returned %v, want nil", got)
	}
	got := selectPendingDeletes(pending, 3)
	want := []string{"b-fresh", "m-fresh", "z-fresh"}
	if len(got) != len(want) {
		t.Fatalf("len(selectPendingDeletes) = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("selectPendingDeletes[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}

	gotAll := selectPendingDeletes(pending, 10)
	wantAll := []string{"b-fresh", "m-fresh", "z-fresh", "c-retry-1", "a-retry-2"}
	if len(gotAll) != len(wantAll) {
		t.Fatalf("len(selectPendingDeletes all) = %d, want %d", len(gotAll), len(wantAll))
	}
	for i := range wantAll {
		if gotAll[i] != wantAll[i] {
			t.Fatalf("selectPendingDeletes all[%d] = %q, want %q (all=%v)", i, gotAll[i], wantAll[i], gotAll)
		}
	}
}
