package openaispeech

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestDeepgramReusesBatchSink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/listen" ||
			r.URL.Query().Get("model") != DeepgramDefaultModel || r.URL.Query().Get("smart_format") != "true" ||
			r.URL.Query().Get("language") != "zh" || r.Header.Get("Authorization") != "Token synthetic-key" ||
			r.Header.Get("Content-Type") != "audio/wav" {
			t.Error("incorrect Deepgram request")
		}
		wav, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		checkWAV(t, wav)
		_, _ = io.WriteString(w, `{"results":{"channels":[{"alternatives":[{"transcript":" 深声定稿 "},{"transcript":"discard"}]}]}}`)
	}))
	defer server.Close()
	client, err := NewClient(Config{Protocol: ProtocolDeepgram, BaseURL: server.URL + "/v1", APIKey: "synthetic-key", Language: "zh"})
	testutil.NoError(t, err)
	sink := client.NewSink()
	defer sink.Close()
	testutil.NoError(t, sink.TryWrite([]int16{-32768, 32767}))
	testutil.NoError(t, sink.Drain(t.Context()))
	if text, err := sink.FinalText(); err != nil || text != " 深声定稿 " {
		t.Fatal("final text did not survive the shared batch sink")
	}
}
