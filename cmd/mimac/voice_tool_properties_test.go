package main

import (
	"slices"
	"testing"

	"mimac.local/mimac/internal/voicetools"
)

func TestBuiltInVoiceToolLookupUsesRegisteredIdentity(t *testing.T) {
	tools := builtInVoiceTools()
	s := &shell{voiceToolsState: voiceToolsState{tools: tools}}
	seen := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if seen[tool.id] {
			t.Fatalf("duplicate built-in voice tool ID %q", tool.id)
		}
		seen[tool.id] = true
		if got := s.voiceToolByID(tool.id); got != tool {
			t.Fatalf("lookup %q = %p, want manifest tool %p", tool.id, got, tool)
		}
		s.currentVoiceTool = tool.id
		if got := s.selectedVoiceTool(); got != tool {
			t.Fatalf("selected %q = %p, want manifest tool %p", tool.id, got, tool)
		}
	}
	s.currentVoiceTool = "missing"
	if got := s.selectedVoiceTool(); got != nil {
		t.Fatalf("missing selection = %p, want nil", got)
	}
}

func TestRestoreVoiceToolsPreservesHiddenCurrentForEveryEnabledSubset(t *testing.T) {
	tools := builtInVoiceTools()
	var hidden *voiceTool
	var selectable []*voiceTool
	for _, tool := range tools {
		if !tool.releaseReady {
			hidden = tool
			continue
		}
		selectable = append(selectable, tool)
	}
	if hidden == nil {
		t.Fatal("fixture requires a build-hidden voice tool")
	}

	for _, development := range []bool{false, true} {
		for mask := 0; mask < 1<<len(selectable); mask++ {
			enabled := []string{hidden.id}
			for index, tool := range selectable {
				if mask&(1<<index) != 0 {
					enabled = append(enabled, tool.id)
				}
			}
			preferences := toolPreferences{Version: 1, Enabled: enabled, Current: hidden.id}
			if !validToolPreferences(preferences) {
				t.Fatalf("generated invalid preferences: %+v", preferences)
			}
			originalEnabled := slices.Clone(preferences.Enabled)
			s := &shell{development: development, voiceToolsState: voiceToolsState{tools: tools}}
			var started []string
			if failed := s.restoreVoiceTools(preferences, func(id string) error {
				started = append(started, id)
				return nil
			}); failed {
				t.Fatalf("development=%t mask=%b: unexpectedly failed", development, mask)
			}

			wantCurrent := hidden.id
			if !development {
				wantCurrent = ""
			}
			if s.currentVoiceTool != wantCurrent {
				t.Fatalf("development=%t mask=%b: runtime Current=%q, want %q", development, mask, s.currentVoiceTool, wantCurrent)
			}
			var wantStarted []string
			for _, tool := range tools {
				if !s.voicePluginVisible(tool) || !slices.Contains(enabled, tool.id) {
					continue
				}
				wantStarted = append(wantStarted, tool.id)
			}
			if !slices.Equal(started, wantStarted) {
				t.Fatalf("development=%t mask=%b: started=%v, want %v", development, mask, started, wantStarted)
			}
			if preferences.Current != hidden.id || !slices.Equal(preferences.Enabled, originalEnabled) {
				t.Fatalf("development=%t mask=%b: restore mutated persisted preferences: %+v", development, mask, preferences)
			}
		}
	}
}

func TestVoiceToolDiscoveryIconAndInputSourceShareReadyBoundary(t *testing.T) {
	var fallback []byte
	for _, tool := range builtInVoiceTools() {
		if tool.id == "voice-doubao" {
			fallback = tool.fallbackIconPNG
			break
		}
	}
	for _, test := range []struct {
		name  string
		state voicetools.State
	}{
		{name: "ready", state: voicetools.Ready},
		{name: "read-error", state: voicetools.ReadError},
		{name: "not-installed", state: voicetools.NotFound},
		{name: "ambiguous", state: voicetools.Ambiguous},
		{name: "unsupported", state: voicetools.Unsupported},
	} {
		for _, busy := range []bool{false, true} {
			busyName := "idle"
			if busy {
				busyName = "busy"
			}
			wantSelect := test.state == voicetools.Ready && !busy
			t.Run(test.name+"/"+busyName, func(t *testing.T) {
				tool := testInputSourceTool("voice-doubao")
				tool.busy, tool.snapshot.State, tool.fallbackIconPNG = busy, test.state, fallback
				controller := &fakeInputSourceController{current: "com.apple.keylayout.ABC"}
				s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, inputSource: controller}}
				icon := s.voiceToolIcon(tool)
				if icon == nil {
					t.Fatal("embedded icon missing during discovery")
				}
				if err := s.ensureVoiceInputSource(tool); err != nil {
					t.Fatal(err)
				}
				if wantSelect {
					if err := s.ensureVoiceInputSource(tool); err != nil {
						t.Fatal(err)
					}
					if controller.current != testDoubaoSourceID || controller.currentCalls != 3 || !slices.Equal(controller.selectCalls, []string{testDoubaoSourceID}) {
						t.Fatalf("ready discovery did not select/read back once: %+v", controller)
					}
				} else if controller.currentCalls != 0 || len(controller.selectCalls) != 0 {
					t.Fatalf("unready discovery touched input source: %+v", controller)
				}
				if s.voiceToolIcon(tool) != icon || s.voiceToolIcons[tool.id].cancel != nil {
					t.Fatal("discovery or source selection replaced the cached fallback artwork")
				}
			})
		}
	}
}

// A source belongs to an action, even when only the last shortcut works.
// Duplicate raw IDs are ambiguous. A different valid action may veto it.
func TestInputSourceCandidateSets(t *testing.T) {
	for mask := range 256 {
		for _, conflict := range []bool{false, true} {
			tool := testInputSourceTool("voice-doubao")
			a := tool.snapshot.Actions[0]
			a.Candidates = nil
			valid := false
			for i := range 4 {
				state := mask >> (2 * i) & 3
				c := voicetools.Candidate{Raw: string(rune('a' + i)), Shortcut: "Control+Space", Supported: state != 0}
				if state == 1 {
					c.Shortcut = ""
				}
				if state == 2 {
					a.Candidates = append(a.Candidates, c)
				}
				if state == 3 {
					valid = true
				}
				a.Candidates = append(a.Candidates, c)
			}
			other := tool.snapshot.Actions[0]
			other.ID = "conflicting"
			tool.snapshot.Actions = []voicetools.Action{a}
			if conflict {
				tool.snapshot.Actions = append(tool.snapshot.Actions, other)
			}
			source, ok := requiredInputSourceForSelection(tool)
			if ok != (valid && !conflict) || (source == testDoubaoSourceID) != ok {
				t.Fatalf("mask=%x conflict=%t got %q %v", mask, conflict, source, ok)
			}
		}
	}
}
