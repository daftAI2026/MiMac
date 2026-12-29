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
		nodes[i] = str("distinct-heap-reference-" + strconv.Itoa(i))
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
	for _, depth = range []int{1, 6, 12, 20, 30, 31, 32, 33, 48, 64} {
		api := budgetDirectFinalAX(&base, 250*time.Millisecond)
		calls, setups = 0, 0
		_, class, err := classifyDirectElement(api, nodes[0], "revalidate", true)
		if err != nil || class != "container" || calls != depth || setups != depth || api.metadata != nil {
			t.Fatal(depth, class, err, calls, setups)
		}
		t.Logf("depth=%d batches=%d timeouts=%d", depth, calls, setups)
	}
	// A different reference for the same parent can share a validated tail.
	// A weaker validation cannot substitute for paste ancestor checks.
	apiAlias := budgetDirectFinalAX(&base, 250*time.Millisecond)
	calls, setups = 0, 0
	end := apiAlias.observeDirectMetadata()
	testutil.NoError(t, apiAlias.checkProtectedPath(nodes[0], false))
	alias := str("distinct-heap-reference-" + strconv.Itoa(depth/2))
	if alias == nodes[depth/2] || apiAlias.cfEqual(alias, nodes[depth/2]) == 0 {
		t.Fatal("missing distinct equivalent node")
	}
	if apiAlias.verifiedTail(alias, true, false) != nil {
		t.Fatal("reused weaker check")
	}
	testutil.NoError(t, apiAlias.checkProtectedPath(nodes[0], true))
	testutil.NoError(t, apiAlias.checkProtectedPath(alias, true))
	if calls != depth || setups != depth+1 || apiAlias.directAXDepth != depth {
		t.Fatal(calls, setups, apiAlias.directAXDepth)
	}
	end()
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
}

func TestDirectMetadataMixedSources(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	api := *native
	values := api.cfArrayCreateMutable(0, 8, api.arrayCallbacks)
	defer api.cfRelease(values)
	sources := []int32{axNullSlot, -25205, -25202, -25204, -25212}
	// Use a local sentinel for the array's null slot, without a real application.
	api.cfNullGetTypeID = api.cfBooleanGetTypeID
	api.cfArrayAppendValue(values, api.cfBooleanFalse)
	for _, code := range sources[1:] {
		v := api.axValueCreate(5, unsafe.Pointer(&code))
		api.cfArrayAppendValue(values, v)
		api.cfRelease(v)
	}
	api.metadata = &directMetadata{names: 1, nodes: map[uintptr]uintptr{1: values}}
	for i, want := range sources {
		v, got, err := api.attributeSource(1, directNodeNames[i])
		transient := want == -25202 || want == -25204
		if v != 0 || got != want || IsTransientFocusError(err) != transient || transient && DeliveryDiagnostics(err).AXCode != want || !transient && err != nil {
			t.Fatalf("slot=%d source=%d error=%v", i, got, err)
		}
	}
}

func TestDirectLeafPrefetchOneShotSelectionAndCFEqualNodeReuse(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	base := *native
	str := func(s string) uintptr {
		v, err := base.makeString(s)
		testutil.NoError(t, err)
		t.Cleanup(func() { base.cfRelease(v) })
		return v
	}
	var batchCalls, singleCalls int
	roleArea := str("AXTextArea")
	roleWin := str("AXWindow")
	leafPtr := str("leaf-element")
	winPtrA := str("window-element-same")
	winPtrB := str("window-element-" + "same") // distinct CFStringRef, CFEqual == 1
	if winPtrA == winPtrB || base.cfEqual(winPtrA, winPtrB) == 0 {
		// Force distinct heap CFStringRef via runtime concat.
		suffix := "same"
		winPtrB = str("window-element-" + suffix)
	}
	rangePtrA := str("range-a")
	rangePtrB := str("range-b")
	markerPtrA := str("marker-a")
	markerPtrB := str("marker-b")
	unsupportedCode := axErrorAttrUnsupported
	unsupported := base.axValueCreate(5, unsafe.Pointer(&unsupportedCode))
	defer base.cfRelease(unsupported)

	base.setMessagingTimeout = func(uintptr, float32) int32 { return axErrorSuccess }
	base.copyMultiple = func(element, names uintptr, _ uint32, values *uintptr) int32 {
		batchCalls++
		count := base.cfArrayGetCount(names)
		out := base.cfArrayCreateMutable(0, count, base.arrayCallbacks)
		for i := int64(0); i < count; i++ {
			name := base.cfArrayGetValueAtIndex(names, i)
			if base.stringEquals(name, "AXValue") || base.stringEquals(name, "AXSelectedText") {
				t.Fatal("leaf or node batch must never read field text")
			}
			v := unsupported
			switch {
			case base.stringEquals(name, "AXRole") && element == leafPtr:
				v = roleArea
			case base.stringEquals(name, "AXRole") && base.cfEqual(element, winPtrA) != 0:
				v = roleWin
			case base.stringEquals(name, "AXWindow") && element == leafPtr:
				v = winPtrA
			case base.stringEquals(name, "AXSelectedTextRange") && element == leafPtr:
				v = rangePtrA
			case base.stringEquals(name, "AXSelectedTextMarkerRange") && element == leafPtr:
				v = markerPtrA
			}
			base.cfArrayAppendValue(out, v)
		}
		*values = out
		return axErrorSuccess
	}
	base.copyAttributeValue = func(element, attr uintptr, value *uintptr) int32 {
		singleCalls++
		switch {
		case element == leafPtr && base.stringEquals(attr, "AXSelectedTextRange"):
			*value = base.cfRetain(rangePtrB)
			return axErrorSuccess
		case element == leafPtr && base.stringEquals(attr, "AXSelectedTextMarkerRange"):
			*value = base.cfRetain(markerPtrB)
			return axErrorSuccess
		default:
			return axErrorAttrUnsupported
		}
	}

	api := budgetDirectFinalAX(&base, time.Second)
	end := api.observeDirectMetadata()
	defer end()

	testutil.NoError(t, api.prefetchDirectLeaf(leafPtr, true))
	if batchCalls != 1 || singleCalls != 0 {
		t.Fatalf("after leaf prefetch: batch=%d single=%d", batchCalls, singleCalls)
	}
	// Role, window and first selection reads must all hit the single leaf batch.
	gotRole, err := api.requiredAttribute(leafPtr, "AXRole")
	testutil.NoError(t, err)
	defer base.cfRelease(gotRole)
	if base.cfEqual(gotRole, roleArea) == 0 {
		t.Fatalf("role mismatch")
	}
	gotWin, err := api.optionalAttribute(leafPtr, "AXWindow")
	testutil.NoError(t, err)
	defer base.cfRelease(gotWin)
	if base.cfEqual(gotWin, winPtrA) == 0 {
		t.Fatalf("window mismatch")
	}
	gotRange1, err := api.optionalAttribute(leafPtr, "AXSelectedTextRange")
	testutil.NoError(t, err)
	defer base.cfRelease(gotRange1)
	if base.cfEqual(gotRange1, rangePtrA) == 0 {
		t.Fatalf("first range mismatch")
	}
	gotMarker1, err := api.optionalAttribute(leafPtr, "AXSelectedTextMarkerRange")
	testutil.NoError(t, err)
	defer base.cfRelease(gotMarker1)
	if base.cfEqual(gotMarker1, markerPtrA) == 0 {
		t.Fatalf("first marker mismatch")
	}
	if batchCalls != 1 || singleCalls != 0 {
		t.Fatalf("expected 0 extra IPCs on first leaf reads, got batch=%d single=%d", batchCalls, singleCalls)
	}
	// Second selection/marker reads (e.g. selection-gap retry) must bypass one-shot slots.
	gotRange2, err := api.optionalAttribute(leafPtr, "AXSelectedTextRange")
	testutil.NoError(t, err)
	defer base.cfRelease(gotRange2)
	if base.cfEqual(gotRange2, rangePtrB) == 0 {
		t.Fatalf("second range mismatch")
	}
	gotMarker2, err := api.optionalAttribute(leafPtr, "AXSelectedTextMarkerRange")
	testutil.NoError(t, err)
	defer base.cfRelease(gotMarker2)
	if base.cfEqual(gotMarker2, markerPtrB) == 0 {
		t.Fatalf("second marker mismatch")
	}
	if singleCalls != 2 {
		t.Fatalf("expected 2 fresh singleAttribute calls on retry, got %d", singleCalls)
	}

	// Reading AXRole on winPtrA populates node cache; winPtrB (CFEqual) must hit with 0 extra IPCs.
	wRoleA, err := api.requiredAttribute(winPtrA, "AXRole")
	testutil.NoError(t, err)
	defer base.cfRelease(wRoleA)
	wRoleB, err := api.requiredAttribute(winPtrB, "AXRole")
	testutil.NoError(t, err)
	defer base.cfRelease(wRoleB)
	if base.cfEqual(wRoleA, roleWin) == 0 || base.cfEqual(wRoleB, roleWin) == 0 || batchCalls != 2 {
		t.Fatalf("expected CFEqual window cache reuse: batchCalls=%d", batchCalls)
	}
}

func TestDirectAppBatchFreshAnchorAndZeroExtraSecureState(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	base := *native
	// The synthetic app/window pair never receives real desktop input.
	// Counter changes are exercised independently by the budget tests.
	base.eventCounter = func(int32, uint32) uint32 { return 0 }
	str := func(s string) uintptr {
		v, err := base.makeString(s)
		testutil.NoError(t, err)
		t.Cleanup(func() { base.cfRelease(v) })
		return v
	}
	var batchCalls int
	appPtr := str("app-root")
	winPtr1 := str("window-1")
	winPtr2 := str("window-2")
	focPtr := str("focused-leaf")
	unsupportedCode := axErrorAttrUnsupported
	unsupported := base.axValueCreate(5, unsafe.Pointer(&unsupportedCode))
	defer base.cfRelease(unsupported)

	base.setMessagingTimeout = func(uintptr, float32) int32 { return axErrorSuccess }
	base.copyMultiple = func(element, names uintptr, _ uint32, values *uintptr) int32 {
		batchCalls++
		count := base.cfArrayGetCount(names)
		out := base.cfArrayCreateMutable(0, count, base.arrayCallbacks)
		for i := int64(0); i < count; i++ {
			name := base.cfArrayGetValueAtIndex(names, i)
			v := unsupported
			switch {
			case base.stringEquals(name, "AXFocusedWindow"):
				if batchCalls == 1 {
					v = winPtr1
				} else {
					v = winPtr2
				}
			case base.stringEquals(name, "AXFrontmost"):
				v = base.cfBooleanTrue
			case base.stringEquals(name, "AXFocusedUIElement"):
				v = focPtr
			case base.stringEquals(name, "AXContainsProtectedContent"):
				v = base.cfBooleanFalse
			}
			base.cfArrayAppendValue(out, v)
		}
		*values = out
		return axErrorSuccess
	}

	api := budgetDirectFinalAX(&base, time.Second)
	end := api.observeDirectMetadata()
	defer end()

	w1, front1, known1, foc1, used1, err := api.readDirectAppBatch(appPtr, true)
	testutil.NoError(t, err)
	defer base.cfRelease(w1)
	defer base.cfRelease(foc1)
	if !used1 || base.cfEqual(w1, winPtr1) == 0 || !front1 || !known1 || base.cfEqual(foc1, focPtr) == 0 {
		t.Fatalf("first app batch mismatch: used=%v front=%v known=%v", used1, front1, known1)
	}
	// secureState(appPtr) must reuse the just-fetched batch with 0 additional IPCs.
	testutil.NoError(t, api.secureState(appPtr))
	if batchCalls != 1 {
		t.Fatalf("expected secureState to reuse app batch, batchCalls=%d", batchCalls)
	}
	// A second readDirectAppBatch must ALWAYS issue a fresh IPC (never serve stale window).
	w2, front2, known2, foc2, used2, err := api.readDirectAppBatch(appPtr, false)
	testutil.NoError(t, err)
	defer base.cfRelease(w2)
	if !used2 || base.cfEqual(w2, winPtr2) == 0 || !front2 || !known2 || foc2 != 0 || batchCalls != 2 {
		t.Fatalf("second app batch must be fresh: used=%v front=%v known=%v foc=%v batchCalls=%d", used2, front2, known2, foc2, batchCalls)
	}
}

func TestDirectLeafRangeAXValueAndAppRemoteFocusFallback(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	base := *native
	str := func(s string) uintptr {
		v, err := base.makeString(s)
		testutil.NoError(t, err)
		t.Cleanup(func() { base.cfRelease(v) })
		return v
	}
	leafPtr := str("leaf-cfrange")
	appPtr := str("app-webkit-remote")
	winPtr := str("win-webkit")
	remoteFoc := str("remote-webcontent-focus")
	wantRange := nativeRange{location: 3, length: 5}
	rangeVal := base.axValueCreate(axValueCFRange, unsafe.Pointer(&wantRange))
	defer base.cfRelease(rangeVal)
	redirectCode := int32(-25238)
	redirectVal := base.axValueCreate(5, unsafe.Pointer(&redirectCode))
	defer base.cfRelease(redirectVal)
	unsupportedCode := axErrorAttrUnsupported
	unsupported := base.axValueCreate(5, unsafe.Pointer(&unsupportedCode))
	defer base.cfRelease(unsupported)

	var singleFocusCalls int
	base.setMessagingTimeout = func(uintptr, float32) int32 { return axErrorSuccess }
	base.copyMultiple = func(element, names uintptr, _ uint32, values *uintptr) int32 {
		count := base.cfArrayGetCount(names)
		out := base.cfArrayCreateMutable(0, count, base.arrayCallbacks)
		for i := int64(0); i < count; i++ {
			name := base.cfArrayGetValueAtIndex(names, i)
			v := unsupported
			switch {
			case element == leafPtr && base.stringEquals(name, "AXSelectedTextRange"):
				v = rangeVal
			case element == appPtr && base.stringEquals(name, "AXFocusedWindow"):
				v = winPtr
			case element == appPtr && base.stringEquals(name, "AXFrontmost"):
				v = base.cfBooleanTrue
			case element == appPtr && base.stringEquals(name, "AXFocusedUIElement"):
				v = redirectVal
			}
			base.cfArrayAppendValue(out, v)
		}
		*values = out
		return axErrorSuccess
	}
	base.copyAttributeValue = func(element, attr uintptr, value *uintptr) int32 {
		if element == appPtr && base.stringEquals(attr, "AXFocusedUIElement") {
			singleFocusCalls++
			*value = base.cfRetain(remoteFoc)
			return axErrorSuccess
		}
		return axErrorAttrUnsupported
	}

	api := budgetDirectFinalAX(&base, time.Second)
	end := api.observeDirectMetadata()
	defer end()

	testutil.NoError(t, api.prefetchDirectLeaf(leafPtr, false))
	gotRangeVal, err := api.optionalAttribute(leafPtr, "AXSelectedTextRange")
	testutil.NoError(t, err)
	defer base.cfRelease(gotRangeVal)
	gotRange, ok := readNativeRange(api, gotRangeVal)
	if !ok || gotRange != wantRange {
		t.Fatalf("got range=%+v ok=%v want=%+v", gotRange, ok, wantRange)
	}

	w, front, known, foc, used, err := api.readDirectAppBatch(appPtr, true)
	testutil.NoError(t, err)
	defer base.cfRelease(w)
	defer base.cfRelease(foc)
	if !used || !front || !known || base.cfEqual(w, winPtr) == 0 || base.cfEqual(foc, remoteFoc) == 0 || singleFocusCalls != 1 {
		t.Fatalf("remote redirect fallback mismatch: used=%v front=%v known=%v singleFocusCalls=%d", used, front, known, singleFocusCalls)
	}
}

func TestDirectFinalUnicodeEventSkipsPreSendAXValueReadback(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	base := *native
	api := budgetDirectFinalAX(&base, directFinalAXBudget)
	api.preflightPostEvent = func() bool { return true }
	var posted int
	api.eventPostToPID = func(int32, uintptr) { posted++ }
	api.copyAttributeValue = func(_, attr uintptr, _ *uintptr) int32 {
		if base.stringEquals(attr, "AXValue") {
			t.Fatal("direct-final unicode_event must not read AXValue before sending")
		}
		return axErrorAttrUnsupported
	}
	state := snapshot{
		processID: 42, verifyAX: true, directFinal: true, unicodeText: true,
		directFinalStep: "prepare", directFinalRoute: "unicode_event",
	}
	checked := 0
	err = insertUnicodeText(api, &state, "测试不读正文", func() error {
		checked++
		return nil
	})
	if !errors.Is(err, ErrSentUnverified) || checked != 1 || posted != 2 {
		t.Fatalf("insertUnicodeText: err=%v checked=%d posted=%d", err, checked, posted)
	}
}

func TestDirectFinalUnicodePrepareFastPathAvoidsDeepAncestorWalk(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	base := *native
	str := func(s string) uintptr {
		v, err := base.makeString(s)
		testutil.NoError(t, err)
		t.Cleanup(func() { base.cfRelease(v) })
		return v
	}
	// Verify confirmSnapshotWithTimeout directly against a deep tree without walking parents.
	appPtr := str("deep-app")
	winPtr := str("deep-window")
	leafPtr := str("deep-leaf")
	parentPtr := str("deep-parent-must-not-be-walked")
	roleArea := str("AXTextArea")
	wantRange := nativeRange{location: 2, length: 4}
	rangeVal := base.axValueCreate(axValueCFRange, unsafe.Pointer(&wantRange))
	defer base.cfRelease(rangeVal)
	markerVal := str("marker-same")
	unsupportedCode := axErrorAttrUnsupported
	unsupported := base.axValueCreate(5, unsafe.Pointer(&unsupportedCode))
	defer base.cfRelease(unsupported)

	frontPID, err := frontmostProcessID()
	if err != nil || frontPID <= 0 {
		t.Skip("no frontmost process")
	}
	startTime := runningApplicationStart(frontPID)
	if startTime == 0 {
		t.Skip("no process start time")
	}

	var batches, singles int
	focusValue := base.cfBooleanTrue
	base.isProcessTrusted = func() uint8 { return 1 }
	base.isSecureEventInputOn = func() uint8 { return 0 }
	base.createApplication = func(int32) uintptr { return base.cfRetain(appPtr) }
	base.getPID = func(_ uintptr, out *int32) int32 { *out = frontPID; return axErrorSuccess }
	base.setMessagingTimeout = func(uintptr, float32) int32 { return axErrorSuccess }
	base.axElementGetTypeID = func() uintptr { return base.cfStringGetTypeID() }
	base.copyAttributeValue = func(uintptr, uintptr, *uintptr) int32 {
		singles++
		return axErrorAttrUnsupported
	}
	base.copyMultiple = func(element, names uintptr, _ uint32, values *uintptr) int32 {
		batches++
		if base.cfEqual(element, parentPtr) != 0 {
			t.Fatal("prepare fast path must not walk deep intermediate ancestors")
		}
		count := base.cfArrayGetCount(names)
		out := base.cfArrayCreateMutable(0, count, base.arrayCallbacks)
		for i := int64(0); i < count; i++ {
			name := base.cfArrayGetValueAtIndex(names, i)
			v := unsupported
			switch {
			case base.cfEqual(element, appPtr) != 0:
				switch {
				case base.stringEquals(name, "AXFocusedWindow"):
					v = winPtr
				case base.stringEquals(name, "AXFrontmost"):
					v = base.cfBooleanTrue
				case base.stringEquals(name, "AXFocusedUIElement"):
					v = leafPtr
				case base.stringEquals(name, "AXContainsProtectedContent"):
					v = base.cfBooleanFalse
				}
			case base.cfEqual(element, leafPtr) != 0:
				switch {
				case base.stringEquals(name, "AXRole"):
					v = roleArea
				case base.stringEquals(name, "AXParent"):
					v = parentPtr
				case base.stringEquals(name, "AXWindow"):
					v = winPtr
				case base.stringEquals(name, "AXFocused"):
					v = focusValue
				case base.stringEquals(name, "AXIsEditable"), base.stringEquals(name, "AXEnabled"):
					v = base.cfBooleanTrue
				case base.stringEquals(name, "AXReadOnly"), base.stringEquals(name, "AXContainsProtectedContent"):
					v = base.cfBooleanFalse
				case base.stringEquals(name, "AXSelectedTextRange"):
					v = rangeVal
				case base.stringEquals(name, "AXSelectedTextMarkerRange"):
					v = markerVal
				}
			}
			base.cfArrayAppendValue(out, v)
		}
		*values = out
		return axErrorSuccess
	}

	api := budgetDirectFinalAX(&base, directFinalAXBudget)
	snap := snapshot{
		processID: frontPID, processStart: startTime, window: winPtr, element: leafPtr,
		selection: rangeVal, marker: markerVal, capturedAt: time.Now(),
		verifyAX: true, directFinal: true, unicodeText: true,
		directFinalStep: "prepare", directFinalRoute: "unicode_event",
		directFinalRole: "editor", axTimeout: directFinalAXBudget,
	}
	testutil.NoError(t, confirmSnapshotWithTimeout(api, snap, directFinalAXBudget))
	if batches != 2 || singles != 0 {
		t.Fatalf("expected exactly 2 batches and 0 singles on prepare fast path, got batches=%d singles=%d", batches, singles)
	}
	// The application returned the original editor, then that editor lost
	// focus before the leaf batch. Its window, range and marker still match.
	for _, tc := range []struct {
		name  string
		value uintptr
		role  string
		want  error
	}{
		{"editor lost focus", base.cfBooleanFalse, "editor", ErrFocusedElementChanged},
		{"unsupported focus", unsupported, "editor", nil},
		{"opaque focus", base.cfBooleanFalse, "container", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			focusValue = tc.value
			batches, singles = 0, 0
			current := snap
			current.directFinalRole = tc.role
			current.capturedAt = time.Now()
			err := confirmSnapshotWithTimeout(budgetDirectFinalAX(&base, directFinalAXBudget), current, directFinalAXBudget)
			if !errors.Is(err, tc.want) || batches != 2 || singles != 0 {
				t.Fatalf("focus changed between batches: err=%v want=%v batches=%d singles=%d", err, tc.want, batches, singles)
			}
		})
	}
}
