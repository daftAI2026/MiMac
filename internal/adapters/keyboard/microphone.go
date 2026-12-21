package keyboard

import "sync"

// MicrophoneAuthorization is the system's current audio capture permission.
type MicrophoneAuthorization uint8

const (
	Unknown MicrophoneAuthorization = iota
	NotDetermined
	Restricted
	Denied
	Authorized
)

type microphonePermission struct {
	statusFn   func() MicrophoneAuthorization
	requestFn  func()
	mu         sync.Mutex
	requesting bool
}

func newMicrophonePermission(status func() MicrophoneAuthorization, request func()) *microphonePermission {
	return &microphonePermission{statusFn: status, requestFn: request}
}

func (p *microphonePermission) status() MicrophoneAuthorization {
	if p == nil || p.statusFn == nil {
		return Unknown
	}
	return p.statusFn()
}

func (p *microphonePermission) authorized() bool { return p.status() == Authorized }

// request starts the system request only while permission is undetermined.
// The operation runs asynchronously so a UI event handler never waits on it.
func (p *microphonePermission) request() MicrophoneAuthorization {
	status := p.status()
	if status != NotDetermined || p == nil || p.requestFn == nil {
		return status
	}
	p.mu.Lock()
	if p.requesting {
		p.mu.Unlock()
		return status
	}
	p.requesting = true
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			p.requesting = false
			p.mu.Unlock()
		}()
		p.requestFn()
	}()
	return status
}

var systemMicrophonePermission = newMicrophonePermission(nativeMicrophoneAuthorizationStatus, nativeRequestMicrophone)

// MicrophoneAuthorizationStatus only reads the OS permission state.
func MicrophoneAuthorizationStatus() MicrophoneAuthorization {
	return systemMicrophonePermission.status()
}

// MicrophoneAuthorized reports whether the OS currently grants audio capture.
func MicrophoneAuthorized() bool { return systemMicrophonePermission.authorized() }

// RequestMicrophone starts an explicit system permission request when the
// current state is NotDetermined. Call it only from a user-initiated action.
// It returns immediately with the status observed before the request.
func RequestMicrophone() MicrophoneAuthorization { return systemMicrophonePermission.request() }
