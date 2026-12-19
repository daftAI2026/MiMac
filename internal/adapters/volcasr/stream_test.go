package volcasr

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/testutil"
)

func serverFrame(header byte, prefix int32, payload []byte, compressed bool) []byte {
	var frame bytes.Buffer
	encoding := byte(0x10)
	if compressed {
		encoding |= 1
		var zip bytes.Buffer
		z := gzip.NewWriter(&zip)
		_, _ = z.Write(payload)
		_ = z.Close()
		payload = zip.Bytes()
	}
	frame.Write([]byte{0x11, header, encoding, 0})
	_ = binary.Write(&frame, binary.BigEndian, prefix)
	_ = binary.Write(&frame, binary.BigEndian, uint32(len(payload)))
	frame.Write(payload)
	return frame.Bytes()
}

func TestDecodeServerFrame(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame []byte
		text  string
		final bool
		err   error
	}{
		{"partial", serverFrame(0x91, 2, []byte(`{"result":{"text":"draft"}}`), true), "draft", false, nil},
		{"final", serverFrame(0x93, -3, []byte(`{"result":{"text":" full result "}}`), false), " full result ", true, nil},
		{"provider error", serverFrame(0xf0, 45000001, []byte("private body"), true), "", false, ErrServer},
		{"empty acknowledgement", []byte{0x11, 0x91, 0x11, 0, 0, 0, 0, 1, 0, 0, 0, 0}, "", false, nil},
		{"truncated", []byte{0x11, 0x93, 0x11, 0}, "", false, ErrProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeResponse(tc.frame)
			if !errors.Is(err, tc.err) || got.Text != tc.text || got.Final != tc.final {
				t.Fatalf("unexpected response shape or status: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "private body") {
				t.Fatal("service body escaped the adapter")
			}
		})
	}
}

func mockStream(t *testing.T, handle func(*websocket.Conn)) Config {
	t.Helper()
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
		header := ws.Request().Header
		if header.Get("X-Api-App-Key") != "test-app" || header.Get("X-Api-Access-Key") != "test-token" ||
			header.Get("X-Api-Resource-Id") != DefaultResourceID || header.Get("X-Api-Connect-Id") == "" ||
			header.Get("X-Api-Request-Id") != header.Get("X-Api-Connect-Id") {
			t.Error("missing handshake values")
			return
		}
		handle(ws)
	}))
	t.Cleanup(server.Close)
	return Config{Endpoint: strings.Replace(server.URL, "http", "ws", 1)}
}

func connectTest(t *testing.T, ctx context.Context, cfg Config) *Sink {
	t.Helper()
	sink, err := Open(ctx, cfg, Credentials{AppID: "test-app", AccessToken: "test-token"})
	testutil.NoError(t, err)
	t.Cleanup(func() { _ = sink.Close() })
	return sink
}

func readClientFrame(t *testing.T, ws *websocket.Conn, kind byte, seq int32) ([]byte, bool) {
	t.Helper()
	var wire []byte
	if err := websocket.Message.Receive(ws, &wire); err != nil {
		t.Errorf("receive frame: %v", err)
		return nil, false
	}
	if len(wire) < 12 || !bytes.Equal(wire[:4], []byte{0x11, kind, 0x11, 0}) ||
		int32(binary.BigEndian.Uint32(wire[4:8])) != seq || int(binary.BigEndian.Uint32(wire[8:12])) != len(wire)-12 {
		t.Error("unexpected client frame layout")
		return nil, false
	}
	z, err := gzip.NewReader(bytes.NewReader(wire[12:]))
	if err != nil {
		t.Error(err)
		return nil, false
	}
	defer z.Close()
	payload, err := io.ReadAll(z)
	if err != nil {
		t.Error(err)
	}
	return payload, err == nil
}

func TestStreamPartialAndFinal(t *testing.T) {
	pcm := make([]int16, 3200)
	pcm[0], pcm[1] = 258, -2
	cfg := mockStream(t, func(ws *websocket.Conn) {
		request, ok := readClientFrame(t, ws, 0x11, 1)
		if !ok {
			return
		}
		for _, want := range []string{`"format":"pcm"`, `"rate":16000`, `"channel":1`, `"bits":16`, `"model_name":"bigmodel"`, `"result_type":"full"`} {
			if !bytes.Contains(request, []byte(want)) {
				t.Errorf("initial request lacks %s", want)
			}
		}
		if err := websocket.Message.Send(ws, serverFrame(0x91, 1, []byte(`{}`), true)); err != nil {
			t.Error(err)
			return
		}
		for i, draft := range []string{"one", "one two"} {
			audio, ok := readClientFrame(t, ws, 0x21, int32(i+2))
			if !ok {
				return
			}
			if len(audio) != 6400 || !bytes.Equal(audio[:4], []byte{2, 1, 254, 255}) {
				t.Error("incorrect 200 ms PCM chunk")
			}
			if err := websocket.Message.Send(ws, serverFrame(0x91, int32(i+1), []byte(`{"result":{"text":"`+draft+`"}}`), true)); err != nil {
				t.Error(err)
				return
			}
		}
		audio, ok := readClientFrame(t, ws, 0x23, -4)
		if !ok {
			return
		}
		if len(audio) != 640 || !bytes.Equal(audio[len(audio)-2:], []byte{7, 0}) {
			t.Error("last frame lost its short tail")
		}
		_ = websocket.Message.Send(ws, serverFrame(0x93, -3, []byte(`{"result":{"text":" one two three "}}`), true))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	sink := connectTest(t, ctx, cfg)
	drafts := make(chan string, 2)
	testutil.NoError(t, sink.SetPartialHandler(func(stable, tentative string) { drafts <- stable + tentative }))
	first := append(append([]int16(nil), pcm...), pcm[:320]...)
	second := append(append([]int16(nil), pcm[320:]...), make([]int16, 320)...)
	second[len(second)-1] = 7
	packets := [][]int16{first, second}
	for i, want := range []string{"one", "one two"} {
		testutil.NoError(t, sink.TryWrite(packets[i]))
		select {
		case draft := <-drafts:
			if draft != want {
				t.Fatal("incorrect partial")
			}
		case <-ctx.Done():
			t.Fatal("draft did not arrive during capture")
		}
	}
	testutil.NoError(t, sink.Drain(ctx))
	if final, err := sink.FinalText(); err != nil || final != " one two three " {
		t.Fatal("full final transcript was not preserved")
	}
}

func TestStreamFailureAndCancellation(t *testing.T) {
	for _, name := range []string{"provider error", "cancel capture", "drain timeout"} {
		t.Run(name, func(t *testing.T) {
			closed := make(chan struct{})
			cfg := mockStream(t, func(ws *websocket.Conn) {
				defer close(closed)
				if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
					return
				}
				if err := websocket.Message.Send(ws, serverFrame(0x91, 1, []byte(`{}`), true)); err != nil {
					t.Error(err)
					return
				}
				switch name {
				case "provider error":
					_ = websocket.Message.Send(ws, serverFrame(0xf0, 45000001, []byte("private body"), true))
				case "drain timeout":
					if _, ok := readClientFrame(t, ws, 0x23, -2); !ok {
						return
					}
				}
				var ignored []byte
				_ = websocket.Message.Receive(ws, &ignored)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			sink := connectTest(t, ctx, cfg)
			switch name {
			case "provider error":
				select {
				case <-sink.done:
				case <-ctx.Done():
					t.Fatal("response reader did not stop after the provider error")
				}
				if err := sink.Drain(ctx); !errors.Is(err, ErrServer) || strings.Contains(err.Error(), "private body") {
					t.Fatalf("provider error not handled: %v", err)
				}
			case "cancel capture":
				cancel()
				select {
				case <-sink.done:
				case <-time.After(time.Second):
					t.Fatal("response reader did not stop on cancellation")
				}
			case "drain timeout":
				drainCtx, stop := context.WithTimeout(ctx, 100*time.Millisecond)
				defer stop()
				if err := sink.Drain(drainCtx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("drain without a final result: %v", err)
				}
			}
			testutil.NoError(t, sink.Close())
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("mock connection did not close")
			}
		})
	}
}

func TestStreamCancelsUpgrade(t *testing.T) {
	started := make(chan struct{})
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		defer close(done)
		close(started)
		<-req.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		sink, err := Open(ctx, Config{Endpoint: strings.Replace(server.URL, "http", "ws", 1)}, Credentials{AppID: "test-app", AccessToken: "test-token"})
		if sink != nil {
			_ = sink.Close()
		}
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("upgrade did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("upgrade did not cancel")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("upgrade connection remained open")
	}
}

func TestStreamRejectsInitializationFailure(t *testing.T) {
	cfg := mockStream(t, func(ws *websocket.Conn) {
		if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
			return
		}
		_ = websocket.Message.Send(ws, serverFrame(0xf0, 45000001, []byte("private body"), true))
	})
	sink, err := Open(t.Context(), cfg, Credentials{AppID: "test-app", AccessToken: "test-token"})
	if sink != nil {
		_ = sink.Close()
	}
	if !errors.Is(err, ErrServer) || strings.Contains(err.Error(), "private body") {
		t.Fatalf("provider initialization error was not handled: %v", err)
	}
}

func TestStreamCancelsWhileWaitingForAcknowledgement(t *testing.T) {
	received, done := make(chan struct{}), make(chan struct{})
	cfg := mockStream(t, func(ws *websocket.Conn) {
		defer close(done)
		if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
			return
		}
		close(received)
		var ignored []byte
		_ = websocket.Message.Receive(ws, &ignored)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		sink, err := Open(ctx, cfg, Credentials{AppID: "test-app", AccessToken: "test-token"})
		if sink != nil {
			_ = sink.Close()
		}
		result <- err
	}()
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("initialization request did not arrive")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("initialization cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("initialization read did not cancel")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("initialization connection remained open")
	}
}

func TestStreamBackpressureCanBeCancelledAgainstLocalWebSocket(t *testing.T) {
	started := make(chan struct{})
	serverClosed := make(chan struct{})
	cfg := mockStream(t, func(ws *websocket.Conn) {
		defer close(serverClosed)
		if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
			return
		}
		if err := websocket.Message.Send(ws, serverFrame(0x91, 1, []byte(`{}`), true)); err != nil {
			t.Error(err)
			return
		}
		close(started)
		var ignored []byte
		_ = websocket.Message.Receive(ws, &ignored)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sink, err := Open(ctx, cfg, Credentials{AppID: "test-app", AccessToken: "test-token"})
	testutil.NoError(t, err)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("mock WebSocket did not acknowledge startup")
	}
	block := make([]int16, samplesPerFrame)
	backpressured := false
	for range 5000 {
		err := sink.TryWrite(block)
		if errors.Is(err, audiooutput.ErrBackpressure) {
			backpressured = true
			break
		}
		testutil.NoError(t, err, "write before queue saturation")
	}
	if !backpressured {
		t.Fatal("local WebSocket did not fill the bounded audio queue")
	}
	cancel()
	testutil.NoError(t, sink.Close())
	select {
	case <-serverClosed:
	case <-time.After(time.Second):
		t.Fatal("cancelled queue left the local WebSocket active")
	}
}

func TestCloseZerosQueuedRecordedPCM(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	audio := make(chan []int16, 1)
	queued := []int16{17, -21, 325}
	audio <- queued
	close(audio)
	done, writerDone, socketDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	close(done)
	close(writerDone)
	close(socketDone)
	sink := &Sink{
		ctx: ctx, cancel: cancel, audio: audio, done: done,
		writerDone: writerDone, socketDone: socketDone, sealed: true,
	}
	testutil.NoError(t, sink.Close())
	if !bytes.Equal(int16Bytes(queued), make([]byte, len(queued)*2)) {
		t.Fatalf("queued PCM remained in memory after close: %v", queued)
	}
}

func int16Bytes(samples []int16) []byte {
	data := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(data[i*2:], uint16(sample))
	}
	return data
}

func TestRecordedStopsDuringPacing(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"early final", ErrProtocol}, {"disconnect", ErrTransport}, {"cancel", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			cfg := mockStream(t, func(ws *websocket.Conn) {
				if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
					return
				}
				_ = websocket.Message.Send(ws, serverFrame(0x91, 1, []byte("{}"), false))
				if _, ok := readClientFrame(t, ws, 0x21, 2); !ok {
					return
				}
				switch tc.name {
				case "early final":
					_ = websocket.Message.Send(ws, serverFrame(0x93, -2, []byte(`{"result":{"text":"early"}}`), false))
				case "cancel":
					cancel()
				default:
					return
				}
				var next []byte
				if websocket.Message.Receive(ws, &next) == nil {
					t.Error("sent another audio frame after stop")
				}
			})
			text, err := TranscribeRecorded(ctx, cfg, Credentials{AppID: "test-app", AccessToken: "test-token"}, make([]int16, 16000))
			if !errors.Is(err, tc.want) || text != "" {
				t.Fatalf("got %q %v", text, err)
			}
		})
	}
}

// Model a final received just before waitFinal observes cancellation.
// A cancelled caller must not be able to retrieve that text afterwards.
func TestCancelledWaitDiscardsRacingFinal(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &Sink{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.finish("late", true, nil)
	close(s.done)
	wait, stop := context.WithCancel(t.Context())
	stop()
	if err := s.waitFinal(wait); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait result = %v", err)
	}
	if text, err := s.FinalText(); text != "" || !errors.Is(err, context.Canceled) {
		t.Error("cancelled drain exposed a racing final")
	}
}

func TestStreamCancelFinalAndExplicitRetry(t *testing.T) {
	wait, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	closed := make(chan struct{}, 2)
	cfg := mockStream(t, func(ws *websocket.Conn) {
		defer func() { closed <- struct{}{} }()
		n := calls.Add(1)
		if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
			return
		}
		_ = websocket.Message.Send(ws, serverFrame(0x91, 1, nil, false))
		if audio, ok := readClientFrame(t, ws, 0x23, -2); !ok || !bytes.Equal(audio, []byte{byte(n), 0}) {
			t.Error("wrong short tail")
			return
		}
		if n == 1 {
			cancel()
		} else {
			_ = websocket.Message.Send(ws, serverFrame(0x93, -2, []byte(`{"result":{"text":"retry"}}`), false))
		}
		var extra []byte
		if websocket.Message.Receive(ws, &extra) == nil {
			t.Error("unexpected frame after tail")
		}
	})
	for i := 1; i <= 2; i++ {
		ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
		defer stop()
		s := connectTest(t, ctx, cfg)
		testutil.NoError(t, s.TryWrite([]int16{int16(i)}))
		drain := ctx
		if i == 1 {
			drain = wait
		}
		err := s.Drain(drain)
		text, finalErr := s.FinalText()
		if i == 1 {
			if !errors.Is(err, context.Canceled) || text != "" || !errors.Is(finalErr, context.Canceled) {
				t.Fatal("lost cancellation")
			}
		} else if err != nil || finalErr != nil || text != "retry" {
			t.Fatal("explicit retry did not return its final")
		}
		_ = s.Close()
		waitConnectionProbeSignal(t, closed)
		if calls.Load() != int32(i) {
			t.Fatal("unexpected automatic retry")
		}
	}
}

func TestLiveTailAndFinalReceipt(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		samples, frames, tail int
		payload, text         string
	}{
		{"no_payload", 27600, 9, 2000, "", ""},
		{"missing_text", 46320, 15, 1520, `{"audio_info":{"duration":2895},"result":{}}`, ""},
		{"blank", 36240, 12, 1040, `{"result":{"text":" "}}`, " "},
		{"text", 63120, 20, 2320, `{"audio_info":{"duration":"private"},"result":{"text":"测试"}}`, "测试"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcm := make([]int16, tc.samples)
			var expected bytes.Buffer
			for i := range pcm {
				pcm[i] = int16(i)
			}
			testutil.NoError(t, binary.Write(&expected, binary.LittleEndian, pcm))
			cfg := mockStream(t, func(ws *websocket.Conn) {
				if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
					return
				}
				if err := websocket.Message.Send(ws, serverFrame(0x91, 1, []byte("{}"), false)); err != nil {
					t.Error(err)
					return
				}
				for i := range tc.frames {
					kind, seq, n := byte(0x21), int32(i+2), 3200
					if i == tc.frames-1 {
						kind, seq, n = 0x23, -seq, tc.tail
					}
					got, ok := readClientFrame(t, ws, kind, seq)
					if !ok || !bytes.Equal(got, expected.Next(n*2)) {
						t.Error("audio changed on wire")
						return
					}
				}
				if err := websocket.Message.Send(ws, serverFrame(0x93, -2, []byte(tc.payload), false)); err != nil {
					t.Error(err)
				}
			})
			s := connectTest(t, t.Context(), cfg)
			testutil.NoError(t, s.TryWrite(pcm))
			testutil.NoError(t, s.Drain(t.Context()))
			if got, err := s.FinalText(); err != nil || got != tc.text {
				t.Fatal("unexpected final")
			}
			m := s.FinalMetrics()
			wantDuration := int64(-1)
			if tc.name == "missing_text" {
				wantDuration = 2895
			}
			if m.ReportedAudioMillis != wantDuration || m.Peak != min(tc.samples-1, 32768) || m.RMS <= 0 || m.MaxGap < m.MinGap || m.Subscribed {
				t.Fatalf("bad counters %+v", m)
			}
			if m.FinalKind() != tc.name || m.Frames != tc.frames || m.TailSamples != tc.tail || m.Samples != tc.samples || m.Partials != 0 || m.FinalBytes != len(tc.text) || m.FinalLatency <= 0 {
				t.Fatalf("unexpected final receipt %+v", m)
			}
		})
	}
}
