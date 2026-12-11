package secretstore

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	itemNotFound  = -25300
	itemDuplicate = -25299
	maxItemBytes  = 4096
)

type keychainAPI struct {
	find    func(uintptr, uint32, string, uint32, string, *uint32, *unsafe.Pointer, *uintptr) int32
	add     func(uintptr, uint32, string, uint32, string, uint32, string, *uintptr) int32
	modify  func(uintptr, uintptr, uint32, string) int32
	remove  func(uintptr) int32
	free    func(uintptr, unsafe.Pointer) int32
	release func(uintptr)
}

var sharedKeychain = sync.OnceValues(loadKeychain)

func loadKeychain() (*keychainAPI, error) {
	security, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, ErrUnsupported
	}
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		_ = purego.Dlclose(security)
		return nil, ErrUnsupported
	}
	api := &keychainAPI{}
	for _, binding := range []struct {
		lib  uintptr
		name string
		fn   any
	}{
		{security, "SecKeychainFindGenericPassword", &api.find},
		{security, "SecKeychainAddGenericPassword", &api.add},
		{security, "SecKeychainItemModifyAttributesAndData", &api.modify},
		{security, "SecKeychainItemDelete", &api.remove},
		{security, "SecKeychainItemFreeContent", &api.free},
		{cf, "CFRelease", &api.release},
	} {
		address, err := purego.Dlsym(binding.lib, binding.name)
		if err != nil {
			_ = purego.Dlclose(cf)
			_ = purego.Dlclose(security)
			return nil, ErrUnsupported
		}
		purego.RegisterFunc(binding.fn, address)
	}
	return api, nil
}

type keychain struct {
	service string
	native  *keychainAPI
}

func New(service string) (Store, error) {
	if !validItem(service) {
		return nil, errors.New("invalid keychain service")
	}
	native, err := sharedKeychain()
	if err != nil {
		return nil, err
	}
	return keychain{service: service, native: native}, nil
}

func (k keychain) Get(account string) (string, error) {
	if !validItem(account) {
		return "", errors.New("invalid keychain account")
	}
	var size uint32
	var ptr unsafe.Pointer
	status := k.native.find(0, uint32(len(k.service)), k.service, uint32(len(account)), account, &size, &ptr, nil)
	if ptr != nil {
		defer k.native.free(0, ptr)
	}
	if err := keychainStatus(status); err != nil {
		return "", err
	}
	if ptr == nil || size == 0 || size > maxItemBytes {
		return "", errors.New("invalid keychain credential size")
	}
	return string(unsafe.Slice((*byte)(ptr), size)), nil
}

func (k keychain) Set(account, value string) error {
	if !validItem(account) || !validItem(value) {
		return errors.New("invalid keychain write")
	}
	status := k.native.add(0, uint32(len(k.service)), k.service, uint32(len(account)), account, uint32(len(value)), value, nil)
	if status != itemDuplicate {
		return keychainStatus(status)
	}
	item, err := k.findItem(account)
	if err != nil {
		return err
	}
	defer k.native.release(item)
	return keychainStatus(k.native.modify(item, 0, uint32(len(value)), value))
}

func (k keychain) Delete(account string) error {
	item, err := k.findItem(account)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.native.release(item)
	return keychainStatus(k.native.remove(item))
}

func (k keychain) findItem(account string) (uintptr, error) {
	if !validItem(account) {
		return 0, errors.New("invalid keychain account")
	}
	var item uintptr
	status := k.native.find(0, uint32(len(k.service)), k.service, uint32(len(account)), account, nil, nil, &item)
	if err := keychainStatus(status); err != nil {
		return 0, err
	}
	if item == 0 {
		return 0, errors.New("keychain item reference missing")
	}
	return item, nil
}

func validItem(value string) bool {
	return value != "" && len(value) <= maxItemBytes && !strings.ContainsRune(value, 0)
}

func keychainStatus(status int32) error {
	switch status {
	case 0:
		return nil
	case itemNotFound:
		return ErrNotFound
	default:
		return fmt.Errorf("keychain operation failed (%d)", status)
	}
}
