//go:build !darwin

package keyboard

import "fmt"

// ListenWithFeedback is unavailable until a native passive input backend is implemented
// for the current platform.
func ListenWithFeedback(trigger string, emit func(Event), feedback func()) (*Listener, error) {
	if !ValidTrigger(trigger) {
		return nil, ErrInvalidTrigger
	}
	if emit == nil {
		return nil, fmt.Errorf("keyboard: nil event callback")
	}
	return nil, ErrUnsupportedTrigger
}
