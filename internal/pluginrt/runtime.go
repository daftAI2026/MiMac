// Package pluginrt provides a small, compile-time plugin lifecycle runtime.
// Calls are expected to be serialized by the host; the runtime creates no
// goroutines and deliberately has no platform-specific dependencies.
package pluginrt

import (
	"errors"
	"fmt"
	"strings"
)

// StopFunc cleans up a module Start attempt, including a partially failed one.
// Start must return a non-nil StopFunc on every path. If a failed Start has
// already cleaned up everything, it must return a no-op StopFunc; nil means the
// runtime cannot establish that the module's resources are clean.
type StopFunc func() error

// Manifest describes one statically registered module and its dependencies.
// Start must always return a non-nil StopFunc, including when it returns an
// error. A successful Start with nil StopFunc is a contract failure and faults
// the module while retaining its dependencies.
type Manifest struct {
	ID       string
	Requires []string
	Start    func() (StopFunc, error)
}

var (
	// ErrRuntimeClosed indicates that no modules can be enabled after Close.
	ErrRuntimeClosed = errors.New("plugin runtime is closed")
	// ErrRuntimeBusy indicates a mutating method was called from a lifecycle callback.
	ErrRuntimeBusy = errors.New("plugin runtime is busy in a lifecycle callback")
	// ErrUnknownModule indicates that an ID was not part of the fixed manifest set.
	ErrUnknownModule = errors.New("unknown plugin module")
	// ErrModuleFaulted indicates that cleanup may have left module resources active.
	ErrModuleFaulted = errors.New("plugin module is faulted")
	// ErrNilStopFunc indicates that Start did not provide the required cleanup function.
	ErrNilStopFunc = errors.New("plugin Start returned a nil StopFunc")
)

type moduleState uint8

const (
	stateInactive moduleState = iota
	stateActive
	stateFaulted
)

type module struct {
	id                   string
	start                func() (StopFunc, error)
	index                int
	requires, dependents []*module
	state                moduleState
	stop                 StopFunc
	faultErr             error
}

// Runtime owns the lifecycle state for a fixed set of manifests. Its methods
// must be called serially by the host, typically on the main thread.
type Runtime struct {
	modules       map[string]*module
	order         []*module // dependency-first, stable relative to manifest order
	closed        bool
	busy          bool
	after         []func()
	cleanupErrors []error
}

// New validates and registers a fixed set of modules. It does not start them.
func New(manifests ...Manifest) (*Runtime, error) {
	r := &Runtime{modules: make(map[string]*module, len(manifests))}
	for _, manifest := range manifests {
		if strings.TrimSpace(manifest.ID) == "" || manifest.ID != strings.TrimSpace(manifest.ID) {
			return nil, fmt.Errorf("plugin module ID must be non-empty and have no surrounding whitespace: %q", manifest.ID)
		}
		if _, exists := r.modules[manifest.ID]; exists {
			return nil, fmt.Errorf("duplicate plugin module ID %q", manifest.ID)
		}
		if manifest.Start == nil {
			return nil, fmt.Errorf("plugin module %q has no Start function", manifest.ID)
		}
		r.modules[manifest.ID] = &module{id: manifest.ID, start: manifest.Start}
	}

	for _, manifest := range manifests {
		id := manifest.ID
		m := r.modules[id]
		seen := make(map[string]struct{}, len(manifest.Requires))
		for _, dependency := range manifest.Requires {
			if strings.TrimSpace(dependency) == "" || dependency != strings.TrimSpace(dependency) {
				return nil, fmt.Errorf("plugin module %q has invalid dependency ID %q", id, dependency)
			}
			if dependency == id {
				return nil, fmt.Errorf("plugin module %q depends on itself", id)
			}
			if _, exists := seen[dependency]; exists {
				return nil, fmt.Errorf("plugin module %q repeats dependency %q", id, dependency)
			}
			seen[dependency] = struct{}{}
			dep := r.modules[dependency]
			if dep == nil {
				return nil, fmt.Errorf("plugin module %q requires missing module %q", id, dependency)
			}
			m.requires = append(m.requires, dep)
		}
	}

	marks := make(map[*module]uint8, len(r.modules))
	var visit func(*module) error
	visit = func(m *module) error {
		switch marks[m] {
		case 1:
			return fmt.Errorf("plugin dependency cycle includes %q", m.id)
		case 2:
			return nil
		}
		marks[m] = 1
		for _, dep := range m.requires {
			if err := visit(dep); err != nil {
				return err
			}
		}
		for _, dep := range m.requires {
			dep.dependents = append(dep.dependents, m)
		}
		marks[m] = 2
		m.index = len(r.order)
		r.order = append(r.order, m)
		return nil
	}
	for _, manifest := range manifests {
		if err := visit(r.modules[manifest.ID]); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Active reports whether a module is active, including a faulted module whose
// failed cleanup may have left resources in use.
func (r *Runtime) Active(id string) bool {
	if r == nil {
		return false
	}
	m := r.modules[id]
	return m != nil && m.state != stateInactive
}

// Failure returns the retained cleanup or lifecycle-contract failure for id.
// Active alone cannot distinguish a healthy module from resources retained
// after failed cleanup. This query never retries cleanup or changes state.
// A nil runtime or unknown module has no recorded failure and returns nil.
func (r *Runtime) Failure(id string) error {
	if r == nil {
		return nil
	}
	m := r.modules[id]
	if m == nil {
		return nil
	}
	return m.faultErr
}

// AfterLifecycle queues work only inside a lifecycle transaction. Callbacks
// run on the owner thread after rollback and before returning to the host.
// Close discards pending configuration.
func (r *Runtime) AfterLifecycle(fn func()) bool {
	if r == nil || !r.busy {
		return false
	}
	if !r.closed {
		r.after = append(r.after, fn)
	}
	return true
}

func (r *Runtime) finishLifecycle() {
	callbacks := r.after
	r.after = nil
	r.busy = false
	for _, fn := range callbacks {
		fn()
	}
}

func (r *Runtime) lookup(id string) (*module, error) {
	if r.busy {
		return nil, ErrRuntimeBusy
	}
	if r.closed {
		return nil, ErrRuntimeClosed
	}
	m := r.modules[id]
	if m == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownModule, id)
	}
	return m, nil
}

func (m *module) failure() error {
	return errors.Join(ErrModuleFaulted, fmt.Errorf("module %q: %w", m.id, m.faultErr))
}

// Enable starts missing dependencies in stable topological order. Active
// modules already pin a healthy dependency chain, so stop traversal there.
func (r *Runtime) Enable(id string) error {
	root, err := r.lookup(id)
	if err != nil || root.state == stateActive {
		return err
	}
	r.busy = true
	defer r.finishLifecycle()

	// One reverse pass marks each required vertex at most once, even when
	// many branches share a dependency. Preflight all faults before Start.
	order := r.order[:root.index+1]
	needed := make([]bool, len(order))
	needed[root.index] = true
	for i := len(order) - 1; i >= 0; i-- {
		if needed[i] {
			for _, dep := range order[i].requires {
				if dep.state != stateActive {
					needed[dep.index] = true
				}
			}
		}
	}
	var plan []*module
	for i, m := range order {
		if !needed[i] {
			continue
		}
		if m.state == stateFaulted {
			return m.failure()
		}
		plan = append(plan, m)
	}
	for i, m := range plan {
		stop, err := m.start()
		if err != nil {
			err = fmt.Errorf("start module %q: %w", m.id, err)
		}
		m.state, m.stop = stateActive, stop
		if stop == nil || err != nil {
			var cleanup error
			if stop == nil {
				cleanup = fmt.Errorf("%w: module %q", ErrNilStopFunc, m.id)
				if err != nil {
					cleanup = errors.Join(cleanup, err)
				}
				r.fault(m, cleanup)
			} else {
				cleanup = r.stopModule(m, "rollback failed Start for")
			}
			return errors.Join(err, cleanup, r.stopReverse(plan[:i]))
		}
	}
	return nil
}

// Disable never stops dependents on the caller's behalf.
func (r *Runtime) Disable(id string) error {
	m, err := r.lookup(id)
	if err != nil || m.state == stateInactive {
		return err
	}
	if m.state == stateFaulted {
		return m.failure()
	}
	if dependent := m.activeDependent(); dependent != nil {
		return fmt.Errorf("cannot disable module %q while active module %q depends on it", id, dependent.id)
	}
	r.busy = true
	defer r.finishLifecycle()
	return r.stopModule(m, "stop")
}

// Close and rollback share the same reverse traversal. A failed stop pins
// its dependencies while independent branches continue to release.
func (r *Runtime) Close() error {
	if r.busy {
		return ErrRuntimeBusy
	}
	if !r.closed {
		r.busy, r.closed = true, true
		defer r.finishLifecycle()
		r.stopReverse(r.order)
	}
	return errors.Join(r.cleanupErrors...)
}

// Every active or faulted module keeps all direct dependencies active.
// Thus the first active transitive dependent must be a direct dependent.
// Reverse edges were appended in the same stable order as r.order.
func (m *module) activeDependent() *module {
	for _, d := range m.dependents {
		if d.state != stateInactive {
			return d
		}
	}
	return nil
}

func (r *Runtime) stopReverse(plan []*module) error {
	first := len(r.cleanupErrors)
	for i := len(plan) - 1; i >= 0; i-- {
		m := plan[i]
		if m.state == stateActive && m.activeDependent() == nil {
			r.stopModule(m, "stop")
		}
	}
	return errors.Join(r.cleanupErrors[first:]...)
}

func (r *Runtime) fault(m *module, err error) {
	m.state, m.faultErr = stateFaulted, err
	r.cleanupErrors = append(r.cleanupErrors, err)
}

// Consume Stop before calling out. Active remains true during cleanup, even
// for partial starts. A fault retains the cause but never the spent closure.
func (r *Runtime) stopModule(m *module, action string) error {
	stop := m.stop
	if stop == nil {
		return errors.Join(ErrModuleFaulted, fmt.Errorf("module %q Stop has already been called", m.id))
	}
	m.stop = nil
	if err := stop(); err != nil {
		cleanup := fmt.Errorf("%s module %q: %w", action, m.id, err)
		r.fault(m, cleanup)
		return cleanup
	}
	m.state = stateInactive
	return nil
}
