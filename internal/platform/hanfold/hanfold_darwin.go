//go:build darwin

package hanfold

import (
	"runtime"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ebitengine/purego"
)

const (
	coreFoundationPath = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	cfStringUTF8       = uint32(0x08000100)
	transformName      = "Traditional-Simplified"
)

type cfRange struct {
	location int64
	length   int64
}

type coreFoundationAPI struct {
	stringCreateWithBytes func(uintptr, *byte, int64, uint32, uint8) uintptr
	stringCreateMutable   func(uintptr, int64, uintptr) uintptr
	stringLength          func(uintptr) int64
	stringGetCharacters   func(uintptr, cfRange, *uint16)
	stringTransform       func(uintptr, *cfRange, uintptr, uint8) uint8
	release               func(uintptr)
}

var sharedAPI = sync.OnceValues(loadCoreFoundation)

func loadCoreFoundation() (*coreFoundationAPI, error) {
	library, err := purego.Dlopen(coreFoundationPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	keepLibrary := false
	defer func() {
		if !keepLibrary {
			_ = purego.Dlclose(library)
		}
	}()

	api := &coreFoundationAPI{}
	for _, binding := range []struct {
		destination any
		symbol      string
	}{
		{&api.stringCreateWithBytes, "CFStringCreateWithBytes"},
		{&api.stringCreateMutable, "CFStringCreateMutableCopy"},
		{&api.stringLength, "CFStringGetLength"},
		{&api.stringGetCharacters, "CFStringGetCharacters"},
		{&api.stringTransform, "CFStringTransform"},
		{&api.release, "CFRelease"},
	} {
		address, err := purego.Dlsym(library, binding.symbol)
		if err != nil {
			return nil, err
		}
		purego.RegisterFunc(binding.destination, address)
	}
	keepLibrary = true
	return api, nil
}

func simplified(s string) string {
	if s == "" || !utf8.ValidString(s) {
		return s
	}
	api, err := sharedAPI()
	if err != nil {
		return s
	}

	inputBytes := []byte(s)
	input := api.stringCreateWithBytes(0, &inputBytes[0], int64(len(inputBytes)), cfStringUTF8, 0)
	runtime.KeepAlive(inputBytes)
	if input == 0 {
		return s
	}
	defer api.release(input)

	mutable := api.stringCreateMutable(0, 0, input)
	if mutable == 0 {
		return s
	}
	defer api.release(mutable)

	nameBytes := []byte(transformName)
	name := api.stringCreateWithBytes(0, &nameBytes[0], int64(len(nameBytes)), cfStringUTF8, 0)
	runtime.KeepAlive(nameBytes)
	if name == 0 {
		return s
	}
	defer api.release(name)

	length := api.stringLength(mutable)
	if length <= 0 {
		return s
	}
	wholeString := cfRange{length: length}
	if api.stringTransform(mutable, &wholeString, name, 0) == 0 {
		return s
	}

	length = api.stringLength(mutable)
	if length <= 0 || uint64(length) > uint64(int(^uint(0)>>1)) {
		return s
	}
	characters := make([]uint16, int(length))
	wholeString = cfRange{length: length}
	api.stringGetCharacters(mutable, wholeString, &characters[0])
	runtime.KeepAlive(characters)

	converted := string(utf16.Decode(characters))
	if !utf8.ValidString(converted) || utf8.RuneCountInString(converted) != utf8.RuneCountInString(s) || !sameLineBreaks(s, converted) {
		return s
	}
	return converted
}
