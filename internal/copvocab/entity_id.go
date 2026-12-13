// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copvocab

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	semtypes "github.com/c360studio/semengine/pkg/types"
)

const (
	contactSystemSegment = "situational"
	contactDomainSegment = "cop"
	contactTypeSegment   = "contact"

	maxProviderSlugBytes = 32
	hashHexBytes         = 16 // 8 bytes (64 bits) of SHA-256 hex
)

// NormalizeProviderSlug sanitizes a raw provider name into a lowercase ASCII
// slug (`[a-z0-9][a-z0-9-]*`, <= 32 bytes) suitable for deterministic entity IDs.
func NormalizeProviderSlug(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("copvocab: empty provider slug")
	}
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if isAlphaNum {
			b.WriteByte(ch)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > maxProviderSlugBytes {
		slug = strings.TrimRight(slug[:maxProviderSlugBytes], "-")
	}
	if slug == "" {
		return "", fmt.Errorf("copvocab: provider slug %q has no alphanumeric characters", raw)
	}
	return slug, nil
}

// ContactEntityID constructs and validates a deterministic local-authority 6-part
// SemEngine ADR-102/104 entity ID `<org>.<platform>.situational.cop.contact.<slug>`
// (<= 256 bytes) from local org/platform and foreign (provider, externalID).
//
// Upstream UIDs are hashed with a NUL separator (`<normProvider>\x00<externalID>`)
// into `<normProvider>-<16-hex-sha256>` so arbitrary foreign URNs, UUIDs, dots,
// slashes, Unicode, or overlong identifiers never violate SemEngine's 6-part
// syntax or trigger `authority_foreign` rejections.
func ContactEntityID(org, platform, provider, externalID string) (string, error) {
	if org == "" || strings.Contains(org, ".") {
		return "", fmt.Errorf("copvocab: invalid org segment %q", org)
	}
	if platform == "" || strings.Contains(platform, ".") {
		return "", fmt.Errorf("copvocab: invalid platform segment %q", platform)
	}
	normProvider, err := NormalizeProviderSlug(provider)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(externalID) == "" {
		return "", fmt.Errorf("copvocab: empty external ID")
	}

	h := sha256.New()
	_, _ = h.Write([]byte(normProvider))
	_, _ = h.Write([]byte{0x00})
	_, _ = h.Write([]byte(externalID))
	sum := h.Sum(nil)
	instance := normProvider + "-" + hex.EncodeToString(sum[:hashHexBytes/2])

	entityID := org + "." + platform + "." + contactSystemSegment + "." + contactDomainSegment + "." + contactTypeSegment + "." + instance
	if len(entityID) > semtypes.MaxEntityIDBytes {
		return "", fmt.Errorf("copvocab: entity ID length %d exceeds %d bytes", len(entityID), semtypes.MaxEntityIDBytes)
	}
	if _, err := semtypes.ParseEntityID(entityID); err != nil {
		return "", fmt.Errorf("copvocab: invalid entity ID %q: %w", entityID, err)
	}
	return entityID, nil
}
