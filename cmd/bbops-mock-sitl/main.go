package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/boxbotix/bbops/internal/mocksitl"
)

var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(runContext(ctx, os.Args[1:], os.Stdout, os.Stderr, version, commit))
}

func runContext(ctx context.Context, args []string, stdout, stderr io.Writer, ver, sha string) int {
	fs := flag.NewFlagSet("bbops-mock-sitl", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		showVersion = fs.Bool("version", false, "print bbops-mock-sitl version and commit")
		bridgeSITL  = fs.String("bridge-sitl", "", "optional passive bbnav sitl UDP address (e.g. 127.0.0.1:14551) to bridge with -target")
		targetAddr  = fs.String("target", mocksitl.DefaultTargetAddr, "bbops MAVLink v2 UDP target address (host:port)")
		bindHost    = fs.String("bind-host", mocksitl.DefaultBindHost, "local IP for simulated vehicle UDP sockets")
		vehicles    = fs.Int("vehicles", mocksitl.DefaultVehicles, "number of simulated 0xB1 vehicles (1..25)")
		startSysID  = fs.Int("start-sysid", 1, "starting MAVLink system ID (1..254)")
		kinHz       = fs.Float64("hz", mocksitl.DefaultKinematicsHz, "kinematics publish rate per vehicle in Hz (1..50)")
		hbHz        = fs.Float64("heartbeat-hz", mocksitl.DefaultHeartbeatHz, "HEARTBEAT publish rate per vehicle in Hz (0.2..10)")
		deadman     = fs.Duration("deadman", mocksitl.DefaultDeadmanTimeout, "teleop #84 deadman clamp timeout (> 0)")
		duration    = fs.Duration("duration", 0, "optional run duration before clean exit (0 runs until signal)")
		statusText  = fs.Bool("statustext", true, "emit startup #253 STATUSTEXT banner per vehicle")
	)

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "bbops-mock-sitl %s (%s)\n", ver, sha)
		return 0
	}
	if *duration < 0 {
		_, _ = fmt.Fprintf(stderr, "invalid -duration %v: must be >= 0\n", *duration)
		return 1
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if *duration > 0 {
		runCtx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if *bridgeSITL != "" {
		bridge, err := mocksitl.StartBridge(runCtx, mocksitl.BridgeConfig{
			BBopsAddr: *targetAddr,
			SITLAddr:  *bridgeSITL,
			BindHost:  *bindHost,
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "bridge startup failed: %v\n", err)
			return 1
		}
		logger.Info("bbops-mock-sitl bridge running",
			"version", ver,
			"commit", sha,
			"local", bridge.LocalAddr().String(),
			"sitl", *bridgeSITL,
			"target", *targetAddr,
		)
		<-runCtx.Done()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := bridge.Stop(stopCtx); err != nil {
			_, _ = fmt.Fprintf(stderr, "bridge shutdown error: %v\n", err)
			return 1
		}
		st := bridge.Stats()
		logger.Info("bbops-mock-sitl bridge stopped",
			"probes_sent", st.ProbesSent,
			"sitl_to_bbops", st.SITLToBBops,
			"bbops_to_sitl", st.BBopsToSITL,
		)
		return 0
	}

	if *vehicles < mocksitl.MinVehicles || *vehicles > mocksitl.MaxVehicles {
		_, _ = fmt.Fprintf(stderr, "invalid -vehicles %d: must be in %d..%d\n", *vehicles, mocksitl.MinVehicles, mocksitl.MaxVehicles)
		return 1
	}
	if *startSysID < 1 || *startSysID > 254 {
		_, _ = fmt.Fprintf(stderr, "invalid -start-sysid %d: must be in 1..254\n", *startSysID)
		return 1
	}
	if math.IsNaN(*kinHz) || math.IsInf(*kinHz, 0) || *kinHz < mocksitl.MinKinematicsHz || *kinHz > mocksitl.MaxKinematicsHz {
		_, _ = fmt.Fprintf(stderr, "invalid -hz %v: must be in %v..%v\n", *kinHz, mocksitl.MinKinematicsHz, mocksitl.MaxKinematicsHz)
		return 1
	}
	if math.IsNaN(*hbHz) || math.IsInf(*hbHz, 0) || *hbHz < mocksitl.MinHeartbeatHz || *hbHz > mocksitl.MaxHeartbeatHz {
		_, _ = fmt.Fprintf(stderr, "invalid -heartbeat-hz %v: must be in %v..%v\n", *hbHz, mocksitl.MinHeartbeatHz, mocksitl.MaxHeartbeatHz)
		return 1
	}
	if *deadman <= 0 {
		_, _ = fmt.Fprintf(stderr, "invalid -deadman %v: must be > 0\n", *deadman)
		return 1
	}

	swarm, err := mocksitl.Start(runCtx, mocksitl.Config{
		TargetAddr:            *targetAddr,
		BindHost:              *bindHost,
		Vehicles:              *vehicles,
		StartSysID:            uint8(*startSysID),
		KinematicsHz:          *kinHz,
		HeartbeatHz:           *hbHz,
		DeadmanTimeout:        *deadman,
		EmitInitialStatusText: *statusText,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "startup failed: %v\n", err)
		return 1
	}

	logger.Info("bbops-mock-sitl running",
		"version", ver,
		"commit", sha,
		"target", *targetAddr,
		"vehicles", *vehicles,
		"start_sysid", *startSysID,
		"hz", *kinHz,
		"heartbeat_hz", *hbHz,
	)

	<-runCtx.Done()

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := swarm.Stop(stopCtx); err != nil {
		_, _ = fmt.Fprintf(stderr, "shutdown error: %v\n", err)
		return 1
	}
	stats := swarm.Stats()
	logger.Info("bbops-mock-sitl stopped",
		"sent_datagrams", stats.SentDatagrams,
		"sent_heartbeats", stats.SentHeartbeats,
		"sent_kinematics", stats.SentKinematics,
		"sent_acks", stats.SentAcks,
		"received_frames", stats.ReceivedFrames,
	)
	return 0
}
