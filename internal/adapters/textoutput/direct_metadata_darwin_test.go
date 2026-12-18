//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"mimac.local/mimac/internal/testutil"
)

// Use local CF objects for the result arrays, including the AX errors carried
// in individual slots. No AX application, user data or permission is involved.
func TestDirectMetadataDeepContainer(t *testing.T) {
	synctest.Test(t, checkDirectMetadataDeepContainer)
}

func checkDirectMetadataDeepContainer(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	base := *native
	base.isSecureEventInputOn = func() uint8 { return 0 }
	base.eventCounter = nil
	base.axElementGetTypeID = base.cfStringGetTypeID
	str := func(s string) uintptr {
		v, err := base.makeString(s)
		testutil.NoError(t, err)
		t.Cleanup(func() { base.cfRelease(v) })
		return v
	}
	role := str("AXGroup")
	nodes := make([]uintptr, 65)
	for i := range nodes {
		nodes[i] = str(strconv.Itoa(i))
	}
	axErr := func(code int32) uintptr {
		v := base.axValueCreate(5, unsafe.Pointer(&code))
		if v == 0 {
			t.Fatal("AXValueCreate")
		}
		t.Cleanup(func() { base.cfRelease(v) })
		return v
	}
	missing, unsupported, failed := axErr(axErrorNoValue), axErr(axErrorAttrUnsupported), axErr(axErrorCannotComplete)
	depth, calls, setups := 0, 0, 0
	denial := ""
	base.setMessagingTimeout = func(uintptr, float32) int32 { setups++; return 0 }
	base.copyAttributeValue = func(uintptr, uintptr, *uintptr) int32 { t.Fatal("unexpected single read"); return -1 }
	base.copyMultiple = func(e, attrs uintptr, opts uint32, values *uintptr) int32 {
		if opts != 0 || calls >= depth || nodes[calls] != e {
			t.Fatal("unexpected node", calls, depth)
		}
		// Charge the same synthetic latency to every AX batch. Wall time in
		// the race detector and local CF conversions is not AX latency.
		time.Sleep(time.Millisecond)
		calls++
		count := base.cfArrayGetCount(attrs)
		*values = base.cfArrayCreateMutable(0, count, base.arrayCallbacks)
		for i := int64(0); i < count; i++ {
			attr := base.cfArrayGetValueAtIndex(attrs, i)
			v := unsupported
			switch {
			case base.stringEquals(attr, "AXRole"):
				v = role
			case base.stringEquals(attr, "AXParent"):
				v = missing
				if calls < depth {
					v = nodes[calls]
				}
			case calls == depth && base.stringEquals(attr, denial):
				v = base.cfBooleanTrue
				if denial == "AXContainsProtectedContent" {
					v = failed
				}
			case base.stringEquals(attr, "AXValue"), base.stringEquals(attr, "AXSelectedText"):
				t.Fatal("private value requested")
			}
			base.cfArrayAppendValue(*values, v)
		}
		return 0
	}
	// Each independent target gets its own preflight. Capability capture and
	// its revalidation below still share one deadline.
	for _, depth = range []int{1, 6, 12, 20, 30, 31, 32} {
		api := budgetDirectFinalAX(&base, 250*time.Millisecond)
		calls, setups = 0, 0
		_, class, err := classifyDirectElement(api, nodes[0], "revalidate", true)
		if err != nil || class != "container" || calls != depth || setups != depth || api.metadata != nil {
			t.Fatal(depth, class, err, calls, setups)
		}
		t.Logf("depth=%d batches=%d timeouts=%d", depth, calls, setups)
	}
	// A container has no setter. Falling back to paste must not traverse
	// the same tree twice, and the next check must observe a new denial.
	calls, setups = 0, 0
	api := budgetDirectFinalAX(&base, 250*time.Millisecond)
	state := snapshot{directFinal: true, verifyAX: true, element: nodes[0]}
	probe, err := captureDirectCapability(api, &state)
	if err != nil || probe || !state.pasteText || state.directFinalRole != "container" ||
		calls != depth || setups != depth || api.metadata != nil {
		t.Fatal(probe, err, state.directFinalRole, calls, setups)
	}
	calls, denial = 0, "AXContainsProtectedContent"
	if _, _, err := classifyDirectElement(api, nodes[0], "revalidate", true); DeliveryDiagnostics(err).AXCode != axErrorCannotComplete || calls != depth || api.metadata != nil {
		t.Fatal("missed changed protection after capability check", err, calls)
	}
	denial = ""
	// Both traversals used the original deadline. A third one at the
	// boundary must fail before touching even the first node.
	if left := time.Until(api.directDeadline); left != 250*time.Millisecond-2*time.Duration(depth)*time.Millisecond {
		t.Fatal("unexpected preflight budget", left)
	}
	time.Sleep(time.Until(api.directDeadline) - time.Nanosecond)
	testutil.NoError(t, checkDirectFinalBudget(api))
	time.Sleep(time.Nanosecond)
	calls = 0
	if _, _, err := classifyDirectElement(api, nodes[0], "revalidate", true); !errors.Is(err, context.DeadlineExceeded) || calls != 0 {
		t.Fatal("expired traversal", err, calls)
	}
	// Post-write confirmation has no preflight deadline. Re-read every
	// node on each pass, including a denial first seen after the write.
	api.directDeadline = time.Time{}
	if base.directMetadataEnabled {
		t.Fatal("modified shared API")
	}
	calls = 0
	if err := api.secureState(nodes[0]); err != nil || calls != depth {
		t.Fatal(err, calls)
	}
	for _, denial = range []string{"AXReadOnly", "AXContainsProtectedContent"} {
		calls = 0
		_, _, err := classifyDirectElement(api, nodes[0], "revalidate", true)
		if denial == "AXReadOnly" && !errors.Is(err, ErrNotEditable) || denial == "AXContainsProtectedContent" && DeliveryDiagnostics(err).AXCode != axErrorCannotComplete {
			t.Fatal(denial, err)
		}
	}
	calls, depth, denial = 0, 33, ""
	if _, _, err := classifyDirectElement(api, nodes[0], "revalidate", true); !errors.Is(err, ErrProtectionUnknown) || DeliveryDiagnostics(err).Reason != "path_limit" || calls != 32 {
		t.Fatal(err, calls)
	}
}
