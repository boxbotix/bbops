package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const (
	// CommandFrontDoorPath is the same-origin HTTP POST endpoint for discrete #76 commands.
	CommandFrontDoorPath = "/control/command"

	// TeleopFrontDoorPath is the same-origin HTTP POST endpoint for 10-30 Hz #84 velocity setpoints.
	TeleopFrontDoorPath = "/control/teleop"

	// StatusFrontDoorPath is the read-only same-origin HTTP GET endpoint reporting signing
	// activation and authoritative per-vehicle warmup holdoff remaining duration.
	StatusFrontDoorPath = "/control/status"

	// MaxControlBodyBytes caps inbound JSON request bodies on /control/* at 16 KiB.
	MaxControlBodyBytes = 16 * 1024
)

// Envelope is the deterministic JSON response wrapper returned by /control/command and /control/teleop.
type Envelope[T any] struct {
	OK     bool         `json:"ok"`
	Result *T           `json:"result,omitempty"`
	Error  *ErrorDetail `json:"error,omitempty"`
}

// ErrorDetail encodes a structured refusal or transport error on /control/*.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// UnmarshalJSON decodes a CommandRequest while preserving both "param1" presence and
// its exact RFC 8259 numeric token so discrete integer actions (sitl-crsf-override and
// sitl-companion-blackout) validate exact integers before IEEE-754 float64 underflow
// or rounding, while rejecting quoted numbers and non-number tokens as invalid JSON.
func (r *CommandRequest) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	type wireCommandRequest struct {
		VehicleID string          `json:"vehicle_id,omitempty"`
		SysID     uint8           `json:"sysid,omitempty"`
		Action    string          `json:"action"`
		Param1    json.RawMessage `json:"param1"`
		Param2    float64         `json:"param2,omitempty"`
		Param3    float64         `json:"param3,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var wire wireCommandRequest
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON content")
	}
	*r = CommandRequest{
		VehicleID:       wire.VehicleID,
		SysID:           wire.SysID,
		Action:          wire.Action,
		Param2:          wire.Param2,
		Param3:          wire.Param3,
		decodedFromJSON: true,
	}
	rawParam1 := bytes.TrimSpace(wire.Param1)
	if len(rawParam1) > 0 && !bytes.Equal(rawParam1, []byte("null")) {
		rawToken := string(rawParam1)
		if !isValidJSONNumberToken(rawToken) {
			return errors.New("param1 must be a JSON number")
		}
		parsed, _ := strconv.ParseFloat(rawToken, 64)
		r.hasParam1 = true
		r.rawParam1 = rawToken
		r.Param1 = parsed
	}
	return nil
}

func isValidJSONNumberToken(s string) bool {
	_, _, _, _, _, ok := parseJSONNumberParts(s)
	return ok
}

func parseJSONNumberParts(s string) (neg bool, intDigits, fracDigits string, expSign int, expDigits string, ok bool) {
	if len(s) == 0 {
		return false, "", "", 0, "", false
	}
	i := 0
	if s[i] == '-' {
		neg = true
		i++
		if i >= len(s) {
			return false, "", "", 0, "", false
		}
	}
	intStart := i
	if s[i] == '0' {
		i++
		if i < len(s) && s[i] >= '0' && s[i] <= '9' {
			return false, "", "", 0, "", false
		}
	} else if s[i] >= '1' && s[i] <= '9' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return false, "", "", 0, "", false
	}
	intDigits = s[intStart:i]

	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == fracStart {
			return false, "", "", 0, "", false
		}
		fracDigits = s[fracStart:i]
	}

	expSign = 1
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			if s[i] == '-' {
				expSign = -1
			}
			i++
		}
		expStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == expStart {
			return false, "", "", 0, "", false
		}
		expDigits = s[expStart:i]
	}

	if i != len(s) {
		return false, "", "", 0, "", false
	}
	return neg, intDigits, fracDigits, expSign, expDigits, true
}

// parseExactJSONUint32Token parses an RFC 8259 JSON number token as an exact mathematical
// integer in [0..maxVal] without float64 rounding or underflow, accepting exact numeric
// equivalents (such as 0.0, -0, 1.0, 1e0, 0.1e1, 3.5e2) and rejecting non-integers
// (such as 1e-400, -1e-400, 0.99999999999999999, 16777216.000000001) and out-of-range values.
func parseExactJSONUint32Token(s string, maxVal uint32) (uint32, bool) {
	neg, intDigits, fracDigits, expSign, expDigits, ok := parseJSONNumberParts(s)
	if !ok {
		return 0, false
	}

	totalDigits := len(intDigits) + len(fracDigits)
	digitAt := func(idx int) byte {
		if idx < len(intDigits) {
			return intDigits[idx]
		}
		return fracDigits[idx-len(intDigits)]
	}

	firstNZ := -1
	lastNZ := -1
	for idx := 0; idx < totalDigits; idx++ {
		if digitAt(idx) != '0' {
			if firstNZ < 0 {
				firstNZ = idx
			}
			lastNZ = idx
		}
	}
	if firstNZ < 0 {
		return 0, true
	}
	if neg {
		return 0, false
	}

	expLimit := totalDigits + 16
	expMag := 0
	for i := 0; i < len(expDigits); i++ {
		expMag = expMag*10 + int(expDigits[i]-'0')
		if expMag > expLimit {
			expMag = expLimit
			break
		}
	}
	exp := expSign * expMag

	trailingZeros := (totalDigits - 1) - lastNZ
	shift := exp - len(fracDigits) + trailingZeros
	if shift < 0 {
		return 0, false
	}

	limit := uint64(maxVal)
	var acc uint64
	for idx := firstNZ; idx <= lastNZ; idx++ {
		acc = acc*10 + uint64(digitAt(idx)-'0')
		if acc > limit {
			return 0, false
		}
	}
	for z := 0; z < shift; z++ {
		acc *= 10
		if acc > limit {
			return 0, false
		}
	}
	return uint32(acc), true
}

// ServeCommand handles POST /control/command after host middleware validates
// HTTP method, same-origin Origin header, and runtime readiness.
func (s *Service) ServeCommand(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	var req CommandRequest
	if !decodeStrictBody(w, r, &req) {
		return
	}

	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, err := s.SubmitCommand(reqCtx, req)
	if err != nil {
		writeControlFailure[CommandResult](w, err)
		return
	}
	writeControlJSON(w, http.StatusOK, Envelope[CommandResult]{
		OK:     true,
		Result: &res,
	})
}

// ServeTeleop handles POST /control/teleop after host middleware validates
// HTTP method, same-origin Origin header, and runtime readiness.
func (s *Service) ServeTeleop(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	var req TeleopRequest
	if !decodeStrictBody(w, r, &req) {
		return
	}

	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, err := s.SubmitTeleop(reqCtx, req)
	if err != nil {
		writeControlFailure[TeleopResult](w, err)
		return
	}
	writeControlJSON(w, http.StatusOK, Envelope[TeleopResult]{
		OK:     true,
		Result: &res,
	})
}

// ServeStatus handles GET /control/status after host middleware validates HTTP method,
// same-origin Host/Origin allowlist, and runtime readiness. Optional ?vehicle_id=<vkey|entity_id>
// and/or ?sysid=<1..254> query parameters filter the vehicles array.
func (s *Service) ServeStatus(w http.ResponseWriter, r *http.Request) {
	var filterSysID *uint8
	var filterVehicleKey string
	if rawSysID := strings.TrimSpace(r.URL.Query().Get("sysid")); rawSysID != "" {
		parsed, err := strconv.ParseUint(rawSysID, 10, 8)
		if err != nil || !isValidVehicleSysID(uint8(parsed)) {
			writeControlError[StatusResult](w, http.StatusBadRequest, "invalid_sysid", "sysid query parameter must be an integer in [1..254]")
			return
		}
		v := uint8(parsed)
		filterSysID = &v
	}
	if rawVehID := strings.TrimSpace(r.URL.Query().Get("vehicle_id")); rawVehID != "" {
		var (
			id  uxsvocab.VehicleIdentity
			err error
		)
		if strings.Contains(rawVehID, ".") {
			id, err = uxsvocab.ParseVehicleEntityID(rawVehID)
		} else {
			id, err = uxsvocab.ParseVehicleKey(rawVehID)
		}
		if err != nil || (id.Org != "" && (id.Org != s.org || id.Platform != s.platform)) {
			writeControlError[StatusResult](w, http.StatusBadRequest, "invalid_vehicle_id", "vehicle_id query parameter must be a canonical vehicle key or local 6-part uxs.vehicle entity ID")
			return
		}
		if filterSysID != nil && *filterSysID != id.SysID {
			writeControlError[StatusResult](w, http.StatusBadRequest, "invalid_vehicle_id", "vehicle_id sysid does not match sysid query parameter")
			return
		}
		if id.HasEndpoint {
			filterVehicleKey = id.Key
		} else if filterSysID == nil {
			v := id.SysID
			filterSysID = &v
		}
	}

	res, err := s.StatusQuery(filterVehicleKey, filterSysID)
	if err != nil {
		writeControlFailure[StatusResult](w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeControlJSON(w, http.StatusOK, Envelope[StatusResult]{
		OK:     true,
		Result: &res,
	})
}

func bindShutdownContext(base, shutdownCtx context.Context) (context.Context, func()) {
	if shutdownCtx == nil {
		return base, func() {}
	}
	reqCtx, cancel := context.WithCancel(base)
	stopCancel := context.AfterFunc(shutdownCtx, cancel)
	return reqCtx, func() {
		stopCancel()
		cancel()
	}
}

func decodeStrictBody(w http.ResponseWriter, r *http.Request, target any) bool {
	limited := http.MaxBytesReader(w, r.Body, MaxControlBodyBytes)
	defer func() { _ = limited.Close() }()

	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeControlError[struct{}](w, http.StatusBadRequest, "request_too_large", "request body exceeds 16 KiB limit")
			return false
		}
		writeControlError[struct{}](w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return false
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeControlError[struct{}](w, http.StatusBadRequest, "invalid_json", "expected JSON object")
		return false
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		writeControlError[struct{}](w, http.StatusBadRequest, "invalid_json", err.Error())
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeControlError[struct{}](w, http.StatusBadRequest, "invalid_json", "unexpected trailing JSON content")
		return false
	}
	return true
}

func writeControlFailure[T any](w http.ResponseWriter, err error) {
	var ce *ControlError
	if errors.As(err, &ce) {
		status := ce.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		writeControlError[T](w, status, ce.Code, ce.Message)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		writeControlError[T](w, http.StatusGatewayTimeout, "timeout", "control operation timed out")
		return
	}
	writeControlError[T](w, http.StatusInternalServerError, "internal_error", err.Error())
}

func writeControlError[T any](w http.ResponseWriter, status int, code, message string) {
	writeControlJSON(w, status, Envelope[T]{
		OK: false,
		Error: &ErrorDetail{
			Code:    code,
			Message: message,
		},
	})
}

func writeControlJSON[T any](w http.ResponseWriter, status int, payload Envelope[T]) {
	encoded, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}
