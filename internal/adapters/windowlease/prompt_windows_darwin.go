//go:build darwin

package windowlease

import "runtime"

// promptDarwinProbe belongs to one baseline and its one discovery worker.
type promptDarwinProbe struct {
	darwinPresentationProbe
	beforeAll     map[uint32]struct{}
	beforeVisible map[uint32]struct{}
	ownerIDs      []uintptr
}

func LoadPromptDarwinProbe() (Probe, error) {
	api, err := loadPresentationNativeAPI()
	if err != nil {
		return nil, err
	}
	return &promptDarwinProbe{darwinPresentationProbe: darwinPresentationProbe{api: api}}, nil
}

func (p *promptDarwinProbe) WindowNumbers(pid int32) (map[uint32]struct{}, error) {
	if pid <= 0 {
		return nil, ErrUnavailable
	}
	all, err := p.api.windowIDsExcept(0, nil)
	if err != nil {
		return nil, err
	}
	ownerIDs, err := p.api.ownerWindowIDs(pid)
	if err != nil {
		return nil, err
	}
	visible, err := p.api.windowIDsExcept(presentationOnScreenWindows, nil)
	if err != nil {
		return nil, err
	}
	p.beforeAll = windowIDSet(mergeWindowIDs(all, ownerIDs, nil))
	p.beforeVisible = windowIDSet(visible)
	p.ownerIDs = ownerIDs
	return p.beforeVisible, nil
}

func (p *promptDarwinProbe) WindowNumbersIncludingOffscreen(pid int32) (map[uint32]struct{}, error) {
	if pid <= 0 || p.beforeAll == nil {
		return nil, ErrUnavailable
	}
	return p.beforeAll, nil
}

func (p *promptDarwinProbe) Windows(pid int32, excluded map[uint32]struct{}) ([]Window, error) {
	windows, err := p.VisibleCandidates(pid, excluded)
	if err != nil {
		return nil, err
	}
	return p.ClassifyVisibleCandidate(pid, windows)
}

func (p *promptDarwinProbe) VisibleCandidates(pid int32, excluded map[uint32]struct{}) ([]Window, error) {
	if p.beforeVisible == nil {
		return nil, ErrUnavailable
	}
	ids, err := p.api.windowIDsExcept(presentationOnScreenWindows, excluded)
	if err != nil {
		return nil, err
	}
	return p.api.describeWindows(pid, ids)
}

func (p *promptDarwinProbe) ClassifyVisibleCandidate(pid int32, records []Window) ([]Window, error) {
	return p.matchSingleWindow(pid, records)
}

func (p *promptDarwinProbe) WindowForPrepaint(pid int32, element uintptr) (Window, int, bool, error) {
	visibleCount := 0
	window, _, found, err := p.matchNotifiedElement(pid, element, func() ([]Window, error) {
		if p.beforeAll == nil {
			return nil, ErrUnavailable
		}
		created, err := p.api.windowIDsExcept(0, p.beforeAll)
		if err != nil {
			return nil, err
		}
		visible, err := p.api.windowIDsExcept(presentationOnScreenWindows, p.beforeVisible)
		if err != nil {
			return nil, err
		}
		visibleIDs := windowIDSet(visible)
		// Include old same-owner windows in the geometry join. An old AX
		// element can otherwise be misidentified as a new CG row at its frame.
		ids := mergeWindowIDs(created, visible, p.ownerIDs)
		windows, err := p.api.describeWindows(pid, ids)
		for _, row := range windows {
			if _, visible := visibleIDs[row.ID]; visible {
				visibleCount++
			}
		}
		return windows, err
	})
	return window, visibleCount, found, err
}

func (api *presentationNativeAPI) ownerWindowIDs(pid int32) ([]uintptr, error) {
	list := api.windowList(0, 0)
	if list == 0 {
		return nil, ErrUnavailable
	}
	defer api.cfRelease(list)
	count := api.cfArrayCount(list)
	if count < 0 || count > presentationMaxWindowCount {
		return nil, ErrUnavailable
	}
	var ids []uintptr
	for index := int64(0); index < count; index++ {
		row := api.cfArrayValue(list, index)
		if row == 0 || api.numberValue(api.cfDictionaryGet(row, api.keyWindowOwnerPID)) != int64(pid) {
			continue
		}
		id := api.numberValue(api.cfDictionaryGet(row, api.keyWindowNumber))
		if id > 0 && id <= int64(^uint32(0)) {
			ids = append(ids, uintptr(id))
		}
	}
	return ids, nil
}

func mergeWindowIDs(created, visible, existing []uintptr) []uintptr {
	ids := created
	seen := windowIDSet(created)
	for _, group := range [][]uintptr{visible, existing} {
		for _, id := range group {
			if _, duplicate := seen[uint32(id)]; duplicate {
				continue
			}
			seen[uint32(id)] = struct{}{}
			ids = append(ids, id)
		}
	}
	return ids
}

func (api *presentationNativeAPI) windowIDsExcept(options uint32, excluded map[uint32]struct{}) ([]uintptr, error) {
	list := api.windowIDs(options, 0)
	if list == 0 {
		return nil, ErrUnavailable
	}
	defer api.cfRelease(list)
	count := api.cfArrayCount(list)
	if count < 0 || count > presentationMaxWindowCount {
		return nil, ErrUnavailable
	}
	if count == 0 {
		return nil, nil
	}
	// CGWindowListCreate stores IDs as pointer-sized integers, not CFNumbers.
	rawIDs := make([]uintptr, count)
	api.cfArrayGetValues(list, presentationCFRange{Length: count}, &rawIDs[0])
	result := rawIDs[:0]
	for _, raw := range rawIDs {
		id := uint32(raw)
		if id == 0 || uintptr(id) != raw {
			return nil, ErrUnavailable
		}
		if _, exists := excluded[id]; !exists {
			result = append(result, raw)
		}
	}
	return result, nil
}

func windowIDSet(ids []uintptr) map[uint32]struct{} {
	result := make(map[uint32]struct{}, len(ids))
	for _, raw := range ids {
		result[uint32(raw)] = struct{}{}
	}
	return result
}

func (api *presentationNativeAPI) describeWindows(pid int32, ids []uintptr) ([]Window, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	list := api.cfArrayCreate(0, &ids[0], int64(len(ids)), 0)
	runtime.KeepAlive(ids)
	if list == 0 {
		return nil, ErrUnavailable
	}
	defer api.cfRelease(list)
	details := api.windowDescriptions(list)
	if details == 0 {
		return nil, ErrUnavailable
	}
	defer api.cfRelease(details)
	return api.readWindowRecords(pid, details, nil)
}
