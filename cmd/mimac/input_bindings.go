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
	"sort"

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
	Intent inputBindingIntent `json:"intent"`
	Source json.RawMessage    `json:"source,omitempty"`
	Rules  []inputBindingRule `json:"rules,omitempty"`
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
	for profileID, device := range next.Devices {
		device.Rules = nil
		next.Devices[profileID] = device
	}
	for profileID, buttons := range profile.Profiles {
		device, exists := next.Devices[profileID]
		if !exists {
			device.Intent = inputIntentOff
		}
		for trigger, shortcut := range buttons {
			kind := "keys.send"
			if shortcut == "" {
				kind = "mapping.empty"
			}
			device.Rules = append(device.Rules, inputBindingRule{
				Trigger: trigger, Gesture: "press",
				Action: inputBindingAction{Kind: kind, Shortcut: shortcut},
			})
		}
		next.Devices[profileID] = device
	}
	for profileID, actions := range profile.ToolActions {
		device, exists := next.Devices[profileID]
		if !exists {
			device.Intent = inputIntentOff
		}
		for trigger, action := range actions {
			actionCopy := action
			device.Rules = append(device.Rules, inputBindingRule{
				Trigger: trigger, Gesture: "press",
				Action: inputBindingAction{Kind: "tool.invoke", ToolAction: &actionCopy},
			})
		}
		next.Devices[profileID] = device
	}
	for profileID, device := range next.Devices {
		sort.Slice(device.Rules, func(i, j int) bool { return device.Rules[i].Trigger < device.Rules[j].Trigger })
		next.Devices[profileID] = device
	}
	return next, nil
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
