//go:build !darwin

package textoutput

import "context"

type unsupportedNative struct{}

func WatchMarkedText(context.Context, func(string))                                 {}
func WatchDictationCommit(context.Context, func() bool, func(string), func(string)) {}

func WatchMarkedTextWithEligibility(ctx context.Context, onDraft func(string), onStatus func(MarkedTextWatchStatus), onEligibility func(bool)) {
	if onEligibility != nil {
		onEligibility(false)
	}
	WatchMarkedTextWithStatus(ctx, onDraft, onStatus)
}

func WatchDictationCommitWithEligibility(_ context.Context, _ func() bool, _ func(string), _ func(string), onEligibility func(bool)) {
	if onEligibility != nil {
		onEligibility(false)
	}
}

func WatchMarkedTextWithStatus(_ context.Context, _ func(string), onStatus func(MarkedTextWatchStatus)) {
	if onStatus != nil {
		onStatus(MarkedTextWatchUnavailable)
	}
}

func NewClipboardGuard(allowed, keep func() bool) *ClipboardGuard {
	return newClipboardGuard(nil, allowed, keep, nil, ErrClipboardUnavailable)
}

func copyClipboardGuard(*ClipboardGuard, string) error { return ErrClipboardUnavailable }

func defaultNative() native { return unsupportedNative{} }

func hasAccessibilityAccess() bool       { return false }
func requestAccessibilityAccess() bool   { return false }
func requestPostEventAccess() bool       { return false }
func frontmostProcessID() (int32, error) { return 0, ErrUnsupported }

func (unsupportedNative) checkFocus(snapshot) error         { return ErrUnsupported }
func (unsupportedNative) sameField(snapshot, snapshot) bool { return false }
func (unsupportedNative) capture(context.Context, captureRequest) (snapshot, error) {
	return snapshot{}, ErrUnsupported
}
func (unsupportedNative) insert(snapshot, string) error { return ErrUnsupported }
func (unsupportedNative) close(snapshot) error          { return nil }

func captureRelayPressAnchor(int32) relayPressAnchor { return nil }

func captureRelayEditor(int32) (relayEditor, bool) { return nil, false }

func captureRelayEditorDetailed(int32, bool) (relayEditor, bool, string, error) {
	return nil, false, "read_failed", ErrUnsupported
}
