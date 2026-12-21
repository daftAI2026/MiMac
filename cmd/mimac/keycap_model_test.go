package main

import "testing"

func TestKeyboardKeycapStyleChoices(t *testing.T) {
	got := keyboardKeycapStyleChoices()
	want := []keyboardKeycapStyleChoice{
		{ID: "minimal", Label: "极简"},
		{ID: "laptop", Label: "轻薄"},
		{ID: "lowprofile", Label: "矮轴"},
		{ID: "pbt", Label: "机械"},
	}
	if len(got) != len(want) {
		t.Fatalf("style choices = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("style choice %d = %#v, want %#v", i, got[i], want[i])
		}
	}
	if keyboardKeycapStyleFromID("unknown") != keyboardKeycapLowProfile {
		t.Fatal("unknown style did not fall back to the persisted default")
	}
}

func TestKeyboardKeycapProfilesKeepTheirMotionAndDepth(t *testing.T) {
	tests := []struct {
		name            string
		style           keyboardKeycapStyle
		pressed, reduce bool
		wantScale       float32
		wantSkirt       float32
		wantInset       float32
		wantDrop        float32
		wantTopRim      float32
	}{
		{name: "minimal", style: keyboardKeycapMinimal, pressed: true, wantScale: 0.95},
		{name: "minimal reduced", style: keyboardKeycapMinimal, pressed: true, reduce: true, wantScale: 1},
		{name: "slim", style: keyboardKeycapSlim, pressed: true, wantScale: 1, wantTopRim: 0.5},
		{name: "low profile", style: keyboardKeycapLowProfile, pressed: true, wantScale: 1, wantSkirt: 6, wantDrop: 4},
		{name: "low profile reduced", style: keyboardKeycapLowProfile, pressed: true, reduce: true, wantScale: 1, wantSkirt: 6},
		{name: "mechanical", style: keyboardKeycapMechanical, pressed: true, wantScale: 1, wantSkirt: 10, wantInset: 4, wantDrop: 6},
		{name: "mechanical reduced", style: keyboardKeycapMechanical, pressed: true, reduce: true, wantScale: 1, wantSkirt: 10, wantInset: 4},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := keyboardKeycapGeometry(tc.style, 64, tc.pressed, tc.reduce)
			if got.Scale != tc.wantScale || got.Skirt != tc.wantSkirt || got.FaceInset != tc.wantInset || got.Drop != tc.wantDrop || got.TopRim != tc.wantTopRim {
				t.Fatalf("geometry = %+v; want scale %.2f skirt %.2f inset %.2f drop %.2f rim %.2f", got, tc.wantScale, tc.wantSkirt, tc.wantInset, tc.wantDrop, tc.wantTopRim)
			}
			if got.FaceHeight != 64-tc.wantSkirt {
				t.Errorf("face height = %.2f, want %.2f", got.FaceHeight, 64-tc.wantSkirt)
			}
			if got.Pressed != tc.pressed {
				t.Errorf("pressed face tint = %t, want %t", got.Pressed, tc.pressed)
			}
		})
	}
}

func TestKeyboardKeycapGroupThresholdAndWrap(t *testing.T) {
	if got := keyboardKeycapGroupModeForWidth(208); got != keyboardKeycapGroupWide {
		t.Fatalf("208pt mode = %v, want wide", got)
	}
	if got := keyboardKeycapGroupModeForWidth(207.99); got != keyboardKeycapGroupCompact {
		t.Fatalf("207.99pt mode = %v, want compact", got)
	}
	if got := keyboardKeycapGroupModeForWidth(120); got != keyboardKeycapGroupCompact {
		t.Fatalf("120pt mode = %v, want compact", got)
	}
	if got := keyboardKeycapGroupModeForWidth(119.99); got != keyboardKeycapGroupVertical {
		t.Fatalf("119.99pt mode = %v, want vertical", got)
	}

	wide := keyboardKeycapLayout(208, []float32{72, 100})
	if len(wide.Rows) != 1 || wide.Rows[0].Width != 176 {
		t.Fatalf("wide two-key layout = %+v, want one 176pt row without a plus key", wide)
	}
	compact := keyboardKeycapLayout(120, []float32{44, 56})
	if len(compact.Rows) != 1 || compact.Rows[0].Width != 104 {
		t.Fatalf("compact two-key layout = %+v, want one 104pt row", compact)
	}
	narrow := keyboardKeycapLayout(90, []float32{44, 56})
	if len(narrow.Rows) != 2 {
		t.Fatalf("narrow layout rows = %+v, want stacked keys", narrow.Rows)
	}
	for i, row := range narrow.Rows {
		if row.Width > 90 {
			t.Errorf("row %d width %.2f exceeds available width 90", i, row.Width)
		}
	}
}

func TestKeyboardKeycapCapsKeepTriggerOrderAndLiveMask(t *testing.T) {
	caps := keyboardKeycapCaps("left_alt+space", 0b01)
	if len(caps) != 2 {
		t.Fatalf("caps = %+v, want two trigger members", caps)
	}
	if caps[0].Key != "left_alt" || !caps[0].Pressed || caps[0].Top != "⌥" || caps[0].Bottom != "左" {
		t.Errorf("first cap = %+v, want the pressed left Option key", caps[0])
	}
	if caps[1].Key != "space" || caps[1].Pressed || caps[1].Label != "空格" {
		t.Errorf("second cap = %+v, want an unpressed Space key", caps[1])
	}
	if got := keyboardKeycapAccessibleLabel("left_alt+space"); got == "" || got == "左⌥+空格" {
		t.Errorf("accessible label = %q, want a complete no-plus label", got)
	}
}

func TestKeyboardKeycapPreviewMatchesStageAspectRatio(t *testing.T) {
	wantRatio := keyboardKeycapReferenceW / keyboardKeycapReferenceH
	gotRatio := keyboardKeycapPreviewWidth / keyboardKeycapPreviewHeight
	if gotRatio != wantRatio {
		t.Fatalf("preview aspect ratio = %.4f (%.1fx%.1f), want %.4f (%.1fx%.1f)",
			gotRatio, keyboardKeycapPreviewWidth, keyboardKeycapPreviewHeight,
			wantRatio, keyboardKeycapReferenceW, keyboardKeycapReferenceH)
	}
}
