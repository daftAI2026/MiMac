// [INPUT] Explicit keyboard intent and saved input method voice actions.
// [OUTPUT] Shared overlap checks for keyboard admission and settings feedback.
// [POS] Read-only shortcut discovery and trigger comparison.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/voicetools"
)

const shortcutFreshness = 5 * time.Second

type keyboardConflictState struct {
	revision         uint64
	trigger, message string
	checked          time.Time
	cancel           context.CancelFunc
}

type shortcutReader struct {
	name     string
	discover func(context.Context, voicetools.Locator) voicetools.Snapshot
}

func (s *shell) checkMappingConflicts() {
	if s.page == pageMappings && s.mappingProfile().ID == keyboard.ProfileID {
		s.refreshKeyboardConflicts()
	}
}

func (s *shell) refreshKeyboardConflicts() {
	k, state := s.keyboardSettings(), &s.conflicts
	if k.Intent == inputIntentOff || s.closing {
		if state.cancel != nil {
			state.cancel()
		}
		*state = keyboardConflictState{revision: state.revision + 1}
		return
	}
	if s.toolLocator.Home == "" || state.trigger == k.Trigger && (state.cancel != nil || time.Since(state.checked) < shortcutFreshness) {
		return
	}
	if state.cancel != nil {
		state.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	revision := state.revision + 1
	*state = keyboardConflictState{revision: revision, trigger: k.Trigger, cancel: cancel}
	locator := s.toolLocator
	var readers []shortcutReader
	for _, t := range s.tools {
		if t != nil && t.kind == voiceInputMethod && t.discover != nil {
			read := t.discover
			if !t.busy && t.snapshot.State == voicetools.Ready && time.Since(t.discoveredAt) < shortcutFreshness {
				snapshot := t.snapshot
				read = func(context.Context, voicetools.Locator) voicetools.Snapshot { return snapshot }
			}
			readers = append(readers, shortcutReader{t.name, read})
		}
	}
	go func() {
		defer cancel()
		message := keyboardConflict(ctx, locator, k.Trigger, readers)
		if ctx.Err() != nil {
			return
		}
		mygo.RunOnMain(func() {
			if s.closing || state.revision != revision || s.keyboardSettings().Trigger != k.Trigger || s.keyboardSettings().Intent == inputIntentOff {
				return
			}
			state.cancel, state.checked, state.message = nil, time.Now(), message
			s.invalidateDeviceView()
		})
	}()
}

func keyboardConflict(ctx context.Context, locator voicetools.Locator, trigger string, readers []shortcutReader) string {
	for _, r := range readers {
		if ctx.Err() != nil {
			return ""
		}
		snapshot := r.discover(ctx, locator)
		if snapshot.State != voicetools.Ready || snapshot.AppPath == "" {
			continue
		}
		for _, a := range snapshot.Actions {
			if a.Disabled {
				continue
			}
			if shortcutOverlaps(trigger, a) {
				return r.name + "的语音快捷键与" + keyboard.Label(trigger, runtime.GOOS) + "重叠，建议更换触发键"
			}
		}
	}
	return ""
}

func shortcutOverlaps(trigger string, a voicetools.Action) bool {
	if saved := a.Saved; saved != nil && keyboard.Overlaps(trigger, saved.Codes, saved.Flags) {
		return true
	}
	for _, c := range a.Candidates {
		if c.Shortcut != "" && keyboard.NamedOverlap(trigger, c.Shortcut) {
			return true
		}
	}
	return false
}

func (s *shell) keyboardConflictHint(c *ui.Context, a appearance) {
	k := s.keyboardSettings()
	message := ""
	if k.Trigger == s.conflicts.trigger {
		message = s.conflicts.message
	}
	if t := s.selectedVoiceTool(); voiceToolUsesNativeMarkedText(t) {
		if blocked := s.keyboardIMEBlocked(t); blocked != "" {
			message = blocked
		} else if plan, err := s.keyboardIMEAction(); err == nil && k.Gesture != keyboard.Hold && plan.Spec().Trigger == bridge.ActionHold {
			message = t.name + "当前仅支持按住说话"
		}
	}
	if k.Intent != inputIntentOff && message != "" {
		ui.Text(c, message).FillWidth().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
	}
}
