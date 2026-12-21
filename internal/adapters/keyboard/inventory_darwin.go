//go:build darwin

package keyboard

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

const cfStringEncodingUTF8 uint32 = 0x08000100

type registryAPI struct {
	matching       func(string) uintptr
	services       func(uint32, uintptr, *uint32) int32
	next           func(uint32) uint32
	iteratorValid  func(uint32) uint8
	releaseObject  func(uint32) int32
	entryID        func(uint32, *uint64) int32
	property       func(uint32, uintptr, uintptr, uint32) uintptr
	parent         func(uint32, string, *uint32) int32
	conforms       func(uint32, string) bool
	cfRelease      func(uintptr)
	typeID         func(uintptr) uint64
	stringType     func() uint64
	numberType     func() uint64
	numberIsFloat  func(uintptr) bool
	booleanType    func() uint64
	arrayType      func() uint64
	dictionaryType func() uint64
	makeString     func(uintptr, string, uint32) uintptr
	stringBytes    func(uintptr, *byte, int64, uint32) bool
	number         func(uintptr, int64, *int64) bool
	boolean        func(uintptr) bool
	arrayCount     func(uintptr) int64
	arrayValue     func(uintptr, int64) uintptr
	dictionaryGet  func(uintptr, uintptr) uintptr
}

var registryRuntime struct {
	once sync.Once
	api  registryAPI
	err  error
}

func loadRegistryAPI() (*registryAPI, error) {
	registryRuntime.once.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			registryRuntime.err = err
			return
		}
		io, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			registryRuntime.err = err
			return
		}
		a := &registryRuntime.api
		for _, binding := range []struct {
			library uintptr
			dest    any
			symbol  string
		}{
			{io, &a.matching, "IOServiceMatching"}, {io, &a.services, "IOServiceGetMatchingServices"},
			{io, &a.next, "IOIteratorNext"}, {io, &a.iteratorValid, "IOIteratorIsValid"},
			{io, &a.releaseObject, "IOObjectRelease"}, {io, &a.entryID, "IORegistryEntryGetRegistryEntryID"},
			{io, &a.property, "IORegistryEntryCreateCFProperty"}, {io, &a.parent, "IORegistryEntryGetParentEntry"},
			{io, &a.conforms, "IOObjectConformsTo"},
			{cf, &a.cfRelease, "CFRelease"}, {cf, &a.typeID, "CFGetTypeID"},
			{cf, &a.stringType, "CFStringGetTypeID"}, {cf, &a.numberType, "CFNumberGetTypeID"},
			{cf, &a.numberIsFloat, "CFNumberIsFloatType"},
			{cf, &a.booleanType, "CFBooleanGetTypeID"}, {cf, &a.arrayType, "CFArrayGetTypeID"},
			{cf, &a.dictionaryType, "CFDictionaryGetTypeID"}, {cf, &a.makeString, "CFStringCreateWithCString"},
			{cf, &a.stringBytes, "CFStringGetCString"}, {cf, &a.number, "CFNumberGetValue"},
			{cf, &a.boolean, "CFBooleanGetValue"}, {cf, &a.arrayCount, "CFArrayGetCount"},
			{cf, &a.arrayValue, "CFArrayGetValueAtIndex"}, {cf, &a.dictionaryGet, "CFDictionaryGetValue"},
		} {
			address, err := purego.Dlsym(binding.library, binding.symbol)
			if err != nil {
				registryRuntime.err = fmt.Errorf("keyboard: resolve registry symbol %s: %w", binding.symbol, err)
				return
			}
			purego.RegisterFunc(binding.dest, address)
		}
	})
	return &registryRuntime.api, registryRuntime.err
}

func readNativeInventory(ctx context.Context) (Inventory, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Inventory{}, err
	}
	a, err := loadRegistryAPI()
	if err != nil {
		return Inventory{}, fmt.Errorf("keyboard: registry unavailable: %w", err)
	}
	devices := make([]deviceRecord, 0)
	deviceIDs := make(map[uint64]struct{})
	err = a.enumerate("IOHIDDevice", func(entry uint32) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		record, ok := a.readDevice(entry)
		if !ok {
			return nil
		}
		devices = append(devices, record)
		deviceIDs[record.RegistryID] = struct{}{}
		return nil
	})
	if err != nil {
		return Inventory{}, err
	}
	serviceBattery := make(map[uint64][]int)
	err = a.enumerate("AppleDeviceManagementHIDEventService", func(entry uint32) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		value, ok := a.integer(entry, "BatteryPercent")
		if !ok || value < 0 || value > 100 {
			return nil
		}
		deviceID, ok := a.keyboardAncestor(entry, deviceIDs)
		if ok {
			serviceBattery[deviceID] = append(serviceBattery[deviceID], int(value))
		}
		return nil
	})
	if err != nil {
		return Inventory{}, err
	}
	return makeInventory(devices, serviceBattery, time.Now()), nil
}

func (a *registryAPI) enumerate(class string, visit func(uint32) error) error {
	matching := a.matching(class)
	if matching == 0 {
		return fmt.Errorf("keyboard: create %s matching dictionary", class)
	}
	var iterator uint32
	status := a.services(0, matching, &iterator) // Consumes matching, including failure cases.
	if status != 0 {
		if iterator != 0 {
			a.releaseObject(iterator)
		}
		return fmt.Errorf("keyboard: %s query status %d", class, status)
	}
	if iterator == 0 {
		return nil
	}
	defer a.releaseObject(iterator)
	for entry := a.next(iterator); entry != 0; entry = a.next(iterator) {
		err := visit(entry)
		a.releaseObject(entry)
		if err != nil {
			return err
		}
	}
	if a.iteratorValid(iterator) == 0 {
		return fmt.Errorf("keyboard: %s iterator became invalid", class)
	}
	return nil
}

func (a *registryAPI) get(entry uint32, name string) uintptr {
	key := a.makeString(0, name, cfStringEncodingUTF8)
	if key == 0 {
		return 0
	}
	defer a.cfRelease(key)
	return a.property(entry, key, 0, 0)
}

func (a *registryAPI) integer(entry uint32, name string) (int64, bool) {
	value := a.get(entry, name)
	if value == 0 {
		return 0, false
	}
	defer a.cfRelease(value)
	return a.numberValue(value)
}

func (a *registryAPI) booleanProperty(entry uint32, name string) bool {
	value := a.get(entry, name)
	if value == 0 {
		return false
	}
	defer a.cfRelease(value)
	if a.typeID(value) == a.booleanType() {
		return a.boolean(value)
	}
	if a.typeID(value) == a.numberType() {
		var result int64
		return a.number(value, 4, &result) && result == 1
	}
	return false
}

func (a *registryAPI) text(entry uint32, name string) string {
	value := a.get(entry, name)
	if value == 0 {
		return ""
	}
	defer a.cfRelease(value)
	if a.typeID(value) != a.stringType() {
		return ""
	}
	var buffer [1024]byte
	if !a.stringBytes(value, &buffer[0], int64(len(buffer)), cfStringEncodingUTF8) {
		return ""
	}
	for index, b := range buffer {
		if b == 0 {
			return string(buffer[:index])
		}
	}
	return ""
}

func (a *registryAPI) usagePairs(entry uint32) []usagePair {
	value := a.get(entry, "DeviceUsagePairs")
	if value == 0 {
		return nil
	}
	defer a.cfRelease(value)
	if a.typeID(value) != a.arrayType() {
		return nil
	}
	count := a.arrayCount(value)
	if count <= 0 || count > 256 {
		return nil
	}
	pageKey, usageKey := a.makeString(0, "UsagePage", cfStringEncodingUTF8), a.makeString(0, "Usage", cfStringEncodingUTF8)
	if pageKey == 0 || usageKey == 0 {
		if pageKey != 0 {
			a.cfRelease(pageKey)
		}
		if usageKey != 0 {
			a.cfRelease(usageKey)
		}
		return nil
	}
	defer a.cfRelease(pageKey)
	defer a.cfRelease(usageKey)
	pairs := make([]usagePair, 0, int(count))
	for index := int64(0); index < count; index++ {
		dictionary := a.arrayValue(value, index)
		if dictionary == 0 || a.typeID(dictionary) != a.dictionaryType() {
			continue
		}
		page, pageOK := a.numberValue(a.dictionaryGet(dictionary, pageKey))
		usage, usageOK := a.numberValue(a.dictionaryGet(dictionary, usageKey))
		if pageOK && usageOK {
			pairs = append(pairs, usagePair{Page: page, Usage: usage})
		}
	}
	return pairs
}

func (a *registryAPI) numberValue(value uintptr) (int64, bool) {
	if value == 0 || a.typeID(value) != a.numberType() || a.numberIsFloat(value) {
		return 0, false
	}
	var result int64
	if !a.number(value, 4, &result) {
		return 0, false
	}
	return result, true
}

func (a *registryAPI) readDevice(entry uint32) (deviceRecord, bool) {
	primaryPage, pageOK := a.integer(entry, "PrimaryUsagePage")
	primaryUsage, usageOK := a.integer(entry, "PrimaryUsage")
	if !pageOK {
		primaryPage = 0
	}
	if !usageOK {
		primaryUsage = 0
	}
	pairs := a.usagePairs(entry)
	virtual := a.booleanProperty(entry, "HIDVirtualDevice")
	if !isKeyboardUsage(primaryPage, primaryUsage, pairs) || virtual {
		return deviceRecord{}, false
	}
	vendor, vendorOK := a.integer(entry, "VendorID")
	product, productOK := a.integer(entry, "ProductID")
	if vendorOK && productOK && vendor >= 0 && product >= 0 && vendor <= int64(^uint32(0)) && product <= int64(^uint32(0)) {
		if _, blocked := otherProfileDevices[deviceIdentity{uint32(vendor), uint32(product)}]; blocked {
			return deviceRecord{}, false
		}
	}
	var id uint64
	if a.entryID(entry, &id) != 0 || id == 0 {
		return deviceRecord{}, false
	}
	var ownBattery *int
	if value, ok := a.integer(entry, "BatteryPercent"); ok {
		ownBattery, _ = validBatteryPercent(value)
	}
	record := deviceRecord{Device: Device{RegistryID: id, Product: a.text(entry, "Product"),
		Transport: a.text(entry, "Transport"), BuiltIn: a.booleanProperty(entry, "Built-In")},
		Virtual: virtual, PrimaryPage: primaryPage,
		PrimaryUsage: primaryUsage, UsagePairs: pairs, OwnBatteryValue: ownBattery}
	if vendorOK && vendor >= 0 && vendor <= int64(^uint32(0)) {
		record.VendorID = uint32(vendor)
	}
	if productOK && product >= 0 && product <= int64(^uint32(0)) {
		record.ProductID = uint32(product)
	}
	return record, true
}

func (a *registryAPI) keyboardAncestor(service uint32, keyboardIDs map[uint64]struct{}) (uint64, bool) {
	const maxParentDepth = 24
	current := service
	currentOwned := false
	var candidate uint64
	for depth := 0; depth < maxParentDepth; depth++ {
		var parent uint32
		status := a.parent(current, "IOService", &parent)
		if currentOwned {
			a.releaseObject(current)
			currentOwned = false
		}
		if status != 0 {
			return 0, false
		}
		if parent == 0 {
			return candidate, candidate != 0
		}
		if a.conforms(parent, "IOHIDDevice") {
			var id uint64
			validID := a.entryID(parent, &id) == 0 && id != 0
			if !validID {
				a.releaseObject(parent)
				return 0, false
			}
			if _, ok := keyboardIDs[id]; ok {
				if candidate != 0 && candidate != id {
					a.releaseObject(parent)
					return 0, false
				}
				candidate = id
			}
			// Keep walking to prove there is no second keyboard ancestor before
			// the transport boundary.
			current, currentOwned = parent, true
			continue
		}
		if registryParentBoundary(a, parent) {
			a.releaseObject(parent)
			return candidate, candidate != 0
		}
		current, currentOwned = parent, true
	}
	if currentOwned {
		a.releaseObject(current)
	}
	return 0, false
}

func registryParentBoundary(a *registryAPI, entry uint32) bool {
	for _, class := range []string{"IOUSBHostDevice", "IOUSBHostInterface", "IOUSBHostController", "IOUSBInterface", "IOUSBDevice", "IOUSBHub", "IOBluetoothDevice", "IOBluetoothHostController"} {
		if a.conforms(entry, class) {
			return true
		}
	}
	return false
}
