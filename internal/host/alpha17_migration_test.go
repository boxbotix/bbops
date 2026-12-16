package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/c360studio/semengine/config"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/types"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
)

func legacyAlpha7GraphIngestOutputs() []any {
	return []any{
		map[string]any{
			"name": "entity_states",
			"config": map[string]any{
				"kind":   "kv-write",
				"bucket": "ENTITY_STATES",
			},
		},
	}
}

func legacyAlpha7GraphIndexOutputs() []any {
	return []any{
		map[string]any{
			"name":   "outgoing_index",
			"config": map[string]any{"kind": "kv-write", "bucket": "OUTGOING_INDEX"},
		},
		map[string]any{
			"name":   "incoming_index",
			"config": map[string]any{"kind": "kv-write", "bucket": "INCOMING_INDEX"},
		},
		map[string]any{
			"name":   "alias_index",
			"config": map[string]any{"kind": "kv-write", "bucket": "ALIAS_INDEX"},
		},
		map[string]any{
			"name":   "predicate_index",
			"config": map[string]any{"kind": "kv-write", "bucket": "PREDICATE_INDEX"},
		},
	}
}

func injectOutputsOnComponent(t *testing.T, comp *types.ComponentConfig, outputs any, extraFields map[string]any) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(comp.Config, &doc); err != nil {
		t.Fatalf("unmarshal %s config: %v", comp.Name, err)
	}
	portsMap := doc["ports"].(map[string]any)
	portsMap["outputs"] = outputs
	for k, v := range extraFields {
		doc[k] = v
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal %s config: %v", comp.Name, err)
	}
	comp.Config = encoded
}

func seedPersistedKV(t *testing.T, ctx context.Context, dataDir string, mutate func(cfg *config.Config)) {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:       "127.0.0.1",
		Port:       -1,
		NoLog:      true,
		NoSigs:     true,
		JetStream:  true,
		StoreDir:   filepath.Join(dataDir, "jetstream"),
		MaxPending: embeddedNATSMaxPending,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		srv.Shutdown()
		srv.WaitForShutdown()
		t.Fatal("seed NATS server not ready")
	}
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()

	discardLogger := slog.New(slog.DiscardHandler)
	seedCfg, err := config.NewLoader().LoadFromBytes(configs.DefaultFlowJSON)
	if err != nil {
		t.Fatalf("LoadFromBytes default flow: %v", err)
	}
	seedCfg.NATS.URLs = []string{srv.ClientURL()}
	if mutate != nil {
		mutate(seedCfg)
	}

	seedClient, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithLogger(discardLogger))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := seedClient.Connect(ctx); err != nil {
		t.Fatalf("seedClient.Connect: %v", err)
	}
	defer func() { _ = seedClient.Close(context.Background()) }()

	seedMgr, err := config.NewConfigManager(seedCfg, seedClient, discardLogger)
	if err != nil {
		t.Fatalf("NewConfigManager: %v", err)
	}
	if err := seedMgr.Start(ctx); err != nil {
		t.Fatalf("seedMgr.Start: %v", err)
	}
	if err := seedMgr.Stop(context.Background()); err != nil {
		t.Fatalf("seedMgr.Stop: %v", err)
	}
}

type kvSnapshotEntry struct {
	rev uint64
	val []byte
}

func snapshotConfigKV(t *testing.T, ctx context.Context, dataDir, bucketName string) map[string]kvSnapshotEntry {
	t.Helper()
	srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
	if err != nil {
		t.Fatalf("startEmbeddedNATS(snapshot): %v", err)
	}
	defer func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	}()
	client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
	if err != nil {
		t.Fatalf("openNATSClient(snapshot): %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()
	js, err := client.JetStream()
	if err != nil {
		t.Fatalf("JetStream(snapshot): %v", err)
	}
	kv, err := js.KeyValue(ctx, bucketName)
	if err != nil {
		t.Fatalf("KeyValue(snapshot): %v", err)
	}
	lister, err := kv.ListKeys(ctx)
	if err != nil {
		t.Fatalf("ListKeys(snapshot): %v", err)
	}
	out := make(map[string]kvSnapshotEntry)
	for k := range lister.Keys() {
		e, gErr := kv.Get(ctx, k)
		if gErr != nil {
			t.Fatalf("kv.Get(%s): %v", k, gErr)
		}
		out[k] = kvSnapshotEntry{
			rev: e.Revision(),
			val: append([]byte(nil), e.Value()...),
		}
	}
	return out
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
func TestBootConfigSurvivesBucketWipeAndConcurrentKVVersionAndListenerEdits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>boot-cfg</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	t.Run("emptying the config bucket after snapshot capture neither re-mints identity nor overwrites restored settings", func(t *testing.T) {
		tcpPorts, err := AllocateLoopbackPorts(4)
		if err != nil {
			t.Fatalf("AllocateLoopbackPorts: %v", err)
		}
		udpPorts, err := AllocateLoopbackUDPPorts(2)
		if err != nil {
			t.Fatalf("AllocateLoopbackUDPPorts: %v", err)
		}
		requestedUDP := udpPorts[0]
		restoredUDP := udpPorts[1]

		var restoredVersionRev, restoredMavRev atomic.Uint64
		var wipeHookFired atomic.Bool

		rt, err := Start(ctx, Options{
			DataDir: t.TempDir(),
			UIDir:   uiDir,
			Version: "v0.17.1-wipe",
			Overrides: PortOverrides{
				BindHost:        "127.0.0.1",
				HTTPPort:        tcpPorts[0],
				TelemetryWSPort: tcpPorts[1],
				GraphWSPort:     tcpPorts[2],
				MetricsPort:     tcpPorts[3],
				MAVLinkUDPPort:  requestedUDP,
			},
			afterEndpointSnapshot: func(hookCtx context.Context, client *natsclient.Client, _ *config.Manager) error {
				js, jsErr := client.JetStream()
				if jsErr != nil {
					return jsErr
				}
				kv, kvErr := js.KeyValue(hookCtx, bucketName)
				if kvErr != nil {
					return kvErr
				}
				keys, kErr := kv.Keys(hookCtx)
				if kErr != nil {
					return kErr
				}
				for _, k := range keys {
					if pErr := kv.Purge(hookCtx, k); pErr != nil {
						return fmt.Errorf("purge %s: %w", k, pErr)
					}
				}
				// Restore operator-chosen version and listener config after the wipe.
				verRev, pErr := kv.Put(hookCtx, "version", []byte(`"0.2.0"`))
				if pErr != nil {
					return pErr
				}
				restoredVersionRev.Store(verRev)

				restoredCfg, lErr := LoadConfig("", PortOverrides{BindHost: "127.0.0.1", MAVLinkUDPPort: restoredUDP})
				if lErr != nil {
					return lErr
				}
				rawRestored, mErr := json.Marshal(restoredCfg.Components[MAVLinkIngestComponent])
				if mErr != nil {
					return mErr
				}
				mavRev, pErr := kv.Put(hookCtx, "components."+MAVLinkIngestComponent, rawRestored)
				if pErr != nil {
					return pErr
				}
				restoredMavRev.Store(mavRev)
				wipeHookFired.Store(true)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("Start(bucket wipe after capture): %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt.Stop(stopCtx)
		})
		if !wipeHookFired.Load() {
			t.Fatal("afterEndpointSnapshot wipe hook did not fire")
		}

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("rt.WaitReady: %v", err)
		}

		wantAddr := fmt.Sprintf("127.0.0.1:%d", requestedUDP)
		if gotAdv := rt.Endpoints().MAVLinkUDPAddr; gotAdv != wantAddr {
			t.Fatalf("advertised UDP = %q, want %q", gotAdv, wantAddr)
		}
		if rt.MAVLinkIngest() == nil || rt.MAVLinkIngest().BoundAddr().String() != wantAddr {
			t.Fatalf("bound UDP = %v, want %q", rt.MAVLinkIngest().BoundAddr(), wantAddr)
		}

		js, err := rt.NATSClient().JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}
		if entry, gErr := kv.Get(ctx, "platform_identity"); !errors.Is(gErr, jetstream.ErrKeyNotFound) {
			t.Fatalf("unexpected platform_identity state after wipe: entry=%v err=%v (want ErrKeyNotFound)", entry, gErr)
		}
		verEntry, err := kv.Get(ctx, "version")
		if err != nil {
			t.Fatalf("kv.Get(version): %v", err)
		}
		if verEntry.Revision() != restoredVersionRev.Load() || string(verEntry.Value()) != `"0.2.0"` {
			t.Fatalf("restored version overwritten: rev=%d (want %d) val=%s", verEntry.Revision(), restoredVersionRev.Load(), string(verEntry.Value()))
		}
		mavEntry, err := kv.Get(ctx, "components."+MAVLinkIngestComponent)
		if err != nil {
			t.Fatalf("kv.Get(mavlink-ingest): %v", err)
		}
		if mavEntry.Revision() != restoredMavRev.Load() {
			t.Fatalf("restored mavlink-ingest overwritten: rev=%d, want %d", mavEntry.Revision(), restoredMavRev.Load())
		}
	})

	t.Run("concurrent KV version downgrade and listener edit survive in KV while boot binds captured CLI overrides", func(t *testing.T) {
		tcpPorts, err := AllocateLoopbackPorts(4)
		if err != nil {
			t.Fatalf("AllocateLoopbackPorts: %v", err)
		}
		udpPorts, err := AllocateLoopbackUDPPorts(2)
		if err != nil {
			t.Fatalf("AllocateLoopbackUDPPorts: %v", err)
		}
		requestedUDP := udpPorts[0]
		concurrentKVUDP := udpPorts[1]

		var versionRev, mavRev atomic.Uint64
		var watcherObserved atomic.Bool

		rt, err := Start(ctx, Options{
			DataDir: t.TempDir(),
			UIDir:   uiDir,
			Version: "v0.17.1-downgrade",
			Overrides: PortOverrides{
				BindHost:        "127.0.0.1",
				HTTPPort:        tcpPorts[0],
				TelemetryWSPort: tcpPorts[1],
				GraphWSPort:     tcpPorts[2],
				MetricsPort:     tcpPorts[3],
				MAVLinkUDPPort:  requestedUDP,
			},
			afterEndpointSnapshot: func(hookCtx context.Context, client *natsclient.Client, liveMgr *config.Manager) error {
				js, jsErr := client.JetStream()
				if jsErr != nil {
					return jsErr
				}
				kv, kvErr := js.KeyValue(hookCtx, bucketName)
				if kvErr != nil {
					return kvErr
				}
				vRev, pErr := kv.Put(hookCtx, "version", []byte(`"0.1.0"`))
				if pErr != nil {
					return pErr
				}
				versionRev.Store(vRev)

				staleCfg, lErr := LoadConfig("", PortOverrides{BindHost: "127.0.0.1", MAVLinkUDPPort: concurrentKVUDP})
				if lErr != nil {
					return lErr
				}
				rawStale, mErr := json.Marshal(staleCfg.Components[MAVLinkIngestComponent])
				if mErr != nil {
					return mErr
				}
				mRev, pErr := kv.Put(hookCtx, "components."+MAVLinkIngestComponent, rawStale)
				if pErr != nil {
					return pErr
				}
				mavRev.Store(mRev)

				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					_, portNow, eErr := extractMAVLinkUDPEndpoint(liveMgr.GetConfig().Get())
					if eErr == nil && portNow == concurrentKVUDP {
						watcherObserved.Store(true)
						return nil
					}
					time.Sleep(5 * time.Millisecond)
				}
				return fmt.Errorf("live ConfigManager watcher did not observe concurrent UDP port %d", concurrentKVUDP)
			},
		})
		if err != nil {
			t.Fatalf("Start(concurrent downgrade + listener edit): %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt.Stop(stopCtx)
		})
		if !watcherObserved.Load() {
			t.Fatal("live ConfigManager watcher did not observe concurrent KV edit")
		}

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("rt.WaitReady: %v", err)
		}

		resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/health") //nolint:noctx
		if err != nil {
			t.Fatalf("GET /health: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /health = %d, want 200", resp.StatusCode)
		}

		wantAddr := fmt.Sprintf("127.0.0.1:%d", requestedUDP)
		if rt.Endpoints().MAVLinkUDPAddr != wantAddr || rt.MAVLinkIngest().BoundAddr().String() != wantAddr {
			t.Fatalf("UDP mismatch: advertised=%q bound=%v want=%q",
				rt.Endpoints().MAVLinkUDPAddr, rt.MAVLinkIngest().BoundAddr(), wantAddr)
		}

		hbMsg, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
			Armed: true,
			Custom: mavcodec.CustomMode{
				Domain:           mavcodec.DomainQuadcopter,
				ControlAuthority: mavcodec.AuthorityCompanionTeleop,
				CompanionMode:    mavcodec.ModeHoldPosition,
				LinkTier:         mavcodec.LinkTierSITLLocal,
			},
		})
		if err != nil {
			t.Fatalf("EncodeVehicleHeartbeat: %v", err)
		}
		wire, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    1,
			SystemID:    9,
			ComponentID: 1,
			Message:     hbMsg,
		})
		if err != nil {
			t.Fatalf("EncodeFrame: %v", err)
		}
		conn, err := net.Dial("udp", wantAddr)
		if err != nil {
			t.Fatalf("dial UDP %s: %v", wantAddr, err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.Write(wire); err != nil {
			t.Fatalf("write heartbeat: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := rt.MAVLinkIngest().PeerAddr(9); ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, ok := rt.MAVLinkIngest().PeerAddr(9); !ok {
			t.Fatalf("MAVLinkIngest bound on %s did not receive heartbeat for sysid 9", wantAddr)
		}

		js, err := rt.NATSClient().JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}
		vEntry, err := kv.Get(ctx, "version")
		if err != nil || vEntry.Revision() != versionRev.Load() || string(vEntry.Value()) != `"0.1.0"` {
			t.Fatalf("KV version changed: err=%v rev=%d (want %d) val=%q", err, vEntry.Revision(), versionRev.Load(), string(vEntry.Value()))
		}
		mEntry, err := kv.Get(ctx, "components."+MAVLinkIngestComponent)
		if err != nil || mEntry.Revision() != mavRev.Load() {
			t.Fatalf("KV mavlink-ingest changed: err=%v rev=%d (want %d)", err, mEntry.Revision(), mavRev.Load())
		}
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
func TestMaxDeliveryObserverDefaultOnAndOptOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>observer</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	t.Run("enabled by default over MAX_DELIVERY_EVENTS framework stream", func(t *testing.T) {
		rt, err := StartEphemeral(ctx, Options{
			DataDir: t.TempDir(),
			UIDir:   uiDir,
			Version: "v0.17.1-observer-on",
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral(default): %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt.Stop(stopCtx)
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("rt.WaitReady: %v", err)
		}

		js, err := rt.NATSClient().JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		if _, err := js.Stream(ctx, "MAX_DELIVERY_EVENTS"); err != nil {
			t.Fatalf("MAX_DELIVERY_EVENTS stream missing: %v", err)
		}

		resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/services") //nolint:noctx
		if err != nil {
			t.Fatalf("GET /services: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"max-delivery-observer"`) {
			t.Fatalf("GET /services = %d %s, want 200 listing max-delivery-observer", resp.StatusCode, string(body))
		}
	})

	t.Run("explicit enabled false opts out of max-delivery-observer cleanly", func(t *testing.T) {
		var doc map[string]any
		if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
			t.Fatalf("unmarshal default flow: %v", err)
		}
		services := doc["services"].(map[string]any)
		services["max-delivery-observer"] = map[string]any{
			"enabled": false,
			"config":  map[string]any{},
		}
		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal opt-out flow: %v", err)
		}
		cfgPath := filepath.Join(t.TempDir(), "observer-disabled.json")
		if err := os.WriteFile(cfgPath, encoded, 0o600); err != nil {
			t.Fatalf("write opt-out flow: %v", err)
		}

		if _, err := PrepareConfig(cfgPath, PortOverrides{}, "v0.17.1-observer-off"); err != nil {
			t.Fatalf("PrepareConfig(opt-out): %v", err)
		}

		rt, err := StartEphemeral(ctx, Options{
			ConfigPath: cfgPath,
			DataDir:    t.TempDir(),
			UIDir:      uiDir,
			Version:    "v0.17.1-observer-off",
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral(opt-out): %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt.Stop(stopCtx)
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("rt.WaitReady(opt-out): %v", err)
		}

		resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/services") //nolint:noctx
		if err != nil {
			t.Fatalf("GET /services: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"max-delivery-observer"`) {
			t.Fatalf("GET /services = %d %s, want 200 omitting disabled max-delivery-observer", resp.StatusCode, string(body))
		}
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
func TestGreenfieldFailClosedStaleConfigsAndDistinctMixedCaseInstances(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>greenfield</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	t.Run("valid v0.1.0-alpha.17.1 warm store preserves operator settings and boots to ready", func(t *testing.T) {
		dataDir := t.TempDir()
		seedPersistedKV(t, ctx, dataDir, func(cfg *config.Config) {
			cfg.Version = "1.0.0"

			gi := cfg.Components["graph-ingest"]
			var giDoc map[string]any
			if uErr := json.Unmarshal(gi.Config, &giDoc); uErr != nil {
				t.Fatalf("unmarshal graph-ingest: %v", uErr)
			}
			giDoc["ingest_lanes"] = 4
			gi.Config, _ = json.Marshal(giDoc)
			cfg.Components["graph-ingest"] = gi

			gx := cfg.Components["graph-index"]
			var gxDoc map[string]any
			if uErr := json.Unmarshal(gx.Config, &gxDoc); uErr != nil {
				t.Fatalf("unmarshal graph-index: %v", uErr)
			}
			gxDoc["coalesce_ms"] = 750
			gx.Config, _ = json.Marshal(gxDoc)
			cfg.Components["graph-index"] = gx

			cfg.Components["spare-custom"] = types.ComponentConfig{
				Type:    types.ComponentTypeProcessor,
				Name:    "graph-index",
				Enabled: false,
				Config:  json.RawMessage(`{"coalesce_ms":999}`),
			}
		})

		beforeSnap := snapshotConfigKV(t, ctx, dataDir, bucketName)

		rt, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			Version: "v0.17.1-warm",
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral(valid warm store): %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt.Stop(stopCtx)
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("WaitReady(valid warm store): %v", err)
		}

		// Confirm live ComponentManager consumed the preserved operator settings.
		for _, tc := range []struct {
			name string
			want string
		}{
			{name: "graph-index", want: `"coalesce_ms":750`},
			{name: "graph-ingest", want: `"ingest_lanes":4`},
		} {
			resp, gErr := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/" + tc.name) //nolint:noctx
			if gErr != nil {
				t.Fatalf("GET /components/config/%s: %v", tc.name, gErr)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), tc.want) {
				t.Fatalf("GET /components/config/%s = %d %s, want 200 containing %s", tc.name, resp.StatusCode, string(body), tc.want)
			}
		}

		// Confirm KV entries were not rewritten during warm boot.
		js, err := rt.NATSClient().JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}
		for _, key := range []string{"components.graph-ingest", "components.graph-index", "components.spare-custom"} {
			entry, gErr := kv.Get(ctx, key)
			if gErr != nil {
				t.Fatalf("kv.Get(%s): %v", key, gErr)
			}
			want := beforeSnap[key]
			if entry.Revision() != want.rev || !bytes.Equal(entry.Value(), want.val) {
				t.Fatalf("warm boot modified %s: rev=%d (want %d)", key, entry.Revision(), want.rev)
			}
		}
	})

	t.Run("distinct mixed-case component instance names cold-spare and Cold-Spare pass validation leaving disk intact", func(t *testing.T) {
		var doc map[string]any
		if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
			t.Fatalf("unmarshal default flow: %v", err)
		}
		comps := doc["components"].(map[string]any)
		comps["cold-spare"] = map[string]any{
			"type":    "processor",
			"name":    "graph-index",
			"enabled": false,
			"config":  map[string]any{},
		}
		comps["Cold-Spare"] = map[string]any{
			"type":    "processor",
			"name":    "graph-index",
			"enabled": false,
			"config":  map[string]any{},
		}
		rawFile, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatalf("marshal mixed-case instances flow: %v", err)
		}
		cfgPath := filepath.Join(t.TempDir(), "mixed-case-spares.json")
		if err := os.WriteFile(cfgPath, rawFile, 0o600); err != nil {
			t.Fatalf("write mixed-case instances flow: %v", err)
		}

		prepared, err := PrepareConfig(cfgPath, PortOverrides{}, "v0.17.1-spares")
		if err != nil {
			t.Fatalf("PrepareConfig(cold-spare + Cold-Spare) failed: %v", err)
		}
		if _, ok := prepared.Base.Components["cold-spare"]; !ok {
			t.Fatal("prepared.Base missing cold-spare")
		}
		if _, ok := prepared.Base.Components["Cold-Spare"]; !ok {
			t.Fatal("prepared.Base missing Cold-Spare")
		}
		if got, want := len(prepared.Composition.Graph.Nodes), 8; got != want {
			t.Fatalf("admitted enabled nodes = %d, want %d", got, want)
		}
		afterDisk, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read disk file: %v", err)
		}
		if !bytes.Equal(afterDisk, rawFile) {
			t.Fatal("PrepareConfig modified explicit file on disk")
		}
	})

	t.Run("stale pre-alpha.17.1 explicit -config files fail closed leaving disk bytes untouched", func(t *testing.T) {
		cases := []struct {
			name    string
			mutate  func(doc map[string]any)
			wantErr string
		}{
			{
				name: "legacy graph-ingest ports.outputs",
				mutate: func(doc map[string]any) {
					comps := doc["components"].(map[string]any)
					gi := comps["graph-ingest"].(map[string]any)["config"].(map[string]any)
					gi["ports"].(map[string]any)["outputs"] = legacyAlpha7GraphIngestOutputs()
				},
				wantErr: "remove ports.outputs",
			},
			{
				name: "legacy graph-index ports.outputs",
				mutate: func(doc map[string]any) {
					comps := doc["components"].(map[string]any)
					gx := comps["graph-index"].(map[string]any)["config"].(map[string]any)
					gx["ports"].(map[string]any)["outputs"] = legacyAlpha7GraphIndexOutputs()
				},
				wantErr: "remove ports.outputs",
			},
			{
				name: "missing required mavlink-ingest",
				mutate: func(doc map[string]any) {
					comps := doc["components"].(map[string]any)
					delete(comps, MAVLinkIngestComponent)
				},
				wantErr: `required component "mavlink-ingest" is missing`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var doc map[string]any
				if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
					t.Fatalf("unmarshal default flow: %v", err)
				}
				tc.mutate(doc)
				rawFile, err := json.MarshalIndent(doc, "", "  ")
				if err != nil {
					t.Fatalf("marshal %s: %v", tc.name, err)
				}
				cfgPath := filepath.Join(t.TempDir(), "stale-flow.json")
				if err := os.WriteFile(cfgPath, rawFile, 0o600); err != nil {
					t.Fatalf("write %s: %v", tc.name, err)
				}

				_, err = PrepareConfig(cfgPath, PortOverrides{}, "v0.17.1-stale-file")
				if err == nil {
					t.Fatalf("PrepareConfig(%s) unexpectedly succeeded", tc.name)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("PrepareConfig(%s) error = %v, want substring %q", tc.name, err, tc.wantErr)
				}

				afterDisk, readErr := os.ReadFile(cfgPath)
				if readErr != nil {
					t.Fatalf("ReadFile(%s): %v", cfgPath, readErr)
				}
				if !bytes.Equal(afterDisk, rawFile) {
					t.Fatalf("PrepareConfig(%s) modified explicit file on disk", tc.name)
				}
			})
		}
	})

	t.Run("stale pre-alpha.17.1 persisted KV stores fail closed leaving KV bytes and revisions untouched", func(t *testing.T) {
		cases := []struct {
			name    string
			seed    func(cfg *config.Config)
			wantErr string
		}{
			{
				name: "persisted legacy graph-ingest ports.outputs",
				seed: func(cfg *config.Config) {
					gi := cfg.Components["graph-ingest"]
					injectOutputsOnComponent(t, &gi, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 4})
					cfg.Components["graph-ingest"] = gi
				},
				wantErr: "remove ports.outputs",
			},
			{
				name: "persisted legacy graph-index ports.outputs",
				seed: func(cfg *config.Config) {
					gx := cfg.Components["graph-index"]
					injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
					cfg.Components["graph-index"] = gx
				},
				wantErr: "remove ports.outputs",
			},
			{
				name: "persisted store missing mavlink-ingest",
				seed: func(cfg *config.Config) {
					delete(cfg.Components, MAVLinkIngestComponent)
				},
				wantErr: `missing required component "mavlink-ingest"`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := t.TempDir()
				seedPersistedKV(t, ctx, dataDir, tc.seed)
				beforeSnap := snapshotConfigKV(t, ctx, dataDir, bucketName)

				rt, startErr := StartEphemeral(ctx, Options{
					DataDir: dataDir,
					UIDir:   uiDir,
					Version: "v0.17.1-stale-kv",
				}, 1)
				if rt != nil {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = rt.Stop(stopCtx)
					stopCancel()
				}
				if startErr == nil {
					t.Fatalf("StartEphemeral(%s) unexpectedly succeeded", tc.name)
				}
				if !strings.Contains(startErr.Error(), tc.wantErr) {
					t.Fatalf("StartEphemeral(%s) error = %v, want substring %q", tc.name, startErr, tc.wantErr)
				}

				afterSnap := snapshotConfigKV(t, ctx, dataDir, bucketName)
				if len(afterSnap) != len(beforeSnap) {
					t.Fatalf("%s KV key count changed: got %d, want %d", tc.name, len(afterSnap), len(beforeSnap))
				}
				for k, want := range beforeSnap {
					got, ok := afterSnap[k]
					if !ok {
						t.Fatalf("%s KV key %q disappeared after failed boot", tc.name, k)
					}
					if got.rev != want.rev || !bytes.Equal(got.val, want.val) {
						t.Fatalf("%s KV key %q mutated: rev=%d (want %d) bytesEqual=%v", tc.name, k, got.rev, want.rev, bytes.Equal(got.val, want.val))
					}
				}
			})
		}

		t.Run("persisted legacy graph-index with operator annotations and duplicate JSON fields fails closed byte-for-byte untouched", func(t *testing.T) {
			dataDir := t.TempDir()
			seedPersistedKV(t, ctx, dataDir, nil)

			rawCustom := []byte(`{"type":"processor","name":"graph-index","enabled":true,"annotations":{"tag":"first","tag":"second"},"config":{"coalesce_ms":750,"ports":{"inputs":[{"name":"entity_states","description":"first","description":"second","config":{"kind":"kv-watch","bucket":"ENTITY_STATES","keys":["*"]}}],"outputs":[{"name":"outgoing_index","config":{"kind":"kv-write","bucket":"OUTGOING_INDEX"}},{"name":"incoming_index","config":{"kind":"kv-write","bucket":"INCOMING_INDEX"}},{"name":"alias_index","config":{"kind":"kv-write","bucket":"ALIAS_INDEX"}},{"name":"predicate_index","config":{"kind":"kv-write","bucket":"PREDICATE_INDEX"}}]}}}`)
			{
				srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
				if err != nil {
					t.Fatalf("startEmbeddedNATS: %v", err)
				}
				client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
				if err != nil {
					srv.Shutdown()
					srv.WaitForShutdown()
					t.Fatalf("openNATSClient: %v", err)
				}
				js, err := client.JetStream()
				if err != nil {
					_ = client.Close(context.Background())
					srv.Shutdown()
					srv.WaitForShutdown()
					t.Fatalf("JetStream: %v", err)
				}
				kv, err := js.KeyValue(ctx, bucketName)
				if err != nil {
					_ = client.Close(context.Background())
					srv.Shutdown()
					srv.WaitForShutdown()
					t.Fatalf("KeyValue: %v", err)
				}
				if _, err := kv.Put(ctx, "components.graph-index", rawCustom); err != nil {
					t.Fatalf("kv.Put custom graph-index: %v", err)
				}
				_ = client.Close(context.Background())
				srv.Shutdown()
				srv.WaitForShutdown()
			}

			beforeSnap := snapshotConfigKV(t, ctx, dataDir, bucketName)

			rt, startErr := StartEphemeral(ctx, Options{
				DataDir: dataDir,
				UIDir:   uiDir,
				Version: "v0.17.1-stale-raw",
			}, 1)
			if rt != nil {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = rt.Stop(stopCtx)
				stopCancel()
			}
			if startErr == nil || !strings.Contains(startErr.Error(), "remove ports.outputs") {
				t.Fatalf("StartEphemeral(custom raw legacy KV) = %v, want remove ports.outputs refusal", startErr)
			}

			afterSnap := snapshotConfigKV(t, ctx, dataDir, bucketName)
			got := afterSnap["components.graph-index"]
			want := beforeSnap["components.graph-index"]
			if got.rev != want.rev || !bytes.Equal(got.val, rawCustom) {
				t.Fatalf("raw legacy KV entry mutated on refusal: rev=%d (want %d) bytesEqual=%v", got.rev, want.rev, bytes.Equal(got.val, rawCustom))
			}
		})
	})

	t.Run("newer shipped flow file (1.0.0) replaces lower-version (0.9.0) persisted KV store during SemEngine startup arbitration", func(t *testing.T) {
		cases := []struct {
			name   string
			seed   func(t *testing.T, cfg *config.Config)
			verify func(t *testing.T, rt *Runtime, beforeSnap map[string]kvSnapshotEntry, kv jetstream.KeyValue)
		}{
			{
				name: "lower-version 0.9.0 store with legacy graph-index ports.outputs and coalesce_ms 750",
				seed: func(t *testing.T, cfg *config.Config) {
					cfg.Version = "0.9.0"
					gx := cfg.Components["graph-index"]
					injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
					cfg.Components["graph-index"] = gx
				},
				verify: func(t *testing.T, rt *Runtime, beforeSnap map[string]kvSnapshotEntry, kv jetstream.KeyValue) {
					entry, gErr := kv.Get(ctx, "components.graph-index")
					if gErr != nil {
						t.Fatalf("kv.Get(components.graph-index): %v", gErr)
					}
					if entry.Revision() <= beforeSnap["components.graph-index"].rev {
						t.Fatalf("components.graph-index revision did not advance: got %d, before %d", entry.Revision(), beforeSnap["components.graph-index"].rev)
					}
					var persisted types.ComponentConfig
					if uErr := json.Unmarshal(entry.Value(), &persisted); uErr != nil {
						t.Fatalf("unmarshal persisted graph-index: %v", uErr)
					}
					var cfgDoc map[string]any
					if uErr := json.Unmarshal(persisted.Config, &cfgDoc); uErr != nil {
						t.Fatalf("unmarshal persisted graph-index config: %v", uErr)
					}
					if got, ok := cfgDoc["coalesce_ms"].(float64); !ok || got != 500 {
						t.Fatalf("persisted graph-index coalesce_ms = %v, want 500", cfgDoc["coalesce_ms"])
					}
					if ports, ok := cfgDoc["ports"].(map[string]any); ok {
						if _, hasOutputs := ports["outputs"]; hasOutputs {
							t.Fatalf("persisted graph-index still contains obsolete ports.outputs: %s", string(persisted.Config))
						}
					}

					resp, hErr := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/graph-index") //nolint:noctx
					if hErr != nil {
						t.Fatalf("GET /components/config/graph-index: %v", hErr)
					}
					body, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"coalesce_ms":500`) || strings.Contains(string(body), `"coalesce_ms":750`) || strings.Contains(string(body), `"outputs"`) {
						t.Fatalf("GET /components/config/graph-index = %d %s, want 200 with shipped coalesce_ms 500 and no outputs", resp.StatusCode, string(body))
					}
				},
			},
			{
				name: "lower-version 0.9.0 store missing mavlink-ingest",
				seed: func(_ *testing.T, cfg *config.Config) {
					cfg.Version = "0.9.0"
					delete(cfg.Components, MAVLinkIngestComponent)
				},
				verify: func(t *testing.T, rt *Runtime, beforeSnap map[string]kvSnapshotEntry, kv jetstream.KeyValue) {
					if _, existed := beforeSnap["components."+MAVLinkIngestComponent]; existed {
						t.Fatal("precondition failed: mavlink-ingest should be absent in seeded 0.9.0 store")
					}
					entry, gErr := kv.Get(ctx, "components."+MAVLinkIngestComponent)
					if gErr != nil {
						t.Fatalf("kv.Get(components.%s) after newer-file arbitration: %v", MAVLinkIngestComponent, gErr)
					}
					if len(entry.Value()) == 0 {
						t.Fatal("persisted mavlink-ingest entry is empty")
					}
					if rt.MAVLinkIngest() == nil {
						t.Fatal("live runtime MAVLinkIngest is nil after newer-file arbitration")
					}
					resp, hErr := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/" + MAVLinkIngestComponent) //nolint:noctx
					if hErr != nil {
						t.Fatalf("GET /components/config/%s: %v", MAVLinkIngestComponent, hErr)
					}
					body, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"mavlink-udp"`) {
						t.Fatalf("GET /components/config/%s = %d %s, want 200 listing mavlink-udp", MAVLinkIngestComponent, resp.StatusCode, string(body))
					}
				},
			},
			{
				name: "valid lower-version 0.9.0 store with operator coalesce_ms 750 and ingest_lanes 4",
				seed: func(t *testing.T, cfg *config.Config) {
					cfg.Version = "0.9.0"

					gx := cfg.Components["graph-index"]
					var gxDoc map[string]any
					if uErr := json.Unmarshal(gx.Config, &gxDoc); uErr != nil {
						t.Fatalf("unmarshal graph-index: %v", uErr)
					}
					gxDoc["coalesce_ms"] = 750
					gx.Config, _ = json.Marshal(gxDoc)
					cfg.Components["graph-index"] = gx

					gi := cfg.Components["graph-ingest"]
					var giDoc map[string]any
					if uErr := json.Unmarshal(gi.Config, &giDoc); uErr != nil {
						t.Fatalf("unmarshal graph-ingest: %v", uErr)
					}
					giDoc["ingest_lanes"] = 4
					gi.Config, _ = json.Marshal(giDoc)
					cfg.Components["graph-ingest"] = gi
				},
				verify: func(t *testing.T, rt *Runtime, beforeSnap map[string]kvSnapshotEntry, kv jetstream.KeyValue) {
					for _, tc := range []struct {
						comp      string
						field     string
						wantVal   float64
						wantJSON  string
						staleJSON string
					}{
						{comp: "graph-index", field: "coalesce_ms", wantVal: 500, wantJSON: `"coalesce_ms":500`, staleJSON: `"coalesce_ms":750`},
						{comp: "graph-ingest", field: "ingest_lanes", wantVal: 8, wantJSON: `"ingest_lanes":8`, staleJSON: `"ingest_lanes":4`},
					} {
						key := "components." + tc.comp
						entry, gErr := kv.Get(ctx, key)
						if gErr != nil {
							t.Fatalf("kv.Get(%s): %v", key, gErr)
						}
						if entry.Revision() <= beforeSnap[key].rev {
							t.Fatalf("%s revision did not advance: got %d, before %d", key, entry.Revision(), beforeSnap[key].rev)
						}
						var persisted types.ComponentConfig
						if uErr := json.Unmarshal(entry.Value(), &persisted); uErr != nil {
							t.Fatalf("unmarshal persisted %s: %v", tc.comp, uErr)
						}
						var cfgDoc map[string]any
						if uErr := json.Unmarshal(persisted.Config, &cfgDoc); uErr != nil {
							t.Fatalf("unmarshal persisted %s config: %v", tc.comp, uErr)
						}
						if got, ok := cfgDoc[tc.field].(float64); !ok || got != tc.wantVal {
							t.Fatalf("persisted %s %s = %v, want %v", tc.comp, tc.field, cfgDoc[tc.field], tc.wantVal)
						}

						resp, hErr := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/" + tc.comp) //nolint:noctx
						if hErr != nil {
							t.Fatalf("GET /components/config/%s: %v", tc.comp, hErr)
						}
						body, _ := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), tc.wantJSON) || strings.Contains(string(body), tc.staleJSON) {
							t.Fatalf("GET /components/config/%s = %d %s, want 200 with %s (and not %s)", tc.comp, resp.StatusCode, string(body), tc.wantJSON, tc.staleJSON)
						}
					}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := t.TempDir()
				seedPersistedKV(t, ctx, dataDir, func(cfg *config.Config) {
					tc.seed(t, cfg)
				})
				beforeSnap := snapshotConfigKV(t, ctx, dataDir, bucketName)
				if string(beforeSnap["version"].val) != `"0.9.0"` {
					t.Fatalf("seeded version = %s, want \"0.9.0\"", string(beforeSnap["version"].val))
				}

				rt, startErr := StartEphemeral(ctx, Options{
					DataDir: dataDir,
					UIDir:   uiDir,
					Version: "v0.17.1-newer-file",
				}, 3)
				if startErr != nil {
					t.Fatalf("StartEphemeral(%s): %v", tc.name, startErr)
				}
				t.Cleanup(func() {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer stopCancel()
					_ = rt.Stop(stopCtx)
				})

				readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
				defer readyCancel()
				if err := rt.WaitReady(readyCtx); err != nil {
					t.Fatalf("WaitReady(%s): %v", tc.name, err)
				}

				healthResp, hErr := http.Get(rt.Endpoints().HTTPBaseURL + "/health") //nolint:noctx
				if hErr != nil {
					t.Fatalf("GET /health(%s): %v", tc.name, hErr)
				}
				_ = healthResp.Body.Close()
				if healthResp.StatusCode != http.StatusOK {
					t.Fatalf("GET /health(%s) = %d, want 200", tc.name, healthResp.StatusCode)
				}

				js, jsErr := rt.NATSClient().JetStream()
				if jsErr != nil {
					t.Fatalf("JetStream: %v", jsErr)
				}
				kv, kvErr := js.KeyValue(ctx, bucketName)
				if kvErr != nil {
					t.Fatalf("KeyValue: %v", kvErr)
				}
				verEntry, vErr := kv.Get(ctx, "version")
				if vErr != nil {
					t.Fatalf("kv.Get(version): %v", vErr)
				}
				if verEntry.Revision() <= beforeSnap["version"].rev || string(verEntry.Value()) != `"1.0.0"` {
					t.Fatalf("version after newer-file arbitration = rev %d val %s, want rev > %d val \"1.0.0\"", verEntry.Revision(), string(verEntry.Value()), beforeSnap["version"].rev)
				}

				tc.verify(t, rt, beforeSnap, kv)
			})
		}
	})
}
