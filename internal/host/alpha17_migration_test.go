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

func componentHasPortsOutputs(t *testing.T, raw json.RawMessage) (bool, map[string]any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode component config: %v", err)
	}
	portsMap, _ := doc["ports"].(map[string]any)
	if portsMap == nil {
		return false, doc
	}
	_, has := portsMap["outputs"]
	return has, doc
}

func seedLegacyAlpha7KV(t *testing.T, ctx context.Context, dataDir string, mutate func(cfg *config.Config)) {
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

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
func TestStripLegacyGraphOutputsIndependentOracle(t *testing.T) {
	t.Run("strips non-empty outputs from graph-ingest and graph-index while preserving custom settings and disk file", func(t *testing.T) {
		var doc map[string]any
		if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
			t.Fatalf("unmarshal default flow: %v", err)
		}
		comps := doc["components"].(map[string]any)
		gi := comps["graph-ingest"].(map[string]any)["config"].(map[string]any)
		gi["ingest_lanes"] = 4
		gi["ports"].(map[string]any)["outputs"] = legacyAlpha7GraphIngestOutputs()

		gx := comps["graph-index"].(map[string]any)["config"].(map[string]any)
		gx["coalesce_ms"] = 750
		gx["ports"].(map[string]any)["outputs"] = legacyAlpha7GraphIndexOutputs()

		rawLegacy, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatalf("marshal legacy flow: %v", err)
		}
		legacyPath := filepath.Join(t.TempDir(), "legacy-alpha7-bbops.json")
		if err := os.WriteFile(legacyPath, rawLegacy, 0o600); err != nil {
			t.Fatalf("write legacy flow: %v", err)
		}

		prepared, err := PrepareConfig(legacyPath, PortOverrides{}, "v0.17.1-test")
		if err != nil {
			t.Fatalf("PrepareConfig(legacy alpha.7 file): %v", err)
		}
		if got, want := len(prepared.Composition.Graph.Nodes), 8; got != want {
			t.Fatalf("admitted nodes = %d, want %d", got, want)
		}

		hasGIOut, giDoc := componentHasPortsOutputs(t, prepared.Base.Components["graph-ingest"].Config)
		if hasGIOut {
			t.Fatal("graph-ingest still carries ports.outputs after in-memory upgrade")
		}
		if got := giDoc["ingest_lanes"].(json.Number).String(); got != "4" {
			t.Fatalf("graph-ingest ingest_lanes = %s, want 4", got)
		}

		hasGXOut, gxDoc := componentHasPortsOutputs(t, prepared.Base.Components["graph-index"].Config)
		if hasGXOut {
			t.Fatal("graph-index still carries ports.outputs after in-memory upgrade")
		}
		if got := gxDoc["coalesce_ms"].(json.Number).String(); got != "750" {
			t.Fatalf("graph-index coalesce_ms = %s, want 750", got)
		}

		// File on disk must remain byte-for-byte untouched.
		afterDisk, err := os.ReadFile(legacyPath)
		if err != nil {
			t.Fatalf("ReadFile(legacyPath): %v", err)
		}
		if !bytes.Equal(afterDisk, rawLegacy) {
			t.Fatal("explicit legacy -config file on disk was modified")
		}
	})

	t.Run("preserves non-graph outputs, ignores empty slices, and leaves corrupt outputs to fail closed", func(t *testing.T) {
		wsComp := types.ComponentConfig{
			Type:    types.ComponentTypeOutput,
			Name:    "websocket",
			Enabled: true,
			Config:  json.RawMessage(`{"ports":{"outputs":[{"name":"websocket_server","config":{"kind":"network","protocol":"http","host":"127.0.0.1","port":8081}}]}}`),
		}
		gotWS, changed, err := stripLegacyGraphOutputs(wsComp)
		if err != nil || changed || !bytes.Equal(gotWS.Config, wsComp.Config) {
			t.Fatalf("websocket strip = (%v, %v), want unchanged", changed, err)
		}

		emptyOut := types.ComponentConfig{
			Type:    types.ComponentTypeProcessor,
			Name:    "graph-index",
			Enabled: true,
			Config:  json.RawMessage(`{"ports":{"inputs":[{"name":"entity_watch","config":{"kind":"kv-watch","bucket":"ENTITY_STATES"}}],"outputs":[]}}`),
		}
		if _, changed, err := stripLegacyGraphOutputs(emptyOut); err != nil || changed {
			t.Fatalf("empty outputs slice strip = (%v, %v), want (false, nil)", changed, err)
		}

		corruptOut := types.ComponentConfig{
			Type:    types.ComponentTypeProcessor,
			Name:    "graph-ingest",
			Enabled: true,
			Config:  json.RawMessage(`{"ports":{"outputs":"not-an-array"}}`),
		}
		if _, changed, err := stripLegacyGraphOutputs(corruptOut); err == nil || changed {
			t.Fatalf("corrupt outputs strip = (%v, %v), want error and changed=false", changed, err)
		}
	})

	t.Run("rejects malformed, foreign-bucket, wrong-kind, incomplete, duplicate, and mixed legacy outputs on both graph factories in files", func(t *testing.T) {
		badCases := []struct {
			name      string
			component string
			outputs   any
		}{
			{name: "graph-index boolean element", component: "graph-index", outputs: []any{false}},
			{name: "graph-ingest boolean element", component: "graph-ingest", outputs: []any{false}},
			{
				name:      "graph-index wrong bucket",
				component: "graph-index",
				outputs: []any{
					map[string]any{"name": "outgoing_index", "config": map[string]any{"kind": "kv-write", "bucket": "WRONG_INDEX"}},
					map[string]any{"name": "incoming_index", "config": map[string]any{"kind": "kv-write", "bucket": "INCOMING_INDEX"}},
					map[string]any{"name": "alias_index", "config": map[string]any{"kind": "kv-write", "bucket": "ALIAS_INDEX"}},
					map[string]any{"name": "predicate_index", "config": map[string]any{"kind": "kv-write", "bucket": "PREDICATE_INDEX"}},
				},
			},
			{
				name:      "graph-ingest wrong bucket",
				component: "graph-ingest",
				outputs: []any{
					map[string]any{"name": "entity_states", "config": map[string]any{"kind": "kv-write", "bucket": "WRONG_INDEX"}},
				},
			},
			{
				name:      "graph-index wrong port kind",
				component: "graph-index",
				outputs: []any{
					map[string]any{"name": "outgoing_index", "config": map[string]any{"kind": "nats", "subject": "foo.bar"}},
					map[string]any{"name": "incoming_index", "config": map[string]any{"kind": "kv-write", "bucket": "INCOMING_INDEX"}},
					map[string]any{"name": "alias_index", "config": map[string]any{"kind": "kv-write", "bucket": "ALIAS_INDEX"}},
					map[string]any{"name": "predicate_index", "config": map[string]any{"kind": "kv-write", "bucket": "PREDICATE_INDEX"}},
				},
			},
			{
				name:      "graph-ingest wrong port kind",
				component: "graph-ingest",
				outputs: []any{
					map[string]any{"name": "entity_states", "config": map[string]any{"kind": "nats", "subject": "entity.out"}},
				},
			},
			{
				name:      "graph-index incomplete required buckets",
				component: "graph-index",
				outputs: []any{
					map[string]any{"name": "outgoing_index", "config": map[string]any{"kind": "kv-write", "bucket": "OUTGOING_INDEX"}},
					map[string]any{"name": "incoming_index", "config": map[string]any{"kind": "kv-write", "bucket": "INCOMING_INDEX"}},
				},
			},
			{
				name:      "graph-index mixed valid and invalid list",
				component: "graph-index",
				outputs: append(legacyAlpha7GraphIndexOutputs(),
					map[string]any{"name": "extra_bad", "config": map[string]any{"kind": "kv-write", "bucket": "WRONG_INDEX"}},
				),
			},
			{
				name:      "graph-ingest mixed valid and invalid list",
				component: "graph-ingest",
				outputs: append(legacyAlpha7GraphIngestOutputs(),
					map[string]any{"name": "extra_bad", "config": map[string]any{"kind": "kv-write", "bucket": "OUTGOING_INDEX"}},
				),
			},
			{
				name:      "graph-ingest duplicate bucket",
				component: "graph-ingest",
				outputs: append(legacyAlpha7GraphIngestOutputs(),
					map[string]any{"name": "entity_states_dup", "config": map[string]any{"kind": "kv-write", "bucket": "ENTITY_STATES"}},
				),
			},
		}

		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				var doc map[string]any
				if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
					t.Fatalf("unmarshal default flow: %v", err)
				}
				comps := doc["components"].(map[string]any)
				targetCfg := comps[tc.component].(map[string]any)["config"].(map[string]any)
				targetCfg["ports"].(map[string]any)["outputs"] = tc.outputs
				raw, err := json.Marshal(doc)
				if err != nil {
					t.Fatalf("marshal bad flow: %v", err)
				}
				badPath := filepath.Join(t.TempDir(), "bad-legacy.json")
				if err := os.WriteFile(badPath, raw, 0o600); err != nil {
					t.Fatalf("write bad flow: %v", err)
				}
				if _, err := PrepareConfig(badPath, PortOverrides{}, "v0.17.1-bad"); err == nil {
					t.Fatalf("PrepareConfig unexpectedly accepted %s", tc.name)
				}
			})
		}
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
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

		// Boot listener must bind the captured CLI override port.
		wantAddr := fmt.Sprintf("127.0.0.1:%d", requestedUDP)
		if gotAdv := rt.Endpoints().MAVLinkUDPAddr; gotAdv != wantAddr {
			t.Fatalf("advertised UDP = %q, want %q", gotAdv, wantAddr)
		}
		if rt.MAVLinkIngest() == nil || rt.MAVLinkIngest().BoundAddr().String() != wantAddr {
			t.Fatalf("bound UDP = %v, want %q", rt.MAVLinkIngest().BoundAddr(), wantAddr)
		}

		// Inspect KV: no new platform_identity minted and restored operator keys untouched.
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

		// Confirm live /health is 200 (live ConfigManager healthy) and bound UDP matches CLI override.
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

		// Send a live MAVLink heartbeat to the CLI override socket to confirm live ingress.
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
			t.Fatalf("MarshalV2Frame: %v", err)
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

		// Confirm downgraded version and edited listener survive intact in KV.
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

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
func TestPersistedKVLegacyGraphOutputsUpgradeAndSecondWriteCASConflictRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>kv-upgrade</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	seedWithLegacyOutputs := func(dataDir string, extraMutate func(cfg *config.Config)) {
		seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
			gi := cfg.Components["graph-ingest"]
			injectOutputsOnComponent(t, &gi, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 4})
			cfg.Components["graph-ingest"] = gi

			gx := cfg.Components["graph-index"]
			injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
			cfg.Components["graph-index"] = gx

			cfg.Components["spare-custom"] = types.ComponentConfig{
				Type:    types.ComponentTypeProcessor,
				Name:    "graph-index",
				Enabled: false,
				Config:  json.RawMessage(`{"coalesce_ms":999}`),
			}
			if extraMutate != nil {
				extraMutate(cfg)
			}
		})
	}

	t.Run("clean upgrade strips graph-ingest and graph-index outputs while preserving custom settings", func(t *testing.T) {
		dataDir := t.TempDir()
		seedWithLegacyOutputs(dataDir, nil)

		rt, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			Version: "v0.17.1-upgrade",
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral(legacy alpha.7 KV): %v", err)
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
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}

		var storedGI, storedGX, storedSpare types.ComponentConfig
		for _, check := range []struct {
			key string
			dst *types.ComponentConfig
		}{
			{"components.graph-ingest", &storedGI},
			{"components.graph-index", &storedGX},
			{"components.spare-custom", &storedSpare},
		} {
			entry, gErr := kv.Get(ctx, check.key)
			if gErr != nil {
				t.Fatalf("kv.Get(%s): %v", check.key, gErr)
			}
			if uErr := json.Unmarshal(entry.Value(), check.dst); uErr != nil {
				t.Fatalf("unmarshal %s: %v", check.key, uErr)
			}
		}

		hasGIOut, giDoc := componentHasPortsOutputs(t, storedGI.Config)
		if hasGIOut || giDoc["ingest_lanes"].(json.Number).String() != "4" {
			t.Fatalf("migrated graph-ingest = (hasOut=%v, doc=%v), want no outputs and ingest_lanes=4", hasGIOut, giDoc)
		}
		hasGXOut, gxDoc := componentHasPortsOutputs(t, storedGX.Config)
		if hasGXOut || gxDoc["coalesce_ms"].(json.Number).String() != "750" {
			t.Fatalf("migrated graph-index = (hasOut=%v, doc=%v), want no outputs and coalesce_ms=750", hasGXOut, gxDoc)
		}
		if storedSpare.Enabled || !strings.Contains(string(storedSpare.Config), "999") {
			t.Fatalf("unrelated spare-custom clobbered: %+v %s", storedSpare, string(storedSpare.Config))
		}
	})

	t.Run("corrupt persisted KV fails closed before writing any key", func(t *testing.T) {
		dataDir := t.TempDir()
		seedWithLegacyOutputs(dataDir, func(cfg *config.Config) {
			gq := cfg.Components["graph-query"]
			gq.Enabled = false
			cfg.Components["graph-query"] = gq
		})

		if rt, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
		}, 1); err == nil {
			_ = rt.Stop(context.Background())
			t.Fatal("expected StartEphemeral to fail closed on corrupt KV with disabled graph-query")
		}

		// Re-open store directly and verify graph-index still holds its untouched legacy ports.outputs.
		srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
		if err != nil {
			t.Fatalf("startEmbeddedNATS inspect: %v", err)
		}
		defer func() {
			srv.Shutdown()
			srv.WaitForShutdown()
		}()
		client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.DiscardHandler), nil, nil)
		if err != nil {
			t.Fatalf("openNATSClient inspect: %v", err)
		}
		defer func() { _ = client.Close(context.Background()) }()
		js, err := client.JetStream()
		if err != nil {
			t.Fatalf("JetStream inspect: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue inspect: %v", err)
		}
		entry, err := kv.Get(ctx, "components.graph-index")
		if err != nil {
			t.Fatalf("kv.Get(graph-index): %v", err)
		}
		var storedGX types.ComponentConfig
		if err := json.Unmarshal(entry.Value(), &storedGX); err != nil {
			t.Fatalf("unmarshal graph-index: %v", err)
		}
		hasOut, _ := componentHasPortsOutputs(t, storedGX.Config)
		if !hasOut {
			t.Fatal("corrupt KV migration mutated components.graph-index before validation failed")
		}
	})

	t.Run("second-write CAS conflict stops boot preserving operator edit, then fresh restart skips completed first key and finishes migrating remainder", func(t *testing.T) {
		dataDir := t.TempDir()
		seedWithLegacyOutputs(dataDir, nil)

		var migratedIndexRev atomic.Uint64
		var operatorIngestRev atomic.Uint64
		var updatedOrder []string

		// Boot 1: allow first key (graph-index) to CAS-update, then inject a concurrent
		// operator edit on the second key (graph-ingest, setting ingest_lanes=2) right
		// before its CAS update so the second write hits a revision conflict.
		rt1, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			Version: "v0.17.1-cas-boot1",
			beforeMigrationUpdate: func(hookCtx context.Context, client *natsclient.Client, componentName string) error {
				updatedOrder = append(updatedOrder, componentName)
				if componentName != "graph-ingest" {
					return nil
				}
				js, jsErr := client.JetStream()
				if jsErr != nil {
					return jsErr
				}
				kv, kvErr := js.KeyValue(hookCtx, bucketName)
				if kvErr != nil {
					return kvErr
				}
				// Record the revision of the already-migrated first key (graph-index).
				gxEntry, gErr := kv.Get(hookCtx, "components.graph-index")
				if gErr != nil {
					return gErr
				}
				migratedIndexRev.Store(gxEntry.Revision())

				// Concurrently edit graph-ingest with an operator customization (ingest_lanes=2).
				giEntry, gErr := kv.Get(hookCtx, "components.graph-ingest")
				if gErr != nil {
					return gErr
				}
				var opGI types.ComponentConfig
				if uErr := json.Unmarshal(giEntry.Value(), &opGI); uErr != nil {
					return uErr
				}
				injectOutputsOnComponent(t, &opGI, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 2})
				rawOpGI, mErr := json.Marshal(opGI)
				if mErr != nil {
					return mErr
				}
				rev, pErr := kv.Put(hookCtx, "components.graph-ingest", rawOpGI)
				if pErr != nil {
					return pErr
				}
				operatorIngestRev.Store(rev)
				return nil
			},
		}, 1)
		if err == nil {
			_ = rt1.Stop(context.Background())
			t.Fatal("expected Boot 1 to stop on second-write CAS conflict")
		}
		if !strings.Contains(err.Error(), "cas update graph-ingest") {
			t.Fatalf("Boot 1 error = %v, want cas update graph-ingest conflict", err)
		}
		if len(updatedOrder) != 2 || updatedOrder[0] != "graph-index" || updatedOrder[1] != "graph-ingest" {
			t.Fatalf("migration update order = %v, want [graph-index graph-ingest]", updatedOrder)
		}
		if migratedIndexRev.Load() == 0 || operatorIngestRev.Load() == 0 {
			t.Fatalf("missing recorded revisions: index=%d operatorIngest=%d", migratedIndexRev.Load(), operatorIngestRev.Load())
		}

		// Boot 2: fresh restart over the same JetStream store skips the already-migrated
		// graph-index (preserving its exact revision) and finishes migrating graph-ingest
		// while preserving the operator's winning ingest_lanes=2 edit.
		var boot2Updated []string
		rt2, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			Version: "v0.17.1-cas-boot2",
			beforeMigrationUpdate: func(_ context.Context, _ *natsclient.Client, componentName string) error {
				boot2Updated = append(boot2Updated, componentName)
				return nil
			},
		}, 3)
		if err != nil {
			t.Fatalf("Boot 2 StartEphemeral failed: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt2.Stop(stopCtx)
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt2.WaitReady(readyCtx); err != nil {
			t.Fatalf("rt2.WaitReady: %v", err)
		}
		if len(boot2Updated) != 1 || boot2Updated[0] != "graph-ingest" {
			t.Fatalf("Boot 2 updated %v, want only [graph-ingest] (skipping completed graph-index)", boot2Updated)
		}

		js, err := rt2.NATSClient().JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}

		gxEntry, err := kv.Get(ctx, "components.graph-index")
		if err != nil {
			t.Fatalf("kv.Get(graph-index): %v", err)
		}
		if gxEntry.Revision() != migratedIndexRev.Load() {
			t.Fatalf("graph-index revision changed on Boot 2: got %d, want %d (should have been skipped)", gxEntry.Revision(), migratedIndexRev.Load())
		}
		var finalGX types.ComponentConfig
		if err := json.Unmarshal(gxEntry.Value(), &finalGX); err != nil {
			t.Fatalf("unmarshal final graph-index: %v", err)
		}
		hasGXOut, gxDoc := componentHasPortsOutputs(t, finalGX.Config)
		if hasGXOut || gxDoc["coalesce_ms"].(json.Number).String() != "750" {
			t.Fatalf("final graph-index = (hasOut=%v, doc=%v), want no outputs and coalesce_ms=750", hasGXOut, gxDoc)
		}

		giEntry, err := kv.Get(ctx, "components.graph-ingest")
		if err != nil {
			t.Fatalf("kv.Get(graph-ingest): %v", err)
		}
		if giEntry.Revision() <= operatorIngestRev.Load() {
			t.Fatalf("graph-ingest revision = %d, want > operatorIngestRev %d", giEntry.Revision(), operatorIngestRev.Load())
		}
		var finalGI types.ComponentConfig
		if err := json.Unmarshal(giEntry.Value(), &finalGI); err != nil {
			t.Fatalf("unmarshal final graph-ingest: %v", err)
		}
		hasGIOut, giDoc := componentHasPortsOutputs(t, finalGI.Config)
		if hasGIOut || giDoc["ingest_lanes"].(json.Number).String() != "2" {
			t.Fatalf("final graph-ingest = (hasOut=%v, doc=%v), want no outputs and operator-winning ingest_lanes=2", hasGIOut, giDoc)
		}
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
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

		svcMgr := rt.serviceManager.Load()
		if svcMgr == nil {
			t.Fatal("serviceManager is nil")
		}
		if _, exists := svcMgr.GetService("max-delivery-observer"); exists {
			t.Fatal("max-delivery-observer unexpectedly instantiated when enabled=false")
		}
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
func TestRound1MigrationInvariantsNoSecondArbitrationStrictOutputsOrderedConflictAndEnvelopePreservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>round2</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	writeVersionDowngrade := func(hookCtx context.Context, client *natsclient.Client, revOut *atomic.Uint64) error {
		if revOut.Load() != 0 {
			return nil
		}
		js, jsErr := client.JetStream()
		if jsErr != nil {
			return jsErr
		}
		kv, kvErr := js.KeyValue(hookCtx, bucketName)
		if kvErr != nil {
			return kvErr
		}
		rev, pErr := kv.Put(hookCtx, "version", []byte(`"0.1.0"`))
		if pErr != nil {
			return pErr
		}
		revOut.Store(rev)
		return nil
	}

	t.Run("Finding 1: migration keeps original cfgMgr running with zero second arbitration across update-only, create-only, and combined migrations", func(t *testing.T) {
		for _, mode := range []string{"update-only", "create-only", "combined"} {
			t.Run(mode, func(t *testing.T) {
				dataDir := t.TempDir()
				seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
					gx := cfg.Components["graph-index"]
					if mode == "update-only" || mode == "combined" {
						injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
					} else {
						var doc map[string]any
						_ = json.Unmarshal(gx.Config, &doc)
						doc["coalesce_ms"] = 750
						gx.Config, _ = json.Marshal(doc)
					}
					cfg.Components["graph-index"] = gx

					if mode == "update-only" || mode == "combined" {
						gi := cfg.Components["graph-ingest"]
						injectOutputsOnComponent(t, &gi, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 4})
						cfg.Components["graph-ingest"] = gi
					}
					if mode == "create-only" || mode == "combined" {
						delete(cfg.Components, MAVLinkIngestComponent)
					}
				})

				var downgradeRev atomic.Uint64
				rt, err := StartEphemeral(ctx, Options{
					DataDir: dataDir,
					UIDir:   uiDir,
					Version: "v0.17.1-" + mode,
					beforeMigrationCreate: func(hookCtx context.Context, client *natsclient.Client) error {
						return writeVersionDowngrade(hookCtx, client, &downgradeRev)
					},
					beforeMigrationUpdate: func(hookCtx context.Context, client *natsclient.Client, _ string) error {
						return writeVersionDowngrade(hookCtx, client, &downgradeRev)
					},
				}, 3)
				if err != nil {
					t.Fatalf("StartEphemeral(%s): %v", mode, err)
				}
				t.Cleanup(func() {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer stopCancel()
					_ = rt.Stop(stopCtx)
				})
				if downgradeRev.Load() == 0 {
					t.Fatalf("downgrade hook did not run for %s", mode)
				}

				readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
				defer readyCancel()
				if err := rt.WaitReady(readyCtx); err != nil {
					t.Fatalf("WaitReady(%s): %v", mode, err)
				}

				js, err := rt.NATSClient().JetStream()
				if err != nil {
					t.Fatalf("JetStream: %v", err)
				}
				kv, err := js.KeyValue(ctx, bucketName)
				if err != nil {
					t.Fatalf("KeyValue: %v", err)
				}
				verEntry, err := kv.Get(ctx, "version")
				if err != nil {
					t.Fatalf("kv.Get(version): %v", err)
				}
				if verEntry.Revision() != downgradeRev.Load() || string(verEntry.Value()) != `"0.1.0"` {
					t.Fatalf("%s: second arbitration overwrote KV version: rev=%d (want %d) val=%s",
						mode, verEntry.Revision(), downgradeRev.Load(), string(verEntry.Value()))
				}

				gxEntry, err := kv.Get(ctx, "components.graph-index")
				if err != nil {
					t.Fatalf("kv.Get(graph-index): %v", err)
				}
				var storedGX types.ComponentConfig
				if err := json.Unmarshal(gxEntry.Value(), &storedGX); err != nil {
					t.Fatalf("unmarshal graph-index: %v", err)
				}
				hasGXOut, gxDoc := componentHasPortsOutputs(t, storedGX.Config)
				if hasGXOut || gxDoc["coalesce_ms"].(json.Number).String() != "750" {
					t.Fatalf("%s: graph-index = (hasOut=%v, doc=%v), want no outputs and coalesce_ms=750", mode, hasGXOut, gxDoc)
				}
				if rt.MAVLinkIngest() == nil || rt.Endpoints().MAVLinkUDPPort == 0 {
					t.Fatalf("%s: mavlink-ingest missing from running host", mode)
				}
			})
		}
	})

	t.Run("Finding 2: persisted KV rejects foreign or malformed legacy outputs on both graph factories untouched", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			component string
			outputs   any
		}{
			{
				name:      "graph-index wrong bucket in KV",
				component: "graph-index",
				outputs: []any{
					map[string]any{"name": "outgoing_index", "config": map[string]any{"kind": "kv-write", "bucket": "WRONG_INDEX"}},
					map[string]any{"name": "incoming_index", "config": map[string]any{"kind": "kv-write", "bucket": "INCOMING_INDEX"}},
					map[string]any{"name": "alias_index", "config": map[string]any{"kind": "kv-write", "bucket": "ALIAS_INDEX"}},
					map[string]any{"name": "predicate_index", "config": map[string]any{"kind": "kv-write", "bucket": "PREDICATE_INDEX"}},
				},
			},
			{
				name:      "graph-ingest wrong bucket in KV",
				component: "graph-ingest",
				outputs: []any{
					map[string]any{"name": "entity_states", "config": map[string]any{"kind": "kv-write", "bucket": "WRONG_INDEX"}},
				},
			},
			{
				name:      "graph-index mixed valid and invalid in KV",
				component: "graph-index",
				outputs: append(legacyAlpha7GraphIndexOutputs(),
					map[string]any{"name": "extra_bad", "config": map[string]any{"kind": "kv-write", "bucket": "WRONG_INDEX"}},
				),
			},
			{
				name:      "graph-ingest mixed valid and invalid in KV",
				component: "graph-ingest",
				outputs: append(legacyAlpha7GraphIngestOutputs(),
					map[string]any{"name": "bogus", "config": map[string]any{"kind": "kv-write", "bucket": "OUTGOING_INDEX"}},
				),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := t.TempDir()
				seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
					comp := cfg.Components[tc.component]
					injectOutputsOnComponent(t, &comp, tc.outputs, nil)
					cfg.Components[tc.component] = comp
				})

				if rt, err := StartEphemeral(ctx, Options{DataDir: dataDir, UIDir: uiDir}, 1); err == nil {
					_ = rt.Stop(context.Background())
					t.Fatalf("expected StartEphemeral to reject %s", tc.name)
				}

				// Confirm KV entry was not erased or modified.
				srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
				if err != nil {
					t.Fatalf("startEmbeddedNATS: %v", err)
				}
				defer func() {
					srv.Shutdown()
					srv.WaitForShutdown()
				}()
				client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.DiscardHandler), nil, nil)
				if err != nil {
					t.Fatalf("openNATSClient: %v", err)
				}
				defer func() { _ = client.Close(context.Background()) }()
				js, err := client.JetStream()
				if err != nil {
					t.Fatalf("JetStream: %v", err)
				}
				kv, err := js.KeyValue(ctx, bucketName)
				if err != nil {
					t.Fatalf("KeyValue: %v", err)
				}
				entry, err := kv.Get(ctx, "components."+tc.component)
				if err != nil {
					t.Fatalf("kv.Get(%s): %v", tc.component, err)
				}
				var stored types.ComponentConfig
				if err := json.Unmarshal(entry.Value(), &stored); err != nil {
					t.Fatalf("unmarshal %s: %v", tc.component, err)
				}
				hasOut, _ := componentHasPortsOutputs(t, stored.Config)
				if !hasOut {
					t.Fatalf("%s: invalid outputs were erased from KV despite boot rejection", tc.name)
				}
			})
		}
	})

	t.Run("Finding 3: mixed migration executes in sorted key order and stops subsequent writes on create conflict", func(t *testing.T) {
		dataDir := t.TempDir()
		seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
			delete(cfg.Components, MAVLinkIngestComponent)

			gx := cfg.Components["graph-index"]
			injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
			cfg.Components["graph-index"] = gx

			// Disabled legacy graph-index instance whose key sorts AFTER components.mavlink-ingest.
			zComp := gx
			zComp.Enabled = false
			cfg.Components["z-graph-index"] = zComp
		})

		var opOrder []string
		var gxMigratedRev, winnerRev, zInitialRev atomic.Uint64

		rt, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			beforeMigrationUpdate: func(hookCtx context.Context, client *natsclient.Client, componentName string) error {
				opOrder = append(opOrder, "update:"+componentName)
				if componentName == "graph-index" {
					js, _ := client.JetStream()
					kv, _ := js.KeyValue(hookCtx, bucketName)
					if ze, gErr := kv.Get(hookCtx, "components.z-graph-index"); gErr == nil {
						zInitialRev.Store(ze.Revision())
					}
				}
				return nil
			},
			beforeMigrationCreate: func(hookCtx context.Context, client *natsclient.Client) error {
				opOrder = append(opOrder, "create:"+MAVLinkIngestComponent)
				js, jsErr := client.JetStream()
				if jsErr != nil {
					return jsErr
				}
				kv, kvErr := js.KeyValue(hookCtx, bucketName)
				if kvErr != nil {
					return kvErr
				}
				gxEntry, gErr := kv.Get(hookCtx, "components.graph-index")
				if gErr != nil {
					return gErr
				}
				gxMigratedRev.Store(gxEntry.Revision())

				// Competing operator write with invalid factory.
				badWinner := types.ComponentConfig{
					Type:    types.ComponentTypeInput,
					Name:    "invalid-operator-factory",
					Enabled: true,
					Config:  json.RawMessage(`{}`),
				}
				rawBad, mErr := json.Marshal(badWinner)
				if mErr != nil {
					return mErr
				}
				rev, cErr := kv.Create(hookCtx, "components."+MAVLinkIngestComponent, rawBad)
				if cErr != nil {
					return cErr
				}
				winnerRev.Store(rev)
				return nil
			},
		}, 1)
		if err == nil {
			_ = rt.Stop(context.Background())
			t.Fatal("expected mixed migration to stop on mavlink-ingest create conflict")
		}
		if !strings.Contains(err.Error(), "conflicted with concurrent write") {
			t.Fatalf("unexpected error = %v, want create conflict error", err)
		}
		// Must have run graph-index update first, then mavlink-ingest create, and STOPPED before z-graph-index!
		if len(opOrder) != 2 || opOrder[0] != "update:graph-index" || opOrder[1] != "create:"+MAVLinkIngestComponent {
			t.Fatalf("opOrder = %v, want [update:graph-index create:mavlink-ingest]", opOrder)
		}

		// Inspect KV: completed graph-index kept its migrated revision, competing winner survived,
		// and z-graph-index (sorting after the conflict) retained its exact original revision.
		srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
		if err != nil {
			t.Fatalf("startEmbeddedNATS: %v", err)
		}
		defer func() {
			srv.Shutdown()
			srv.WaitForShutdown()
		}()
		client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.DiscardHandler), nil, nil)
		if err != nil {
			t.Fatalf("openNATSClient: %v", err)
		}
		defer func() { _ = client.Close(context.Background()) }()
		js, err := client.JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}

		gxEntry, err := kv.Get(ctx, "components.graph-index")
		if err != nil || gxEntry.Revision() != gxMigratedRev.Load() {
			t.Fatalf("graph-index rev=%v err=%v, want rev=%d", gxEntry.Revision(), err, gxMigratedRev.Load())
		}
		mavEntry, err := kv.Get(ctx, "components."+MAVLinkIngestComponent)
		if err != nil || mavEntry.Revision() != winnerRev.Load() || !strings.Contains(string(mavEntry.Value()), "invalid-operator-factory") {
			t.Fatalf("mavlink-ingest winner altered: rev=%d (want %d) val=%s err=%v", mavEntry.Revision(), winnerRev.Load(), string(mavEntry.Value()), err)
		}
		zEntry, err := kv.Get(ctx, "components.z-graph-index")
		if err != nil || zEntry.Revision() != zInitialRev.Load() {
			t.Fatalf("z-graph-index mutated after earlier conflict: rev=%d, want %d (err=%v)", zEntry.Revision(), zInitialRev.Load(), err)
		}
	})

	t.Run("Finding 4: KV CAS migration preserves unrelated envelope fields and exact 64-bit integers on both graph factories", func(t *testing.T) {
		dataDir := t.TempDir()
		seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
			gi := cfg.Components["graph-ingest"]
			injectOutputsOnComponent(t, &gi, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 4})
			cfg.Components["graph-ingest"] = gi

			gx := cfg.Components["graph-index"]
			injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
			cfg.Components["graph-index"] = gx
		})

		// Inject extra top-level envelope members (string + large integer > 2^53) into both KV entries.
		{
			srv, sErr := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
			if sErr != nil {
				t.Fatalf("startEmbeddedNATS envelope seed: %v", sErr)
			}
			client, cErr := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.DiscardHandler), nil, nil)
			if cErr != nil {
				srv.Shutdown()
				srv.WaitForShutdown()
				t.Fatalf("openNATSClient envelope seed: %v", cErr)
			}
			js, jsErr := client.JetStream()
			if jsErr != nil {
				_ = client.Close(context.Background())
				srv.Shutdown()
				srv.WaitForShutdown()
				t.Fatalf("JetStream envelope seed: %v", jsErr)
			}
			kv, kvErr := js.KeyValue(ctx, bucketName)
			if kvErr != nil {
				_ = client.Close(context.Background())
				srv.Shutdown()
				srv.WaitForShutdown()
				t.Fatalf("KeyValue envelope seed: %v", kvErr)
			}
			for _, compName := range []string{"graph-index", "graph-ingest"} {
				entry, gErr := kv.Get(ctx, "components."+compName)
				if gErr != nil {
					t.Fatalf("kv.Get(%s): %v", compName, gErr)
				}
				dec := json.NewDecoder(bytes.NewReader(entry.Value()))
				dec.UseNumber()
				var env map[string]any
				if dErr := dec.Decode(&env); dErr != nil {
					t.Fatalf("decode %s envelope: %v", compName, dErr)
				}
				env["operator_note"] = "preserve-" + compName
				env["operator_seq"] = json.Number("9007199254740993")
				rawEnv, mErr := json.Marshal(env)
				if mErr != nil {
					t.Fatalf("marshal %s envelope: %v", compName, mErr)
				}
				if _, pErr := kv.Put(ctx, "components."+compName, rawEnv); pErr != nil {
					t.Fatalf("kv.Put(%s): %v", compName, pErr)
				}
			}
			_ = client.Close(context.Background())
			srv.Shutdown()
			srv.WaitForShutdown()
		}

		rt, err := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			Version: "v0.17.1-envelope",
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral(envelope preservation): %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer stopCancel()
			_ = rt.Stop(stopCtx)
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("WaitReady(envelope): %v", err)
		}

		js, err := rt.NATSClient().JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		kv, err := js.KeyValue(ctx, bucketName)
		if err != nil {
			t.Fatalf("KeyValue: %v", err)
		}
		for _, tc := range []struct {
			name        string
			nestedKey   string
			nestedValue string
		}{
			{name: "graph-index", nestedKey: "coalesce_ms", nestedValue: "750"},
			{name: "graph-ingest", nestedKey: "ingest_lanes", nestedValue: "4"},
		} {
			entry, gErr := kv.Get(ctx, "components."+tc.name)
			if gErr != nil {
				t.Fatalf("kv.Get(%s): %v", tc.name, gErr)
			}
			dec := json.NewDecoder(bytes.NewReader(entry.Value()))
			dec.UseNumber()
			var env map[string]any
			if dErr := dec.Decode(&env); dErr != nil {
				t.Fatalf("decode migrated %s envelope: %v", tc.name, dErr)
			}
			if got := env["operator_note"]; got != "preserve-"+tc.name {
				t.Fatalf("%s operator_note = %v, want %q", tc.name, got, "preserve-"+tc.name)
			}
			if got, ok := env["operator_seq"].(json.Number); !ok || got.String() != "9007199254740993" {
				t.Fatalf("%s operator_seq = %v (%T), want json.Number(9007199254740993)", tc.name, env["operator_seq"], env["operator_seq"])
			}
			cfgMap := env["config"].(map[string]any)
			if portsMap, ok := cfgMap["ports"].(map[string]any); ok {
				if _, stillHas := portsMap["outputs"]; stillHas {
					t.Fatalf("%s still carries ports.outputs after migration", tc.name)
				}
			}
			if got, ok := cfgMap[tc.nestedKey].(json.Number); !ok || got.String() != tc.nestedValue {
				t.Fatalf("%s %s = %v, want %s", tc.name, tc.nestedKey, cfgMap[tc.nestedKey], tc.nestedValue)
			}
		}
	})
}
