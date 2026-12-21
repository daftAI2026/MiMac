// [INPUT] Saved bindings, keyboard settings and the active input inventory.
// [OUTPUT] Validated device rules and runtime refresh after a successful commit.
// [POS] Host binding store.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/voicetools"
)

const (
	inputBindingsVersion = 1
	inputBindingsLimit   = 256 * 1024
)

type inputBindingIntent string

const (
	inputIntentAuto inputBindingIntent = "auto"
	inputIntentOn   inputBindingIntent = "on"
	inputIntentOff  inputBindingIntent = "off"
)

type inputBindingAction struct {
	Kind       string                `json:"kind"`
	Shortcut   string                `json:"shortcut,omitempty"`
	ToolAction *voicetools.ActionRef `json:"tool_action,omitempty"`
}

type inputBindingRule struct {
	Trigger string             `json:"trigger"`
	Gesture string             `json:"gesture"`
	Action  inputBindingAction `json:"action"`
}

type inputDeviceBinding struct {
	KeycapStyle string             `json:"keycap_style,omitempty"`
	Intent      inputBindingIntent `json:"intent"`
	Source      json.RawMessage    `json:"source,omitempty"`
	Rules       []inputBindingRule `json:"rules,omitempty"`
}

type inputBindings struct {
	Version  int                           `json:"version"`
	Revision uint64                        `json:"revision"`
	Devices  map[string]inputDeviceBinding `json:"devices"`
}

func emptyInputBindings() inputBindings {
	return inputBindings{Version: inputBindingsVersion, Devices: make(map[string]inputDeviceBinding)}
}

func (value inputBindings) validate() error {
	if value.Version != inputBindingsVersion || value.Devices == nil {
		return errors.New("unsupported input bindings file")
	}
	for profileID, device := range value.Devices {
		if !validMappingID(profileID) {
			return fmt.Errorf("invalid input profile ID %q", profileID)
		}
		switch device.Intent {
		case inputIntentAuto, inputIntentOn, inputIntentOff:
		default:
			return fmt.Errorf("invalid input intent for profile %q", profileID)
		}
		if len(device.Source) != 0 {
			trimmed := bytes.TrimSpace(device.Source)
			if !json.Valid(trimmed) || bytes.Equal(trimmed, []byte("null")) {
				return fmt.Errorf("invalid input source for profile %q", profileID)
			}
		}
		if profileID == keyboard.ProfileID {
			if err := device.validateKeyboard(); err != nil {
				return err
			}
			continue
		}
		if device.KeycapStyle != "" {
			return errors.New("unexpected keycap style")
		}
		seen := make(map[string]struct{}, len(device.Rules))
		for _, rule := range device.Rules {
			if !validMappingID(rule.Trigger) || rule.Gesture != "press" {
				return fmt.Errorf("invalid input trigger or gesture for profile %q", profileID)
			}
			if _, exists := seen[rule.Trigger]; exists {
				return fmt.Errorf("duplicate input trigger %q for profile %q", rule.Trigger, profileID)
			}
			seen[rule.Trigger] = struct{}{}
			switch rule.Action.Kind {
			case "mapping.empty":
				if rule.Action.Shortcut != "" || rule.Action.ToolAction != nil {
					return fmt.Errorf("invalid empty action for %s/%s", profileID, rule.Trigger)
				}
			case "keys.send":
				if rule.Action.Shortcut == "" || rule.Action.ToolAction != nil {
					return fmt.Errorf("invalid shortcut action for %s/%s", profileID, rule.Trigger)
				}
				if _, err := keyoutput.ParseShortcut(rule.Action.Shortcut); err != nil {
					return fmt.Errorf("%s/%s: %w", profileID, rule.Trigger, err)
				}
			case "tool.invoke":
				if rule.Action.ToolAction == nil || rule.Action.Shortcut != "" {
					return fmt.Errorf("invalid tool action for %s/%s", profileID, rule.Trigger)
				}
				if err := rule.Action.ToolAction.Validate(); err != nil {
					return fmt.Errorf("%s/%s: %w", profileID, rule.Trigger, err)
				}
			default:
				return fmt.Errorf("unsupported input action %q", rule.Action.Kind)
			}
		}
	}
	return nil
}

func (value inputBindings) mappingProfile() (mappingProfile, error) {
	if err := value.validate(); err != nil {
		return mappingProfile{}, err
	}
	profile := emptyProfile()
	for profileID, device := range value.Devices {
		buttons := make(map[string]string)
		var actions map[string]voicetools.ActionRef
		for _, rule := range device.Rules {
			switch rule.Action.Kind {
			case "mapping.empty":
				buttons[rule.Trigger] = ""
			case "keys.send":
				buttons[rule.Trigger] = rule.Action.Shortcut
			case "tool.invoke":
				if actions == nil {
					actions = make(map[string]voicetools.ActionRef)
				}
				actions[rule.Trigger] = *rule.Action.ToolAction
			}
		}
		profile.Profiles[profileID] = buttons
		if len(actions) != 0 {
			if profile.ToolActions == nil {
				profile.ToolActions = make(map[string]map[string]voicetools.ActionRef)
			}
			profile.ToolActions[profileID] = actions
		}
	}
	return profile, profile.validate()
}

func (value inputBindings) withMappingProfile(profile mappingProfile) (inputBindings, error) {
	if err := value.validate(); err != nil {
		return inputBindings{}, err
	}
	if err := profile.validate(); err != nil {
		return inputBindings{}, err
	}
	next := value
	next.Devices = maps.Clone(value.Devices)
	// The legacy editor owns only the press entries present in its projection.
	for id := range profile.Profiles {
		if _, ok := next.Devices[id]; !ok {
			next.Devices[id] = inputDeviceBinding{Intent: inputIntentOff}
		}
	}
	for id, buttons := range profile.Profiles {
		for trigger, shortcut := range buttons {
			kind := "keys.send"
			if shortcut == "" {
				kind = "mapping.empty"
			}
			next.putPress(id, trigger, inputBindingAction{Kind: kind, Shortcut: shortcut})
		}
	}
	for id, actions := range profile.ToolActions {
		for trigger, action := range actions {
			next.putPress(id, trigger, inputBindingAction{Kind: "tool.invoke", ToolAction: &action})
		}
	}
	return next, next.validate()
}

func (v inputBindings) putPress(id, trigger string, action inputBindingAction) {
	d, exists := v.Devices[id]
	if !exists {
		d.Intent = inputIntentOff
	}
	rule := inputBindingRule{Trigger: trigger, Gesture: "press", Action: action}
	index := slices.IndexFunc(d.Rules, func(r inputBindingRule) bool { return r.Trigger == trigger && r.Gesture == "press" })
	if index < 0 {
		d.Rules = append(slices.Clip(d.Rules), rule)
	} else {
		old := d.Rules[index].Action
		if old == action || old.ToolAction != nil && action.ToolAction != nil && *old.ToolAction == *action.ToolAction {
			return
		}
		d.Rules = slices.Clone(d.Rules)
		d.Rules[index] = rule
	}
	v.Devices[id] = d
}

// Source is "auto" or a literal hardware UID. Missing fields inherit safe defaults.
func (d inputDeviceBinding) validateKeyboard() error {
	switch d.KeycapStyle {
	case "", "minimal", "laptop", keyboard.DefaultStyle, "pbt":
	default:
		return errors.New("invalid keyboard style")
	}
	if len(d.Source) > 0 {
		var uid string
		if json.Unmarshal(d.Source, &uid) != nil || !validMappingID(uid) || strings.TrimSpace(uid) != uid {
			return errors.New("invalid microphone selection")
		}
	}
	if len(d.Rules) > 1 {
		return errors.New("only one keyboard voice trigger is supported")
	}
	for _, r := range d.Rules {
		if !keyboard.ValidTrigger(r.Trigger) || r.Action != (inputBindingAction{Kind: "voice.dictate"}) {
			return errors.New("invalid keyboard voice rule")
		}
		switch r.Gesture {
		case keyboard.Hold, keyboard.HoldOrTapLock, keyboard.DoubleTapLock:
		default:
			return errors.New("invalid keyboard gesture")
		}
	}
	return nil
}

type keyboardSettings struct {
	Intent                                inputBindingIntent
	Trigger, Gesture, Source, KeycapStyle string
}

func (s *shell) keyboardSettings() keyboardSettings {
	d := s.bindings.Devices[keyboard.ProfileID]
	k := keyboardSettings{Intent: d.Intent, Trigger: keyboard.DefaultTrigger, Gesture: keyboard.Hold, Source: "auto", KeycapStyle: d.KeycapStyle}
	if k.Intent == "" || s.mappingLoadFailed {
		k.Intent = inputIntentOff
	}
	if k.KeycapStyle == "" {
		k.KeycapStyle = keyboard.DefaultStyle
	}
	if len(d.Source) > 0 {
		_ = json.Unmarshal(d.Source, &k.Source)
	}
	if len(d.Rules) > 0 {
		k.Trigger, k.Gesture = d.Rules[0].Trigger, d.Rules[0].Gesture
	}
	return k
}

func (s *shell) saveKeyboardSettings(k keyboardSettings) error {
	if s.mappingLoadFailed || s.bindings.Devices == nil {
		return errors.New("input bindings are unavailable")
	}
	previous := s.keyboardSettings()
	previous.KeycapStyle = k.KeycapStyle
	runtimeChanged := previous != k
	if runtimeChanged && k.Intent != inputIntentOff && !s.mappingChangeAllowed() {
		return errors.New("请先结束当前操作")
	}
	source, err := json.Marshal(k.Source)
	if err != nil {
		return err
	}
	next := s.bindings
	next.Devices = maps.Clone(next.Devices)
	next.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: k.Intent, KeycapStyle: k.KeycapStyle, Source: source, Rules: []inputBindingRule{{Trigger: k.Trigger, Gesture: k.Gesture, Action: inputBindingAction{Kind: "voice.dictate"}}}}
	if err := s.commitInputBindings(next); err != nil {
		return err
	}
	if previous.Trigger != k.Trigger || previous.Intent != k.Intent {
		s.refreshKeyboardConflicts()
	}
	if runtimeChanged && s.plugins != nil {
		// Bridge the asynchronous inventory read only for a live reconfiguration.
		// Only the display uses this snapshot. Capture resolves the policy afresh.
		active := s.plugins.Active(keyboard.ProfileID)
		devices := s.keyboardInput.microphones
		if s.settingsModalID == keyboardSettingsModalID && !s.keyboardModal.loading && !s.keyboardModal.microphoneErr {
			devices = s.keyboardModal.microphones
		}
		if err := s.stopKeyboard(); err != nil {
			return err
		}
		s.refreshRemotePermissions()
		if active && devices != nil && s.plugins.Active(keyboard.ProfileID) {
			s.keyboardInput.selectMicrophone(k.Source, devices, nil)
		}
	}
	return nil
}

func projectInputBindings(profile mappingProfile, manuallyDisabled, legacyUser bool, profileIDs []string) (inputBindings, error) {
	value := emptyInputBindings()
	for _, id := range profileIDs {
		value.Devices[id] = inputDeviceBinding{Intent: inputIntentOff}
	}
	intent := inputIntentOff
	if legacyUser && !manuallyDisabled {
		intent = inputIntentAuto
	}
	value.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: intent}
	return value.withMappingProfile(profile)
}

// loadInputBindings projects legacy input only when the unified file is
// absent. Invalid and future files stay in place and block fallback.
func loadInputBindings(path, legacyPath, preferencesPath string, manuallyDisabled, preferencesFailed bool, profileIDs []string) (inputBindings, mappingProfile, error) {
	value, err := readInputBindings(path)
	if err == nil {
		if _, exists := value.Devices[keyboard.ProfileID]; !exists {
			value.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOff}
		}
		profile, err := value.mappingProfile()
		return value, profile, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return inputBindings{}, mappingProfile{}, err
	}
	legacy, err := readProfile(legacyPath)
	if err != nil {
		return inputBindings{}, mappingProfile{}, err
	}
	legacyUser := !firstRunSettingsRequired(false, legacyPath, preferencesPath)
	value, err = projectInputBindings(legacy, manuallyDisabled || preferencesFailed, legacyUser, profileIDs)
	return value, legacy, err
}

func readInputBindings(path string) (inputBindings, error) {
	file, err := os.Open(path)
	if err != nil {
		return inputBindings{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > inputBindingsLimit {
		return inputBindings{}, errors.New("invalid input bindings file")
	}
	data, err := io.ReadAll(io.LimitReader(file, inputBindingsLimit+1))
	if err != nil || len(data) > inputBindingsLimit {
		return inputBindings{}, errors.New("input bindings file too large")
	}
	var value inputBindings
	// Reject duplicate members, unknown fields and trailing documents.
	if err := jsonv2.Unmarshal(data, &value, jsonv2.RejectUnknownMembers(true)); err != nil {
		return inputBindings{}, err
	}
	if value.Revision == 0 {
		return inputBindings{}, errors.New("missing input bindings revision")
	}
	return value, value.validate()
}

func saveInputBindings(path string, expectedRevision uint64, value inputBindings) error {
	if value.Revision == 0 || value.Revision != expectedRevision+1 {
		return errors.New("input bindings revision did not advance")
	}
	if err := value.validate(); err != nil {
		return err
	}
	current, err := readInputBindings(path)
	if errors.Is(err, os.ErrNotExist) {
		if expectedRevision != 0 {
			return errors.New("input bindings revision changed")
		}
	} else if err != nil {
		return err
	} else if current.Revision != expectedRevision {
		return errors.New("input bindings revision changed")
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if len(data)+1 > inputBindingsLimit {
		return errors.New("input bindings file too large")
	}
	return writeAtomicFile(path, ".input-bindings-*", func(file *os.File) error {
		_, err := file.Write(append(data, '\n'))
		return err
	})
}

func (s *shell) commitInputBindings(next inputBindings) error {
	if s.mappingLoadFailed || s.inputBindingsPath == "" {
		return errors.New("input bindings are unavailable")
	}
	next.Revision = s.bindings.Revision + 1
	if err := saveInputBindings(s.inputBindingsPath, s.bindings.Revision, next); err != nil {
		return err
	}
	s.bindings = next
	return nil
}

func (s *shell) persistInputBindingsProfile(profile mappingProfile) error {
	next, err := s.bindings.withMappingProfile(profile)
	if err != nil {
		return err
	}
	return s.commitInputBindings(next)
}

func (s *shell) persistInputIntent(profileID string, intent inputBindingIntent) error {
	next := s.bindings
	if next.Devices == nil || s.mappingLoadFailed {
		return errors.New("input bindings are unavailable")
	}
	device := next.Devices[profileID]
	if device.Intent == intent && next.Revision != 0 {
		return nil
	}
	next.Devices = maps.Clone(next.Devices)
	device.Intent = intent
	next.Devices[profileID] = device
	return s.commitInputBindings(next)
}

func (s *shell) remoteIntentAllowsStart() bool {
	intent := s.bindings.Devices[legacyXiaomiProfileID].Intent
	return !s.mappingLoadFailed && (intent == inputIntentAuto || intent == inputIntentOn)
}
