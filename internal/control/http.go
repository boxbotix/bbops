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

// UnmarshalJSON decodes a CommandRequest while tracking whether an explicit non-null
// "param1" field was supplied so HTTP/JSON callers cannot silently release simulated
// P1 CRSF override by omitting "param1" or sending "param1": null.
func (r *CommandRequest) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	type wireCommandRequest struct {
		VehicleID string   `json:"vehicle_id,omitempty"`
		SysID     uint8    `json:"sysid,omitempty"`
		Action    string   `json:"action"`
		Param1    *float64 `json:"param1"`
		Param2    float64  `json:"param2,omitempty"`
		Param3    float64  `json:"param3,omitempty"`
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
		hasParam1:       wire.Param1 != nil,
	}
	if wire.Param1 != nil {
		r.Param1 = *wire.Param1
	}
	return nil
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
