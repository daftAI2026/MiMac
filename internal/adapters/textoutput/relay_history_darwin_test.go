//go:build darwin

// [INPUT] 合成应用通知、保护路径与原生引用计数
// [OUTPUT] 注册、合并、释放和正文读取顺序的回归断言
// [POS] 原框只读观察的原生边界测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"slices"
	"testing"
)

func TestRelayApplicationObserverOwnership(t *testing.T) {
	for _, supported := range []int{0, 2, 4} {
		m := newMarkedMockAX("")
		var added, removed []string
		var callbacks []uintptr
		sources := 0
		api := &relayObserverAPI{
			cfRunLoopCommonModes: 1,
			cfRunLoopGetMain:     func() uintptr { return 2 },
			axObserverCreate: func(pid int32, callback uintptr, out *uintptr) int32 {
				if pid != m.pid || callback == 0 {
					t.Fatal("observer identity")
				}
				*out = m.alloc(markedMockObject{kind: "observer"})
				return axErrorSuccess
			},
			axObserverGetSource: func(uintptr) uintptr { return 3 },
			axObserverAdd: func(_, app, key, refcon uintptr) int32 {
				if obj := m.objects[app]; obj.kind != "application" || obj.pid != m.pid {
					t.Fatal("registration outside application")
				}
				added = append(added, m.objects[key].text)
				if len(added) > supported {
					return axErrorAttrUnsupported
				}
				callbacks = append(callbacks, refcon)
				return axErrorSuccess
			},
			axObserverRemove: func(_, app, key uintptr) int32 {
				if m.refs[app] != 1 || m.refs[key] != 1 {
					t.Fatal("release before removal")
				}
				removed = append(removed, m.objects[key].text)
				return axErrorSuccess
			},
			cfRunLoopAddSource:    func(_, _, _ uintptr) { sources++ },
			cfRunLoopRemoveSource: func(_, _, _ uintptr) { sources-- },
			cfRunLoopWakeUp:       func(uintptr) {},
		}
		changed, takeDestroyed, stop := watchRelayNotifications(m.api, api, m.pid, 0)
		if !slices.Equal(added, []string{"AXValueChanged", "AXSelectedTextChanged", "AXFocusedUIElementChanged", "AXUIElementDestroyed"}) {
			t.Fatal(added)
		}
		if supported == 0 {
			if changed != nil || stop != nil {
				t.Fatal("unsupported observer survived")
			}
		} else {
			for _, ref := range callbacks {
				signalRelayObserver(0, 0, 0, ref)
			}
			if len(changed) != 1 || sources != 1 || takeDestroyed() != (supported == 4) || takeDestroyed() {
				t.Fatal("signals not coalesced")
			}
			<-changed
			stop()
			stop()
			signalRelayObserver(0, 0, 0, callbacks[0])
			if len(changed) != 0 {
				t.Fatal("late signal survived removal")
			}
		}
		if sources != 0 || !slices.Equal(removed, added[:supported]) || len(m.doubleReleases) > 0 {
			t.Fatal("unbalanced teardown")
		}
		for _, n := range m.refs {
			if n != 0 {
				t.Fatal("leaked native reference")
			}
		}
	}
}

func TestRelayHistoryProtectsValueBeforeRead(t *testing.T) {
	for _, mode := range []string{"password", "secure_input", "permission", "unknown_path"} {
		t.Run(mode, func(t *testing.T) {
			m := newMarkedMockAX("不可读", nativeRange{})
			e := &axRelayEditor{markedTextField: m.newField(t, 0)}
			m.api.isProcessTrusted = func() uint8 {
				if mode == "permission" {
					return 0
				}
				return 1
			}
			m.secureEventInput = mode == "secure_input"
			m.secureSubrole = mode == "password"
			if mode == "unknown_path" {
				m.attributeErrors["AXParent"] = axErrorCannotComplete
			}
			if _, err := e.read(); err == nil || slices.Contains(m.attributeReads, "AXValue") || len(m.parameterQueries) != 0 {
				t.Fatalf("unsafe read: %v", m.attributeReads)
			}
		})
	}
}

func TestRelayHistoryRequiresEqualNativeEditorRoot(t *testing.T) {
	m := newMarkedMockAX("")
	m.api.axElementGetTypeID = func() uintptr { return 14 }
	m.role = "AXTextArea"
	identity := "root"
	m.api.copyAttributeValue = func(element, key uintptr, out *uintptr) int32 {
		if m.objects[key].text == "AXEditableAncestor" {
			*out = m.alloc(markedMockObject{kind: "element", key: identity, pid: m.pid})
			return axErrorSuccess
		}
		return m.copyAttributeValue(element, key, out)
	}
	build := func(leaf string) *axRelayEditor {
		e := &axRelayEditor{processStart: 1, window: m.alloc(markedMockObject{kind: "element", key: "window", pid: m.pid}),
			markedTextField: markedTextField{api: m.api, pid: m.pid, element: m.alloc(markedMockObject{kind: "element", key: leaf, pid: m.pid})}}
		if err := e.captureEditingRoot(); err != nil {
			t.Fatal(err)
		}
		return e
	}
	a, b := build("first"), build("replacement")
	if a.same(b) || a.editingRoot == b.editingRoot || !a.sameEditingRoot(b) {
		t.Fatal("equal roots on distinct references not recognized")
	}
	identity = "other"
	c := build("replacement")
	if b.sameEditingRoot(c) {
		t.Fatal("leaf equality concealed a changed root")
	}
	m.role = "AXGroup"
	identity = "root"
	d := build("container")
	if a.sameEditingRoot(d) {
		t.Fatal("container proved editor identity")
	}
	for _, e := range []*axRelayEditor{a, b, c, d} {
		e.close()
	}
	for _, n := range m.refs {
		if n != 0 {
			t.Fatal("leaked root or leaf")
		}
	}
	if len(m.doubleReleases) != 0 {
		t.Fatal("double release")
	}
}
