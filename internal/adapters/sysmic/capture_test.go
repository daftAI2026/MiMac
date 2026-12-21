// [INPUT] Synthetic devices and callbacks.
// [OUTPUT] Single ownership, release, overflow and cleanup regression checks.
// [POS] Microphone adapter tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package sysmic

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"
)

func TestCapture(t *testing.T) {
	c, feed := NewReplay(nil)
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	feed([]int16{1, 2})
	s, err := c.Claim()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Claim(); err == nil {
		t.Fatal("second owner")
	}
	if err = c.Discard(); err == nil {
		t.Fatal("discard after claim")
	}
	feed([]int16{3})
	if err = s.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	feed([]int16{4})
	buf := make([]int16, 4)
	n, err := s.Read(t.Context(), buf)
	if n != 3 || !slices.Equal(buf[:n], []int16{1, 2, 3}) || err != nil {
		t.Fatal(n, buf, err)
	}
	if _, err = s.Read(t.Context(), buf); err != io.EOF {
		t.Fatal(err)
	}
	if s.Close() != nil || s.Close() != nil {
		t.Fatal("close")
	}
}

func TestOverflow(t *testing.T) {
	c, feed := NewReplay(nil)
	c.Start(t.Context())
	feed(make([]int16, capacity+1))
	if !errors.Is(c.Err(), ErrOverflow) {
		t.Fatal(c.Err())
	}
	if err := c.Discard(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Claim(); err == nil {
		t.Fatal("claimed discarded source")
	}
}

func TestReleaseDuringStart(t *testing.T) {
	c, feed := NewReplay(nil)
	entered, done := make(chan struct{}), make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	c.start = func() error { close(entered); <-ctx.Done(); feed([]int16{99}); return nil }
	go func() { done <- c.Start(ctx) }()
	<-entered
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("start blocked")
	}
	if c.Stats().Samples != 0 || c.Discard() != nil {
		t.Fatal("late callback accepted")
	}
}

func TestDeviceSelection(t *testing.T) {
	devices := []Device{
		{UID: "loop", Transport: "virtual", Channels: 1}, {UID: "unknown", Transport: "unknown", Channels: 1},
		{UID: "out", Transport: "usb"}, {UID: "headset", Transport: "bluetooth", Channels: 1},
		{UID: "cable", Transport: "usb", Channels: 2}, {UID: "internal", Transport: "built-in", Channels: 1},
	}
	for _, id := range []string{"loop", "unknown", "out", "gone", "bad\x00uid"} {
		if _, err := Select(devices, id); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	if _, err := Select(devices[:3], ""); err == nil {
		t.Fatal("automatic loopback selection")
	}
	for _, id := range []string{"", "headset", "cable"} {
		d, err := Select(devices, id)
		if id == "" {
			id = "internal"
		}
		if err != nil || d.UID != id {
			t.Fatal(d, err)
		}
	}
}

func TestStopTailAndFailedClose(t *testing.T) {
	fence := &Fence{}
	c, feed := NewReplay(fence)
	var disposed int
	c.dispose = func() error {
		disposed++
		if disposed == 1 {
			return errDevice
		}
		return nil
	}
	c.stop = func() error {
		c.receive([]int16{42, 43, 44}, fence.released().Add(-2*time.Second/Rate))
		return nil
	}
	s, _ := c.Claim()
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	feed(make([]int16, capacity-1))
	buf := make([]int16, capacity)
	if n, err := s.Read(t.Context(), buf); err != nil || n != capacity-1 {
		t.Fatal(n, err)
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Read(t.Context(), buf); n != 2 || err != nil || buf[0] != 42 || buf[1] != 43 {
		t.Fatal("incorrect timestamp cutoff", n, err)
	}
	if err := s.Close(); err == nil || s.Stats().Closed {
		t.Fatal("lost failed disposal")
	}
	if err := s.Close(); err != nil || !s.Stats().Closed || disposed != 2 {
		t.Fatal("close retry failed")
	}
}

func TestReleaseFencesConcurrentOpen(t *testing.T) {
	fence := &Fence{}
	c, feed := NewReplay(fence)
	c.start = func() error { fence.Release(); feed([]int16{123}); return nil }
	if !errors.Is(c.Start(t.Context()), context.Canceled) || c.Stats().Samples != 0 {
		t.Fatal("callback escaped release")
	}
	if c.Discard() != nil {
		t.Fatal("discard")
	}
}

func TestReaderUnblocks(t *testing.T) {
	for _, fault := range []bool{false, true} {
		c, _ := NewReplay(nil)
		s, _ := c.Claim()
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { _, err := s.Read(t.Context(), make([]int16, 320)); result <- err }()
		want := io.EOF
		if fault {
			c.fail(errDevice)
			want = errDevice
		} else if err := s.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if !errors.Is(err, want) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("Read blocked")
		}
		if s.Close() != nil {
			t.Fatal("close")
		}
	}
}

func TestSysMicAutomaticFallback(t *testing.T) {
	devices := []Device{
		{UID: "dev.mimac.audio.compat.v1", Name: "renamed", Transport: "usb", Channels: 1},
		{UID: "other", Name: "MiMac Input", Transport: "built-in", Channels: 1},
		{UID: "loop", Transport: "virtual", Channels: 1},
		{UID: "bt", Transport: "bluetooth", Channels: 1, Default: true},
		{UID: "usb", Transport: "usb", Channels: 1},
		{UID: "built", Transport: "built-in", Channels: 1},
	}
	for i, want := range []string{"", "", "", "bt", "usb", "built"} {
		got, err := Select(devices[:i+1], "")
		if got.UID != want || (err == errDevice) != (want == "") {
			t.Errorf("step %d got %v %v", i, got, err)
		}
	}
	for _, d := range devices[:3] {
		if _, err := Select(devices, d.UID); err != errDevice {
			t.Errorf("selected %q", d.UID)
		}
	}
}
