package atvv

import (
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDeviceTransport struct {
	mu sync.Mutex

	handler     NativeEventHandler
	readyErr    error
	stopErr     error
	stopIDs     []byte
	closeErrors []error
	closeCalls  int
	autoStop    bool
}

func (f *fakeDeviceTransport) Ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	err := f.readyErr
	f.mu.Unlock()
	return err
}

func (f *fakeDeviceTransport) RequestStop(ctx context.Context, streamID byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.stopIDs = append(f.stopIDs, streamID)
	err := f.stopErr
	autoStop := f.autoStop
	handler := f.handler
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if autoStop && handler != nil {
		return handler(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x00}})
	}
	return nil
}

func (f *fakeDeviceTransport) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := f.closeCalls
	f.closeCalls++
	if call < len(f.closeErrors) {
		return f.closeErrors[call]
	}
	return nil
}

func (f *fakeDeviceTransport) emit(event NativeEvent) error {
	f.mu.Lock()
	handler := f.handler
	f.mu.Unlock()
	if handler == nil {
		return errors.New("fake transport has no handler")
	}
	return handler(event)
}

func (f *fakeDeviceTransport) snapshot() (stopIDs []byte, closeCalls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.stopIDs...), f.closeCalls
}

func newFakeDeviceOwner(t *testing.T, generation uint64, transport *fakeDeviceTransport) *DeviceOwner {
	t.Helper()
	owner, err := NewDeviceOwner(generation, func(handler NativeEventHandler) (DeviceTransport, error) {
		transport.handler = handler
		return transport, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return owner
}

func emitTestCapabilities(t *testing.T, transport *fakeDeviceTransport) []byte {
	t.Helper()
	capabilities := []byte{0x0B, 0x01, 0x00, 0xA5, 0x5A, 0x00, 0x78, 0xCC}
	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: capabilities}); err != nil {
		t.Fatal(err)
	}
	return capabilities
}

func newDeviceSession(t *testing.T, owner *DeviceOwner, key StreamKey) *SessionSource {
	t.Helper()
	session, err := owner.NewSource(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestDeviceOwnerWaitsForAndCachesActualCapabilities(t *testing.T) {
	transport := &fakeDeviceTransport{autoStop: true}
	owner := newFakeDeviceOwner(t, 11, transport)
	t.Cleanup(func() { _ = owner.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := owner.NewSource(ctx, StreamKey{Generation: 11, Session: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("NewSource before CAPS error = %v, want deadline", err)
	}

	want := emitTestCapabilities(t, transport)
	for i := range want {
		want[i] = 0 // the event payload is borrowed; the owner must retain its own CAPS copy.
	}
	owner.mu.Lock()
	got := append([]byte(nil), owner.capabilities...)
	ready := owner.capsReady
	owner.mu.Unlock()
	if !ready || len(got) == 0 {
		t.Fatalf("CAPS cache state = (ready=%v, bytes=%x), want cached payload", ready, got)
	}
	if got[0] != 0x0B || got[3] != 0xA5 || got[4] != 0x5A || got[7] != 0xCC {
		t.Fatalf("cached CAPS = %x, want a preserved copy of the device payload", got)
	}

	session := newDeviceSession(t, owner, StreamKey{Generation: 11, Session: 2})
	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x09}}); err != nil {
		t.Fatalf("AUDIO_START after cached CAPS: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close armed but inactive session: %v", err)
	}
}

func TestDeviceOwnerDoesNotAdoptAnUnleasedStartIntoTheNextSession(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 12, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)

	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x17}}); err != nil {
		t.Fatalf("unleased AUDIO_START: %v", err)
	}
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 12, Session: 1}); !errors.Is(err, ErrDeviceOrphanStreamActive) {
		t.Fatalf("NewSource during an unleased stream = %v, want ErrDeviceOrphanStreamActive", err)
	}

	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x00}}); err != nil {
		t.Fatalf("unleased AUDIO_STOP: %v", err)
	}
	session := newDeviceSession(t, owner, StreamKey{Generation: 12, Session: 2})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if _, err := session.Ready(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("next session Ready without its own AUDIO_START = %v, want deadline", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("close session that never started: %v", err)
	}
}

func TestDeviceOwnerReusesTransportAndClosesOnlyAtDeviceBoundary(t *testing.T) {
	transport := &fakeDeviceTransport{autoStop: true}
	owner := newFakeDeviceOwner(t, 3, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)

	first := newDeviceSession(t, owner, StreamKey{Generation: 3, Session: 1})
	if err := first.Close(); err != nil {
		t.Fatalf("close first session: %v", err)
	}
	if stops, closes := transport.snapshot(); len(stops) != 0 || closes != 0 {
		t.Fatalf("inactive session close caused stops=%v transport closes=%d, want no device action", stops, closes)
	}

	second := newDeviceSession(t, owner, StreamKey{Generation: 3, Session: 2})
	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x07}}); err != nil {
		t.Fatalf("forward AUDIO_START: %v", err)
	}
	if err := transport.emit(NativeEvent{Kind: NativeEventAudioValue, Bytes: []byte{0x70}}); err != nil {
		t.Fatalf("forward audio packet: %v", err)
	}
	pcm := make([]int16, 2)
	if n, err := second.Read(context.Background(), pcm); err != nil || n != 2 || pcm[0] != 11 || pcm[1] != 13 {
		t.Fatalf("read forwarded audio = (%d, %v, %v), want (2, nil, [11 13])", n, err, pcm)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close active session: %v", err)
	}
	if stops, closes := transport.snapshot(); len(stops) != 1 || stops[0] != 7 || closes != 0 {
		t.Fatalf("active session close caused stops=%v transport closes=%d, want one MIC_CLOSE for stream 7 and no device close", stops, closes)
	}

	third := newDeviceSession(t, owner, StreamKey{Generation: 3, Session: 3})
	if err := third.Close(); err != nil {
		t.Fatalf("close third session: %v", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatalf("close device owner: %v", err)
	}
	if _, closes := transport.snapshot(); closes != 1 {
		t.Fatalf("device Close calls=%d, want exactly 1", closes)
	}
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 3, Session: 4}); !errors.Is(err, ErrDeviceOwnerClosed) {
		t.Fatalf("NewSource after device close = %v, want ErrDeviceOwnerClosed", err)
	}
}

func TestSessionSourceStopTimeoutBeforeStartDoesNotLeakOwnerLease(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 18, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)

	first := newDeviceSession(t, owner, StreamKey{Generation: 18, Session: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := first.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("armed Stop without AUDIO_START = %v, want deadline", err)
	}
	if stops, _ := transport.snapshot(); len(stops) != 0 {
		t.Fatalf("armed Stop sent MIC_CLOSE without AUDIO_START: %v", stops)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close timed-out inactive session: %v", err)
	}

	second := newDeviceSession(t, owner, StreamKey{Generation: 18, Session: 2})
	if err := second.Close(); err != nil {
		t.Fatalf("new session could not use released owner lease: %v", err)
	}
	if stops, _ := transport.snapshot(); len(stops) != 0 {
		t.Fatalf("inactive session cleanup sent unexpected MIC_CLOSE: %v", stops)
	}
}

func TestDeviceOwnerRejectsConcurrentAndStaleSessionLeases(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 21, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)

	first := newDeviceSession(t, owner, StreamKey{Generation: 21, Session: 4})
	firstProxy := first.source.transport.(*leasedStreamTransport)
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 21, Session: 5}); !errors.Is(err, ErrDeviceLeaseActive) {
		t.Fatalf("second concurrent lease error = %v, want ErrDeviceLeaseActive", err)
	}
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 20, Session: 5}); !errors.Is(err, ErrStaleSession) {
		t.Fatalf("wrong generation error = %v, want ErrStaleSession", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first lease: %v", err)
	}
	second := newDeviceSession(t, owner, StreamKey{Generation: 21, Session: 5})
	if err := firstProxy.RequestStop(context.Background(), 1); !errors.Is(err, ErrSessionLeaseDetached) {
		t.Fatalf("stale first proxy request error = %v, want ErrSessionLeaseDetached", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close second lease: %v", err)
	}
}

func TestDeviceOwnerKeepsLeaseWhenStopFailsAndRetriesDeviceClose(t *testing.T) {
	stopErr := errors.New("stop write failed")
	closeErr := errors.New("native close timed out")
	transport := &fakeDeviceTransport{stopErr: stopErr, closeErrors: []error{closeErr, nil}}
	owner := newFakeDeviceOwner(t, 31, transport)
	emitTestCapabilities(t, transport)
	session := newDeviceSession(t, owner, StreamKey{Generation: 31, Session: 1})
	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x09}}); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); !errors.Is(err, stopErr) || !errors.Is(err, closeErr) {
		t.Fatalf("session Close error = %v, want retained stop and device-close failures", err)
	}
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 31, Session: 2}); !errors.Is(err, ErrDeviceOwnerClosing) {
		t.Fatalf("new lease after failed device teardown = %v, want ErrDeviceOwnerClosing", err)
	}
	if err := owner.Close(); err != nil {
		t.Fatalf("retry device Close: %v", err)
	}
	if _, closes := transport.snapshot(); closes != 2 {
		t.Fatalf("native close calls=%d, want 2 attempts", closes)
	}
}

func TestSessionSourceReadyAndErrReflectTerminalNativeFailure(t *testing.T) {
	t.Run("ready waiter", func(t *testing.T) {
		transport := &fakeDeviceTransport{}
		owner := newFakeDeviceOwner(t, 51, transport)
		t.Cleanup(func() { _ = owner.Close() })
		emitTestCapabilities(t, transport)
		session := newDeviceSession(t, owner, StreamKey{Generation: 51, Session: 1})
		if err := session.Err(); err != nil {
			t.Fatalf("armed, not-yet-started source Err() = %v, want nil", err)
		}

		readyDone := make(chan error, 1)
		go func() {
			_, err := session.Ready(context.Background())
			readyDone <- err
		}()
		failure := NativeEvent{Kind: NativeEventFailure, Status: 9}
		_ = transport.emit(failure)
		select {
		case err := <-readyDone:
			if err == nil || !strings.Contains(err.Error(), "native failure status=9") {
				t.Fatalf("Ready after native failure = %v, want native failure", err)
			}
		case <-time.After(200 * time.Millisecond):
			t.Fatal("Ready did not wake on native failure")
		}
		if err := session.Err(); err == nil {
			t.Fatal("SessionSource.Err() = nil after native failure")
		}
	})

	t.Run("read waiter", func(t *testing.T) {
		transport := &fakeDeviceTransport{}
		owner := newFakeDeviceOwner(t, 52, transport)
		t.Cleanup(func() { _ = owner.Close() })
		emitTestCapabilities(t, transport)
		session := newDeviceSession(t, owner, StreamKey{Generation: 52, Session: 1})
		if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x21}}); err != nil {
			t.Fatal(err)
		}
		if rate, err := session.Ready(context.Background()); err != nil || rate != 16000 {
			t.Fatalf("Ready before Read = (%d, %v), want (16000, nil)", rate, err)
		}
		readDone := make(chan error, 1)
		go func() {
			_, err := session.Read(context.Background(), make([]int16, 4))
			readDone <- err
		}()
		_ = transport.emit(NativeEvent{Kind: NativeEventFailure, Status: 10})
		select {
		case err := <-readDone:
			if err == nil || !strings.Contains(err.Error(), "native failure status=10") {
				t.Fatalf("Read after native failure = %v, want native failure", err)
			}
		case <-time.After(200 * time.Millisecond):
			t.Fatal("Read did not wake on native failure")
		}
	})
}

func TestSessionSourceCloseTearsDownAndRetriesTerminalFault(t *testing.T) {
	closeErr := errors.New("native close timed out")
	transport := &fakeDeviceTransport{closeErrors: []error{closeErr, nil}}
	owner := newFakeDeviceOwner(t, 71, transport)
	emitTestCapabilities(t, transport)
	session := newDeviceSession(t, owner, StreamKey{Generation: 71, Session: 1})
	if err := transport.emit(NativeEvent{Kind: NativeEventFailure, Status: 17}); err == nil {
		t.Fatal("native failure did not fault the session")
	}

	if err := session.Close(); !errors.Is(err, closeErr) {
		t.Fatalf("first faulted session Close = %v, want retained native-close failure", err)
	}
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 71, Session: 2}); !errors.Is(err, ErrDeviceOwnerClosing) {
		t.Fatalf("new lease after failed fault cleanup = %v, want closing owner", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("retry faulted session Close: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("idempotent session Close after teardown: %v", err)
	}
	if _, closes := transport.snapshot(); closes != 2 {
		t.Fatalf("native close calls=%d, want failed attempt plus retry", closes)
	}
	if err := owner.Close(); err != nil {
		t.Fatalf("idempotent owner Close after fault teardown: %v", err)
	}
}

func TestSessionSourceCloseTearsDownWhenStopAckHasNoAudioStop(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 72, transport)
	emitTestCapabilities(t, transport)
	session := newDeviceSession(t, owner, StreamKey{Generation: 72, Session: 1})
	if err := transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x27}}); err != nil {
		t.Fatal(err)
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close after bounded wait and native teardown: %v", err)
	}
	stops, closes := transport.snapshot()
	if len(stops) != 1 || stops[0] != 0x27 || closes != 1 {
		t.Fatalf("stop IDs=%v native closes=%d, want one close request and connection teardown", stops, closes)
	}
	if _, err := owner.NewSource(context.Background(), StreamKey{Generation: 72, Session: 2}); !errors.Is(err, ErrDeviceOwnerClosed) {
		t.Fatalf("new lease after missing AUDIO_STOP teardown = %v, want closed owner", err)
	}
}

func TestNewDeviceOwnerRetainsPartialTransportForCleanup(t *testing.T) {
	transport := &fakeDeviceTransport{}
	factoryErr := errors.New("factory setup failed after transport creation")
	owner, err := NewDeviceOwner(61, func(handler NativeEventHandler) (DeviceTransport, error) {
		transport.handler = handler
		return transport, factoryErr
	})
	if !errors.Is(err, factoryErr) || owner == nil {
		t.Fatalf("NewDeviceOwner(partial factory result) = (%v, %v), want owner plus factory error", owner, err)
	}
	if err := owner.Close(); err != nil {
		t.Fatalf("close retained partial transport: %v", err)
	}
	if _, closes := transport.snapshot(); closes != 1 {
		t.Fatalf("partial transport close calls=%d, want 1", closes)
	}
}

func TestDeviceOwnerCallbackAndSessionCloseAreMutuallyExclusive(t *testing.T) {
	transport := &fakeDeviceTransport{autoStop: true}
	owner := newFakeDeviceOwner(t, 41, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)
	session := newDeviceSession(t, owner, StreamKey{Generation: 41, Session: 1})

	session.source.mu.Lock()
	eventDone := make(chan error, 1)
	go func() {
		eventDone <- transport.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x0B}})
	}()
	deadline := time.Now().Add(time.Second)
	for owner.mu.TryLock() {
		owner.mu.Unlock()
		if time.Now().After(deadline) {
			session.source.mu.Unlock()
			t.Fatal("native callback did not enter owner handler")
		}
		runtime.Gosched()
	}
	closeDone := make(chan error, 1)
	go func() { closeDone <- session.Close() }()
	select {
	case err := <-closeDone:
		session.source.mu.Unlock()
		t.Fatalf("session Close returned while callback was in flight: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	session.source.mu.Unlock()
	if err := <-eventDone; err != nil {
		t.Fatalf("in-flight AUDIO_START callback: %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("session Close after callback drain: %v", err)
	}
	stops, _ := transport.snapshot()
	if len(stops) != 1 {
		t.Fatalf("close did not stop callback-observed stream: stop IDs=%v", stops)
	}
}

type gatedReadyTransport struct {
	*fakeDeviceTransport
	entered chan struct{}
	resume  chan struct{}
}

func (g *gatedReadyTransport) Ready(ctx context.Context) error {
	select {
	case g.entered <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-g.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReservedSourceReceivesStreamBeforeNotificationReadiness(t *testing.T) {
	tr := &gatedReadyTransport{&fakeDeviceTransport{}, make(chan struct{}, 1), make(chan struct{})}
	owner, err := NewDeviceOwner(1, func(h NativeEventHandler) (DeviceTransport, error) {
		tr.handler = h
		return tr, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	type result struct {
		src *SessionSource
		err error
	}
	done := make(chan result, 1)
	go func() {
		src, err := owner.NewSource(ctx, StreamKey{Generation: 1, Session: 1})
		done <- result{src, err}
	}()
	select {
	case <-tr.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, event := range []NativeEvent{
		{Kind: NativeEventControlValue, Bytes: []byte{0x04, 0x03, 0x02, 0x09}},
		{Kind: NativeEventAudioValue, Bytes: []byte{0x70}},
		{Kind: NativeEventAudioValue, Bytes: []byte{0x00}},
		{Kind: NativeEventControlValue, Bytes: []byte{0x00}},
	} {
		if err := tr.emit(event); err != nil {
			t.Fatal(err)
		}
	}
	emitTestCapabilities(t, tr.fakeDeviceTransport)
	select {
	case <-done:
		t.Fatal("published source before notification readiness")
	default:
	}
	close(tr.resume)
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	buf := make([]int16, 8)
	n, err := res.src.Read(ctx, buf)
	if err != nil || n != 4 || buf[0] != 11 || buf[1] != 13 || buf[2] != 14 || buf[3] != 15 {
		t.Fatalf("early prefix n=%d pcm=%v err=%v", n, buf, err)
	}
	if err := res.src.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCanceledReservationQuarantinesOnlyItsUnfinishedStream(t *testing.T) {
	tr := &gatedReadyTransport{&fakeDeviceTransport{}, make(chan struct{}, 1), make(chan struct{})}
	owner, err := NewDeviceOwner(2, func(h NativeEventHandler) (DeviceTransport, error) {
		tr.handler = h
		return tr, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	first, abort := context.WithCancel(ctx)
	defer abort()
	dropped := make(chan error, 1)
	go func() { _, err := owner.PrepareSource(first, StreamKey{Generation: 2, Session: 1}); dropped <- err }()
	select {
	case <-tr.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	emit := func(kind NativeEventKind, data ...byte) {
		t.Helper()
		if err := tr.emit(NativeEvent{Kind: kind, Bytes: data}); err != nil {
			t.Fatal(err)
		}
	}
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 1)
	emit(NativeEventAudioValue, 0x77)
	abort()
	if err := <-dropped; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled reservation: %v", err)
	}
	if _, err := owner.NewSource(ctx, StreamKey{Generation: 2, Session: 2}); !errors.Is(err, ErrDeviceOrphanStreamActive) {
		t.Fatalf("old stream still active: %v", err)
	}
	during, cancelDuring := context.WithCancel(ctx)
	canceled := make(chan error, 1)
	go func() { _, err := owner.PrepareSource(during, StreamKey{Generation: 2, Session: 2}); canceled <- err }()
	cancelDuring()
	if err := <-canceled; !errors.Is(err, context.Canceled) {
		t.Fatalf("orphan wait cancellation: %v", err)
	}
	type result struct {
		src *SessionSource
		err error
	}
	next := make(chan result, 1)
	go func() {
		src, err := owner.PrepareSource(ctx, StreamKey{Generation: 2, Session: 3})
		next <- result{src, err}
	}()
	emit(NativeEventAudioValue, 0x77)
	emit(NativeEventControlValue, 0x00)
	select {
	case <-tr.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	emitTestCapabilities(t, tr.fakeDeviceTransport)
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 3)
	emit(NativeEventAudioValue, 0x70)
	emit(NativeEventControlValue, 0x00)
	close(tr.resume)
	res := <-next
	if res.err != nil {
		t.Fatal(res.err)
	}
	buf := make([]int16, 8)
	n, err := res.src.Read(ctx, buf)
	if n != 2 || err != nil || buf[0] != 11 || buf[1] != 13 {
		t.Fatalf("next stream n=%d pcm=%v err=%v", n, buf, err)
	}
	if err := res.src.Close(); err != nil {
		t.Fatal(err)
	}
	if stops, closes := tr.snapshot(); len(stops) != 0 || closes != 0 {
		t.Fatalf("unnecessary reconnect or stop: %v, %d", stops, closes)
	}
}

// Two physical presses may both start on the transport before the output
// consumer has closed the first lease. Exercise all three control boundaries.
func TestPreparedSourceSeparatesBackToBackWireStreams(t *testing.T) {
	for _, tt := range []struct {
		name           string
		firstClosed    bool
		secondReleased bool
	}{
		{"old sink draining", false, false},
		{"old lease detached", true, false},
		{"second released before any consumer", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tr := &fakeDeviceTransport{}
			owner := newFakeDeviceOwner(t, 3, tr)
			t.Cleanup(func() { _ = owner.Close() })
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			emitTestCapabilities(t, tr)
			prepare := func(seq uint64) *SessionSource {
				t.Helper()
				src, err := owner.PrepareSource(ctx, StreamKey{Generation: 3, Session: seq})
				if err != nil {
					t.Fatal(err)
				}
				return src
			}
			emit := func(kind NativeEventKind, data ...byte) {
				t.Helper()
				if err := tr.emit(NativeEvent{Kind: kind, Bytes: data}); err != nil {
					t.Fatal(err)
				}
			}
			compare := func(source *SessionSource, want int16) {
				t.Helper()
				buf := make([]int16, 8)
				n, err := source.Read(ctx, buf)
				if err != nil || n != 2 || buf[0] != want {
					t.Fatalf("samples=%v n=%d err=%v", buf[:n], n, err)
				}
			}
			first := prepare(1)
			emit(NativeEventControlValue, 0x04, 0x03, 0x02, 0x02)
			emit(NativeEventAudioValue, 0x70)
			emit(NativeEventControlValue, 0x00)
			if tt.firstClosed {
				compare(first, 11)
				if err := first.Close(); err != nil {
					t.Fatal(err)
				}
			}
			emit(NativeEventControlValue, 0x04, 0x03, 0x02, 0x03)
			emit(NativeEventAudioValue, 0xf0)
			if tt.secondReleased {
				emit(NativeEventControlValue, 0x00)
			}
			if !tt.firstClosed {
				compare(first, 11)
				if err := first.Close(); err != nil {
					t.Fatal(err)
				}
			}
			next := prepare(2)
			if tt.secondReleased {
				emit(NativeEventControlValue, 0x04, 0x03, 0x02, 0x04)
				emit(NativeEventAudioValue, 0x70)
			}
			emit(NativeEventControlValue, 0x00)
			if tt.secondReleased {
				compare(next, 11)
			} else {
				compare(next, -11)
			}
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
			if stops, closes := tr.snapshot(); len(stops) != 0 || closes != 0 {
				t.Fatalf("unexpected device stop / reopen: %v %d", stops, closes)
			}
		})
	}
}

func TestWithdrawnPressCannotDonatePCMToNextClaim(t *testing.T) {
	for _, when := range []string{"during stream", "after wire stop", "before delayed stream"} {
		t.Run(when, func(t *testing.T) {
			tr := &fakeDeviceTransport{}
			d := newFakeDeviceOwner(t, 1, tr)
			t.Cleanup(func() { _ = d.Close() })
			emitTestCapabilities(t, tr)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			src, err := d.PrepareSource(ctx, StreamKey{Generation: 1, Session: 1})
			if err != nil {
				t.Fatal(err)
			}
			emit := func(kind NativeEventKind, data ...byte) {
				t.Helper()
				if err := tr.emit(NativeEvent{Kind: kind, Bytes: data}); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before delayed stream" {
				d.DiscardUnclaimedPress()
			}
			emit(NativeEventControlValue, 0x04, 0x03, 0x02, 1)
			emit(NativeEventAudioValue, 0x77)
			if when == "during stream" {
				d.DiscardUnclaimedPress()
				emit(NativeEventAudioValue, 0x77)
			}
			emit(NativeEventControlValue, 0x00)
			if when == "after wire stop" {
				d.DiscardUnclaimedPress()
			}
			emit(NativeEventControlValue, 0x04, 0x03, 0x02, 2)
			emit(NativeEventAudioValue, 0x70)
			src.ClaimPreparedPress()
			d.DiscardUnclaimedPress() // another withdrawal must leave the claimed source alone
			emit(NativeEventControlValue, 0x00)
			samples := make([]int16, 8)
			n, err := src.Read(ctx, samples)
			if err != nil || n != 2 || samples[0] != 11 || samples[1] != 13 {
				t.Fatalf("got %v n=%d err=%v", samples, n, err)
			}
			if err := src.Close(); err != nil {
				t.Fatal(err)
			}
			if stops, closes := tr.snapshot(); len(stops) != 0 || closes != 0 {
				t.Fatalf("unexpected device stop / reopen: %v %d", stops, closes)
			}
		})
	}
}

func TestConsecutiveWireStartsBeforeSubscriptionReady(t *testing.T) {
	tr := &gatedReadyTransport{&fakeDeviceTransport{}, make(chan struct{}, 2), make(chan struct{})}
	d, err := NewDeviceOwner(1, func(h NativeEventHandler) (DeviceTransport, error) { tr.handler = h; return tr, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	type result struct {
		source *SessionSource
		err    error
	}
	made := make(chan result, 1)
	go func() {
		source, err := d.PrepareSource(ctx, StreamKey{Generation: 1, Session: 1})
		made <- result{source, err}
	}()
	select {
	case <-tr.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	emitTestCapabilities(t, tr.fakeDeviceTransport)
	emit := func(kind NativeEventKind, body ...byte) {
		t.Helper()
		if err := tr.emit(NativeEvent{Kind: kind, Bytes: body}); err != nil {
			t.Fatal(err)
		}
	}
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 1)
	emit(NativeEventAudioValue, 0x70)
	emit(NativeEventControlValue, 0)
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 2)
	emit(NativeEventAudioValue, 0xf0)
	close(tr.resume)
	first := <-made
	if first.err != nil {
		t.Fatal(first.err)
	}
	buf := make([]int16, 8)
	if n, err := first.source.Read(ctx, buf); err != nil || n != 2 || buf[0] != 11 {
		t.Fatalf("first n=%d pcm=%v err=%v", n, buf, err)
	}
	if err := first.source.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := d.PrepareSource(ctx, StreamKey{Generation: 1, Session: 2})
	if err != nil {
		t.Fatal(err)
	}
	emit(NativeEventControlValue, 0)
	if n, err := next.Read(ctx, buf); err != nil || n != 2 || buf[0] != -11 {
		t.Fatalf("second n=%d pcm=%v err=%v", n, buf, err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFirstLiveReservationReceivesCallbacksDuringOpen(t *testing.T) {
	tr := &fakeDeviceTransport{}
	d, err := newDeviceOwner(1, func(h NativeEventHandler) (DeviceTransport, error) {
		tr.handler = h
		for _, ev := range []NativeEvent{
			{Kind: NativeEventControlValue, Bytes: []byte{4, 3, 2, 9}},
			{Kind: NativeEventAudioValue, Bytes: []byte{0x70}},
		} {
			if err := h(ev); err != nil {
				return nil, err
			}
		}
		return tr, nil
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	emitTestCapabilities(t, tr)
	src, err := d.PrepareSource(ctx, StreamKey{Generation: 1, Session: 1})
	if err != nil {
		t.Fatal(err)
	}
	src.ClaimPreparedPress()
	if err := tr.emit(NativeEvent{Kind: NativeEventControlValue, Bytes: []byte{0}}); err != nil {
		t.Fatal(err)
	}
	buf := make([]int16, 4)
	if n, err := src.Read(ctx, buf); err != nil || n != 2 || buf[0] != 11 || buf[1] != 13 {
		t.Fatalf("first wire prefix n=%d pcm=%v err=%v", n, buf, err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedReplacementIgnoresAudioWithoutAStart(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 1, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	source, err := owner.PrepareSource(ctx, StreamKey{Generation: 1, Session: 1})
	if err != nil {
		t.Fatal(err)
	}
	emit := func(kind NativeEventKind, data ...byte) {
		t.Helper()
		if err := transport.emit(NativeEvent{Kind: kind, Bytes: data}); err != nil {
			t.Fatal(err)
		}
	}
	// The replacement can subscribe while an earlier, unclaimed gesture
	// still produces data. It has no AUDIO_START on this connection.
	emit(NativeEventAudioValue, 0x77)
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 2)
	emit(NativeEventAudioValue, 0x70) // A valid prefix can arrive before Core claims.
	source.ClaimPreparedPress()
	emit(NativeEventControlValue, 0x00)
	if err := source.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, 8)
	n, err := source.Read(ctx, pcm)
	if err != nil || n != 2 || pcm[0] != 11 || pcm[1] != 13 {
		t.Fatalf("next complete stream read %v (%d samples), error %v", pcm, n, err)
	}
	if n, err := source.Read(ctx, pcm); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("next complete stream EOF = %d, %v", n, err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if stops, closes := transport.snapshot(); len(stops) != 0 || closes != 0 {
		t.Fatalf("unleased audio caused stop attempts %v or %d transport closes", stops, closes)
	}
}

func TestClaimedSourceStillRejectsAudioWithoutAStart(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 1, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	source, err := owner.PrepareSource(ctx, StreamKey{Generation: 1, Session: 1})
	if err != nil {
		t.Fatal(err)
	}
	source.ClaimPreparedPress()
	err = transport.emit(NativeEvent{Kind: NativeEventAudioValue, Bytes: []byte{0x77}})
	if !errors.Is(err, ErrAudioBeforeStart) || !errors.Is(source.Err(), ErrAudioBeforeStart) {
		t.Fatalf("claimed source without START: callback error=%v source error=%v", err, source.Err())
	}
}

func TestNextReservationKeepsItsValidPrefixDuringPreviousDrain(t *testing.T) {
	transport := &fakeDeviceTransport{}
	owner := newFakeDeviceOwner(t, 1, transport)
	t.Cleanup(func() { _ = owner.Close() })
	emitTestCapabilities(t, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	prepare := func(session uint64) *SessionSource {
		t.Helper()
		src, err := owner.PrepareSource(ctx, StreamKey{Generation: 1, Session: session})
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	emit := func(kind NativeEventKind, data ...byte) {
		t.Helper()
		if err := transport.emit(NativeEvent{Kind: kind, Bytes: data}); err != nil {
			t.Fatal(err)
		}
	}
	checkPCM := func(src *SessionSource, first, last int16) {
		t.Helper()
		if err := src.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		pcm := make([]int16, 8)
		if n, err := src.Read(ctx, pcm); err != nil || n != 2 || pcm[0] != first || pcm[1] != last {
			t.Fatalf("stream read %v (%d samples), error %v", pcm, n, err)
		}
		if n, err := src.Read(ctx, pcm); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("extra stream data = %d samples, error %v", n, err)
		}
		if err := src.Close(); err != nil {
			t.Fatal(err)
		}
	}
	first := prepare(1)
	first.ClaimPreparedPress()
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 1)
	emit(NativeEventAudioValue, 0x70)
	emit(NativeEventControlValue, 0x00)
	// SYNC installs the next receiver but does not identify a started stream.
	emit(NativeEventControlValue, 0x0a, 0x02, 0, 0, 0, 0, 0)
	emit(NativeEventAudioValue, 0x77)
	emit(NativeEventControlValue, 0x04, 0x03, 0x02, 2)
	emit(NativeEventAudioValue, 0xf0)
	checkPCM(first, 11, 13)
	next := prepare(2)
	next.ClaimPreparedPress()
	emit(NativeEventControlValue, 0x00)
	checkPCM(next, -11, -9)
	if stops, closes := transport.snapshot(); len(stops) != 0 || closes != 0 {
		t.Fatalf("two valid streams caused extra stop or reopen: %v, %d", stops, closes)
	}
}

func TestReceiptBindsNativeConnectionToItsOwnWireStream(t *testing.T) {
	api := &fakeNativeTransportAPI{}
	owner, err := NewDeviceOwner(3, func(handle NativeEventHandler) (DeviceTransport, error) {
		return newFakeTransport(t, api, time.Second, handle), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	token, _, _ := api.snapshot()
	sendReady(t, api)
	emitFakeNativeEvent(token, NativeEventControlValue, 0, []byte{0x0b, 1, 0, 0, 3, 0, 0x78, 0, 0})

	var first *SessionSource
	for i, stream := range []byte{255, 0} {
		s := newDeviceSession(t, owner, StreamKey{Generation: 3, Session: uint64(i + 1)})
		if got := s.Snapshot(); !got.StartAt.IsZero() || got.ConnectionID != 0 {
			t.Fatalf("unstarted lease published a stream: %+v", got)
		}
		emitFakeNativeEvent(token, NativeEventControlValue, 0, []byte{4, 3, 2, stream})
		emitFakeNativeEvent(token, NativeEventAudioValue, 0, []byte{0x70})
		emitFakeNativeEvent(token, NativeEventControlValue, 0, []byte{0, 2})
		if got := s.Snapshot(); got.ConnectionID != api.handle || got.StreamID != stream || got.Packets != 1 {
			t.Fatalf("wrong native receipt for stream %d: %+v", stream, got)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = s
		}
	}
	if got := first.Snapshot(); got.ConnectionID != api.handle || got.StreamID != 255 {
		t.Fatalf("retired source was reassigned: %+v", got)
	}
}
