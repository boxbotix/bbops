package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/boxbotix/bbops/internal/e2eharness"
	"github.com/boxbotix/bbops/internal/host"
)

type commandRequest struct {
	ID       string                          `json:"id"`
	Action   string                          `json:"action"`
	SysID    uint8                           `json:"sysid,omitempty"`
	Severity uint8                           `json:"severity,omitempty"`
	Text     string                          `json:"text,omitempty"`
	Tier     string                          `json:"tier,omitempty"`
	Count    int                             `json:"count,omitempty"`
	Paused   bool                            `json:"paused,omitempty"`
	Locked   bool                            `json:"locked,omitempty"`
	NED      *[3]float64                     `json:"ned,omitempty"`
	Vel      *[3]float64                     `json:"vel,omitempty"`
	Contact  *e2eharness.ExternalContactSeed `json:"contact,omitempty"`
}

type commandReply struct {
	ID        string                `json:"id"`
	OK        bool                  `json:"ok"`
	Error     string                `json:"error,omitempty"`
	EntityID  string                `json:"entity_id,omitempty"`
	PeerStats *e2eharness.PeerStats `json:"peer_stats,omitempty"`
}

func seedDemoTilesDir() (string, error) {
	dir, err := os.MkdirTemp("", "bbops-e2e-tiles-*")
	if err != nil {
		return "", err
	}
	demBytes, err := host.BuildTerrariumDEMPMTiles(0, 3, 18.5)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "local-dem.pmtiles"), demBytes, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	roadsBytes, err := host.BuildSingleLayerVectorPMTiles("roads", 0, 14, [][][2]float64{
		{{-122.4240, 37.7705}, {-122.4194, 37.7749}, {-122.4148, 37.7793}},
		{{-122.4240, 37.7793}, {-122.4194, 37.7749}, {-122.4148, 37.7705}},
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "_NorthSurvey.pmtiles"), roadsBytes, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func main() {
	var uiDir, tilesDir, videoConfigPath string
	var seedDemoTiles, benchGate4, signing bool
	flag.StringVar(&uiDir, "ui-dir", "", "Path to compiled SvelteKit ui/build directory")
	flag.StringVar(&tilesDir, "tiles-dir", "", "Optional directory of offline .pmtiles archives")
	flag.StringVar(&videoConfigPath, "video-config", "", "Optional JSON config file for per-vehicle WHEP video stream discovery")
	flag.BoolVar(&seedDemoTiles, "seed-demo-tiles", false, "Seed temporary Terrarium DEM and custom roads vector .pmtiles directory")
	flag.BoolVar(&benchGate4, "bench-gate4", false, "Run a single pose-less direct-bench vehicle returning MAV_RESULT_DENIED on #76 commands")
	flag.BoolVar(&signing, "signing", false, "Run a single signed direct-bench Rover peer with an ephemeral 32-byte 0600 signing key")
	flag.Parse()

	if seedDemoTiles && tilesDir == "" {
		seeded, err := seedDemoTilesDir()
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "e2eharness seed demo tiles failed: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = os.RemoveAll(seeded) }()
		tilesDir = seeded
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	stack, err := e2eharness.StartStack(ctx, e2eharness.Options{
		UIDir:           uiDir,
		TilesDir:        tilesDir,
		VideoConfigPath: videoConfigPath,
		BenchGate4:      benchGate4,
		Signing:         signing,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "e2eharness start failed: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = stack.Stop(stopCtx)
	}()

	enc := json.NewEncoder(os.Stdout)
	if err := enc.Encode(stack.Info()); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "e2eharness write info: %v\n", err)
		os.Exit(1)
	}

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for scanner.Scan() {
			line := scanner.Bytes()
			if len(line) == 0 {
				continue
			}
			var req commandRequest
			if decErr := json.Unmarshal(line, &req); decErr != nil {
				_ = enc.Encode(commandReply{OK: false, Error: decErr.Error()})
				continue
			}
			reply := commandReply{ID: req.ID, OK: true}
			switch req.Action {
			case "pulseCrsfOverride":
				if actErr := stack.PulseCRSFOverride(req.SysID); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "restoreCompanionTeleop":
				if actErr := stack.RestoreCompanionTeleop(req.SysID); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "setLinkTier":
				if actErr := stack.SetVehicleLinkTier(req.SysID, req.Tier); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "setDropCommandAck":
				if actErr := stack.SetDropCommandAck(req.SysID, req.Count); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "emitStatusText":
				if actErr := stack.EmitStatusText(req.SysID, req.Severity, req.Text); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "triggerTrunkPull":
				if actErr := stack.TriggerTrunkPull(req.SysID); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "restoreTrunkHealth":
				if actErr := stack.RestoreTrunkHealth(req.SysID); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "setPeriodicPaused":
				if actErr := stack.SetPeriodicTelemetryPaused(req.SysID, req.Paused); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "setLocalKinematics":
				if req.NED == nil || req.Vel == nil {
					reply.OK = false
					reply.Error = "ned and vel payloads required"
				} else if actErr := stack.SetVehicleLocalKinematics(req.SysID, *req.NED, *req.Vel); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "injectForgedAndReplay":
				if actErr := stack.InjectForgedAndReplay(req.SysID); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "setClockSyncLocked":
				if actErr := stack.SetClockSyncLocked(req.SysID, req.Locked); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "getPeerStats":
				stats, actErr := stack.PeerStats(req.SysID)
				if actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				} else {
					reply.PeerStats = &stats
				}
			case "spawnCollidingPeer":
				entityID, actErr := stack.SpawnCollidingPeer(ctx, req.SysID)
				if actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				} else {
					reply.EntityID = entityID
				}
			case "upsertExternalContact":
				if req.Contact == nil {
					reply.OK = false
					reply.Error = "contact payload required"
				} else if actErr := stack.UpsertExternalContact(ctx, *req.Contact); actErr != nil {
					reply.OK = false
					reply.Error = actErr.Error()
				}
			case "shutdown":
				_ = enc.Encode(reply)
				return
			default:
				reply.OK = false
				reply.Error = fmt.Sprintf("unknown action %q", req.Action)
			}
			_ = enc.Encode(reply)
		}
	}()

	select {
	case <-ctx.Done():
	case <-stdinDone:
	}
}
