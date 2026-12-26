package translate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/chenpinetree/SimCallHub/internal/agent/classify"
)

func TestConfigEndpointAndKeys(t *testing.T) {
	cfg := DefaultConfig()
	// Default Qwen endpoint without Bailian classifier uses public Beijing URL.
	got, err := cfg.Endpoint(classify.Config{Provider: classify.ProviderOpenAI, BaseURL: "https://api.deepseek.com/v1"})
	if err != nil || got != QwenDefaultEndpoint+"?model="+QwenDefaultModel {
		t.Fatalf("Qwen public endpoint = %q, err=%v", got, err)
	}
	// Bailian classifier derives host.
	got, err = cfg.Endpoint(classify.Config{Provider: classify.ProviderOpenAI, BaseURL: "https://ws-123.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", APIKey: "sk-bailian"})
	if err != nil || got != "wss://ws-123.ap-southeast-1.maas.aliyuncs.com/api-ws/v1/realtime?model="+QwenDefaultModel {
		t.Fatalf("Qwen Bailian derived = %q, err=%v", got, err)
	}
	if k := cfg.Key(classify.Config{Provider: classify.ProviderOpenAI, BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", APIKey: "sk-bailian"}); k != "sk-bailian" {
		t.Fatalf("Qwen Bailian fallback key = %q", k)
	}

	// Doubao never falls back to classifier key and defaults to AST v2 endpoint.
	doubao := Config{Model: DoubaoDefaultModel}
	if ep, err := doubao.Endpoint(classify.Config{}); err != nil || ep != DoubaoDefaultEndpoint {
		t.Fatalf("Doubao endpoint = %q, err=%v", ep, err)
	}
	if k := doubao.Key(classify.Config{Provider: classify.ProviderOpenAI, BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", APIKey: "sk-bailian"}); k != "" {
		t.Fatalf("Doubao should not fall back to classifier key, got %q", k)
	}

	// SupportedLanguages differs between Qwen (29) and Doubao (16).
	if len(SupportedLanguages(QwenDefaultModel)) != 29 {
		t.Fatalf("Qwen langs = %d, want 29", len(SupportedLanguages(QwenDefaultModel)))
	}
	if len(SupportedLanguages(DoubaoDefaultModel)) != 16 {
		t.Fatalf("Doubao langs = %d, want 16", len(SupportedLanguages(DoubaoDefaultModel)))
	}
}

func TestDoubaoProtoRoundTrip(t *testing.T) {
	reqBytes := encodeASTStartSession(astStartSessionParams{
		SessionID:                  "sess-1",
		UID:                        "simcallhub",
		Mode:                       "s2s",
		SourceLang:                 "auto",
		TargetLang:                 "en",
		SpeechRate:                 10,
		EnableSourceLanguageDetect: true,
	})
	if len(reqBytes) == 0 {
		t.Fatal("empty StartSession protobuf")
	}

	// Build a mock TranslateResponse: response_meta(session_id="sess-1", status=20000000), event=352, data=PCM, text="hello"
	meta := appendStringField(nil, 1, "sess-1")
	meta = appendVarintField(meta, 3, 20000000)
	var respBytes []byte
	respBytes = appendBytesField(respBytes, 1, meta)
	respBytes = appendVarintField(respBytes, 2, astEventTTSResponse)
	respBytes = appendBytesField(respBytes, 3, []byte{1, 2, 3, 4})
	respBytes = appendStringField(respBytes, 4, "hello")

	resp, err := decodeASTResponse(respBytes)
	if err != nil {
		t.Fatal(err)
	}
	if resp.SessionID != "sess-1" || resp.Event != astEventTTSResponse || resp.Text != "hello" || len(resp.Data) != 4 {
		t.Fatalf("decoded = %+v", resp)
	}
}

func TestQwenAndDoubaoMockWebSocket(t *testing.T) {
	// 1. Mock Qwen server
	qwenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-qwen" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.created"}`))
		_, data, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		var req map[string]any
		if json.Unmarshal(data, &req) != nil || req["type"] != "session.update" {
			return
		}
		// Verify session.audio.input.format is an object {type, sample_rate}, not a string.
		sess, _ := req["session"].(map[string]any)
		audio, _ := sess["audio"].(map[string]any)
		in, _ := audio["input"].(map[string]any)
		fmtObj, ok := in["format"].(map[string]any)
		if !ok || fmtObj["type"] != "pcm" {
			_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","error":{"code":"invalid_value","message":"Invalid value for field 'session.audio.input.format'."}}`))
			return
		}
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.updated"}`))
		// Return 24kHz PCM delta (6 samples -> 2 samples at 8kHz)
		pcm24k := make([]byte, 960) // 20ms at 24kHz
		for i := 0; i < len(pcm24k); i += 2 {
			pcm24k[i] = 0x10
		}
		delta, _ := json.Marshal(map[string]any{
			"type":  "response.audio.delta",
			"delta": base64.StdEncoding.EncodeToString(pcm24k),
		})
		_ = ws.Write(r.Context(), websocket.MessageText, delta)
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.audio_transcript.done","transcript":"你好"}`))
		time.Sleep(100 * time.Millisecond)
	}))
	defer qwenSrv.Close()

	qwenCfg := DefaultConfig()
	qwenCfg.URL = "ws" + strings.TrimPrefix(qwenSrv.URL, "http") + "/api-ws/v1/realtime"
	qs, err := OpenStream(context.Background(), qwenCfg, qwenCfg.URL, "sk-qwen", StreamParams{Role: "caller", TargetLang: "zh"})
	if err != nil {
		t.Fatalf("OpenStream qwen: %v", err)
	}
	select {
	case pcm := <-qs.AudioOut():
		if len(pcm) == 0 {
			t.Fatal("empty qwen 8k PCM")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for qwen audio")
	}
	_ = qs.Close()

	// 2. Mock Doubao AST server (supports both new X-Api-Key and legacy AppID+AccessKey)
	doubaoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okNew := r.Header.Get("X-Api-Key") == "volc-key"
		okLegacy := r.Header.Get("X-Api-App-Id") == "9331216694" && r.Header.Get("X-Api-Access-Key") == "legacy-token"
		if (!okNew && !okLegacy) || r.Header.Get("X-Api-Resource-Id") != DoubaoResourceID {
			http.Error(w, `{"error":"Invalid X-Api-Key"}`, http.StatusUnauthorized)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		_, _, err = ws.Read(r.Context())
		if err != nil {
			return
		}
		var started []byte
		started = appendVarintField(started, 2, astEventSessionStarted)
		_ = ws.Write(r.Context(), websocket.MessageBinary, started)

		pcm16k := make([]byte, 640)
		for i := 0; i < len(pcm16k); i += 2 {
			pcm16k[i] = 0x20
		}
		var tts []byte
		tts = appendVarintField(tts, 2, astEventTTSResponse)
		tts = appendBytesField(tts, 3, pcm16k)
		_ = ws.Write(r.Context(), websocket.MessageBinary, tts)
		time.Sleep(100 * time.Millisecond)
	}))
	defer doubaoSrv.Close()

	dbCfg := Config{Model: DoubaoDefaultModel, VoiceClone: true, DefaultOrigVolume: 0.25, DefaultTransVolume: 1}
	dbCfg.URL = "ws" + strings.TrimPrefix(doubaoSrv.URL, "http") + "/api/v4/ast/v2/translate"
	ds, err := OpenStream(context.Background(), dbCfg, dbCfg.URL, "volc-key", StreamParams{Role: "caller", SourceLang: "auto", TargetLang: "zh"})
	if err != nil {
		t.Fatalf("OpenStream doubao: %v", err)
	}
	select {
	case pcm := <-ds.AudioOut():
		if len(pcm) == 0 {
			t.Fatal("empty doubao 8k PCM")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for doubao audio")
	}
	_ = ds.Close()

	// 2b. Verify Doubao legacy APP ID + Access Token auth headers.
	legacyCfg := dbCfg
	legacyCfg.AppID = "9331216694"
	dsLegacy, err := OpenStream(context.Background(), legacyCfg, legacyCfg.URL, "legacy-token", StreamParams{Role: "caller", SourceLang: "auto", TargetLang: "zh"})
	if err != nil {
		t.Fatalf("OpenStream doubao legacy auth: %v", err)
	}
	_ = dsLegacy.Close()
}

func TestBridgeMixingAndTXIsolation(t *testing.T) {
	// Verify mixPCM16 mixes original and translated audio according to volume.
	orig := []byte{100, 0, 100, 0}  // sample = 100
	trans := []byte{200, 0, 200, 0} // sample = 200
	mixed := mixPCM16(orig, 0.5, trans, 1.0)
	if len(mixed) != 4 {
		t.Fatalf("mixed len = %d", len(mixed))
	}
	s0 := int16(uint16(mixed[0]) | uint16(mixed[1])<<8)
	if s0 != 250 {
		t.Fatalf("mixed sample = %d, want 250", s0)
	}

	// Verify Bridge TX isolation: when SpeakEnabled=true, ProcessTX returns nil
	// (never leaks raw mic audio) and delivers translated frames to writeModem.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.created"}`))
		_, _, _ = ws.Read(r.Context())
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.updated"}`))
		pcm24k := make([]byte, 960)
		for i := 0; i < len(pcm24k); i += 2 {
			pcm24k[i] = 0x33
		}
		delta, _ := json.Marshal(map[string]any{
			"type":  "response.audio.delta",
			"delta": base64.StdEncoding.EncodeToString(pcm24k),
		})
		_ = ws.Write(r.Context(), websocket.MessageText, delta)
		time.Sleep(150 * time.Millisecond)
	}))
	defer srv.Close()

	var mu sync.Mutex
	var modemWrites int
	cfg := DefaultConfig()
	cfg.URL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/api-ws/v1/realtime"
	br, err := NewBridge(context.Background(), BridgeOptions{
		Config:       cfg,
		Endpoint:     cfg.URL,
		APIKey:       "sk-test",
		ListenTarget: "zh",
		SpeakEnabled: true,
		SpeakTarget:  "en",
		OrigVolume:   0.25,
		TransVolume:  1.0,
	}, func(frame []byte) error {
		mu.Lock()
		modemWrites++
		mu.Unlock()
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer br.Close()

	if out := br.ProcessTX(make([]byte, 320)); out != nil {
		t.Fatalf("ProcessTX should suppress raw mic PCM when SpeakEnabled=true, got %d bytes", len(out))
	}
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	writes := modemWrites
	mu.Unlock()
	if writes == 0 {
		t.Fatal("expected translated TX audio to be written to modem")
	}
}
