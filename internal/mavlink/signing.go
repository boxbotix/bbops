package mavlink

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
)

const (
	// DefaultSigningLinkID is the MAVLink v2 link_id stamped on outbound signed frames from bbops.
	DefaultSigningLinkID uint8 = 1

	// DefaultSigningWatermarkFilename is the local owner-only watermark file stored under DataDir.
	DefaultSigningWatermarkFilename = "mavlink-signing-watermark.json"

	// DefaultOutboundReserveStep reserves 200 ms (20,000 ticks of 10 µs) ahead of the current
	// outbound timestamp before durable publication so normal and abrupt restarts stay strictly
	// monotonic while remaining well inside bbnav's 5-second clock-skew window.
	DefaultOutboundReserveStep uint64 = 20_000

	// NewStreamMaxPastTicks caps how far behind local signing time a brand-new inbound signed
	// stream's first timestamp may be (60 s = 6,000,000 ticks of 10 µs).
	NewStreamMaxPastTicks uint64 = 60 * mavcodec.SigningTicksPerSecond

	signingWatermarkFileVersion = 1
)

var (
	// ErrSigningReplay indicates an inbound signed frame whose timestamp is <= the
	// stream's last accepted watermark.
	ErrSigningReplay = errors.New("mavlink: signed frame timestamp replay")

	// ErrSigningStaleNewStream indicates a new inbound signed stream whose first
	// timestamp is zero or more than 60 s behind local signing time.
	ErrSigningStaleNewStream = errors.New("mavlink: new signed stream timestamp too old")
)

// ReplayStreamKey identifies a unique authenticated inbound MAVLink v2 signing stream.
// Storage is naturally bounded by the supported identity ranges (link_id 0..=255,
// vehicle sysid 1..=254, compid 1) with no artificial 64-stream ceiling.
type ReplayStreamKey struct {
	LinkID uint8
	SysID  uint8
	CompID uint8
}

// SigningConfig configures MAVLink v2 message signing and verification on a Component.
type SigningConfig struct {
	Key         mavcodec.SigningKey
	LinkID      uint8
	GCSSysID    uint8
	Store       *SigningWatermarkStore
	ReserveStep uint64
}

// LoadSigningKeyFile validates and loads a local 32-byte raw MAVLink v2 signing key
// file, rejecting non-regular files (including symlinks), group/other Unix permissions
// (mode & 0o077 != 0), and any file length other than 32 bytes.
func LoadSigningKeyFile(path string) (mavcodec.SigningKey, error) {
	if path == "" || strings.TrimSpace(path) == "" {
		return mavcodec.SigningKey{}, errors.New("mavlink: signing key file path is empty")
	}

	linfo, err := os.Lstat(path)
	if err != nil {
		return mavcodec.SigningKey{}, fmt.Errorf("mavlink: stat signing key file %q: %w", path, err)
	}
	if !linfo.Mode().IsRegular() {
		return mavcodec.SigningKey{}, fmt.Errorf("mavlink: signing key file %q must be a regular file", path)
	}
	if perm := linfo.Mode().Perm(); perm&0o077 != 0 {
		return mavcodec.SigningKey{}, fmt.Errorf(
			"mavlink: signing key file %q permissions %04o grant group or other access (require owner-only, e.g. 0600)",
			path,
			perm,
		)
	}
	if linfo.Size() != mavcodec.SigningKeySize {
		return mavcodec.SigningKey{}, fmt.Errorf(
			"mavlink: signing key file %q size %d != %d bytes",
			path,
			linfo.Size(),
			mavcodec.SigningKeySize,
		)
	}

	f, err := os.Open(path)
	if err != nil {
		return mavcodec.SigningKey{}, fmt.Errorf("mavlink: open signing key file %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	finfo, err := f.Stat()
	if err != nil {
		return mavcodec.SigningKey{}, fmt.Errorf("mavlink: fstat signing key file %q: %w", path, err)
	}
	if !os.SameFile(linfo, finfo) || !finfo.Mode().IsRegular() {
		return mavcodec.SigningKey{}, fmt.Errorf("mavlink: signing key file %q changed during open", path)
	}
	if perm := finfo.Mode().Perm(); perm&0o077 != 0 {
		return mavcodec.SigningKey{}, fmt.Errorf(
			"mavlink: signing key file %q permissions %04o grant group or other access (require owner-only, e.g. 0600)",
			path,
			perm,
		)
	}

	raw, err := io.ReadAll(io.LimitReader(f, mavcodec.SigningKeySize+1))
	if err != nil {
		return mavcodec.SigningKey{}, fmt.Errorf("mavlink: read signing key file %q: %w", path, err)
	}
	if len(raw) != mavcodec.SigningKeySize {
		return mavcodec.SigningKey{}, fmt.Errorf(
			"mavlink: signing key file %q length %d != %d bytes",
			path,
			len(raw),
			mavcodec.SigningKeySize,
		)
	}
	return mavcodec.NewSigningKey(raw)
}

type signingWatermarkDisk struct {
	Version int               `json:"version"`
	Bounds  map[string]uint64 `json:"bounds"`
}

// SigningWatermarkStore durably publishes forward-reserved outbound MAVLink v2
// signing timestamp upper bounds to an owner-only local file (temp write + fsync +
// atomic rename + parent directory fsync). Bounds are left intact on shutdown so
// neither normal nor abrupt restarts can lower a durable watermark.
type SigningWatermarkStore struct {
	mu       sync.Mutex
	path     string
	bounds   map[string]uint64
	lastSent map[string]uint64

	// syncDirFn overrides parent directory sync in unit tests (defaults to syncDirectory).
	syncDirFn func(dir string) error
}

// OpenSigningWatermarkStore loads an existing watermark file at path (if present)
// or prepares a new durable store at path.
func OpenSigningWatermarkStore(path string) (*SigningWatermarkStore, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, errors.New("mavlink: signing watermark path is empty")
	}

	store := &SigningWatermarkStore{
		path:      trimmed,
		bounds:    make(map[string]uint64),
		lastSent:  make(map[string]uint64),
		syncDirFn: syncDirectory,
	}

	raw, err := os.ReadFile(trimmed)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store, nil
		}
		return nil, fmt.Errorf("mavlink: read signing watermark file %q: %w", trimmed, err)
	}

	var disk signingWatermarkDisk
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&disk); err != nil {
		return nil, fmt.Errorf("mavlink: decode signing watermark file %q: %w", trimmed, err)
	}
	if disk.Version != signingWatermarkFileVersion {
		return nil, fmt.Errorf(
			"mavlink: unsupported signing watermark file version %d in %q",
			disk.Version,
			trimmed,
		)
	}
	for k, bound := range disk.Bounds {
		if bound > mavcodec.MaxSigningTimestamp {
			return nil, fmt.Errorf(
				"mavlink: signing watermark bound 0x%x for %q exceeds 48-bit maximum",
				bound,
				k,
			)
		}
		store.bounds[k] = bound
		store.lastSent[k] = bound
	}
	return store, nil
}

// StoredBound returns the currently persisted upper bound for entryKey (0 if absent).
func (s *SigningWatermarkStore) StoredBound(entryKey string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bounds[entryKey]
}

// ReserveAndAdvance allocates the next strictly increasing 48-bit 10 µs timestamp
// for entryKey (always > any prior sent timestamp and > any persisted bound loaded
// at startup). Before using any timestamp above the persisted bound, it durably
// publishes the new forward-reserved upper bound (including parent-directory fsync).
func (s *SigningWatermarkStore) ReserveAndAdvance(entryKey string, wallTicks, reserveStep uint64) (uint64, error) {
	if entryKey == "" {
		return 0, errors.New("mavlink: empty signing watermark entry key")
	}
	if wallTicks > mavcodec.MaxSigningTimestamp {
		return 0, mavcodec.ErrTimestampExhausted
	}
	if reserveStep == 0 {
		reserveStep = DefaultOutboundReserveStep
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	last := s.lastSent[entryKey]
	if last >= mavcodec.MaxSigningTimestamp {
		return 0, mavcodec.ErrTimestampExhausted
	}

	next := last + 1
	if wallTicks > next {
		next = wallTicks
	}
	if next > mavcodec.MaxSigningTimestamp {
		return 0, mavcodec.ErrTimestampExhausted
	}

	durable := s.bounds[entryKey]
	if next > durable {
		var newBound uint64
		if reserveStep > mavcodec.MaxSigningTimestamp-next {
			newBound = mavcodec.MaxSigningTimestamp
		} else {
			newBound = next + reserveStep
		}
		nextBounds := make(map[string]uint64, len(s.bounds)+1)
		for k, v := range s.bounds {
			nextBounds[k] = v
		}
		nextBounds[entryKey] = newBound
		if err := s.publishLocked(nextBounds); err != nil {
			return 0, err
		}
		s.bounds[entryKey] = newBound
	}

	s.lastSent[entryKey] = next
	return next, nil
}

func (s *SigningWatermarkStore) publishLocked(bounds map[string]uint64) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mavlink: create watermark directory %q: %w", dir, err)
	}

	payload, err := json.Marshal(signingWatermarkDisk{
		Version: signingWatermarkFileVersion,
		Bounds:  bounds,
	})
	if err != nil {
		return fmt.Errorf("mavlink: marshal signing watermark: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".mavlink-signing-watermark-*.tmp")
	if err != nil {
		return fmt.Errorf("mavlink: create temp watermark file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	if err := tmp.Chmod(0o600); err != nil {
		cleanupTmp()
		return fmt.Errorf("mavlink: chmod temp watermark file: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		cleanupTmp()
		return fmt.Errorf("mavlink: write temp watermark file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		return fmt.Errorf("mavlink: sync temp watermark file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("mavlink: close temp watermark file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("mavlink: rename watermark file: %w", err)
	}
	syncFn := s.syncDirFn
	if syncFn == nil {
		syncFn = syncDirectory
	}
	if err := syncFn(dir); err != nil {
		return fmt.Errorf("mavlink: sync watermark parent directory %q: %w", dir, err)
	}
	return nil
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

type signingState struct {
	key         mavcodec.SigningKey
	linkID      uint8
	gcsSysID    uint8
	entryKey    string
	store       *SigningWatermarkStore
	reserveStep uint64

	// sendMu serializes outbound timestamp reservation, signing, and UDP socket write
	// for this signing stream so concurrent heartbeats, commands, setpoints, and stops
	// always hit the wire in strictly ascending timestamp order.
	sendMu sync.Mutex

	replayMu sync.Mutex
	replay   map[ReplayStreamKey]uint64
}

func newSigningState(cfg SigningConfig) (*signingState, error) {
	if cfg.Key.IsZero() {
		return nil, errors.New("mavlink: signing key is required")
	}
	if cfg.Store == nil {
		return nil, errors.New("mavlink: signing watermark store is required")
	}
	step := cfg.ReserveStep
	if step == 0 {
		step = DefaultOutboundReserveStep
	}
	gcsSysID := cfg.GCSSysID
	if gcsSysID == 0 {
		gcsSysID = DefaultGCSSysID
	}
	entryKey := cfg.Key.Fingerprint() + ":" + strconv.Itoa(int(cfg.LinkID))
	if gcsSysID != DefaultGCSSysID {
		entryKey += ":sys" + strconv.Itoa(int(gcsSysID))
	}
	return &signingState{
		key:         cfg.Key,
		linkID:      cfg.LinkID,
		gcsSysID:    gcsSysID,
		entryKey:    entryKey,
		store:       cfg.Store,
		reserveStep: step,
		replay:      make(map[ReplayStreamKey]uint64),
	}, nil
}

// CheckInboundReplay validates sig against the admitted replay table without
// allocating or mutating state.
func (s *signingState) CheckInboundReplay(stream ReplayStreamKey, timestamp uint64, localNow time.Time) error {
	if stream.SysID < minVehicleSysID || stream.SysID > maxVehicleSysID || stream.CompID != mavcodec.CompIDAutopilot1 {
		return errors.New("mavlink: signed stream sender outside supported vehicle identity range")
	}
	if timestamp == 0 || timestamp > mavcodec.MaxSigningTimestamp {
		return ErrSigningStaleNewStream
	}

	s.replayMu.Lock()
	last, seen := s.replay[stream]
	s.replayMu.Unlock()

	if seen {
		if timestamp <= last {
			return ErrSigningReplay
		}
		return nil
	}

	localTicks, err := mavcodec.SigningTimestampFromTime(localNow)
	if err != nil {
		return err
	}
	if localTicks > NewStreamMaxPastTicks && timestamp < localTicks-NewStreamMaxPastTicks {
		return ErrSigningStaleNewStream
	}
	return nil
}

// CommitInboundReplay records timestamp for an already-authenticated and admitted
// vehicle stream.
func (s *signingState) CommitInboundReplay(stream ReplayStreamKey, timestamp uint64) {
	if stream.SysID < minVehicleSysID || stream.SysID > maxVehicleSysID || stream.CompID != mavcodec.CompIDAutopilot1 {
		return
	}
	s.replayMu.Lock()
	if timestamp > s.replay[stream] {
		s.replay[stream] = timestamp
	}
	s.replayMu.Unlock()
}

// ReplayStreamCount returns the number of admitted replay streams currently tracked.
func (s *signingState) ReplayStreamCount() int {
	s.replayMu.Lock()
	defer s.replayMu.Unlock()
	return len(s.replay)
}

func (s *signingState) EncodeOutbound(frame mavcodec.Frame, localNow time.Time) ([]byte, uint64, error) {
	wallTicks, err := mavcodec.SigningTimestampFromTime(localNow)
	if err != nil {
		return nil, 0, err
	}
	ts, err := s.store.ReserveAndAdvance(s.entryKey, wallTicks, s.reserveStep)
	if err != nil {
		return nil, 0, err
	}
	raw, err := mavcodec.EncodeSignedFrame(frame, s.key, s.linkID, ts)
	if err != nil {
		return nil, 0, err
	}
	return raw, ts, nil
}
