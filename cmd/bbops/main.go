package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/boxbotix/bbops/internal/host"
)

type repeatableStringFlag []string

func (f *repeatableStringFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *repeatableStringFlag) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return errors.New("value must not be empty")
	}
	*f = append(*f, trimmed)
	return nil
}

type optionalIntFlag struct {
	val int
	set bool
}

func (f *optionalIntFlag) String() string {
	if f == nil || !f.set {
		return ""
	}
	return fmt.Sprintf("%d", f.val)
}

func (f *optionalIntFlag) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return errors.New("value must not be empty")
	}
	parsed, err := strconv.Atoi(trimmed)
	if err != nil {
		return fmt.Errorf("invalid integer %q: %w", value, err)
	}
	f.val = parsed
	f.set = true
	return nil
}

func (f *optionalIntFlag) Ptr() *int {
	if f == nil || !f.set {
		return nil
	}
	v := f.val
	return &v
}

var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(runContext(ctx, os.Args[1:], os.Stdout, os.Stderr, version, commit))
}

func run(args []string, stdout, stderr io.Writer, ver, sha string) int {
	return runContext(context.Background(), args, stdout, stderr, ver, sha)
}

func runContext(ctx context.Context, args []string, stdout, stderr io.Writer, ver, sha string) int {
	fs := flag.NewFlagSet("bbops", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		showVersion              = fs.Bool("version", false, "print bbops version and commit")
		validateOnly             = fs.Bool("validate", false, "validate SemEngine configuration and composition offline")
		configPath               = fs.String("config", "", "path to SemEngine flow configuration JSON (empty uses embedded default)")
		dataDir                  = fs.String("data-dir", ".bbops/data", "JetStream data directory for embedded NATS")
		natsURL                  = fs.String("nats-url", "", "external NATS server URL (empty starts embedded NATS + JetStream)")
		uiDir                    = fs.String("ui-dir", "ui/build", "compiled SvelteKit static UI directory")
		tilesDir                 = fs.String("tiles-dir", "", "optional directory of local .pmtiles archives and OGC sources.json")
		copFeeds                 = fs.String("cop-feeds", "", "optional JSON config file for external OGC CS API and multi-source COP feeds")
		takConfig                = fs.String("tak-config", "", "optional JSON config file for outbound mTLS TAK client and opt-in vehicle position sharing (disabled by default)")
		copilotConfig            = fs.String("copilot-config", "", "optional JSON config file for loopback-brokered Copilot session adapter (disabled by default)")
		videoConfigPath          string
		videoConfigFileSet       bool
		httpPort                 = fs.Int("http-port", 0, "override service-manager HTTP port (1024..65535)")
		telemetryWSPort          = fs.Int("telemetry-ws-port", 0, "override telemetry output/websocket port (1024..65535)")
		graphWSPort              = fs.Int("graph-ws-port", 0, "override SKG ENTITY_STATES output/websocket port (1024..65535)")
		metricsPort              = fs.Int("metrics-port", 0, "enable and override Prometheus metrics port (1024..65535; <0 disables)")
		mavlinkUDPPort           = fs.Int("mavlink-udp-port", 0, "override MAVLink v2 UDP ingest port (1024..65535; <0 disables)")
		bindHost                 = fs.String("bind-host", "", "override output/websocket and UDP bind host (e.g. 127.0.0.1)")
		mavlinkBindHost          = fs.String("mavlink-bind-host", "", "override MAVLink v2 UDP bind host only (leaves HTTP and WebSockets on 127.0.0.1)")
		mavlinkGCSSysID          optionalIntFlag
		mavlinkSigningLinkID     optionalIntFlag
		mavlinkSigningKeyFile    string
		mavlinkSigningKeyFileSet bool
		shutdownTimeout          = fs.Duration("shutdown-timeout", 10*time.Second, "graceful shutdown timeout")
		mavlinkPeers             repeatableStringFlag
		allowedHosts             []string
	)
	fs.Var(&mavlinkGCSSysID, "mavlink-gcs-sysid", "override station outbound MAVLink GCS system ID (1..255; default 255)")
	fs.Var(&mavlinkSigningLinkID, "mavlink-signing-link-id", "override station outbound MAVLink v2 signing link_id (0..255; default 1)")
	fs.Func("video-config", "optional JSON config file for per-vehicle WHEP WebRTC live video stream discovery", func(v string) error {
		videoConfigPath = v
		videoConfigFileSet = true
		return nil
	})
	fs.Func("mavlink-signing-key-file", "optional path to 32-byte owner-only (0600) MAVLink v2 signing key file", func(v string) error {
		mavlinkSigningKeyFile = v
		mavlinkSigningKeyFileSet = true
		return nil
	})
	fs.Var(&mavlinkPeers, "mavlink-allow-peer", "allowed MAVLink UDP peer IP or CIDR (repeatable; one entry per occurrence)")
	fs.Func("allowed-host", "additional allowed HTTP Host/Origin hostname or IP for /control/*, /cop/*, and /ws/* (repeatable, one host per flag)", func(v string) error {
		allowedHosts = append(allowedHosts, v)
		return nil
	})

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "bbops %s (%s)\n", ver, sha)
		return 0
	}

	overrides := host.PortOverrides{
		HTTPPort:             *httpPort,
		TelemetryWSPort:      *telemetryWSPort,
		GraphWSPort:          *graphWSPort,
		MetricsPort:          *metricsPort,
		MAVLinkUDPPort:       *mavlinkUDPPort,
		BindHost:             *bindHost,
		MAVLinkBindHost:      strings.TrimSpace(*mavlinkBindHost),
		MAVLinkAllowedPeers:  []string(mavlinkPeers),
		MAVLinkGCSSysID:      mavlinkGCSSysID.Ptr(),
		MAVLinkSigningLinkID: mavlinkSigningLinkID.Ptr(),
	}

	if *validateOnly {
		prepared, err := host.PrepareConfig(*configPath, overrides, ver)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if err := host.ValidateTilesDir(*tilesDir, nil); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if _, err := host.ValidateCOPFeeds(*copFeeds, nil); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if _, err := host.ValidateTAKConfig(*takConfig, nil); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if _, err := host.ValidateCopilotConfig(*copilotConfig, nil); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if err := host.ValidateVideoConfigFlag(
			videoConfigPath,
			videoConfigFileSet,
			prepared.Effective.Platform.Org,
			prepared.Effective.Platform.ID,
		); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if _, err := host.ValidateMAVLinkSigningKeyFileFlag(mavlinkSigningKeyFile, mavlinkSigningKeyFileSet); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		if err := host.ValidateAllowedHosts(allowedHosts); err != nil {
			_, _ = fmt.Fprintf(stderr, "validation error: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, "bbops configuration valid")
		return 0
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	rt, err := host.Start(ctx, host.Options{
		ConfigPath:               *configPath,
		DataDir:                  *dataDir,
		NATSURL:                  *natsURL,
		UIDir:                    *uiDir,
		TilesDir:                 *tilesDir,
		COPFeedsPath:             *copFeeds,
		TAKConfigPath:            *takConfig,
		CopilotConfigPath:        *copilotConfig,
		VideoConfigPath:          videoConfigPath,
		VideoConfigFileSet:       videoConfigFileSet,
		MAVLinkSigningKeyFile:    mavlinkSigningKeyFile,
		MAVLinkSigningKeyFileSet: mavlinkSigningKeyFileSet,
		AllowedHosts:             allowedHosts,
		Version:                  ver,
		Overrides:                overrides,
		Logger:                   logger,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "startup failed: %v\n", err)
		return 1
	}

	if err := rt.WaitReady(ctx); err == nil {
		endpoints := rt.Endpoints()
		logger.Info("bbops host ready",
			"version", ver,
			"commit", sha,
			"http", endpoints.HTTPBaseURL,
			"telemetry_ws", endpoints.TelemetryWS,
			"graph_ws", endpoints.GraphWS,
			"mavlink_udp", endpoints.MAVLinkUDPAddr,
			"nats", rt.NATSURL(),
		)
		<-ctx.Done()
	} else if ctx.Err() == nil {
		_, _ = fmt.Fprintf(stderr, "readiness failed: %v\n", err)
		stopCtx, cancel := context.WithTimeout(context.Background(), *shutdownTimeout)
		defer cancel()
		_ = rt.Stop(stopCtx)
		return 1
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), *shutdownTimeout)
	defer cancel()
	if err := rt.Stop(stopCtx); err != nil {
		_, _ = fmt.Fprintf(stderr, "shutdown error: %v\n", err)
		return 1
	}
	return 0
}
