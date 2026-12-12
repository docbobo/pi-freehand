package freehandui

import "testing"

func TestHUDUpdatesFooterFigures(t *testing.T) {
	u := newUIState()
	u.applyHUD(map[string]any{"cost": 1.25, "last": 50000.0, "estimate": 55000.0})
	if u.cost != 1.25 {
		t.Errorf("cost = %v, want 1.25", u.cost)
	}
	if u.lastContextTokens == nil || *u.lastContextTokens != 50000 {
		t.Errorf("last = %v, want 50000", u.lastContextTokens)
	}
	if u.contextEst == nil || *u.contextEst != 55000 {
		t.Errorf("estimate = %v, want 55000", u.contextEst)
	}

	// A later snapshot without an estimate clears the approximate figure
	// instead of leaving the last edit's number in place.
	u.applyHUD(map[string]any{"cost": 1.5, "last": 60000.0})
	if u.contextEst != nil {
		t.Errorf("estimate = %v after a snapshot without one, want nil", u.contextEst)
	}
	if u.lastContextTokens == nil || *u.lastContextTokens != 60000 {
		t.Errorf("last = %v, want 60000", u.lastContextTokens)
	}
}
