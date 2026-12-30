package mavcodec

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/bluenviron/gomavlib/v3/pkg/message"
	"github.com/bluenviron/gomavlib/v3/pkg/x25"
)

const (
	// IncompatFlagSigned is MAVLINK_IFLAG_SIGNED (0x01) in the MAVLink v2 header.
	IncompatFlagSigned byte = 0x01

	// SigningKeySize is the exact byte length of a MAVLink v2 shared signing secret.
	SigningKeySize = 32

	// SignatureTrailerSize is the exact 13-byte MAVLink v2 signature trailer:
	// [link_id (1B) | timestamp_48b_le (6B) | sha256_48b (6B)].
	SignatureTrailerSize = 13

	// SignatureTagSize is the truncated 48-bit (6-byte) SHA-256 signature length.
	SignatureTagSize = 6

	// MaxSigningTimestamp is the maximum 48-bit unsigned 10 µs MAVLink v2 signing timestamp.
	MaxSigningTimestamp uint64 = (1 << 48) - 1

	// SigningTicksPerSecond is the number of 10 µs MAVLink v2 signing ticks per second.
	SigningTicksPerSecond uint64 = 100_000

	// signingEpochUnixSec is 2015-01-01T00:00:00Z in Unix seconds.
	signingEpochUnixSec int64 = 1420070400

	v2HeaderSize   = 10
	v2ChecksumSize = 2
)

// SigningEpoch is the canonical MAVLink v2 signing timestamp epoch (2015-01-01T00:00:00Z).
var SigningEpoch = time.Date(2015, time.January, 1, 0, 0, 0, 0, time.UTC)

// SigningKey holds a 32-byte MAVLink v2 shared signing secret while redacting
// all string, debug, and text/JSON formatting outputs.
type SigningKey struct {
	raw [SigningKeySize]byte
	set bool
}

// NewSigningKey validates that raw is exactly 32 bytes and copies it into an
// immutable redacted SigningKey.
func NewSigningKey(raw []byte) (SigningKey, error) {
	if len(raw) != SigningKeySize {
		return SigningKey{}, newDecodeError(
			ErrInvalidFrame,
			fmt.Sprintf("signing key length %d != %d bytes", len(raw), SigningKeySize),
		)
	}
	var out SigningKey
	copy(out.raw[:], raw)
	out.set = true
	return out, nil
}

// IsZero reports whether k is an uninitialized zero SigningKey.
func (k SigningKey) IsZero() bool { return !k.set }

// String implements fmt.Stringer without exposing key bytes.
func (SigningKey) String() string { return "<redacted>" }

// GoString implements fmt.GoStringer without exposing key bytes.
func (SigningKey) GoString() string { return "mavcodec.SigningKey{<redacted>}" }

// MarshalText implements encoding.TextMarshaler without exposing key bytes.
func (SigningKey) MarshalText() ([]byte, error) { return []byte("<redacted>"), nil }

// MarshalJSON implements json.Marshaler without exposing key bytes.
func (SigningKey) MarshalJSON() ([]byte, error) { return []byte(`"<redacted>"`), nil }

// Fingerprint returns a non-secret hex-encoded SHA-256 digest of the key bytes
// suitable for keying persisted timestamp watermarks across key rotations.
func (k SigningKey) Fingerprint() string {
	if !k.set {
		return ""
	}
	sum := sha256.Sum256(k.raw[:])
	return hex.EncodeToString(sum[:])
}

// SecretStrings returns encoded string representations of k for runtime log
// redaction so key material cannot leak through formatted log fields or errors.
func (k SigningKey) SecretStrings() []string {
	if !k.set {
		return nil
	}
	lowerHex := hex.EncodeToString(k.raw[:])
	upperHex := strings.ToUpper(lowerHex)
	stdB64 := base64.StdEncoding.EncodeToString(k.raw[:])
	rawStdB64 := base64.RawStdEncoding.EncodeToString(k.raw[:])
	urlB64 := base64.URLEncoding.EncodeToString(k.raw[:])
	rawURLB64 := base64.RawURLEncoding.EncodeToString(k.raw[:])
	return []string{
		lowerHex,
		upperHex,
		stdB64,
		rawStdB64,
		urlB64,
		rawURLB64,
		string(k.raw[:]),
	}
}

// Signature holds the verified 13-byte MAVLink v2 signature trailer fields.
type Signature struct {
	LinkID    uint8
	Timestamp uint64
	Tag       [SignatureTagSize]byte
}

// SigningTimestampFromTime converts t to MAVLink v2 48-bit 10 µs ticks since
// 2015-01-01T00:00:00Z, returning a typed error if t precedes the epoch or
// overflows 48 bits.
func SigningTimestampFromTime(t time.Time) (uint64, error) {
	if t.IsZero() {
		return 0, newDecodeError(ErrInvalidFrame, "zero signing timestamp")
	}
	utc := t.UTC()
	sec := utc.Unix() - signingEpochUnixSec
	if sec < 0 {
		return 0, newDecodeError(ErrInvalidFrame, "signing timestamp precedes 2015-01-01T00:00:00Z epoch")
	}
	const maxSec = MaxSigningTimestamp / SigningTicksPerSecond
	usec := uint64(utc.Nanosecond() / 10_000)
	if uint64(sec) > maxSec {
		return 0, newDecodeError(ErrTimestampExhausted, "signing timestamp overflows 48-bit 10us counter")
	}
	base := uint64(sec) * SigningTicksPerSecond
	if usec > MaxSigningTimestamp-base {
		return 0, newDecodeError(ErrTimestampExhausted, "signing timestamp overflows 48-bit 10us counter")
	}
	return base + usec, nil
}

// EncodeSignedFrame encodes f into a signed MAVLink v2 (0xFD, incompat_flags=0x01)
// wire packet with a 13-byte [link_id | 48-bit LE timestamp | 48-bit SHA-256] trailer.
func EncodeSignedFrame(f Frame, key SigningKey, linkID uint8, timestamp uint64) ([]byte, error) {
	if key.IsZero() {
		return nil, newDecodeError(ErrInvalidFrame, "signing key is unset")
	}
	if timestamp > MaxSigningTimestamp {
		return nil, newDecodeError(
			ErrTimestampExhausted,
			fmt.Sprintf("timestamp 0x%x exceeds 48-bit maximum", timestamp),
		)
	}
	if f.SystemID == 0 {
		return nil, newDecodeError(ErrInvalidFrame, "system_id must be in 1..255")
	}
	if f.ComponentID == 0 {
		return nil, newDecodeError(ErrInvalidFrame, "component_id must be in 1..255")
	}
	if f.Message == nil {
		return nil, newDecodeError(ErrInvalidFrame, "nil message")
	}

	wireMsg, err := toWireMessage(f.Message)
	if err != nil {
		return nil, err
	}
	msgID := wireMsg.GetID()
	msgRW := contractDialectRW.GetMessage(msgID)
	if msgRW == nil {
		return nil, &DecodeError{
			Kind:      ErrUnsupportedMessage,
			MessageID: msgID,
			Detail:    fmt.Sprintf("message #%d not in contract dialect", msgID),
		}
	}

	rawMsg := msgRW.Write(wireMsg, true)
	payload := rawMsg.Payload
	if len(payload) > 255 {
		return nil, &DecodeError{
			Kind:      ErrInvalidFrame,
			MessageID: msgID,
			Detail:    fmt.Sprintf("payload length %d exceeds 255 bytes", len(payload)),
		}
	}

	totalLen := v2HeaderSize + len(payload) + v2ChecksumSize + SignatureTrailerSize
	pkt := make([]byte, totalLen)
	pkt[0] = V2MagicByte
	pkt[1] = byte(len(payload))
	pkt[2] = IncompatFlagSigned
	pkt[3] = 0 // compat_flags
	pkt[4] = f.Sequence
	pkt[5] = f.SystemID
	pkt[6] = f.ComponentID
	pkt[7] = byte(msgID)
	pkt[8] = byte(msgID >> 8)
	pkt[9] = byte(msgID >> 16)
	copy(pkt[v2HeaderSize:], payload)

	crcOff := v2HeaderSize + len(payload)
	crc := computeX25CRC(pkt[1:crcOff], msgRW.CRCExtra())
	binary.LittleEndian.PutUint16(pkt[crcOff:crcOff+v2ChecksumSize], crc)

	sigOff := crcOff + v2ChecksumSize
	pkt[sigOff] = linkID
	putUint48LE(pkt[sigOff+1:sigOff+7], timestamp)

	tag := computeSignatureTag(key, pkt[:sigOff+7])
	copy(pkt[sigOff+7:], tag[:])
	return pkt, nil
}

// DecodeVerifiedFrame strictly verifies a signed MAVLink v2 (0xFD, incompat_flags=0x01)
// frame against key using constant-time 48-bit SHA-256 comparison over the exact
// received wire bytes (header || payload || crc || link_id || timestamp_6B) before
// verifying the X.25 CRC and decoding one of the 17 contract messages.
func DecodeVerifiedFrame(data []byte, key SigningKey) (Frame, Signature, error) {
	if key.IsZero() {
		return Frame{}, Signature{}, newDecodeError(ErrInvalidFrame, "signing key is unset")
	}
	if len(data) == 0 {
		return Frame{}, Signature{}, newDecodeError(ErrInvalidFrame, "empty frame")
	}
	if data[0] != V2MagicByte {
		return Frame{}, Signature{}, newDecodeError(
			ErrNonV2Frame,
			fmt.Sprintf("magic byte 0x%02X != 0x%02X", data[0], V2MagicByte),
		)
	}
	if len(data) < v2HeaderSize+v2ChecksumSize {
		return Frame{}, Signature{}, newDecodeError(
			ErrInvalidFrame,
			fmt.Sprintf("truncated v2 frame length %d < %d", len(data), v2HeaderSize+v2ChecksumSize),
		)
	}
	switch data[2] {
	case 0:
		return Frame{}, Signature{}, newDecodeError(ErrSignatureRequired, "unsigned v2 frame rejected when signing is active")
	case IncompatFlagSigned:
	default:
		return Frame{}, Signature{}, newDecodeError(
			ErrInvalidFrame,
			fmt.Sprintf("unsupported v2 incompatibility flag 0x%02X", data[2]),
		)
	}

	payloadLen := int(data[1])
	expectedLen := v2HeaderSize + payloadLen + v2ChecksumSize + SignatureTrailerSize
	if len(data) != expectedLen {
		return Frame{}, Signature{}, newDecodeError(
			ErrInvalidFrame,
			fmt.Sprintf("signed v2 frame length %d != expected %d", len(data), expectedLen),
		)
	}

	sysid := data[5]
	compid := data[6]
	if sysid == 0 || compid == 0 {
		return Frame{}, Signature{}, newDecodeError(
			ErrInvalidFrame,
			fmt.Sprintf("invalid sender header sysid=%d compid=%d", sysid, compid),
		)
	}

	signedPrefixEnd := expectedLen - SignatureTagSize
	wireTag := data[signedPrefixEnd:]
	wantTag := computeSignatureTag(key, data[:signedPrefixEnd])
	if subtle.ConstantTimeCompare(wireTag, wantTag[:]) != 1 {
		return Frame{}, Signature{}, newDecodeError(ErrBadSignature, "sha256 signature tag mismatch")
	}

	msgID := uint32(data[7]) | uint32(data[8])<<8 | uint32(data[9])<<16
	msgRW := contractDialectRW.GetMessage(msgID)
	maxLen, ok := maxContractPayloadLen(msgID)
	if msgRW == nil || !ok {
		return Frame{}, Signature{}, &DecodeError{
			Kind:      ErrUnsupportedMessage,
			MessageID: msgID,
			Detail:    fmt.Sprintf("message #%d outside 17-message common.xml contract", msgID),
		}
	}

	crcOff := v2HeaderSize + payloadLen
	gotCRC := binary.LittleEndian.Uint16(data[crcOff : crcOff+v2ChecksumSize])
	wantCRC := computeX25CRC(data[1:crcOff], msgRW.CRCExtra())
	if gotCRC != wantCRC {
		return Frame{}, Signature{}, &DecodeError{
			Kind:      ErrBadChecksum,
			MessageID: msgID,
			Detail:    fmt.Sprintf("x25 crc mismatch: got 0x%04X, want 0x%04X", gotCRC, wantCRC),
		}
	}
	if payloadLen == 0 {
		return Frame{}, Signature{}, &DecodeError{
			Kind:      ErrInvalidFrame,
			MessageID: msgID,
			Detail:    fmt.Sprintf("empty v2 payload for non-empty message #%d", msgID),
		}
	}
	if payloadLen > maxLen {
		return Frame{}, Signature{}, &DecodeError{
			Kind:      ErrInvalidFrame,
			MessageID: msgID,
			Detail:    fmt.Sprintf("v2 payload length %d exceeds schema max %d for message #%d", payloadLen, maxLen, msgID),
		}
	}

	sigOff := crcOff + v2ChecksumSize
	var tagArr [SignatureTagSize]byte
	copy(tagArr[:], wireTag)
	sig := Signature{
		LinkID:    data[sigOff],
		Timestamp: getUint48LE(data[sigOff+1 : sigOff+7]),
		Tag:       tagArr,
	}

	// Cap slice capacity so gomavlib zero-extension cannot overwrite caller bytes past crcOff.
	payloadSlice := data[v2HeaderSize:crcOff:crcOff]
	wireMsg, err := msgRW.Read(&message.MessageRaw{
		ID:      msgID,
		Payload: payloadSlice,
	}, true)
	if err != nil {
		return Frame{}, Signature{}, wrapDecodeError(ErrInvalidFrame, msgID, "decode signed payload", err)
	}
	domainMsg, err := fromWireMessage(wireMsg)
	if err != nil {
		return Frame{}, Signature{}, err
	}

	return Frame{
		Sequence:    data[4],
		SystemID:    sysid,
		ComponentID: compid,
		Message:     domainMsg,
	}, sig, nil
}

func computeSignatureTag(key SigningKey, coveredPrefix []byte) [SignatureTagSize]byte {
	h := sha256.New()
	_, _ = h.Write(key.raw[:])
	_, _ = h.Write(coveredPrefix)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	var tag [SignatureTagSize]byte
	copy(tag[:], sum[:SignatureTagSize])
	return tag
}

func computeX25CRC(body []byte, crcExtra byte) uint16 {
	h := x25.New()
	h.Write(body)
	h.Write([]byte{crcExtra})
	return h.Sum16()
}

func putUint48LE(dst []byte, v uint64) {
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
	dst[3] = byte(v >> 24)
	dst[4] = byte(v >> 32)
	dst[5] = byte(v >> 40)
}

func getUint48LE(src []byte) uint64 {
	return uint64(src[0]) |
		uint64(src[1])<<8 |
		uint64(src[2])<<16 |
		uint64(src[3])<<24 |
		uint64(src[4])<<32 |
		uint64(src[5])<<40
}
