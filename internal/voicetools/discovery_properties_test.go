package voicetools

import (
	"context"
	"errors"
	"runtime"
	"testing"
)

func TestBeginApplicationDiscoveryProjectsOnlyVerifiedBundles(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("application metadata is available only on macOS")
	}
	for _, state := range []State{Ready, NotFound, Unsupported, ReadError, Ambiguous} {
		for _, failed := range []bool{false, true} {
			t.Run(string(state)+"/error="+map[bool]string{false: "no", true: "yes"}[failed], func(t *testing.T) {
				locator := Locator{Home: t.TempDir()}
				bundle := Bundle{Path: "/fixture/Tool.app", Version: "1.2", Build: "17"}
				calls := 0
				lookup := func(context.Context, Locator) (Bundle, State, error) {
					calls++
					var err error
					if failed {
						err = errors.New("fixture lookup failure")
					}
					return bundle, state, err
				}
				ctx, result, gotBundle, ready := locator.BeginApplicationDiscovery(
					context.Background(), "platform required", lookup, "metadata failed", "identity missing",
				)
				if ctx == nil || calls != 1 || gotBundle != bundle || ready != (state == Ready && !failed) || result.State != state || result.AppPath != bundle.Path {
					t.Fatalf("state=%s failed=%t result=%+v bundle=%+v ready=%t calls=%d", state, failed, result, gotBundle, ready, calls)
				}
				wantVersion, wantSource := "", "discovery"
				if failed {
					wantSource = "metadata failed"
				} else if state == Ready {
					wantVersion = "1.2 (17)"
				} else {
					wantSource = "identity missing"
				}
				if result.Version != wantVersion || result.Source != wantSource {
					t.Fatalf("state=%s failed=%t version/source=(%q,%q), want (%q,%q)", state, failed, result.Version, result.Source, wantVersion, wantSource)
				}
			})
		}
	}
}

func TestBeginApplicationDiscoveryStopsBeforeLookupOnInvalidContextOrHome(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		for _, missingHome := range []bool{false, true} {
			if !canceled && !missingHome {
				continue
			}
			t.Run(map[bool]string{false: "live", true: "canceled"}[canceled]+"/missing-home="+map[bool]string{false: "no", true: "yes"}[missingHome], func(t *testing.T) {
				locator := Locator{Home: t.TempDir()}
				if missingHome {
					locator.Home = ""
				}
				ctx := context.Background()
				if canceled {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				calls := 0
				_, result, bundle, ready := locator.BeginApplicationDiscovery(ctx, "platform required", func(context.Context, Locator) (Bundle, State, error) {
					calls++
					return Bundle{}, Ready, nil
				}, "metadata failed", "identity missing")
				if ready || calls != 0 || bundle != (Bundle{}) {
					t.Fatalf("invalid precondition reached application lookup: ready=%t calls=%d bundle=%+v", ready, calls, bundle)
				}
				if canceled && (result.State != ReadError || result.Source != "cancelled") {
					t.Fatalf("canceled discovery = %+v", result)
				}
				if missingHome && !canceled {
					if runtime.GOOS == "darwin" && (result.State != ReadError || result.Source != "home directory unavailable") {
						t.Fatalf("missing-home discovery = %+v", result)
					}
					if runtime.GOOS != "darwin" && (result.State != Unsupported || result.Source != "platform required") {
						t.Fatalf("non-macOS missing-home discovery = %+v", result)
					}
				}
			})
		}
	}
}

func TestBeginApplicationDiscoveryRejectsUnsupportedPlatformBeforeLookup(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("the host supports application metadata discovery")
	}
	calls := 0
	_, result, _, ready := (Locator{Home: t.TempDir()}).BeginApplicationDiscovery(
		context.Background(), "platform required", func(context.Context, Locator) (Bundle, State, error) {
			calls++
			return Bundle{}, Ready, nil
		}, "metadata failed", "identity missing",
	)
	if ready || calls != 0 || result.State != Unsupported || result.Source != "platform required" {
		t.Fatalf("unsupported-platform discovery = %+v, ready=%t calls=%d", result, ready, calls)
	}
}
