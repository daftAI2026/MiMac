package doubao

import (
	"context"
	"errors"
	"testing"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/runningapp"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func readyControlFixture(t *testing.T) (settingsCandidate, ControlSettings) {
	t.Helper()
	candidate := shortcutCandidate(t, map[string]any{
		"asrShortcutKeyCode": uint64(61), "asrShortcutModifierFlags": uint64(0), "asrShortcutKeyDisplay": "rightoption",
		"asrLongPressShortcutKeyCode": uint64(54), "asrLongPressShortcutModifierFlags": uint64(1048592), "asrLongPressShortcutKeyDisplay": "RightCommand",
	})
	return candidate, ControlSettings{
		VoiceShortcutEnabled: true, GlobalVoiceEnabled: false,
		SingleClick: ControlShortcutSettings{Configured: true, KeyCode: 61, ModifierFlags: 0},
		LongPress:   ControlShortcutSettings{Configured: true, KeyCode: 54, ModifierFlags: 1048592},
	}
}

func TestLiveControlSettingsMustMatchSupportedStoredShortcuts(t *testing.T) {
	candidate, settings := readyControlFixture(t)
	_, err := matchLiveControlSettings(candidate, settings)
	testutil.NoError(t, err)
	settings.LongPress.KeyCode = 53
	if _, err := matchLiveControlSettings(candidate, settings); !errors.Is(err, ErrControlSettingsChanged) {
		t.Fatalf("changed live shortcut accepted: %v", err)
	}
	if _, err := matchLiveControlSettings(settingsCandidate{}, ControlSettings{}); !errors.Is(err, ErrControlSettingsChanged) {
		t.Fatalf("no supported shortcuts accepted: %v", err)
	}
}

func TestControlReadinessDoesNotQueryAnUnlaunchedOrChangedTarget(t *testing.T) {
	for _, changed := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		deps := controlReadiness{
			checkIdentity: func() error { return nil },
			launch: func(context.Context) (int32, bool, error) {
				if changed {
					return 43, true, nil
				}
				cancel()
				return 42, false, nil
			},
			query: func(context.Context) (ControlSettings, error) {
				t.Fatal("query issued before target launch")
				return ControlSettings{}, nil
			},
		}
		err := new(PreparedControl).prepareControl(ctx, 42, deps)
		cancel()
		want := error(context.Canceled)
		if changed {
			want = runningapp.ErrReadFailed
		}
		if !errors.Is(err, want) {
			t.Fatalf("readiness = %v, want %v", err, want)
		}
	}
}

func TestControlReadinessRechecksGenerationAndPropagatesServiceFailure(t *testing.T) {
	candidate, settings := readyControlFixture(t)
	stale := errors.New("same PID now has different start time")
	for _, queryFails := range []bool{false, true} {
		checks := 0
		deps := controlReadiness{
			checkIdentity: func() error {
				checks++
				if checks == 3 {
					return stale
				}
				return nil
			},
			launch: func(context.Context) (int32, bool, error) { return 42, true, nil },
			query: func(ctx context.Context) (ControlSettings, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("query lacks deadline")
				}
				if queryFails {
					return ControlSettings{}, ErrControlSettingsNotReady
				}
				return settings, nil
			},
			shortcuts: func(context.Context) (settingsCandidate, error) {
				if queryFails {
					t.Fatal("configuration read after service failure")
				}
				return candidate, nil
			},
		}
		err := new(PreparedControl).prepareControl(context.Background(), 42, deps)
		want := stale
		if queryFails {
			want = ErrControlSettingsNotReady
		}
		if !errors.Is(err, want) {
			t.Fatalf("preparation failure = %v, want %v", err, want)
		}
	}
}

func TestControlReadinessSupportsTheExistingRequiredIMEContract(t *testing.T) {
	candidate, settings := readyControlFixture(t)
	err := new(PreparedControl).prepareControl(context.Background(), 42, controlReadiness{
		checkIdentity: func() error { return nil },
		launch:        func(context.Context) (int32, bool, error) { return 42, true, nil },
		query:         func(context.Context) (ControlSettings, error) { return settings, nil },
		shortcuts:     func(context.Context) (settingsCandidate, error) { return candidate, nil },
	})
	testutil.NoError(t, err, "globalVoiceEnabled=false incorrectly blocked current IME")
}

func TestControlReadinessCannotCompleteAfterCancellationDuringConfigRead(t *testing.T) {
	candidate, settings := readyControlFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := new(PreparedControl).prepareControl(ctx, 42, controlReadiness{
		checkIdentity: func() error { return nil }, launch: func(context.Context) (int32, bool, error) { return 42, true, nil }, query: func(context.Context) (ControlSettings, error) { return settings, nil },
		shortcuts: func(context.Context) (settingsCandidate, error) { cancel(); return candidate, nil },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled preparation completed: %v", err)
	}
}

func frozenControlPlan(t *testing.T, candidate settingsCandidate, index int) bridge.ActionPlan {
	t.Helper()
	a := normalizeAction(candidate, verifiedShortcutContracts[index])
	plan, err := voicetools.ResolveAction(voicetools.ActionRef{ToolID: "voice-doubao", ActionID: a.ID, CandidateRaw: a.Candidates[0].Raw}, 7, voicetools.Snapshot{State: voicetools.Ready, Actions: []voicetools.Action{a}})
	testutil.NoError(t, err)
	return plan
}

func prepareFixture(t *testing.T, c *PreparedControl, candidate settingsCandidate, settings ControlSettings) {
	t.Helper()
	testutil.NoError(t, c.prepareControl(context.Background(), 42, controlReadiness{
		checkIdentity: func() error { return nil },
		launch:        func(context.Context) (int32, bool, error) { return 42, true, nil },
		query:         func(context.Context) (ControlSettings, error) { return settings, nil },
		shortcuts:     func(context.Context) (settingsCandidate, error) { return candidate, nil },
	}))
}

func TestPreparedControlCannotAuthorizeAnotherAction(t *testing.T) {
	for missing, contract := range verifiedShortcutContracts {
		t.Run(contract.id, func(t *testing.T) {
			candidate, settings := readyControlFixture(t)
			frozen, other := frozenControlPlan(t, candidate, missing), frozenControlPlan(t, candidate, 1-missing)
			var c PreparedControl
			if err := c.CheckAction(frozen, 7); !errors.Is(err, ErrControlSettingsNotReady) {
				t.Fatalf("unprepared: %v", err)
			}
			prepareFixture(t, &c, candidate, settings)
			testutil.NoError(t, c.CheckAction(frozen, 7))
			delete(candidate.values, contract.prefix+"KeyCode")
			if missing == 1 {
				settings.LongPress = ControlShortcutSettings{}
			} else {
				settings.SingleClick = ControlShortcutSettings{}
			}
			prepareFixture(t, &c, candidate, settings)
			if err := c.CheckAction(frozen, 7); !errors.Is(err, ErrControlSettingsChanged) {
				t.Fatalf("other shortcut authorized %s: %v", contract.id, err)
			}
			testutil.NoError(t, c.CheckAction(other, 7))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := c.PrepareControl(ctx, voicetools.Locator{}, 42); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if err := c.CheckAction(other, 7); !errors.Is(err, ErrControlSettingsNotReady) {
				t.Fatalf("stale preparation: %v", err)
			}
		})
	}
}

func TestPreparedControlChecksWholeFrozenPlan(t *testing.T) {
	candidate, settings := readyControlFixture(t)
	var c PreparedControl
	prepareFixture(t, &c, candidate, settings)
	hold := frozenControlPlan(t, candidate, 1)
	for _, tc := range []struct {
		name   string
		change func(*bridge.ActionSpec)
	}{
		{"tool", func(s *bridge.ActionSpec) { s.ToolID = "other" }},
		{"id", func(s *bridge.ActionSpec) { s.ActionID = "asrShortcut" }},
		{"raw", func(s *bridge.ActionSpec) { s.CandidateRaw += " " }},
		{"release", func(s *bridge.ActionSpec) { s.ReleaseRequest = bridge.RequestNone }},
		{"scope", func(s *bridge.ActionSpec) { s.Scope = bridge.ActionApp }},
		{"revision", func(s *bridge.ActionSpec) { s.Revision++ }},
		{"trigger", func(s *bridge.ActionSpec) {
			s.Trigger = bridge.ActionTap
			s.Request = bridge.RequestToggle
			s.ReleaseRequest = bridge.RequestNone
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := hold.Spec()
			tc.change(&spec)
			plan, err := bridge.NewActionPlan(spec, hold.Keys()...)
			testutil.NoError(t, err)
			if err = c.CheckAction(plan, 7); !errors.Is(err, ErrControlSettingsChanged) {
				t.Fatalf("altered plan accepted: %v", err)
			}
		})
	}
	wrongKey, err := bridge.NewActionPlan(hold.Spec(), "RightOption")
	testutil.NoError(t, err)
	if err = c.CheckAction(wrongKey, 7); !errors.Is(err, ErrControlSettingsChanged) {
		t.Fatalf("different key accepted: %v", err)
	}
}
