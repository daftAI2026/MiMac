//go:build darwin

package audiooutput

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"
)

type fakeAudioQueueAPI struct {
	api                                        *audioQueueAPI
	queue                                      *darwinNativeQueue
	storage                                    [bufferCount][]int16
	buffers                                    [bufferCount]*audioQueueBuffer
	allocations, failAllocation, disposals     int
	disposeStatus                              int32
	primeStatus, pauseStatus, startStatus      int32
	stopStatus, resetStatus, currentTimeStatus int32
	primeFrames                                uint32
	primeCalls, pauseCalls, startCalls         int
	stopCalls, resetCalls, currentTimeCalls    int
	events                                     []string
	returnedRefs                               []uintptr
	format                                     audioStreamBasicDescription
	boundUID                                   uintptr
	routeSame                                  bool
	converter                                  uint32
	running                                    uint32
	currentSampleTime                          float64
	currentTimeFlags                           uint32
	lastStopImmediate                          bool
}

func newFakeAudioQueueAPI(t *testing.T) *fakeAudioQueueAPI {
	t.Helper()
	f := &fakeAudioQueueAPI{failAllocation: -1, routeSame: true, currentTimeFlags: audioTimeStampSampleTimeValid}
	f.api = &audioQueueAPI{
		newOutput: func(format *audioStreamBasicDescription, cb, user, runloop, mode uintptr, flags uint32, out *uintptr) int32 {
			f.format = *format
			*out = 901
			return 0
		},
		allocateBuffer: func(q uintptr, size uint32, out **audioQueueBuffer) int32 {
			i := f.allocations
			f.allocations++
			if i == f.failAllocation {
				return -1
			}
			f.storage[i] = make([]int16, int(size)/2)
			f.buffers[i] = &audioQueueBuffer{audioDataBytesCapacity: size, audioData: unsafe.Pointer(&f.storage[i][0])}
			*out = f.buffers[i]
			return 0
		},
		enqueueBuffer: func(uintptr, *audioQueueBuffer, uint32, uintptr) int32 {
			f.events = append(f.events, "enqueue")
			return 0
		},
		prime: func(_ uintptr, frames uint32, prepared *uint32) int32 {
			f.events = append(f.events, "prime")
			f.primeCalls++
			if frames != 0 {
				t.Fatalf("prime frames=%d", frames)
			}
			*prepared = f.primeFrames
			return f.primeStatus
		},
		start: func(uintptr, uintptr) int32 {
			f.events = append(f.events, "start")
			f.startCalls++
			if f.startStatus == 0 {
				f.running = 1
			}
			return f.startStatus
		},
		pause: func(uintptr) int32 {
			f.events = append(f.events, "pause")
			f.pauseCalls++
			return f.pauseStatus
		},
		stop: func(_ uintptr, immediate bool) int32 {
			f.events = append(f.events, "stop")
			f.stopCalls++
			f.lastStopImmediate = immediate
			if f.stopStatus != 0 {
				return f.stopStatus
			}
			if immediate {
				f.running = 0
				f.currentSampleTime = 0
			}
			return 0
		},
		reset: func(uintptr) int32 {
			f.resetCalls++
			if f.resetStatus == 0 {
				f.currentSampleTime += 2
			}
			return f.resetStatus
		},
		getCurrentTime: func(_ uintptr, _ uintptr, timestamp *audioTimeStamp, isRunning *uint8) int32 {
			f.events = append(f.events, "current_time")
			f.currentTimeCalls++
			if f.currentTimeStatus != 0 {
				return f.currentTimeStatus
			}
			timestamp.sampleTime = f.currentSampleTime
			timestamp.flags = f.currentTimeFlags
			if isRunning != nil {
				if f.running != 0 {
					*isRunning = 1
				} else {
					*isRunning = 0
				}
			}
			return 0
		},
		dispose: func(uintptr, bool) int32 { f.disposals++; return f.disposeStatus },
		setProperty: func(q uintptr, property uint32, value unsafe.Pointer, size uint32) int32 {
			if property != audioQueuePropertyCurrentDevice || size != 8 {
				t.Fatalf("set property=%x size=%d", property, size)
			}
			f.boundUID = *(*uintptr)(value)
			return 0
		},
		getProperty: func(q uintptr, property uint32, value unsafe.Pointer, size *uint32) int32 {
			switch property {
			case audioQueuePropertyCurrentDevice:
				*(*uintptr)(value) = 2
				*size = 8
			case audioQueuePropertyConverterError:
				*(*uint32)(value) = f.converter
				*size = 4
			case audioQueuePropertyIsRunning:
				*(*uint32)(value) = f.running
				*size = 4
			default:
				t.Fatalf("unexpected property=%x", property)
			}
			return 0
		},
		cfStringCreate: func(uintptr, *byte, uint32) uintptr { return 1 },
		cfEqual: func(a, b uintptr) uint8 {
			if a != 2 || b != 1 {
				t.Fatalf("CFEqual=%d,%d", a, b)
			}
			if f.routeSame {
				return 1
			}
			return 0
		},
		cfRelease: func(ref uintptr) { f.returnedRefs = append(f.returnedRefs, ref) },
	}
	return f
}

func TestNativeFormatCopiesShortBuffersAndRetiresCallbackToken(t *testing.T) {
	f := newFakeAudioQueueAPI(t)
	var slots []int
	q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 8000}, func(slot int) { slots = append(slots, slot) }, f.api)
	if err != nil {
		t.Fatal(err)
	}
	d := q.(*darwinNativeQueue)
	defer d.Dispose()
	if f.boundUID != 1 || f.format.sampleRate != 8000 || f.format.channelsPerFrame != 1 || f.format.bitsPerChannel != 16 || f.format.formatFlags != 12 {
		t.Fatalf("format=%+v UID=%d", f.format, f.boundUID)
	}
	pcm := []int16{1, -200, 32767, -32768}
	if err = d.Enqueue(0, pcm); err != nil {
		t.Fatal(err)
	}
	pcm[0] = 999
	if !reflect.DeepEqual(f.storage[0][:4], []int16{1, -200, 32767, -32768}) || f.buffers[0].audioDataByteSize != 8 {
		t.Fatal("native copy or byte size")
	}
	oldToken, oldQueue := d.token, d.queue
	nativeAudioQueueBufferCallback(oldToken, oldQueue, f.buffers[0])
	nativeAudioQueueBufferCallback(oldToken, oldQueue, f.buffers[0])
	if !reflect.DeepEqual(slots, []int{0}) {
		t.Fatal(slots)
	}
	if err = d.Dispose(); err != nil {
		t.Fatal(err)
	}
	nativeAudioQueueBufferCallback(oldToken, oldQueue, f.buffers[0])
	if !reflect.DeepEqual(slots, []int{0}) {
		t.Fatal("stale callback escaped")
	}
	if (*nativeQueueRegistry.snapshot.Load())[oldToken] != nil {
		t.Fatal("registry retained disposed owner")
	}
	if f.returnedRefs[len(f.returnedRefs)-1] != 1 {
		t.Fatal("owned UID not released")
	}
}

func TestNativePrimePausePreserveSameQueue(t *testing.T) {
	f := newFakeAudioQueueAPI(t)
	f.primeFrames = 1280
	q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
	if err != nil {
		t.Fatal(err)
	}
	d := q.(*darwinNativeQueue)
	defer d.Dispose()
	if err = d.Prime(); err != nil {
		t.Fatal(err)
	}
	if err = d.Prime(); err == nil {
		t.Fatal("second prime accepted")
	}
	if err = d.Start(); err != nil {
		t.Fatal(err)
	}
	if err = d.Pause(); err != nil {
		t.Fatal(err)
	}
	if err = d.Start(); err != nil {
		t.Fatal("resume same queue:", err)
	}
	if err = d.Prime(); err == nil {
		t.Fatal("prime after start accepted")
	}
	if f.primeCalls != 1 || f.startCalls != 2 || f.pauseCalls != 1 ||
		!reflect.DeepEqual(f.events, []string{"prime", "start", "pause", "start"}) {
		t.Fatalf("calls prime=%d start=%d pause=%d events=%v", f.primeCalls, f.startCalls, f.pauseCalls, f.events)
	}
}

func TestNativePrimeAndPauseFailures(t *testing.T) {
	for _, test := range []struct {
		name         string
		primeFrames  uint32
		primeStatus  int32
		pauseStatus  int32
		startBefore  bool
		wantPrimeErr bool
		wantPauseErr bool
	}{
		{name: "no frames", wantPrimeErr: true},
		{name: "prime status", primeFrames: 1280, primeStatus: -7, wantPrimeErr: true},
		{name: "pause status", primeFrames: 1280, startBefore: true, pauseStatus: -9, wantPauseErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeAudioQueueAPI(t)
			f.primeFrames, f.primeStatus, f.pauseStatus = test.primeFrames, test.primeStatus, test.pauseStatus
			q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
			if err != nil {
				t.Fatal(err)
			}
			defer q.Dispose()
			d := q.(*darwinNativeQueue)
			if test.startBefore {
				if err = d.Start(); err != nil {
					t.Fatal(err)
				}
			} else if err = d.Prime(); (err != nil) != test.wantPrimeErr {
				t.Fatalf("Prime err=%v", err)
			}
			if test.startBefore {
				if err = d.Pause(); (err != nil) != test.wantPauseErr {
					t.Fatalf("Pause err=%v", err)
				}
			}
		})
	}
}

func TestNativePartialAllocationCleanupAndRetry(t *testing.T) {
	for _, fails := range []bool{false, true} {
		t.Run(map[bool]string{false: "released", true: "retained"}[fails], func(t *testing.T) {
			f := newFakeAudioQueueAPI(t)
			f.failAllocation = 2
			if fails {
				f.disposeStatus = -2
			}
			q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
			if err == nil || f.disposals != 1 {
				t.Fatalf("q=%v err=%v disposals=%d", q, err, f.disposals)
			}
			if !fails {
				if q != nil {
					t.Fatal("successfully cleaned partial queue retained")
				}
				return
			}
			if q == nil {
				t.Fatal("failed cleanup lost queue")
			}
			d := q.(*darwinNativeQueue)
			if (*nativeQueueRegistry.snapshot.Load())[d.token] != d {
				t.Fatal("failed Dispose retired callback owner")
			}
			f.disposeStatus = 0
			if err = q.Dispose(); err != nil {
				t.Fatal(err)
			}
			if (*nativeQueueRegistry.snapshot.Load())[d.token] != nil {
				t.Fatal("cleanup retry retained owner")
			}
		})
	}
}

func TestNativeRouteAndConverterErrors(t *testing.T) {
	f := newFakeAudioQueueAPI(t)
	q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Dispose()
	f.routeSame = false
	if _, err = q.Check(); err == nil {
		t.Fatal("route change ignored")
	}
	f.routeSame = true
	f.converter = 1
	if _, err = q.Check(); err == nil {
		t.Fatal("converter error ignored")
	}
	for _, ref := range f.returnedRefs {
		if ref != 2 {
			t.Fatalf("wrong readback ownership: %v", f.returnedRefs)
		}
	}
}

func TestNativeTimelineResetRequiresExhaustionAndSupportsRepeatedGaps(t *testing.T) {
	f := newFakeAudioQueueAPI(t)
	var returned []int
	q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(slot int) { returned = append(returned, slot) }, f.api)
	if err != nil {
		t.Fatal(err)
	}
	d := q.(*darwinNativeQueue)
	defer d.Dispose()
	queueHandle := d.queue
	now := time.Unix(100, 0)
	d.now = func() time.Time { return now }
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}

	for slot := 0; slot < bufferCount; slot++ {
		if err := d.Enqueue(slot, make([]int16, d.framesPerBuffer)); err != nil {
			t.Fatal(err)
		}
		if slot < bufferCount-1 {
			now = now.Add(time.Millisecond)
		}
	}
	if got, want := d.timelineFrames, uint64(bufferCount*d.framesPerBuffer); got != want {
		t.Fatalf("submitted frames=%d, want %d", got, want)
	}
	for slot := 0; slot < bufferCount-1; slot++ {
		nativeAudioQueueBufferCallback(d.token, d.queue, d.buffers[slot])
	}
	enqueuedAt := now
	now = enqueuedAt.Add(32*time.Millisecond - time.Nanosecond)
	f.currentSampleTime = float64(d.timelineFrames) + float64(d.framesPerBuffer)
	nativeAudioQueueBufferCallback(d.token, d.queue, d.buffers[bufferCount-1])
	if !reflect.DeepEqual(returned, []int{0, 1, 2, 3}) {
		t.Fatalf("returned slots=%v", returned)
	}

	if reset, err := d.ResetIfTimelineExhausted(); err != nil || reset || f.resetCalls != 0 || f.stopCalls != 0 {
		t.Fatalf("recent enqueue recovered the timeline: reset=%t err=%v resets=%d stops=%d", reset, err, f.resetCalls, f.stopCalls)
	}

	now = enqueuedAt.Add(32 * time.Millisecond)
	if err := d.Enqueue(0, []int16{1}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(32 * time.Millisecond)
	f.currentSampleTime = float64(d.timelineFrames) + float64(d.framesPerBuffer)
	if reset, err := d.ResetIfTimelineExhausted(); err != nil || reset || f.resetCalls != 0 || f.stopCalls != 0 {
		t.Fatalf("outstanding buffer recovered the timeline: reset=%t err=%v resets=%d stops=%d", reset, err, f.resetCalls, f.stopCalls)
	}
	nativeAudioQueueBufferCallback(d.token, d.queue, d.buffers[0])

	// Native buffers can return before the output clock has consumed the last
	// samples. Do not reset until the queue clock is at least one full block past
	// the end of all accepted PCM.
	f.currentSampleTime--
	if reset, err := d.ResetIfTimelineExhausted(); err != nil || reset {
		t.Fatalf("early reset=%t err=%v", reset, err)
	}
	if f.resetCalls != 0 || f.stopCalls != 0 {
		t.Fatalf("early recovery resets=%d stops=%d", f.resetCalls, f.stopCalls)
	}

	f.currentSampleTime++
	wantBase := f.currentSampleTime
	if reset, err := d.ResetIfTimelineExhausted(); err != nil || !reset {
		t.Fatalf("first reset=%t err=%v", reset, err)
	}
	if d.queue != queueHandle || d.timelineFrames != 0 || d.timelineBase != wantBase || f.resetCalls != 1 || f.stopCalls != 0 || f.running != 1 {
		t.Fatalf("first reset queue=%d frames=%d base=%g want=%g resets=%d stops=%d running=%d",
			d.queue, d.timelineFrames, d.timelineBase, wantBase, f.resetCalls, f.stopCalls, f.running)
	}
	if err := d.Enqueue(0, make([]int16, d.framesPerBuffer)); err != nil {
		t.Fatal(err)
	}
	nativeAudioQueueBufferCallback(d.token, d.queue, d.buffers[0])
	now = now.Add(32 * time.Millisecond)
	f.currentSampleTime = d.timelineBase + float64(d.timelineFrames) + float64(d.framesPerBuffer)
	wantBase = f.currentSampleTime
	if reset, err := d.ResetIfTimelineExhausted(); err != nil || !reset {
		t.Fatalf("second reset=%t err=%v", reset, err)
	}
	if d.queue != queueHandle || d.timelineFrames != 0 || d.timelineBase != wantBase || f.resetCalls != 2 || f.stopCalls != 0 || f.startCalls != 1 {
		t.Fatalf("second reset queue=%d frames=%d base=%g want=%g resets=%d stops=%d starts=%d",
			d.queue, d.timelineFrames, d.timelineBase, wantBase, f.resetCalls, f.stopCalls, f.startCalls)
	}
}

func TestNativeTimelineResetErrorPreservesTimelineAndQueueOwnership(t *testing.T) {
	f := newFakeAudioQueueAPI(t)
	q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
	if err != nil {
		t.Fatal(err)
	}
	d := q.(*darwinNativeQueue)
	defer d.Dispose()

	now := time.Unix(100, 0)
	d.now = func() time.Time { return now }
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	d.timelineBase = 77
	if err := d.Enqueue(0, []int16{1, 2}); err != nil {
		t.Fatal(err)
	}
	nativeAudioQueueBufferCallback(d.token, d.queue, d.buffers[0])
	now = now.Add(32 * time.Millisecond)
	f.currentSampleTime = 77 + 2 + float64(d.framesPerBuffer)
	f.resetStatus = -37
	handle, token := d.queue, d.token
	reset, err := d.ResetIfTimelineExhausted()
	if reset || err == nil || !strings.Contains(err.Error(), "AudioQueueReset status=-37") {
		t.Fatalf("reset=%t err=%v", reset, err)
	}
	if d.timelineBase != 77 || d.timelineFrames != 2 || d.queue != handle || d.token != token ||
		d.stopRequested || f.stopCalls != 0 || f.resetCalls != 1 || f.running != 1 {
		t.Fatalf("failed reset changed state: base=%g frames=%d queue=%d token=%d stopping=%t stops=%d resets=%d running=%d",
			d.timelineBase, d.timelineFrames, d.queue, d.token, d.stopRequested, f.stopCalls, f.resetCalls, f.running)
	}
}

func TestNativeFinishPreparationStillStopsImmediately(t *testing.T) {
	f := newFakeAudioQueueAPI(t)
	q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
	if err != nil {
		t.Fatal(err)
	}
	d := q.(*darwinNativeQueue)
	defer d.Dispose()
	handle := d.queue
	if err := d.Enqueue(0, []int16{0}); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishPreparation(); err != nil {
		t.Fatal(err)
	}
	if f.stopCalls != 1 || !f.lastStopImmediate || f.resetCalls != 0 || f.running != 0 ||
		d.queue != handle || d.stopRequested || d.timelineFrames != 0 {
		t.Fatalf("preparation stop=%d immediate=%t resets=%d running=%d queue=%d stopping=%t frames=%d",
			f.stopCalls, f.lastStopImmediate, f.resetCalls, f.running, d.queue, d.stopRequested, d.timelineFrames)
	}
}

func TestNativeTimelineQueryFailuresLeaveQueuePathAvailable(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int32
		flags  uint32
		time   float64
	}{
		{name: "get current time status", status: -50, flags: audioTimeStampSampleTimeValid, time: 10000},
		{name: "sample time unavailable", flags: 0, time: 10000},
		{name: "non-finite sample time", flags: audioTimeStampSampleTimeValid, time: math.NaN()},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeAudioQueueAPI(t)
			f.currentTimeStatus, f.currentTimeFlags, f.currentSampleTime = test.status, test.flags, test.time
			q, err := openNativeWithAPI(Config{DeviceUID: "fake", SampleRate: 16000}, func(int) {}, f.api)
			if err != nil {
				t.Fatal(err)
			}
			d := q.(*darwinNativeQueue)
			defer d.Dispose()
			now := time.Unix(100, 0)
			d.now = func() time.Time { return now }
			if err := d.Enqueue(0, make([]int16, d.framesPerBuffer)); err != nil {
				t.Fatal(err)
			}
			nativeAudioQueueBufferCallback(d.token, d.queue, d.buffers[0])
			now = now.Add(32 * time.Millisecond)
			reset, err := d.ResetIfTimelineExhausted()
			if err != nil || reset || f.stopCalls != 0 || f.resetCalls != 0 || f.currentTimeCalls != 1 {
				t.Fatalf("reset=%t err=%v stop calls=%d reset calls=%d clock queries=%d", reset, err, f.stopCalls, f.resetCalls, f.currentTimeCalls)
			}
			if err := d.Enqueue(1, []int16{1}); err != nil {
				t.Fatalf("queue path unavailable after timing observation failure: %v", err)
			}
		})
	}
}

func TestNativeAudioQueueABI(t *testing.T) {
	var b audioQueueBuffer
	if unsafe.Sizeof(audioStreamBasicDescription{}) != 40 || unsafe.Sizeof(b) != 56 || unsafe.Offsetof(b.audioData) != 8 || unsafe.Offsetof(b.audioDataByteSize) != 16 || unsafe.Offsetof(b.packetDescs) != 40 {
		t.Fatal("AudioQueue ABI mismatch")
	}
	var timestamp audioTimeStamp
	if unsafe.Sizeof(timestamp) != 64 || unsafe.Offsetof(timestamp.flags) != 56 {
		t.Fatal("AudioTimeStamp ABI mismatch")
	}
}
