package keyboard

import (
	"context"
	"sort"
	"sync"
	"time"
)

// Device is one keyboard interface observed in the current IORegistry snapshot.
// RegistryID is only a session-local identity. BatteryPercent is nil when no
// unambiguous, valid system reading was available.
type Device struct {
	RegistryID     uint64
	Product        string
	Transport      string
	VendorID       uint32
	ProductID      uint32
	BuiltIn        bool
	BatteryPercent *int
}

type Inventory struct {
	ReadAt  time.Time
	Devices []Device
}

type usagePair struct {
	Page  int64
	Usage int64
}

type deviceRecord struct {
	Device
	Virtual         bool
	PrimaryPage     int64
	PrimaryUsage    int64
	UsagePairs      []usagePair
	OwnBatteryValue *int
}

func isKeyboardUsage(primaryPage, primaryUsage int64, pairs []usagePair) bool {
	if primaryPage == 1 && primaryUsage == 6 {
		return true
	}
	for _, pair := range pairs {
		if pair.Page == 1 && pair.Usage == 6 {
			return true
		}
	}
	return false
}

func validBatteryPercent(value int64) (*int, bool) {
	if value < 0 || value > 100 {
		return nil, false
	}
	percent := int(value)
	return &percent, true
}

type deviceIdentity struct{ vendor, product uint32 }

// These IDs identify an existing non-keyboard profile in this application.
// They are excluded from the keyboard inventory even if their HID interface
// advertises keyboard usage.
var otherProfileDevices = map[deviceIdentity]struct{}{
	{vendor: 0x2717, product: 0x32b8}: {},
}

func usableKeyboard(record deviceRecord) bool {
	if record.Virtual || !isKeyboardUsage(record.PrimaryPage, record.PrimaryUsage, record.UsagePairs) {
		return false
	}
	_, knownOtherProfile := otherProfileDevices[deviceIdentity{record.VendorID, record.ProductID}]
	return !knownOtherProfile
}

func makeInventory(records []deviceRecord, serviceBattery map[uint64][]int, readAt time.Time) Inventory {
	devices := make([]Device, 0, len(records))
	for _, record := range records {
		if !usableKeyboard(record) {
			continue
		}
		var values []int
		if record.OwnBatteryValue != nil && *record.OwnBatteryValue >= 0 && *record.OwnBatteryValue <= 100 {
			values = append(values, *record.OwnBatteryValue)
		}
		values = append(values, serviceBattery[record.RegistryID]...)
		if percent, ok := unambiguousPercent(values); ok {
			record.BatteryPercent = &percent
		} else {
			record.BatteryPercent = nil
		}
		devices = append(devices, record.Device)
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].RegistryID < devices[j].RegistryID })
	return Inventory{ReadAt: readAt, Devices: devices}
}

func unambiguousPercent(values []int) (int, bool) {
	found := false
	var result int
	for _, value := range values {
		if value < 0 || value > 100 {
			continue
		}
		if found && result != value {
			return 0, false
		}
		found, result = true, value
	}
	return result, found
}

type inventoryResult struct {
	inventory Inventory
	err       error
}

type inventoryFlight struct {
	done    chan struct{}
	result  inventoryResult
	waiters int
}

// InventoryReader coalesces concurrent on-demand reads and retains no snapshot
// after a read completes. It never starts a poller or returns stale data.
type InventoryReader struct {
	mu     sync.Mutex
	read   func(context.Context) (Inventory, error)
	flight *inventoryFlight
}

func newInventoryReader(read func(context.Context) (Inventory, error)) *InventoryReader {
	return &InventoryReader{read: read}
}

func (r *InventoryReader) Snapshot(ctx context.Context) (Inventory, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Inventory{}, err
	}
	r.mu.Lock()
	if current := r.flight; current != nil {
		current.waiters++
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return Inventory{}, ctx.Err()
		case <-current.done:
			return cloneInventory(current.result.inventory), current.result.err
		}
	}
	current := &inventoryFlight{done: make(chan struct{})}
	r.flight = current
	r.mu.Unlock()

	current.result.inventory, current.result.err = r.read(ctx)
	r.mu.Lock()
	r.flight = nil
	close(current.done)
	r.mu.Unlock()
	return cloneInventory(current.result.inventory), current.result.err
}

func cloneInventory(source Inventory) Inventory {
	clone := Inventory{ReadAt: source.ReadAt, Devices: append([]Device(nil), source.Devices...)}
	for i := range clone.Devices {
		if source.Devices[i].BatteryPercent != nil {
			value := *source.Devices[i].BatteryPercent
			clone.Devices[i].BatteryPercent = &value
		}
	}
	return clone
}

var defaultInventoryReader = newInventoryReader(readNativeInventory)

// ReadInventory performs a fresh, on-demand hardware read. Concurrent callers
// share only the in-flight read; later calls always query the system again.
func ReadInventory(ctx context.Context) (Inventory, error) {
	return defaultInventoryReader.Snapshot(ctx)
}
