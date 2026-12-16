package main

import (
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/voicetools"
)

// Discovery may fulfill an explicit selection only while its tool and
// sequence are still current, and only after that exact discovery is Ready.
func TestExplicitInputSourceSelectionTracksDiscoveryAndCurrentTool(t *testing.T) {
	for _, state := range []voicetools.State{voicetools.Ready, voicetools.ReadError} {
		for _, initiallyCurrent := range []bool{false, true} {
			for _, keepSelected := range []bool{false, true} {
				name := string(state)
				if initiallyCurrent {
					name += "/already-current"
				} else {
					name += "/switch-current"
				}
				if keepSelected {
					name += "/retained"
				} else {
					name += "/superseded"
				}
				t.Run(name, func(t *testing.T) {
					tool := testInputSourceTool("voice-doubao")
					result := tool.snapshot
					result.State = state
					tool.snapshot = result
					other := &voiceTool{id: "voice-other", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
					current := other.id
					if initiallyCurrent {
						current = tool.id
					}
					controller := &fakeInputSourceController{current: "com.apple.keylayout.ABC"}
					s := &shell{voiceToolsState: voiceToolsState{
						tools: []*voiceTool{tool, other}, currentVoiceTool: current, inputSource: controller,
						toolPreferencesPath: filepath.Join(t.TempDir(), "tools.json"),
						toolPreferences:     toolPreferences{Version: 1, Enabled: []string{tool.id, other.id}, Current: current},
					}}
					release, queue := beginQueuedVoiceToolDiscovery(t, s, tool, result)
					if !tool.busy {
						t.Fatal("discovery did not mark tool busy")
					}
					if err := s.selectVoiceTool(tool); err != nil {
						t.Fatal(err)
					}
					if !keepSelected {
						if err := s.selectVoiceTool(other); err != nil {
							t.Fatal(err)
						}
					}
					close(release)
					awaitToolCallback(t, queue)()

					wantSelect := keepSelected && state == voicetools.Ready
					wantCurrent := tool.id
					if !keepSelected {
						wantCurrent = other.id
					}
					if s.currentVoiceTool != wantCurrent || s.pendingInputSource != nil {
						t.Fatalf("completion changed selection or retained intent: current=%q pending=%+v", s.currentVoiceTool, s.pendingInputSource)
					}
					if wantSelect {
						if controller.current != testDoubaoSourceID || len(controller.selectCalls) != 1 || controller.selectCalls[0] != testDoubaoSourceID {
							t.Fatalf("ready current selection was not applied once: %+v", controller)
						}
					} else if controller.current != "com.apple.keylayout.ABC" || controller.currentCalls != 0 || len(controller.selectCalls) != 0 {
						t.Fatalf("ineligible discovery changed input source: %+v", controller)
					}
				})
			}
		}
	}
}
