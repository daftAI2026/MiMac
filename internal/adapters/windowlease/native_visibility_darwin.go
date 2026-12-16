//go:build darwin

package windowlease

import (
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"mimac.local/mimac/internal/platform/runningapp"
)

// These symbols are resolved only for adapters that claim application visibility.
var visibilityRuntime struct {
	sync.Once
	booleanTrue, booleanFalse uintptr
	err                       error
}

func (p darwinPresentationProbe) loadVisibilityAPI() error {
	visibilityRuntime.Do(func() {
		api := p.api
		for name, dest := range map[string]*uintptr{"kCFBooleanTrue": &visibilityRuntime.booleanTrue, "kCFBooleanFalse": &visibilityRuntime.booleanFalse} {
			addr, err := purego.Dlsym(api.libraries[0], name)
			if err != nil {
				visibilityRuntime.err = err
				return
			}
			api.copyNative(dest, addr, unsafe.Sizeof(*dest))
			if *dest == 0 {
				visibilityRuntime.err = ErrUnavailable
				return
			}
		}
	})
	return visibilityRuntime.err
}

func (p darwinPresentationProbe) ApplicationVisibility(pid int32, element uintptr) (ApplicationVisibility, error) {
	var state ApplicationVisibility
	if err := p.loadVisibilityAPI(); err != nil {
		return state, err
	}
	api := p.api
	app := api.axCreateApplication(pid)
	if app == 0 {
		return state, ErrUnavailable
	}
	defer api.cfRelease(app)
	api.axSetTimeout(app, 0.15)
	// Hidden and the member list come from the input method. The focused app
	// comes from the system and needs no access to the editor's text or views.
	values, err := api.copyAttributes(app, "AXHidden", "AXWindows")
	if err != nil {
		return state, err
	}
	defer api.cfRelease(values)
	hidden, windows := api.cfArrayValue(values, 0), api.cfArrayValue(values, 1)
	if hidden == 0 || windows == 0 || api.cfGetTypeID(hidden) != api.cfBooleanTypeID() {
		return state, ErrUnavailable
	}
	state.Hidden = api.cfBooleanValue(hidden) != 0
	if api.cfGetTypeID(windows) != api.cfArrayTypeID() {
		return state, ErrUnavailable
	}
	count := api.cfArrayCount(windows)
	if count < 0 || count > presentationMaxAXWindows {
		return state, ErrUnavailable
	}
	state.WindowCount = int(count)
	if element != 0 {
		for i := int64(0); i < count; i++ {
			if item := api.cfArrayValue(windows, i); item != 0 && api.cfEqual(item, element) != 0 {
				state.ContainsElement = true
				break
			}
		}
	}
	front, err := runningapp.FrontmostPID()
	if err != nil {
		return state, err
	}
	state.FocusedPID = front
	return state, nil
}

func (p darwinPresentationProbe) PrepaintApplicationVisibility(pid int32) (ApplicationVisibility, error) {
	var state ApplicationVisibility
	api := p.api
	app := api.axCreateApplication(pid)
	if app == 0 {
		return state, ErrUnavailable
	}
	defer api.cfRelease(app)
	api.axSetTimeout(app, 0.15)
	hidden, code := api.copyAttribute(app, "AXHidden")
	if hidden != 0 {
		defer api.cfRelease(hidden)
	}
	if code != 0 || hidden == 0 || api.cfGetTypeID(hidden) != api.cfBooleanTypeID() {
		return state, ErrUnavailable
	}
	state.Hidden = api.cfBooleanValue(hidden) != 0
	front, err := runningapp.FrontmostPID()
	state.FocusedPID = front
	return state, err
}

func (p darwinPresentationProbe) SetApplicationHidden(pid int32, hidden bool) error {
	if err := p.loadVisibilityAPI(); err != nil {
		return err
	}
	api := p.api
	app := api.axCreateApplication(pid)
	if app == 0 {
		return ErrUnavailable
	}
	defer api.cfRelease(app)
	api.axSetTimeout(app, 0.15)
	value := visibilityRuntime.booleanFalse
	if hidden {
		value = visibilityRuntime.booleanTrue
	}
	if code := api.axSetAttribute(app, api.attributes["AXHidden"], value); code != 0 {
		return fmt.Errorf("AXHidden write returned %d", code)
	}
	return nil
}

type darwinApplicationEvents struct {
	*darwinWindowEventSource
	notices     chan ApplicationNotice
	wake        chan struct{}
	drained     chan struct{}
	mu          sync.Mutex
	pending     []ApplicationNotice
	shownQueued bool
	progress    chan struct{}
}

func (s *darwinApplicationEvents) Events() <-chan ApplicationNotice { return s.notices }

func (s *darwinApplicationEvents) Close() {
	s.darwinWindowEventSource.Close()
	<-s.drained
	for notice := range s.notices {
		if notice.Element != 0 {
			s.api.cfRelease(notice.Element)
		}
	}
}

func (s *darwinApplicationEvents) queuedNoticeProgress() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	if s.progress == nil {
		s.progress = make(chan struct{})
	}
	return s.progress
}

// enqueue keeps the native callback nonblocking and retains every created
// element until delivery or observer teardown. Shown is only a poll wake-up.
func (s *darwinApplicationEvents) enqueue(notice ApplicationNotice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		select {
		case s.notices <- notice:
			return
		default:
		}
	}
	if notice.Event == ApplicationEventShown {
		if s.shownQueued {
			return
		}
		s.shownQueued = true
	}
	s.pending = append(s.pending, notice)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *darwinApplicationEvents) deliver() {
	defer close(s.drained)
	defer close(s.notices)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, notice := range s.pending {
			if notice.Element != 0 {
				s.api.cfRelease(notice.Element)
			}
		}
		s.pending = nil
	}()
	for {
		s.mu.Lock()
		if len(s.pending) == 0 {
			s.mu.Unlock()
			select {
			case <-s.wake:
				continue
			case <-s.done:
				return
			}
		}
		notice := s.pending[0]
		s.mu.Unlock()
		select {
		case s.notices <- notice:
			s.mu.Lock()
			s.pending[0] = ApplicationNotice{}
			s.pending = s.pending[1:]
			if notice.Event == ApplicationEventShown {
				s.shownQueued = false
			}
			if len(s.pending) == 0 {
				s.pending = nil
			}
			if s.progress != nil {
				close(s.progress)
				s.progress = nil
			}
			s.mu.Unlock()
		case <-s.done:
			return
		}
	}
}

var applicationObservers sync.Map
var appAXCallback = purego.NewCallback(func(observer, element, notification, ref uintptr) {
	value, ok := applicationObservers.Load(observer)
	if !ok {
		return
	}
	source := value.(*darwinApplicationEvents)
	notice := ApplicationNotice{Event: ApplicationEvent(ref), receivedAt: time.Now()}
	if notice.Event == ApplicationEventWindowCreated && element != 0 {
		notice.Element = source.api.cfRetain(element)
	}
	source.enqueue(notice)
})

func (p darwinPresentationProbe) WatchApplication(pid int32) (ApplicationEventSource, error) {
	app := p.api.axCreateApplication(pid)
	if app == 0 {
		return nil, ErrUnavailable
	}
	source := &darwinApplicationEvents{
		darwinWindowEventSource: &darwinWindowEventSource{api: p.api, element: app, stop: make(chan struct{}), done: make(chan struct{})},
		notices:                 make(chan ApplicationNotice, 8),
		wake:                    make(chan struct{}, 1),
		drained:                 make(chan struct{}),
	}
	go source.deliver()
	ready := make(chan error, 1)
	go func() {
		defer close(source.done)
		defer p.api.cfRelease(app)
		source.observe(pid, ready, appAXCallback, []axSubscription{
			{"AXWindowCreated", uintptr(ApplicationEventWindowCreated)},
			{"AXApplicationShown", uintptr(ApplicationEventShown)},
		}, func(observer uintptr) func() {
			applicationObservers.Store(observer, source)
			return func() { applicationObservers.Delete(observer) }
		})
	}()
	if err := <-ready; err != nil {
		source.Close()
		return nil, err
	}
	return source, nil
}
