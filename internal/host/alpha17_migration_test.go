package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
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

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
func TestRound2MigrationSubPathsRevisionReconcileCreateOnlyReconciledWinnerAndCaseFoldEnvelope(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>round3</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	waitForCondition := func(waitCtx context.Context, desc string, cond func() bool) error {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return nil
			}
			select {
			case <-waitCtx.Done():
				return waitCtx.Err()
			case <-time.After(15 * time.Millisecond):
			}
		}
		return fmt.Errorf("timed out waiting for %s", desc)
	}

	t.Run("Finding 1: authoritative KV revision reconciliation honors deletes and newer puts before snapshot capture while keeping post-capture edits frozen", func(t *testing.T) {
		deleteModes := []struct {
			name       string
			deleteComp string
			seed       func(cfg *config.Config)
		}{
			{
				name:       "pre-capture delete create-only mavlink-ingest",
				deleteComp: MAVLinkIngestComponent,
				seed: func(cfg *config.Config) {
					delete(cfg.Components, MAVLinkIngestComponent)
				},
			},
			{
				name:       "pre-capture delete update-only graph-index",
				deleteComp: "graph-index",
				seed: func(cfg *config.Config) {
					gx := cfg.Components["graph-index"]
					injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), nil)
					cfg.Components["graph-index"] = gx
				},
			},
			{
				name:       "pre-capture delete combined graph-ingest",
				deleteComp: "graph-ingest",
				seed: func(cfg *config.Config) {
					delete(cfg.Components, MAVLinkIngestComponent)
					gi := cfg.Components["graph-ingest"]
					injectOutputsOnComponent(t, &gi, legacyAlpha7GraphIngestOutputs(), nil)
					cfg.Components["graph-ingest"] = gi
				},
			},
		}

		for _, tc := range deleteModes {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := t.TempDir()
				seedLegacyAlpha7KV(t, ctx, dataDir, tc.seed)

				var hookRan atomic.Bool
				rt, startErr := StartEphemeral(ctx, Options{
					DataDir: dataDir,
					UIDir:   uiDir,
					Version: "v0.17.1-pre-delete",
					beforeOverrideSnapshot: func(hookCtx context.Context, _ *natsclient.Client, cfgMgr *config.Manager) error {
						hookRan.Store(true)
						// Wait for live manager to observe the migrated/created component,
						// then delete it and confirm the manager reports it absent before snapshot capture.
						if err := waitForCondition(hookCtx, tc.deleteComp+" observed migrated", func() bool {
							comp, ok := cfgMgr.GetConfig().Get().Components[tc.deleteComp]
							if !ok {
								return false
							}
							_, stillLegacy, sErr := stripLegacyGraphOutputs(comp)
							return sErr == nil && !stillLegacy
						}); err != nil {
							return err
						}
						if err := cfgMgr.DeleteComponentFromKV(hookCtx, tc.deleteComp); err != nil {
							return fmt.Errorf("DeleteComponentFromKV(%s): %w", tc.deleteComp, err)
						}
						return waitForCondition(hookCtx, tc.deleteComp+" observed deleted", func() bool {
							_, ok := cfgMgr.GetConfig().Get().Components[tc.deleteComp]
							return !ok
						})
					},
				}, 1)
				if rt != nil {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = rt.Stop(stopCtx)
					stopCancel()
				}
				if !hookRan.Load() {
					t.Fatal("beforeOverrideSnapshot hook did not execute")
				}
				if startErr == nil {
					t.Fatalf("StartEphemeral(%s) unexpectedly succeeded after pre-capture delete of %s", tc.name, tc.deleteComp)
				}
			})
		}

		t.Run("pre-capture newer disabled graph-index with valid legacy outputs refuses boot", func(t *testing.T) {
			dataDir := t.TempDir()
			seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
				gx := cfg.Components["graph-index"]
				injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), nil)
				cfg.Components["graph-index"] = gx
			})

			var hookRan atomic.Bool
			rt, startErr := StartEphemeral(ctx, Options{
				DataDir: dataDir,
				UIDir:   uiDir,
				Version: "v0.17.1-pre-disabled-legacy",
				beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, cfgMgr *config.Manager) error {
					hookRan.Store(true)
					if err := waitForCondition(hookCtx, "graph-index observed clean", func() bool {
						comp, ok := cfgMgr.GetConfig().Get().Components["graph-index"]
						if !ok {
							return false
						}
						_, stillLegacy, sErr := stripLegacyGraphOutputs(comp)
						return sErr == nil && !stillLegacy
					}); err != nil {
						return err
					}
					js, jsErr := client.JetStream()
					if jsErr != nil {
						return jsErr
					}
					kv, kvErr := js.KeyValue(hookCtx, bucketName)
					if kvErr != nil {
						return kvErr
					}
					comp := cfgMgr.GetConfig().Get().Components["graph-index"]
					comp.Enabled = false
					injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIndexOutputs(), nil)
					raw, mErr := json.Marshal(comp)
					if mErr != nil {
						return mErr
					}
					if _, pErr := kv.Put(hookCtx, "components.graph-index", raw); pErr != nil {
						return pErr
					}
					return waitForCondition(hookCtx, "graph-index observed disabled", func() bool {
						live := cfgMgr.GetConfig().Get().Components["graph-index"]
						return !live.Enabled
					})
				},
			}, 1)
			if rt != nil {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = rt.Stop(stopCtx)
				stopCancel()
			}
			if !hookRan.Load() {
				t.Fatal("beforeOverrideSnapshot hook did not execute")
			}
			if startErr == nil {
				t.Fatal("StartEphemeral unexpectedly succeeded after pre-capture put of disabled graph-index with legacy outputs")
			}
		})

		t.Run("pre-capture newer valid put of migrated graph-index is honored in boot snapshot", func(t *testing.T) {
			dataDir := t.TempDir()
			seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
				gx := cfg.Components["graph-index"]
				injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 500})
				cfg.Components["graph-index"] = gx
			})

			var newerRev atomic.Uint64
			rt, startErr := StartEphemeral(ctx, Options{
				DataDir: dataDir,
				UIDir:   uiDir,
				Version: "v0.17.1-pre-valid-put",
				beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, _ *config.Manager) error {
					js, jsErr := client.JetStream()
					if jsErr != nil {
						return jsErr
					}
					kv, kvErr := js.KeyValue(hookCtx, bucketName)
					if kvErr != nil {
						return kvErr
					}
					entry, gErr := kv.Get(hookCtx, "components.graph-index")
					if gErr != nil {
						return gErr
					}
					var env map[string]any
					if uErr := json.Unmarshal(entry.Value(), &env); uErr != nil {
						return uErr
					}
					cfgMap := env["config"].(map[string]any)
					cfgMap["coalesce_ms"] = 12
					raw, mErr := json.Marshal(env)
					if mErr != nil {
						return mErr
					}
					rev, pErr := kv.Put(hookCtx, "components.graph-index", raw)
					if pErr != nil {
						return pErr
					}
					newerRev.Store(rev)
					return nil
				},
			}, 3)
			if startErr != nil {
				t.Fatalf("StartEphemeral(pre-capture newer valid put): %v", startErr)
			}
			t.Cleanup(func() {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer stopCancel()
				_ = rt.Stop(stopCtx)
			})
			readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
			defer readyCancel()
			if err := rt.WaitReady(readyCtx); err != nil {
				t.Fatalf("WaitReady(pre-capture newer valid put): %v", err)
			}
			js, err := rt.NATSClient().JetStream()
			if err != nil {
				t.Fatalf("JetStream: %v", err)
			}
			kv, err := js.KeyValue(ctx, bucketName)
			if err != nil {
				t.Fatalf("KeyValue: %v", err)
			}
			afterEntry, err := kv.Get(ctx, "components.graph-index")
			if err != nil {
				t.Fatalf("kv.Get(graph-index): %v", err)
			}
			if afterEntry.Revision() != newerRev.Load() {
				t.Fatalf("graph-index revision = %d, want newerRev %d", afterEntry.Revision(), newerRev.Load())
			}
			// Verify the live ComponentManager actually consumed coalesce_ms=12 at boot.
			resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/graph-index") //nolint:noctx
			if err != nil {
				t.Fatalf("GET /components/config/graph-index: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"coalesce_ms":12`) {
				t.Fatalf("GET /components/config/graph-index = %d %s, want 200 with coalesce_ms:12", resp.StatusCode, string(body))
			}
		})

		t.Run("post-capture delete of migrated graph-index keeps frozen boot snapshot booting cleanly", func(t *testing.T) {
			dataDir := t.TempDir()
			seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
				gx := cfg.Components["graph-index"]
				injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), nil)
				cfg.Components["graph-index"] = gx
			})

			var hookRan atomic.Bool
			rt, startErr := StartEphemeral(ctx, Options{
				DataDir: dataDir,
				UIDir:   uiDir,
				Version: "v0.17.1-post-delete",
				afterOverrideSnapshot: func(hookCtx context.Context, _ *natsclient.Client, cfgMgr *config.Manager) error {
					hookRan.Store(true)
					return cfgMgr.DeleteComponentFromKV(hookCtx, "graph-index")
				},
			}, 3)
			if startErr != nil {
				t.Fatalf("StartEphemeral(post-capture delete) failed: %v", startErr)
			}
			t.Cleanup(func() {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer stopCancel()
				_ = rt.Stop(stopCtx)
			})
			if !hookRan.Load() {
				t.Fatal("afterOverrideSnapshot hook did not execute")
			}
			readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
			defer readyCancel()
			if err := rt.WaitReady(readyCtx); err != nil {
				t.Fatalf("WaitReady(post-capture delete): %v", err)
			}
		})
	})

	t.Run("Finding 3: create-only mavlink-ingest winner validates against already-reconciled candidate when graph outputs were cleaned concurrently", func(t *testing.T) {
		for _, targetGraph := range []string{"graph-index", "graph-ingest"} {
			t.Run(targetGraph+" cleaned between initial scan and per-key read", func(t *testing.T) {
				dataDir := t.TempDir()
				seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
					delete(cfg.Components, MAVLinkIngestComponent)
					comp := cfg.Components[targetGraph]
					if targetGraph == "graph-index" {
						injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 250})
					} else {
						injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 6})
					}
					cfg.Components[targetGraph] = comp
				})

				var readHookRan atomic.Bool
				var createHookRan atomic.Bool
				var cleanGraphRev atomic.Uint64
				var winnerRev atomic.Uint64

				rt, startErr := StartEphemeral(ctx, Options{
					DataDir: dataDir,
					UIDir:   uiDir,
					Version: "v0.17.1-create-only-reconciled-" + targetGraph,
					beforeMigrationRead: func(hookCtx context.Context, client *natsclient.Client) error {
						readHookRan.Store(true)
						js, jsErr := client.JetStream()
						if jsErr != nil {
							return jsErr
						}
						kv, kvErr := js.KeyValue(hookCtx, bucketName)
						if kvErr != nil {
							return kvErr
						}
						entry, gErr := kv.Get(hookCtx, "components."+targetGraph)
						if gErr != nil {
							return gErr
						}
						patchedRaw, _, changed, pErr := patchLegacyGraphOutputsEnvelope(entry.Value())
						if pErr != nil {
							return pErr
						}
						if !changed {
							return fmt.Errorf("expected legacy outputs on %s before concurrent cleanup", targetGraph)
						}
						rev, uErr := kv.Update(hookCtx, "components."+targetGraph, patchedRaw, entry.Revision())
						if uErr != nil {
							return uErr
						}
						cleanGraphRev.Store(rev)
						return nil
					},
					beforeMigrationCreate: func(hookCtx context.Context, client *natsclient.Client) error {
						createHookRan.Store(true)
						js, jsErr := client.JetStream()
						if jsErr != nil {
							return jsErr
						}
						kv, kvErr := js.KeyValue(hookCtx, bucketName)
						if kvErr != nil {
							return kvErr
						}
						operatorWinner := types.ComponentConfig{
							Type:    types.ComponentTypeInput,
							Name:    mavlink.FactoryName,
							Enabled: false,
						}
						rawWinner, mErr := json.Marshal(operatorWinner)
						if mErr != nil {
							return mErr
						}
						rev, cErr := kv.Create(hookCtx, "components."+MAVLinkIngestComponent, rawWinner)
						if cErr != nil {
							return cErr
						}
						winnerRev.Store(rev)
						return nil
					},
				}, 1)
				if startErr != nil {
					t.Fatalf("StartEphemeral(%s concurrently cleaned + valid disabled mavlink winner) failed: %v", targetGraph, startErr)
				}
				t.Cleanup(func() {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer stopCancel()
					_ = rt.Stop(stopCtx)
				})
				if !readHookRan.Load() || !createHookRan.Load() || cleanGraphRev.Load() == 0 || winnerRev.Load() == 0 {
					t.Fatalf("hooks did not fire cleanly: read=%v create=%v cleanRev=%d winnerRev=%d",
						readHookRan.Load(), createHookRan.Load(), cleanGraphRev.Load(), winnerRev.Load())
				}

				readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
				defer readyCancel()
				if err := rt.WaitReady(readyCtx); err != nil {
					t.Fatalf("WaitReady(%s): %v", targetGraph, err)
				}

				if rt.MAVLinkIngest() != nil || rt.Endpoints().MAVLinkUDPPort != 0 {
					t.Fatalf("expected adopted disabled mavlink-ingest winner, got ingest=%v endpoints=%+v", rt.MAVLinkIngest(), rt.Endpoints())
				}

				js, err := rt.NATSClient().JetStream()
				if err != nil {
					t.Fatalf("JetStream: %v", err)
				}
				kv, err := js.KeyValue(ctx, bucketName)
				if err != nil {
					t.Fatalf("KeyValue: %v", err)
				}
				gxEntry, err := kv.Get(ctx, "components."+targetGraph)
				if err != nil {
					t.Fatalf("kv.Get(%s): %v", targetGraph, err)
				}
				if gxEntry.Revision() != cleanGraphRev.Load() {
					t.Fatalf("%s revision = %d, want untouched cleanGraphRev %d", targetGraph, gxEntry.Revision(), cleanGraphRev.Load())
				}
				mavEntry, err := kv.Get(ctx, "components."+MAVLinkIngestComponent)
				if err != nil {
					t.Fatalf("kv.Get(%s): %v", MAVLinkIngestComponent, err)
				}
				if mavEntry.Revision() != winnerRev.Load() {
					t.Fatalf("%s revision = %d, want untouched winnerRev %d", MAVLinkIngestComponent, mavEntry.Revision(), winnerRev.Load())
				}
			})
		}
	})

	t.Run("Finding 4: case-folded Config/Ports/Outputs patch in place with zero shadowing sibling and ambiguous envelopes fail closed", func(t *testing.T) {
		t.Run("unit oracle for case-folded and ambiguous envelopes", func(t *testing.T) {
			rawCapitalized, err := json.Marshal(map[string]any{
				"type":          "processor",
				"name":          "graph-ingest",
				"enabled":       true,
				"operator_note": "keep-cap",
				"operator_seq":  json.Number("9007199254740993"),
				"Config": map[string]any{
					"ingest_lanes": 8,
					"Ports": map[string]any{
						"Inputs":  []any{},
						"Outputs": legacyAlpha7GraphIngestOutputs(),
					},
				},
			})
			if err != nil {
				t.Fatalf("marshal capitalized envelope: %v", err)
			}
			patched, _, changed, err := patchLegacyGraphOutputsEnvelope(rawCapitalized)
			if err != nil {
				t.Fatalf("patchLegacyGraphOutputsEnvelope(Config/Ports/Outputs): %v", err)
			}
			if !changed {
				t.Fatal("expected changed=true for Config/Ports/Outputs")
			}
			dec := json.NewDecoder(bytes.NewReader(patched))
			dec.UseNumber()
			var out map[string]any
			if err := dec.Decode(&out); err != nil {
				t.Fatalf("decode patched: %v", err)
			}
			var configKeys []string
			for k := range out {
				if strings.EqualFold(k, "config") {
					configKeys = append(configKeys, k)
				}
			}
			if len(configKeys) != 1 || configKeys[0] != "Config" {
				t.Fatalf("expected exactly one config key [Config], got %v", configKeys)
			}
			if out["operator_note"] != "keep-cap" {
				t.Fatalf("operator_note = %v, want keep-cap", out["operator_note"])
			}
			if n, ok := out["operator_seq"].(json.Number); !ok || n.String() != "9007199254740993" {
				t.Fatalf("operator_seq = %v, want 9007199254740993", out["operator_seq"])
			}
			cfgMap := out["Config"].(map[string]any)
			portsMap := cfgMap["Ports"].(map[string]any)
			for k := range portsMap {
				if strings.EqualFold(k, "outputs") {
					t.Fatalf("patched Config.Ports still contains outputs key %q", k)
				}
			}

			ambiguousCases := []struct {
				name string
				raw  string
			}{
				{
					name: "duplicate case-folded config keys",
					raw:  `{"type":"processor","name":"graph-ingest","enabled":true,"config":{"ports":{"outputs":[{"name":"entity_states","config":{"kind":"kv-write","bucket":"ENTITY_STATES"}}]}},"Config":{"ports":{}}}`,
				},
				{
					name: "duplicate case-folded ports keys",
					raw:  `{"type":"processor","name":"graph-ingest","enabled":true,"config":{"ports":{"outputs":[{"name":"entity_states","config":{"kind":"kv-write","bucket":"ENTITY_STATES"}}]},"Ports":{}}}`,
				},
				{
					name: "duplicate case-folded outputs keys",
					raw:  `{"type":"processor","name":"graph-ingest","enabled":true,"config":{"ports":{"outputs":[{"name":"entity_states","config":{"kind":"kv-write","bucket":"ENTITY_STATES"}}],"Outputs":[]}}}`,
				},
			}
			for _, tc := range ambiguousCases {
				if _, _, _, err := patchLegacyGraphOutputsEnvelope([]byte(tc.raw)); err == nil {
					t.Fatalf("%s: expected fail-closed error, got nil", tc.name)
				}
			}
		})

		t.Run("warm KV upgrade with capitalized Config patches in place and subsequent edit is visible to fresh ConfigManager", func(t *testing.T) {
			dataDir := t.TempDir()
			seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
				gx := cfg.Components["graph-index"]
				injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 500})
				cfg.Components["graph-index"] = gx

				gi := cfg.Components["graph-ingest"]
				injectOutputsOnComponent(t, &gi, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 8})
				cfg.Components["graph-ingest"] = gi
			})

			// Rewrite components.graph-index and components.graph-ingest in KV to use capitalized "Config".
			{
				srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
				if err != nil {
					t.Fatalf("startEmbeddedNATS(Config rewrite): %v", err)
				}
				client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
				if err != nil {
					srv.Shutdown()
					srv.WaitForShutdown()
					t.Fatalf("openNATSClient(Config rewrite): %v", err)
				}
				js, err := client.JetStream()
				if err != nil {
					_ = client.Close(context.Background())
					srv.Shutdown()
					srv.WaitForShutdown()
					t.Fatalf("JetStream(Config rewrite): %v", err)
				}
				kv, err := js.KeyValue(ctx, bucketName)
				if err != nil {
					_ = client.Close(context.Background())
					srv.Shutdown()
					srv.WaitForShutdown()
					t.Fatalf("KeyValue(Config rewrite): %v", err)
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
						t.Fatalf("decode %s: %v", compName, dErr)
					}
					env["Config"] = env["config"]
					delete(env, "config")
					raw, mErr := json.Marshal(env)
					if mErr != nil {
						t.Fatalf("marshal %s: %v", compName, mErr)
					}
					if _, pErr := kv.Put(ctx, "components."+compName, raw); pErr != nil {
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
				Version: "v0.17.1-cap-config",
			}, 3)
			if err != nil {
				t.Fatalf("StartEphemeral(Config spelling): %v", err)
			}
			readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
			if err := rt.WaitReady(readyCtx); err != nil {
				readyCancel()
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = rt.Stop(stopCtx)
				stopCancel()
				t.Fatalf("WaitReady(Config spelling): %v", err)
			}
			readyCancel()

			js, err := rt.NATSClient().JetStream()
			if err != nil {
				t.Fatalf("JetStream: %v", err)
			}
			kv, err := js.KeyValue(ctx, bucketName)
			if err != nil {
				t.Fatalf("KeyValue: %v", err)
			}

			// Verify exactly one Config member (no lowercase config sibling) and no ports.outputs,
			// then edit the original Config member (coalesce_ms=12 / ingest_lanes=12) and confirm
			// a fresh ConfigManager observes 12 (not shadowed by a stale lowercase config member).
			for _, tc := range []struct {
				name      string
				field     string
				editedVal int
			}{
				{name: "graph-index", field: "coalesce_ms", editedVal: 12},
				{name: "graph-ingest", field: "ingest_lanes", editedVal: 12},
			} {
				entry, gErr := kv.Get(ctx, "components."+tc.name)
				if gErr != nil {
					t.Fatalf("kv.Get(%s): %v", tc.name, gErr)
				}
				dec := json.NewDecoder(bytes.NewReader(entry.Value()))
				dec.UseNumber()
				var env map[string]any
				if dErr := dec.Decode(&env); dErr != nil {
					t.Fatalf("decode migrated %s: %v", tc.name, dErr)
				}
				var configKeys []string
				for k := range env {
					if strings.EqualFold(k, "config") {
						configKeys = append(configKeys, k)
					}
				}
				if len(configKeys) != 1 || configKeys[0] != "Config" {
					t.Fatalf("%s after migration has config keys %v, want single [Config] with no lowercase sibling", tc.name, configKeys)
				}
				cfgMap := env["Config"].(map[string]any)
				if portsMap, ok := cfgMap["ports"].(map[string]any); ok {
					for k := range portsMap {
						if strings.EqualFold(k, "outputs") {
							t.Fatalf("%s Config.ports still contains %q after migration", tc.name, k)
						}
					}
				}
				cfgMap[tc.field] = tc.editedVal
				editedRaw, mErr := json.Marshal(env)
				if mErr != nil {
					t.Fatalf("marshal edited %s: %v", tc.name, mErr)
				}
				if _, pErr := kv.Put(ctx, "components."+tc.name, editedRaw); pErr != nil {
					t.Fatalf("kv.Put edited %s: %v", tc.name, pErr)
				}
			}

			// Start a fresh ConfigManager against the live NATS client and verify it reads 12 on both factories.
			baseCfg, err := LoadConfig("", PortOverrides{})
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			freshMgr, err := config.NewConfigManager(baseCfg, rt.NATSClient(), slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatalf("NewConfigManager: %v", err)
			}
			if err := freshMgr.Start(ctx); err != nil {
				t.Fatalf("freshMgr.Start: %v", err)
			}
			freshSnap := freshMgr.GetConfig().Get()
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = freshMgr.Stop(stopCtx)
			_ = rt.Stop(stopCtx)
			stopCancel()

			for _, tc := range []struct {
				name  string
				field string
			}{
				{name: "graph-index", field: "coalesce_ms"},
				{name: "graph-ingest", field: "ingest_lanes"},
			} {
				comp := freshSnap.Components[tc.name]
				dec := json.NewDecoder(bytes.NewReader(comp.Config))
				dec.UseNumber()
				var doc map[string]any
				if err := dec.Decode(&doc); err != nil {
					t.Fatalf("decode fresh %s config: %v", tc.name, err)
				}
				if got, ok := doc[tc.field].(json.Number); !ok || got.String() != "12" {
					t.Fatalf("fresh ConfigManager %s.%s = %v, want 12 (Config member must not be shadowed)", tc.name, tc.field, doc[tc.field])
				}
			}
		})

		t.Run("ambiguous config and Config in KV fails closed preserving exact KV revision", func(t *testing.T) {
			for _, compName := range []string{"graph-index", "graph-ingest"} {
				t.Run(compName, func(t *testing.T) {
					dataDir := t.TempDir()
					seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
						comp := cfg.Components[compName]
						if compName == "graph-index" {
							injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIndexOutputs(), nil)
						} else {
							injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIngestOutputs(), nil)
						}
						cfg.Components[compName] = comp
					})

					var beforeRev uint64
					var beforeVal []byte
					{
						srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
						if err != nil {
							t.Fatalf("startEmbeddedNATS(ambiguous seed): %v", err)
						}
						client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
						if err != nil {
							srv.Shutdown()
							srv.WaitForShutdown()
							t.Fatalf("openNATSClient(ambiguous seed): %v", err)
						}
						js, err := client.JetStream()
						if err != nil {
							_ = client.Close(context.Background())
							srv.Shutdown()
							srv.WaitForShutdown()
							t.Fatalf("JetStream(ambiguous seed): %v", err)
						}
						kv, err := js.KeyValue(ctx, bucketName)
						if err != nil {
							_ = client.Close(context.Background())
							srv.Shutdown()
							srv.WaitForShutdown()
							t.Fatalf("KeyValue(ambiguous seed): %v", err)
						}
						entry, err := kv.Get(ctx, "components."+compName)
						if err != nil {
							t.Fatalf("kv.Get(%s): %v", compName, err)
						}
						dec := json.NewDecoder(bytes.NewReader(entry.Value()))
						dec.UseNumber()
						var env map[string]any
						if err := dec.Decode(&env); err != nil {
							t.Fatalf("decode %s: %v", compName, err)
						}
						env["Config"] = map[string]any{"ports": map[string]any{}}
						raw, err := json.Marshal(env)
						if err != nil {
							t.Fatalf("marshal ambiguous %s: %v", compName, err)
						}
						beforeRev, err = kv.Put(ctx, "components."+compName, raw)
						if err != nil {
							t.Fatalf("kv.Put ambiguous %s: %v", compName, err)
						}
						beforeVal = raw
						_ = client.Close(context.Background())
						srv.Shutdown()
						srv.WaitForShutdown()
					}

					rt, startErr := StartEphemeral(ctx, Options{
						DataDir: dataDir,
						UIDir:   uiDir,
						Version: "v0.17.1-ambiguous-" + compName,
					}, 1)
					if rt != nil {
						stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
						_ = rt.Stop(stopCtx)
						stopCancel()
					}
					if startErr == nil {
						t.Fatalf("StartEphemeral(ambiguous %s) unexpectedly succeeded", compName)
					}

					// Confirm KV retained exact pre-boot revision and bytes.
					srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
					if err != nil {
						t.Fatalf("startEmbeddedNATS(ambiguous verify): %v", err)
					}
					defer func() {
						srv.Shutdown()
						srv.WaitForShutdown()
					}()
					client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
					if err != nil {
						t.Fatalf("openNATSClient(ambiguous verify): %v", err)
					}
					defer func() { _ = client.Close(context.Background()) }()
					js, err := client.JetStream()
					if err != nil {
						t.Fatalf("JetStream(ambiguous verify): %v", err)
					}
					kv, err := js.KeyValue(ctx, bucketName)
					if err != nil {
						t.Fatalf("KeyValue(ambiguous verify): %v", err)
					}
					afterEntry, err := kv.Get(ctx, "components."+compName)
					if err != nil {
						t.Fatalf("kv.Get after(%s): %v", compName, err)
					}
					if afterEntry.Revision() != beforeRev || !bytes.Equal(afterEntry.Value(), beforeVal) {
						t.Fatalf("ambiguous %s KV mutated: rev=%d (want %d)", compName, afterEntry.Revision(), beforeRev)
					}
				})
			}
		})
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
func TestRound3JudgeFindingsRecreatedBucketRevisionReuseRawEnvelopeAmbiguityAndGraphIndexPortsNormalization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>round4</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	// recreateBucketWithTargetAtRevision backs up all keys in bucketName, deletes
	// and recreates the bucket, restores every other key, pads sequence numbers if
	// needed, and writes targetKey with replacementVal so its new KV revision
	// matches targetRev verbatim.
	recreateBucketWithTargetAtRevision := func(
		hookCtx context.Context,
		client *natsclient.Client,
		targetKey string,
		targetRev uint64,
		replacementVal []byte,
	) error {
		js, jsErr := client.JetStream()
		if jsErr != nil {
			return jsErr
		}
		kv, kvErr := js.KeyValue(hookCtx, bucketName)
		if kvErr != nil {
			return kvErr
		}
		lister, lErr := kv.ListKeys(hookCtx)
		if lErr != nil {
			return lErr
		}
		backup := make(map[string][]byte)
		var otherKeys []string
		for k := range lister.Keys() {
			e, gErr := kv.Get(hookCtx, k)
			if gErr != nil {
				return gErr
			}
			valCopy := append([]byte(nil), e.Value()...)
			backup[k] = valCopy
			if k != targetKey {
				otherKeys = append(otherKeys, k)
			}
		}
		if err := js.DeleteKeyValue(hookCtx, bucketName); err != nil {
			return fmt.Errorf("DeleteKeyValue(%s): %w", bucketName, err)
		}
		newKV, cErr := js.CreateKeyValue(hookCtx, jetstream.KeyValueConfig{
			Bucket:  bucketName,
			Storage: jetstream.FileStorage,
		})
		if cErr != nil {
			return fmt.Errorf("CreateKeyValue(%s): %w", bucketName, cErr)
		}
		var seq uint64
		for _, k := range otherKeys {
			rev, pErr := newKV.Put(hookCtx, k, backup[k])
			if pErr != nil {
				return fmt.Errorf("restore %s: %w", k, pErr)
			}
			seq = rev
		}
		if seq >= targetRev {
			return fmt.Errorf("restored other keys reached seq %d >= targetRev %d", seq, targetRev)
		}
		for seq+1 < targetRev {
			rev, pErr := newKV.Put(hookCtx, "version", backup["version"])
			if pErr != nil {
				return fmt.Errorf("pad revision via version: %w", pErr)
			}
			seq = rev
		}
		gotRev, pErr := newKV.Put(hookCtx, targetKey, replacementVal)
		if pErr != nil {
			return fmt.Errorf("write replacement %s: %w", targetKey, pErr)
		}
		if gotRev != targetRev {
			return fmt.Errorf("recreated %s revision = %d, want exact reused revision %d", targetKey, gotRev, targetRev)
		}
		return nil
	}

	t.Run("Finding 1: recreated bucket reusing exact migration revision honors disabled refusal and live-consumed valid replacement", func(t *testing.T) {
		for _, compName := range []string{"graph-index", "graph-ingest"} {
			t.Run("disabled "+compName+" at reused revision refuses boot", func(t *testing.T) {
				dataDir := t.TempDir()
				seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
					comp := cfg.Components[compName]
					if compName == "graph-index" {
						injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 500})
					} else {
						injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 8})
					}
					cfg.Components[compName] = comp
				})

				var reusedRev atomic.Uint64
				rt, startErr := StartEphemeral(ctx, Options{
					DataDir: dataDir,
					UIDir:   uiDir,
					Version: "v0.17.1-reuse-disabled-" + compName,
					beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, _ *config.Manager) error {
						js, jsErr := client.JetStream()
						if jsErr != nil {
							return jsErr
						}
						kv, kvErr := js.KeyValue(hookCtx, bucketName)
						if kvErr != nil {
							return kvErr
						}
						migratedEntry, gErr := kv.Get(hookCtx, "components."+compName)
						if gErr != nil {
							return gErr
						}
						var disabledComp types.ComponentConfig
						if uErr := json.Unmarshal(migratedEntry.Value(), &disabledComp); uErr != nil {
							return uErr
						}
						disabledComp.Enabled = false
						rawDisabled, mErr := json.Marshal(disabledComp)
						if mErr != nil {
							return mErr
						}
						reusedRev.Store(migratedEntry.Revision())
						return recreateBucketWithTargetAtRevision(hookCtx, client, "components."+compName, migratedEntry.Revision(), rawDisabled)
					},
				}, 1)
				if rt != nil {
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = rt.Stop(stopCtx)
					stopCancel()
				}
				if reusedRev.Load() == 0 {
					t.Fatal("beforeOverrideSnapshot did not run")
				}
				if startErr == nil {
					t.Fatalf("StartEphemeral(%s disabled at reused revision %d) unexpectedly succeeded", compName, reusedRev.Load())
				}
			})
		}

		t.Run("valid graph-index replacement at reused revision is consumed by boot", func(t *testing.T) {
			dataDir := t.TempDir()
			seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
				gx := cfg.Components["graph-index"]
				injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 500})
				cfg.Components["graph-index"] = gx
			})

			var reusedRev atomic.Uint64
			rt, startErr := StartEphemeral(ctx, Options{
				DataDir: dataDir,
				UIDir:   uiDir,
				Version: "v0.17.1-reuse-valid",
				beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, _ *config.Manager) error {
					js, jsErr := client.JetStream()
					if jsErr != nil {
						return jsErr
					}
					kv, kvErr := js.KeyValue(hookCtx, bucketName)
					if kvErr != nil {
						return kvErr
					}
					migratedEntry, gErr := kv.Get(hookCtx, "components.graph-index")
					if gErr != nil {
						return gErr
					}
					var env map[string]any
					if uErr := json.Unmarshal(migratedEntry.Value(), &env); uErr != nil {
						return uErr
					}
					cfgMap := env["config"].(map[string]any)
					cfgMap["coalesce_ms"] = 12
					rawUpdated, mErr := json.Marshal(env)
					if mErr != nil {
						return mErr
					}
					reusedRev.Store(migratedEntry.Revision())
					return recreateBucketWithTargetAtRevision(hookCtx, client, "components.graph-index", migratedEntry.Revision(), rawUpdated)
				},
			}, 3)
			if startErr != nil {
				t.Fatalf("StartEphemeral(valid replacement at reused revision): %v", startErr)
			}
			t.Cleanup(func() {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer stopCancel()
				_ = rt.Stop(stopCtx)
			})
			readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
			defer readyCancel()
			if err := rt.WaitReady(readyCtx); err != nil {
				t.Fatalf("WaitReady: %v", err)
			}

			// Verify both stored KV revision AND the actual config consumed by ComponentManager at boot.
			js, err := rt.NATSClient().JetStream()
			if err != nil {
				t.Fatalf("JetStream: %v", err)
			}
			kv, err := js.KeyValue(ctx, bucketName)
			if err != nil {
				t.Fatalf("KeyValue: %v", err)
			}
			afterEntry, err := kv.Get(ctx, "components.graph-index")
			if err != nil {
				t.Fatalf("kv.Get(graph-index): %v", err)
			}
			if afterEntry.Revision() != reusedRev.Load() {
				t.Fatalf("graph-index revision = %d, want exact reused revision %d", afterEntry.Revision(), reusedRev.Load())
			}
			resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/graph-index") //nolint:noctx
			if err != nil {
				t.Fatalf("GET /components/config/graph-index: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"coalesce_ms":12`) {
				t.Fatalf("GET /components/config/graph-index = %d %s, want 200 consuming coalesce_ms:12", resp.StatusCode, string(body))
			}
		})
	})

	t.Run("Finding 2: raw graph envelope uniqueness enforced on initial scan and at snapshot capture in both member orders", func(t *testing.T) {
		buildAmbiguousEnvelope := func(t *testing.T, compName, firstKey string, firstLegacy bool, secondKey string) []byte {
			t.Helper()
			baseCfg, err := LoadConfig("", PortOverrides{})
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			cleanComp := baseCfg.Components[compName]
			legacyComp := cleanComp
			if compName == "graph-index" {
				injectOutputsOnComponent(t, &legacyComp, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 500})
			} else {
				injectOutputsOnComponent(t, &legacyComp, legacyAlpha7GraphIngestOutputs(), map[string]any{"ingest_lanes": 8})
			}
			firstRaw, secondRaw := cleanComp.Config, legacyComp.Config
			if firstLegacy {
				firstRaw, secondRaw = legacyComp.Config, cleanComp.Config
			}
			return []byte(fmt.Sprintf(`{"type":%q,"name":%q,"enabled":true,%q:%s,%q:%s}`,
				cleanComp.Type, cleanComp.Name, firstKey, string(firstRaw), secondKey, string(secondRaw)))
		}

		orders := []struct {
			label       string
			firstKey    string
			firstLegacy bool
			secondKey   string
		}{
			{label: "Config_legacy_then_config_clean", firstKey: "Config", firstLegacy: true, secondKey: "config"},
			{label: "config_legacy_then_Config_clean", firstKey: "config", firstLegacy: true, secondKey: "Config"},
			{label: "config_clean_then_Config_legacy", firstKey: "config", firstLegacy: false, secondKey: "Config"},
			{label: "Config_clean_then_config_legacy", firstKey: "Config", firstLegacy: false, secondKey: "config"},
		}

		for _, compName := range []string{"graph-index", "graph-ingest"} {
			for _, ord := range orders {
				t.Run("initial_scan_"+compName+"_"+ord.label, func(t *testing.T) {
					dataDir := t.TempDir()
					seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
						// Missing mavlink-ingest mimics the exact warm-migration trigger
						// where typed config decoding previously classified the graph key clean.
						delete(cfg.Components, MAVLinkIngestComponent)
					})
					ambiguousRaw := buildAmbiguousEnvelope(t, compName, ord.firstKey, ord.firstLegacy, ord.secondKey)
					var beforeRev uint64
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
						beforeRev, err = kv.Put(ctx, "components."+compName, ambiguousRaw)
						if err != nil {
							t.Fatalf("kv.Put ambiguous %s: %v", compName, err)
						}
						_ = client.Close(context.Background())
						srv.Shutdown()
						srv.WaitForShutdown()
					}

					rt, startErr := StartEphemeral(ctx, Options{
						DataDir: dataDir,
						UIDir:   uiDir,
						Version: "v0.17.1-init-ambig",
					}, 1)
					if rt != nil {
						stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
						_ = rt.Stop(stopCtx)
						stopCancel()
					}
					if startErr == nil {
						t.Fatalf("StartEphemeral(initial scan ambiguous %s %s) unexpectedly succeeded", compName, ord.label)
					}

					// Confirm offending entry was preserved untouched and mavlink-ingest was not created.
					srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
					if err != nil {
						t.Fatalf("startEmbeddedNATS verify: %v", err)
					}
					defer func() {
						srv.Shutdown()
						srv.WaitForShutdown()
					}()
					client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
					if err != nil {
						t.Fatalf("openNATSClient verify: %v", err)
					}
					defer func() { _ = client.Close(context.Background()) }()
					js, err := client.JetStream()
					if err != nil {
						t.Fatalf("JetStream verify: %v", err)
					}
					kv, err := js.KeyValue(ctx, bucketName)
					if err != nil {
						t.Fatalf("KeyValue verify: %v", err)
					}
					afterEntry, err := kv.Get(ctx, "components."+compName)
					if err != nil {
						t.Fatalf("kv.Get after(%s): %v", compName, err)
					}
					if afterEntry.Revision() != beforeRev || !bytes.Equal(afterEntry.Value(), ambiguousRaw) {
						t.Fatalf("ambiguous %s mutated on initial scan refusal: rev=%d (want %d)", compName, afterEntry.Revision(), beforeRev)
					}
					if _, mavErr := kv.Get(ctx, "components."+MAVLinkIngestComponent); !errors.Is(mavErr, jetstream.ErrKeyNotFound) {
						t.Fatalf("expected mavlink-ingest absent after initial scan refusal, got err=%v", mavErr)
					}
				})

				t.Run("snapshot_replacement_"+compName+"_"+ord.label, func(t *testing.T) {
					dataDir := t.TempDir()
					seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
						comp := cfg.Components[compName]
						if compName == "graph-index" {
							injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIndexOutputs(), nil)
						} else {
							injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIngestOutputs(), nil)
						}
						cfg.Components[compName] = comp
					})
					ambiguousRaw := buildAmbiguousEnvelope(t, compName, ord.firstKey, ord.firstLegacy, ord.secondKey)
					var offendingRev atomic.Uint64

					rt, startErr := StartEphemeral(ctx, Options{
						DataDir: dataDir,
						UIDir:   uiDir,
						Version: "v0.17.1-snap-ambig",
						beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, _ *config.Manager) error {
							js, jsErr := client.JetStream()
							if jsErr != nil {
								return jsErr
							}
							kv, kvErr := js.KeyValue(hookCtx, bucketName)
							if kvErr != nil {
								return kvErr
							}
							rev, pErr := kv.Put(hookCtx, "components."+compName, ambiguousRaw)
							if pErr != nil {
								return pErr
							}
							offendingRev.Store(rev)
							return nil
						},
					}, 1)
					if rt != nil {
						stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
						_ = rt.Stop(stopCtx)
						stopCancel()
					}
					if offendingRev.Load() == 0 {
						t.Fatal("beforeOverrideSnapshot did not run")
					}
					if startErr == nil {
						t.Fatalf("StartEphemeral(snapshot replacement ambiguous %s %s) unexpectedly succeeded", compName, ord.label)
					}

					srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
					if err != nil {
						t.Fatalf("startEmbeddedNATS verify: %v", err)
					}
					defer func() {
						srv.Shutdown()
						srv.WaitForShutdown()
					}()
					client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
					if err != nil {
						t.Fatalf("openNATSClient verify: %v", err)
					}
					defer func() { _ = client.Close(context.Background()) }()
					js, err := client.JetStream()
					if err != nil {
						t.Fatalf("JetStream verify: %v", err)
					}
					kv, err := js.KeyValue(ctx, bucketName)
					if err != nil {
						t.Fatalf("KeyValue verify: %v", err)
					}
					afterEntry, err := kv.Get(ctx, "components."+compName)
					if err != nil {
						t.Fatalf("kv.Get after(%s): %v", compName, err)
					}
					if afterEntry.Revision() != offendingRev.Load() || !bytes.Equal(afterEntry.Value(), ambiguousRaw) {
						t.Fatalf("ambiguous %s mutated on snapshot refusal: rev=%d (want %d)", compName, afterEntry.Revision(), offendingRev.Load())
					}
				})
			}
		}
	})

	t.Run("Finding 3: valid alpha.7 graph-index capitalized Ports normalizes to lowercase ports across PrepareConfig and warm KV boot", func(t *testing.T) {
		t.Run("PrepareConfig normalizes graph-index Ports while leaving explicit file intact on disk", func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
				t.Fatalf("unmarshal default flow: %v", err)
			}
			comps := doc["components"].(map[string]any)
			gx := comps["graph-index"].(map[string]any)
			gxCfg := gx["config"].(map[string]any)
			portsMap := gxCfg["ports"].(map[string]any)
			portsMap["outputs"] = legacyAlpha7GraphIndexOutputs()
			gxCfg["Ports"] = portsMap
			delete(gxCfg, "ports")
			gxCfg["coalesce_ms"] = 750

			rawFile, err := json.MarshalIndent(doc, "", "  ")
			if err != nil {
				t.Fatalf("marshal legacy Ports flow: %v", err)
			}
			cfgPath := filepath.Join(t.TempDir(), "legacy-graph-index-Ports.json")
			if err := os.WriteFile(cfgPath, rawFile, 0o600); err != nil {
				t.Fatalf("write legacy Ports flow: %v", err)
			}

			prepared, err := PrepareConfig(cfgPath, PortOverrides{}, "v0.17.1-ports-file")
			if err != nil {
				t.Fatalf("PrepareConfig(graph-index capitalized Ports) failed: %v", err)
			}

			dec := json.NewDecoder(bytes.NewReader(prepared.Effective.Components["graph-index"].Config))
			dec.UseNumber()
			var effectiveDoc map[string]any
			if err := dec.Decode(&effectiveDoc); err != nil {
				t.Fatalf("decode effective graph-index config: %v", err)
			}
			if _, hasCap := effectiveDoc["Ports"]; hasCap {
				t.Fatal("effective graph-index config still has capitalized Ports key")
			}
			outPorts, ok := effectiveDoc["ports"].(map[string]any)
			if !ok {
				t.Fatalf("effective graph-index config missing lowercase ports map: %v", effectiveDoc)
			}
			if _, hasOut := outPorts["outputs"]; hasOut {
				t.Fatal("effective graph-index ports still carries outputs")
			}
			if n, ok := effectiveDoc["coalesce_ms"].(json.Number); !ok || n.String() != "750" {
				t.Fatalf("effective graph-index coalesce_ms = %v, want 750", effectiveDoc["coalesce_ms"])
			}

			afterDisk, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read disk file: %v", err)
			}
			if !bytes.Equal(afterDisk, rawFile) {
				t.Fatal("PrepareConfig modified explicit legacy Ports config file on disk")
			}
		})

		t.Run("warm KV boot normalizes graph-index Ports while preserving envelope Config spelling and operator settings", func(t *testing.T) {
			dataDir := t.TempDir()
			seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
				gx := cfg.Components["graph-index"]
				injectOutputsOnComponent(t, &gx, legacyAlpha7GraphIndexOutputs(), map[string]any{"coalesce_ms": 750})
				cfg.Components["graph-index"] = gx
			})

			// Rewrite KV components.graph-index to use capitalized Config + capitalized Ports + extra operator metadata.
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
				entry, err := kv.Get(ctx, "components.graph-index")
				if err != nil {
					t.Fatalf("kv.Get(graph-index): %v", err)
				}
				dec := json.NewDecoder(bytes.NewReader(entry.Value()))
				dec.UseNumber()
				var env map[string]any
				if err := dec.Decode(&env); err != nil {
					t.Fatalf("decode graph-index envelope: %v", err)
				}
				cfgMap := env["config"].(map[string]any)
				cfgMap["Ports"] = cfgMap["ports"]
				delete(cfgMap, "ports")
				env["Config"] = cfgMap
				delete(env, "config")
				env["operator_note"] = "keep-ports-upgrade"
				env["operator_seq"] = json.Number("9007199254740993")
				raw, err := json.Marshal(env)
				if err != nil {
					t.Fatalf("marshal graph-index Ports KV: %v", err)
				}
				if _, err := kv.Put(ctx, "components.graph-index", raw); err != nil {
					t.Fatalf("kv.Put graph-index Ports: %v", err)
				}
				_ = client.Close(context.Background())
				srv.Shutdown()
				srv.WaitForShutdown()
			}

			rt, err := StartEphemeral(ctx, Options{
				DataDir: dataDir,
				UIDir:   uiDir,
				Version: "v0.17.1-ports-kv",
			}, 3)
			if err != nil {
				t.Fatalf("StartEphemeral(graph-index capitalized Ports in KV): %v", err)
			}
			t.Cleanup(func() {
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer stopCancel()
				_ = rt.Stop(stopCtx)
			})
			readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
			defer readyCancel()
			if err := rt.WaitReady(readyCtx); err != nil {
				t.Fatalf("WaitReady(graph-index Ports KV): %v", err)
			}

			js, err := rt.NATSClient().JetStream()
			if err != nil {
				t.Fatalf("JetStream: %v", err)
			}
			kv, err := js.KeyValue(ctx, bucketName)
			if err != nil {
				t.Fatalf("KeyValue: %v", err)
			}
			afterEntry, err := kv.Get(ctx, "components.graph-index")
			if err != nil {
				t.Fatalf("kv.Get after(graph-index): %v", err)
			}
			dec := json.NewDecoder(bytes.NewReader(afterEntry.Value()))
			dec.UseNumber()
			var env map[string]any
			if err := dec.Decode(&env); err != nil {
				t.Fatalf("decode migrated graph-index: %v", err)
			}
			var configKeys []string
			for k := range env {
				if strings.EqualFold(k, "config") {
					configKeys = append(configKeys, k)
				}
			}
			if len(configKeys) != 1 || configKeys[0] != "Config" {
				t.Fatalf("expected single Config envelope key, got %v", configKeys)
			}
			if env["operator_note"] != "keep-ports-upgrade" {
				t.Fatalf("operator_note = %v, want keep-ports-upgrade", env["operator_note"])
			}
			if n, ok := env["operator_seq"].(json.Number); !ok || n.String() != "9007199254740993" {
				t.Fatalf("operator_seq = %v, want 9007199254740993", env["operator_seq"])
			}
			cfgMap := env["Config"].(map[string]any)
			if _, hasCap := cfgMap["Ports"]; hasCap {
				t.Fatal("migrated KV graph-index still has capitalized Ports")
			}
			portsMap, ok := cfgMap["ports"].(map[string]any)
			if !ok {
				t.Fatalf("migrated KV graph-index missing lowercase ports: %v", cfgMap)
			}
			if _, hasOut := portsMap["outputs"]; hasOut {
				t.Fatal("migrated KV graph-index still has ports.outputs")
			}
			if n, ok := cfgMap["coalesce_ms"].(json.Number); !ok || n.String() != "750" {
				t.Fatalf("migrated KV graph-index coalesce_ms = %v, want 750", cfgMap["coalesce_ms"])
			}

			resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/components/config/graph-index") //nolint:noctx
			if err != nil {
				t.Fatalf("GET /components/config/graph-index: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"coalesce_ms":750`) {
				t.Fatalf("GET /components/config/graph-index = %d %s, want 200 with coalesce_ms:750", resp.StatusCode, string(body))
			}
		})
	})
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
func TestRound4Finding4IdenticalDuplicateJSONKeysTokenGuard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>round5</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	baseCfg, err := LoadConfig("", PortOverrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	// Build raw component envelopes containing identically-spelled duplicate
	// keys at each of the three JSON levels ("config", "ports", "outputs") in
	// both member orders (legacy/operator-custom first vs last).
	buildDuplicateEnvelope := func(t *testing.T, compName, level string, firstIsForeignOrLegacy bool) []byte {
		t.Helper()
		cleanComp := baseCfg.Components[compName]
		legacyComp := cleanComp
		var validOutputs []any
		if compName == "graph-index" {
			validOutputs = legacyAlpha7GraphIndexOutputs()
			injectOutputsOnComponent(t, &legacyComp, validOutputs, map[string]any{"coalesce_ms": 500})
		} else {
			validOutputs = legacyAlpha7GraphIngestOutputs()
			injectOutputsOnComponent(t, &legacyComp, validOutputs, map[string]any{"ingest_lanes": 8})
		}
		validOutputsJSON, mErr := json.Marshal(validOutputs)
		if mErr != nil {
			t.Fatalf("marshal validOutputs: %v", mErr)
		}
		operatorOutputsJSON := []byte(`[{"name":"operator_out","config":{"kind":"kv-write","bucket":"OPERATOR_BUCKET"}}]`)

		var cleanDoc map[string]any
		if uErr := json.Unmarshal(cleanComp.Config, &cleanDoc); uErr != nil {
			t.Fatalf("unmarshal clean %s config: %v", compName, uErr)
		}
		cleanPortsJSON, mErr := json.Marshal(cleanDoc["ports"])
		if mErr != nil {
			t.Fatalf("marshal clean ports: %v", mErr)
		}
		cleanPortsMap := cleanDoc["ports"].(map[string]any)
		inputsJSON, mErr := json.Marshal(cleanPortsMap["inputs"])
		if mErr != nil {
			t.Fatalf("marshal inputs: %v", mErr)
		}

		switch level {
		case "config":
			firstRaw, secondRaw := cleanComp.Config, legacyComp.Config
			if firstIsForeignOrLegacy {
				firstRaw, secondRaw = legacyComp.Config, cleanComp.Config
			}
			return []byte(fmt.Sprintf(`{"type":%q,"name":%q,"enabled":true,"config":%s,"config":%s}`,
				cleanComp.Type, cleanComp.Name, string(firstRaw), string(secondRaw)))

		case "ports":
			foreignPorts := fmt.Sprintf(`{"inputs":%s,"outputs":%s}`, string(inputsJSON), string(operatorOutputsJSON))
			validLegacyPorts := fmt.Sprintf(`{"inputs":%s,"outputs":%s}`, string(inputsJSON), string(validOutputsJSON))
			firstPorts, secondPorts := string(cleanPortsJSON), validLegacyPorts
			if firstIsForeignOrLegacy {
				firstPorts, secondPorts = foreignPorts, validLegacyPorts
			}
			return []byte(fmt.Sprintf(`{"type":%q,"name":%q,"enabled":true,"config":{"ports":%s,"ports":%s}}`,
				cleanComp.Type, cleanComp.Name, firstPorts, secondPorts))

		case "outputs":
			firstOut, secondOut := string(validOutputsJSON), string(operatorOutputsJSON)
			if firstIsForeignOrLegacy {
				firstOut, secondOut = string(operatorOutputsJSON), string(validOutputsJSON)
			}
			return []byte(fmt.Sprintf(`{"type":%q,"name":%q,"enabled":true,"config":{"ports":{"inputs":%s,"outputs":%s,"outputs":%s}}}`,
				cleanComp.Type, cleanComp.Name, string(inputsJSON), firstOut, secondOut))

		default:
			t.Fatalf("unknown level %q", level)
			return nil
		}
	}

	levels := []string{"config", "ports", "outputs"}
	orders := []struct {
		label                  string
		firstIsForeignOrLegacy bool
	}{
		{label: "first_legacy_or_operator_second_valid", firstIsForeignOrLegacy: true},
		{label: "first_clean_or_valid_second_legacy_or_operator", firstIsForeignOrLegacy: false},
	}

	t.Run("initial_KV_scan_rejects_identical_duplicate_config_ports_outputs_in_both_orders", func(t *testing.T) {
		for _, compName := range []string{"graph-index", "graph-ingest"} {
			for _, level := range levels {
				for _, ord := range orders {
					t.Run(compName+"_"+level+"_"+ord.label, func(t *testing.T) {
						dataDir := t.TempDir()
						seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
							delete(cfg.Components, MAVLinkIngestComponent)
						})
						dupRaw := buildDuplicateEnvelope(t, compName, level, ord.firstIsForeignOrLegacy)

						var beforeRev uint64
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
							beforeRev, err = kv.Put(ctx, "components."+compName, dupRaw)
							if err != nil {
								t.Fatalf("kv.Put duplicate %s (%s): %v", compName, level, err)
							}
							_ = client.Close(context.Background())
							srv.Shutdown()
							srv.WaitForShutdown()
						}

						rt, startErr := StartEphemeral(ctx, Options{
							DataDir: dataDir,
							UIDir:   uiDir,
							Version: "v0.17.1-dup-init",
						}, 1)
						if rt != nil {
							stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
							_ = rt.Stop(stopCtx)
							stopCancel()
						}
						if startErr == nil {
							t.Fatalf("StartEphemeral(initial scan duplicate %s %s %s) unexpectedly succeeded", compName, level, ord.label)
						}

						srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
						if err != nil {
							t.Fatalf("startEmbeddedNATS verify: %v", err)
						}
						defer func() {
							srv.Shutdown()
							srv.WaitForShutdown()
						}()
						client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
						if err != nil {
							t.Fatalf("openNATSClient verify: %v", err)
						}
						defer func() { _ = client.Close(context.Background()) }()
						js, err := client.JetStream()
						if err != nil {
							t.Fatalf("JetStream verify: %v", err)
						}
						kv, err := js.KeyValue(ctx, bucketName)
						if err != nil {
							t.Fatalf("KeyValue verify: %v", err)
						}
						afterEntry, err := kv.Get(ctx, "components."+compName)
						if err != nil {
							t.Fatalf("kv.Get after(%s): %v", compName, err)
						}
						if afterEntry.Revision() != beforeRev || !bytes.Equal(afterEntry.Value(), dupRaw) {
							t.Fatalf("duplicate %s (%s) mutated on initial scan refusal: rev=%d (want %d)", compName, level, afterEntry.Revision(), beforeRev)
						}
						if _, mavErr := kv.Get(ctx, "components."+MAVLinkIngestComponent); !errors.Is(mavErr, jetstream.ErrKeyNotFound) {
							t.Fatalf("expected mavlink-ingest absent after duplicate %s (%s) refusal, got err=%v", compName, level, mavErr)
						}
					})
				}
			}
		}
	})

	t.Run("snapshot_capture_rejects_identical_duplicate_config_ports_outputs_replacements", func(t *testing.T) {
		for _, compName := range []string{"graph-index", "graph-ingest"} {
			for _, level := range levels {
				t.Run(compName+"_"+level, func(t *testing.T) {
					dataDir := t.TempDir()
					seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
						comp := cfg.Components[compName]
						if compName == "graph-index" {
							injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIndexOutputs(), nil)
						} else {
							injectOutputsOnComponent(t, &comp, legacyAlpha7GraphIngestOutputs(), nil)
						}
						cfg.Components[compName] = comp
					})
					// Place the clean/valid member last so map/struct decoding alone would have accepted it.
					dupRaw := buildDuplicateEnvelope(t, compName, level, true)
					var offendingRev atomic.Uint64

					rt, startErr := StartEphemeral(ctx, Options{
						DataDir: dataDir,
						UIDir:   uiDir,
						Version: "v0.17.1-dup-snap",
						beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, _ *config.Manager) error {
							js, jsErr := client.JetStream()
							if jsErr != nil {
								return jsErr
							}
							kv, kvErr := js.KeyValue(hookCtx, bucketName)
							if kvErr != nil {
								return kvErr
							}
							rev, pErr := kv.Put(hookCtx, "components."+compName, dupRaw)
							if pErr != nil {
								return pErr
							}
							offendingRev.Store(rev)
							return nil
						},
					}, 1)
					if rt != nil {
						stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
						_ = rt.Stop(stopCtx)
						stopCancel()
					}
					if offendingRev.Load() == 0 {
						t.Fatal("beforeOverrideSnapshot did not run")
					}
					if startErr == nil {
						t.Fatalf("StartEphemeral(snapshot replacement duplicate %s %s) unexpectedly succeeded", compName, level)
					}

					srv, err := startEmbeddedNATS(ctx, filepath.Join(dataDir, "jetstream"))
					if err != nil {
						t.Fatalf("startEmbeddedNATS verify: %v", err)
					}
					defer func() {
						srv.Shutdown()
						srv.WaitForShutdown()
					}()
					client, err := openNATSClient(ctx, srv.ClientURL(), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
					if err != nil {
						t.Fatalf("openNATSClient verify: %v", err)
					}
					defer func() { _ = client.Close(context.Background()) }()
					js, err := client.JetStream()
					if err != nil {
						t.Fatalf("JetStream verify: %v", err)
					}
					kv, err := js.KeyValue(ctx, bucketName)
					if err != nil {
						t.Fatalf("KeyValue verify: %v", err)
					}
					afterEntry, err := kv.Get(ctx, "components."+compName)
					if err != nil {
						t.Fatalf("kv.Get after(%s): %v", compName, err)
					}
					if afterEntry.Revision() != offendingRev.Load() || !bytes.Equal(afterEntry.Value(), dupRaw) {
						t.Fatalf("duplicate %s (%s) mutated on snapshot refusal: rev=%d (want %d)", compName, level, afterEntry.Revision(), offendingRev.Load())
					}
				})
			}
		}
	})

	t.Run("create_only_winner_adoption_rejects_disabled_mavlink_ingest_with_repeated_config_keys", func(t *testing.T) {
		dataDir := t.TempDir()
		seedLegacyAlpha7KV(t, ctx, dataDir, func(cfg *config.Config) {
			delete(cfg.Components, MAVLinkIngestComponent)
		})

		dupWinner := []byte(`{"type":"input","name":"mavlink-udp","enabled":false,"config":{"bind_host":"127.0.0.1"},"config":{}}`)
		var winnerRev atomic.Uint64
		rt, startErr := StartEphemeral(ctx, Options{
			DataDir: dataDir,
			UIDir:   uiDir,
			Version: "v0.17.1-dup-winner",
			beforeMigrationCreate: func(hookCtx context.Context, client *natsclient.Client) error {
				js, jsErr := client.JetStream()
				if jsErr != nil {
					return jsErr
				}
				kv, kvErr := js.KeyValue(hookCtx, bucketName)
				if kvErr != nil {
					return kvErr
				}
				rev, cErr := kv.Create(hookCtx, "components."+MAVLinkIngestComponent, dupWinner)
				if cErr != nil {
					return cErr
				}
				winnerRev.Store(rev)
				return nil
			},
		}, 1)
		if rt != nil {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = rt.Stop(stopCtx)
			stopCancel()
		}
		if winnerRev.Load() == 0 {
			t.Fatal("beforeMigrationCreate did not run")
		}
		if startErr == nil {
			t.Fatal("StartEphemeral unexpectedly adopted disabled mavlink-ingest concurrent winner with repeated config keys")
		}
	})

	t.Run("explicit_config_file_and_PrepareConfig_validate_reject_identical_duplicate_keys", func(t *testing.T) {
		var topDoc map[string]json.RawMessage
		if err := json.Unmarshal(configs.DefaultFlowJSON, &topDoc); err != nil {
			t.Fatalf("unmarshal default flow: %v", err)
		}
		var compsRaw map[string]json.RawMessage
		if err := json.Unmarshal(topDoc["components"], &compsRaw); err != nil {
			t.Fatalf("unmarshal components: %v", err)
		}

		for _, compName := range []string{"graph-index", "graph-ingest"} {
			for _, level := range levels {
				t.Run(compName+"_"+level, func(t *testing.T) {
					// Place the valid/clean member last so standard map/struct decoding would have accepted it.
					dupCompRaw := buildDuplicateEnvelope(t, compName, level, true)
					var compPairs []string
					for _, k := range slices.Sorted(maps.Keys(compsRaw)) {
						val := compsRaw[k]
						if k == compName {
							val = dupCompRaw
						}
						compPairs = append(compPairs, fmt.Sprintf("%q:%s", k, string(val)))
					}
					var topPairs []string
					for _, k := range slices.Sorted(maps.Keys(topDoc)) {
						v := topDoc[k]
						if k == "components" {
							topPairs = append(topPairs, fmt.Sprintf(`"components":{%s}`, strings.Join(compPairs, ",")))
						} else {
							topPairs = append(topPairs, fmt.Sprintf("%q:%s", k, string(v)))
						}
					}
					rawFile := []byte("{" + strings.Join(topPairs, ",") + "}")
					cfgPath := filepath.Join(t.TempDir(), fmt.Sprintf("dup-%s-%s.json", compName, level))
					if err := os.WriteFile(cfgPath, rawFile, 0o600); err != nil {
						t.Fatalf("write duplicate config file: %v", err)
					}

					if _, err := PrepareConfig(cfgPath, PortOverrides{}, "v0.17.1-dup-file"); err == nil {
						t.Fatalf("PrepareConfig(%s %s duplicate key) unexpectedly succeeded", compName, level)
					} else if !strings.Contains(err.Error(), "ambiguous") {
						t.Fatalf("PrepareConfig(%s %s duplicate key) failed with unexpected error %v, want ambiguous duplicate key error", compName, level, err)
					}
					afterDisk, err := os.ReadFile(cfgPath)
					if err != nil {
						t.Fatalf("read disk file: %v", err)
					}
					if !bytes.Equal(afterDisk, rawFile) {
						t.Fatalf("PrepareConfig modified explicit file %s on disk", cfgPath)
					}
				})
			}
		}

		t.Run("duplicate component instance key in components object fails closed leaving disk untouched", func(t *testing.T) {
			var compPairs []string
			for _, k := range slices.Sorted(maps.Keys(compsRaw)) {
				compPairs = append(compPairs, fmt.Sprintf("%q:%s", k, string(compsRaw[k])))
			}
			compPairs = append(compPairs, fmt.Sprintf(`"graph-index":%s`, string(compsRaw["graph-index"])))
			var topPairs []string
			for _, k := range slices.Sorted(maps.Keys(topDoc)) {
				v := topDoc[k]
				if k == "components" {
					topPairs = append(topPairs, fmt.Sprintf(`"components":{%s}`, strings.Join(compPairs, ",")))
				} else {
					topPairs = append(topPairs, fmt.Sprintf("%q:%s", k, string(v)))
				}
			}
			rawFile := []byte("{" + strings.Join(topPairs, ",") + "}")
			cfgPath := filepath.Join(t.TempDir(), "dup-component-instance.json")
			if err := os.WriteFile(cfgPath, rawFile, 0o600); err != nil {
				t.Fatalf("write duplicate component file: %v", err)
			}
			if _, err := PrepareConfig(cfgPath, PortOverrides{}, "v0.17.1-dup-comp"); err == nil {
				t.Fatal("PrepareConfig unexpectedly accepted duplicate graph-index component key")
			} else if !strings.Contains(err.Error(), "ambiguous") {
				t.Fatalf("PrepareConfig(duplicate component key) failed with unexpected error %v, want ambiguous error", err)
			}
			afterDisk, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read disk file: %v", err)
			}
			if !bytes.Equal(afterDisk, rawFile) {
				t.Fatal("PrepareConfig modified explicit file on disk")
			}
		})
	})
}
