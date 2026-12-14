// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import "testing"

// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func TestServiceStatusSnapshot(t *testing.T) {
	var nilSvc *Service
	if got := nilSvc.StatusSnapshot(); got.Enabled || got.Status != "unconfigured" {
		t.Fatalf("nil.StatusSnapshot() = %+v, want unconfigured", got)
	}
	disabledSvc, err := NewService(ServiceOptions{Config: Config{Enabled: false}})
	if err != nil {
		t.Fatalf("NewService(disabled): %v", err)
	}
	if got := disabledSvc.StatusSnapshot(); got.Enabled || got.Status != "unconfigured" {
		t.Fatalf("disabled.StatusSnapshot() = %+v, want unconfigured", got)
	}
	enabledSvc := &Service{
		cfg: ResolvedConfig{
			Enabled:    true,
			ServerSlug: "lab-tak",
		},
	}
	if got := enabledSvc.StatusSnapshot(); !got.Enabled || got.Status != "offline" || got.Network != "tak:lab-tak" {
		t.Fatalf("disconnected StatusSnapshot() = %+v, want offline", got)
	}
	enabledSvc.connected.Store(true)
	enabledSvc.contactsActive.Store(3)
	if got := enabledSvc.StatusSnapshot(); !got.Enabled || !got.Connected || got.Status != "live" || got.ContactsActive != 3 {
		t.Fatalf("connected StatusSnapshot() = %+v, want live with 3 contacts", got)
	}
}
