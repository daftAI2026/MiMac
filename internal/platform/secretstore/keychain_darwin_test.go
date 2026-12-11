package secretstore

import (
	"errors"
	"testing"
	"unsafe"
)

func TestKeychainCRUDAndOwnership(t *testing.T) {
	var data []byte
	var frees, releases int
	store := keychain{service: "test.service", native: &keychainAPI{
		find: func(_ uintptr, _ uint32, service string, _ uint32, account string, size *uint32, ptr *unsafe.Pointer, item *uintptr) int32 {
			if service != "test.service" || account != "account" {
				t.Error("unexpected keychain identity")
			}
			if data == nil {
				return itemNotFound
			}
			if ptr != nil {
				*size, *ptr = uint32(len(data)), unsafe.Pointer(&data[0])
			}
			if item != nil {
				*item = 1
			}
			return 0
		},
		add: func(_ uintptr, _ uint32, _ string, _ uint32, _ string, n uint32, value string, _ *uintptr) int32 {
			if data != nil {
				return itemDuplicate
			}
			data = []byte(value[:n])
			return 0
		},
		modify: func(_, _ uintptr, n uint32, value string) int32 {
			data = []byte(value[:n])
			return 0
		},
		remove:  func(uintptr) int32 { data = nil; return 0 },
		free:    func(uintptr, unsafe.Pointer) int32 { frees++; return 0 },
		release: func(uintptr) { releases++ },
	}}
	if _, err := store.Get("account"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for _, key := range []string{"first", "replacement"} {
		if err := store.Set("account", key); err != nil {
			t.Fatal(err)
		}
		if got, err := store.Get("account"); got != key || err != nil {
			t.Fatal("get did not return the stored credential")
		}
	}
	for range 2 {
		if err := store.Delete("account"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Get("account"); !errors.Is(err, ErrNotFound) || frees != 2 || releases != 2 {
		t.Fatalf("keychain release state: %v, %d frees, %d releases", err, frees, releases)
	}
}

func TestKeychainBindsNativeSymbolsWithoutReadingCredentials(t *testing.T) {
	if _, err := New("test.mimac.binding-only"); err != nil {
		t.Fatal(err)
	}
}
