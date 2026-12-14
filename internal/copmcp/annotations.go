// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/pkg/projection"
)

const (
	// AnnotationsFrontDoorPath is the same-origin HTTP route for creating/updating annotations.
	AnnotationsFrontDoorPath = "/cop/annotations"
	// AnnotationsPrefixPath is the prefix for operator revision-fenced DELETE /cop/annotations/{id}.
	AnnotationsPrefixPath = "/cop/annotations/"
	// MaxAnnotationBodyBytes caps inbound POST /cop/annotations bodies at 64 KiB.
	MaxAnnotationBodyBytes = 64 * 1024

	annotationOpTimeout = 5 * time.Second
)

// BatchPublishFunc publishes serialized SemEngine BaseMessages onto JetStream
// (strictly copvocab.AnnotationUpsertSubject, never bbops.telemetry.>).
type BatchPublishFunc func(ctx context.Context, subject string, msgs [][]byte) error

// EntityDeleter captures the revision-fenced read/delete methods on
// semengine/pkg/projection.MutationClient scoped strictly to local annotations.
type EntityDeleter interface {
	ReadAuthoritative(ctx context.Context, entityID string) (*graph.ExactEntity, error)
	Delete(ctx context.Context, request projection.DeleteMutation) (projection.MutationReceipt, error)
}

var _ EntityDeleter = (*projection.MutationClient)(nil)

// DrawAnnotationRequest is the strict create-only input payload shared by
// operator POST /cop/annotations and the MCP draw_annotation tool. Callers
// cannot supply an entity ID so no agent or request can overwrite an existing
// annotation.
type DrawAnnotationRequest struct {
	Kind     string          `json:"kind"`
	Title    string          `json:"title"`
	Role     string          `json:"role,omitempty"`
	Notes    string          `json:"notes,omitempty"`
	Geometry json.RawMessage `json:"geometry"`
}

// AnnotationResult summarizes a persisted cop.annotation.* entity.
type AnnotationResult struct {
	EntityID   string   `json:"entity_id"`
	Kind       string   `json:"kind"`
	Title      string   `json:"title"`
	Role       string   `json:"role,omitempty"`
	Author     string   `json:"author"`
	AnchorLat  float64  `json:"anchor_lat"`
	AnchorLon  float64  `json:"anchor_lon"`
	RangeM     *float64 `json:"range_m,omitempty"`
	BearingDeg *float64 `json:"bearing_deg,omitempty"`
	UpdatedAt  string   `json:"updated_at"`
}

// DeleteAnnotationResult summarizes a revision-fenced operator deletion.
type DeleteAnnotationResult struct {
	EntityID string `json:"entity_id"`
	Deleted  bool   `json:"deleted"`
	Revision uint64 `json:"revision"`
}

// CreateAnnotation validates req, mints a fresh server-assigned annotation ID,
// persists cop.annotation.v1 into ENTITY_STATES via entity.cop.annotation.upsert,
// and returns the persisted summary.
func (s *Server) CreateAnnotation(ctx context.Context, req DrawAnnotationRequest, author string) (AnnotationResult, error) {
	if s.publishBatch == nil {
		return AnnotationResult{}, errors.New("copmcp: annotation publisher unavailable")
	}
	if !copvocab.IsValidAnnotationAuthor(author) {
		return AnnotationResult{}, fmt.Errorf("copmcp: invalid annotation author %q", author)
	}
	kind := strings.TrimSpace(req.Kind)
	now := s.now().UTC()
	randSuffix, err := randomHexBytes(8)
	if err != nil {
		return AnnotationResult{}, fmt.Errorf("copmcp: mint annotation id: %w", err)
	}
	annID := fmt.Sprintf("%s-%s", kind, randSuffix)

	snap := &copvocab.AnnotationSnapshot{
		Org:          s.org,
		Platform:     s.platform,
		AnnotationID: annID,
		Kind:         kind,
		Title:        strings.TrimSpace(req.Title),
		Role:         strings.TrimSpace(req.Role),
		Author:       author,
		Notes:        strings.TrimSpace(req.Notes),
		Geometry:     req.Geometry,
		CreatedAt:    &now,
		UpdatedAt:    &now,
		Source:       copvocab.AnnotationTripleSource,
	}
	metrics, err := copvocab.ValidateAnnotationGeometry(snap.Kind, snap.Geometry)
	if err != nil {
		return AnnotationResult{}, err
	}
	if err := snap.Validate(); err != nil {
		return AnnotationResult{}, err
	}
	entityID := snap.EntityID()
	if !copvocab.IsLocalAnnotationEntityID(s.org, s.platform, entityID) {
		return AnnotationResult{}, fmt.Errorf("copmcp: entity ID %q outside local annotation scope", entityID)
	}

	raw, err := json.Marshal(message.NewBaseMessage(snap.Schema(), snap, copvocab.AnnotationTripleSource))
	if err != nil {
		return AnnotationResult{}, fmt.Errorf("copmcp: marshal annotation message: %w", err)
	}
	pubCtx, cancel := context.WithTimeout(ctx, annotationOpTimeout)
	defer cancel()
	if err := s.publishBatch(pubCtx, copvocab.AnnotationUpsertSubject, [][]byte{raw}); err != nil {
		return AnnotationResult{}, fmt.Errorf("copmcp: publish annotation upsert: %w", err)
	}

	res := AnnotationResult{
		EntityID:  entityID,
		Kind:      snap.Kind,
		Title:     snap.Title,
		Role:      snap.Role,
		Author:    snap.Author,
		AnchorLat: metrics.AnchorLat,
		AnchorLon: metrics.AnchorLon,
		UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if metrics.HasRangeM {
		r := metrics.RangeM
		res.RangeM = &r
	}
	if metrics.HasBearing {
		b := metrics.BearingDeg
		res.BearingDeg = &b
	}
	return res, nil
}

// DeleteAnnotation executes an operator-only revision-fenced deletion scoped
// strictly to local `<org>.<platform>.situational.cop.annotation.*` entities.
func (s *Server) DeleteAnnotation(ctx context.Context, entityID string) (DeleteAnnotationResult, int, error) {
	trimmed := strings.TrimSpace(entityID)
	if !copvocab.IsLocalAnnotationEntityID(s.org, s.platform, trimmed) {
		return DeleteAnnotationResult{}, http.StatusForbidden, fmt.Errorf("copmcp: delete forbidden outside local cop.annotation scope (%q)", trimmed)
	}
	if s.mutations == nil {
		return DeleteAnnotationResult{}, http.StatusServiceUnavailable, errors.New("copmcp: annotation mutation client unavailable")
	}
	opCtx, cancel := context.WithTimeout(ctx, annotationOpTimeout)
	defer cancel()
	exact, err := s.mutations.ReadAuthoritative(opCtx, trimmed)
	if err != nil {
		var mutErr *projection.MutationError
		if errors.As(err, &mutErr) && mutErr.Kind == projection.MutationNotFound {
			return DeleteAnnotationResult{}, http.StatusNotFound, fmt.Errorf("copmcp: annotation %q not found", trimmed)
		}
		return DeleteAnnotationResult{}, http.StatusBadGateway, fmt.Errorf("copmcp: read annotation revision: %w", err)
	}
	if exact == nil || exact.KVRevision == 0 {
		return DeleteAnnotationResult{}, http.StatusNotFound, fmt.Errorf("copmcp: annotation %q not found", trimmed)
	}
	receipt, err := s.mutations.Delete(opCtx, projection.DeleteMutation{
		EntityID:         trimmed,
		ExpectedRevision: exact.KVRevision,
	})
	if err != nil {
		var mutErr *projection.MutationError
		if errors.As(err, &mutErr) && mutErr.Kind == projection.MutationNotFound {
			return DeleteAnnotationResult{}, http.StatusNotFound, fmt.Errorf("copmcp: annotation %q not found", trimmed)
		}
		return DeleteAnnotationResult{}, http.StatusConflict, fmt.Errorf("copmcp: delete annotation: %w", err)
	}
	return DeleteAnnotationResult{
		EntityID: trimmed,
		Deleted:  true,
		Revision: receipt.KVRevision,
	}, http.StatusOK, nil
}

// ServeCreateAnnotation handles same-origin POST /cop/annotations for operators.
func (s *Server) ServeCreateAnnotation(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	raw, ok := readBoundedBody(w, r, MaxAnnotationBodyBytes)
	if !ok {
		return
	}
	var req DrawAnnotationRequest
	if err := decodeStrictJSONObject(raw, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, err := s.CreateAnnotation(reqCtx, req, copvocab.AnnotationAuthorOperator)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_annotation", err.Error())
		return
	}
	writeJSONEnvelope(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": res,
	})
}

// ServeDeleteAnnotation handles same-origin DELETE /cop/annotations/{id} for operators.
func (s *Server) ServeDeleteAnnotation(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	rawID := strings.TrimPrefix(r.URL.Path, AnnotationsPrefixPath)
	if rawID == "" || strings.Contains(rawID, "/") {
		writeJSONError(w, http.StatusBadRequest, "invalid_entity_id", "annotation entity_id path segment is required")
		return
	}
	decodedID, err := url.PathUnescape(rawID)
	if err != nil || strings.TrimSpace(decodedID) == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid_entity_id", "malformed annotation entity_id")
		return
	}
	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, status, delErr := s.DeleteAnnotation(reqCtx, decodedID)
	if delErr != nil {
		code := "delete_failed"
		switch status {
		case http.StatusForbidden:
			code = "forbidden_entity_scope"
		case http.StatusNotFound:
			code = "not_found"
		case http.StatusConflict:
			code = "revision_conflict"
		}
		writeJSONError(w, status, code, delErr.Error())
		return
	}
	writeJSONEnvelope(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": res,
	})
}
