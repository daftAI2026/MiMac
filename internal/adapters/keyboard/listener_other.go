//go:build !darwin

// [INPUT] Logical triggers on unsupported platforms.
// [OUTPUT] Validation and a closed listener path.
// [POS] Non-macOS keyboard adapter.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import "fmt"

// ListenWithFeedback is unavailable until a native selective input backend is implemented
// for the current platform.
func ListenWithFeedback(trigger string, emit func(Event), feedback func(), paused bool) (*Listener, error) {
	if !ValidTrigger(trigger) {
		return nil, ErrInvalidTrigger
	}
	if emit == nil {
		return nil, fmt.Errorf("keyboard: nil event callback")
	}
	return nil, ErrUnsupportedTrigger
}

func Overlaps(string, []uint16, uint64) bool { return false }
func NamedOverlap(string, string) bool       { return false }
