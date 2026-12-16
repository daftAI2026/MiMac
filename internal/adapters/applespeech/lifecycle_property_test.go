package applespeech

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// Failure classification and native-task ownership are separate contracts:
// Open must preserve the stable cause while retaining an unjoined owner, then
// release exactly once after the termination acknowledgement.
func TestOpenFailureClassificationSurvivesJoinRetryAndIdempotentClose(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		want, forbid  error
	}{
		{"assets unavailable", "assets unavailable: locale model missing", ErrAssetsUnavailable, ErrUnsupported},
		{"assets unsupported", "assets unsupported: platform configuration", ErrUnsupported, ErrAssetsUnavailable},
		{"locale unsupported", "unsupported apple speech locale: xx-ZZ", ErrInvalidLocale, ErrAssetsUnavailable},
		{"reservation failure", "asset installation request failed: reservations exhausted", ErrNativeFailure, ErrAssetsUnavailable},
		{"ordinary model failure", "SpeechAnalyzer prepare failed: model format error", ErrNativeFailure, ErrAssetsUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newFakeOwner(nativeFailed)
			base.failure = tc.message
			owner := &propertyOwner{fakeOwner: base}
			sink, err := openWith(context.Background(), testConfig(true), func(string) (nativeBridge, error) {
				return propertyBridge{owner}, nil
			})
			if sink == nil || !errors.Is(err, tc.want) || !errors.Is(err, ErrCleanupPending) || errors.Is(err, tc.forbid) {
				t.Fatalf("Open=(%v,%v), want %v plus pending cleanup, not %v", sink, err, tc.want, tc.forbid)
			}
			if base.wasReleased() || owner.releases.Load() != 0 {
				t.Fatal("unjoined native owner was released")
			}
			owner.acknowledgeJoin()
			if err := sink.Close(); err != nil {
				t.Fatalf("Close after join acknowledgement: %v", err)
			}
			if err := sink.Close(); err != nil || owner.releases.Load() != 1 {
				t.Fatalf("repeated Close=(%v), releases=%d; want one release", err, owner.releases.Load())
			}
			if err := sink.TryWrite([]int16{1}); !errors.Is(err, ErrClosed) {
				t.Fatalf("write after failed Open cleanup = %v, want ErrClosed", err)
			}
		})
	}
}

type propertyBridge struct{ owner nativeOwner }

func (propertyBridge) isAvailable() (bool, error)                      { return true, nil }
func (b propertyBridge) create(string, int, bool) (nativeOwner, error) { return b.owner, nil }

type propertyOwner struct {
	*fakeOwner
	joined   atomic.Bool
	releases atomic.Int32
}

func (o *propertyOwner) waitTerminated(timeout time.Duration) (bool, error) {
	return o.joined.Load(), nil
}

func (o *propertyOwner) release() error {
	o.releases.Add(1)
	return o.fakeOwner.release()
}

func (o *propertyOwner) acknowledgeJoin() {
	o.fakeOwner.markTerminated()
	o.joined.Store(true)
}
