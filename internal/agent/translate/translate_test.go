package translate

import (
	"bytes"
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
	if !cfg.Denoise {
		t.Fatal("default Denoise should be true")
	}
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

	// SupportedLanguages: Qwen (29) and Doubao (48 total, 16 voice-clone).
	if len(SupportedLanguages(QwenDefaultModel)) != 29 {
		t.Fatalf("Qwen langs = %d, want 29", len(SupportedLanguages(QwenDefaultModel)))
	}
	dbLangs := SupportedLanguages(DoubaoDefaultModel)
	if len(dbLangs) != 48 {
		t.Fatalf("Doubao langs = %d, want 48", len(dbLangs))
	}
	cloneCount := 0
	for _, l := range dbLangs {
		if l.VoiceClone {
			cloneCount++
		}
	}
	if cloneCount != 16 {
		t.Fatalf("Doubao voice-clone langs = %d, want 16", cloneCount)
	}
	// DoubaoSourceLanguages: auto + zhen + 48 languages + 9 dialects = 59.
	if got := len(DoubaoSourceLanguages()); got != 59 {
		t.Fatalf("DoubaoSourceLanguages = %d, want 59", got)
	}

	// KeySlot separates Beijing and Singapore Qwen keys while keeping Doubao single-slot.
	if s := (Config{Model: QwenDefaultModel, URL: "wss://ws-bj.cn-beijing.maas.aliyuncs.com/api-ws/v1/realtime"}).KeySlot(); s != QwenDefaultModel+"@cn-beijing" {
		t.Fatalf("Beijing KeySlot = %q", s)
	}
	if s := (Config{Model: QwenDefaultModel, URL: "wss://ws-sg.ap-southeast-1.maas.aliyuncs.com/api-ws/v1/realtime"}).KeySlot(); s != QwenDefaultModel+"@ap-southeast-1" {
		t.Fatalf("Singapore KeySlot = %q", s)
	}
	if s := (Config{Model: QwenDefaultModel}).KeySlot(); s != QwenDefaultModel {
		t.Fatalf("Default KeySlot = %q", s)
	}
	if s := (Config{Model: DoubaoDefaultModel}).KeySlot(); s != DoubaoDefaultModel {
		t.Fatalf("Doubao KeySlot = %q", s)
	}
}

func TestValidateDoubaoLangPair(t *testing.T) {
	// Valid cases
	for _, tc := range []struct {
		src, tgt string
		clone    bool
	}{
		{"auto", "zh", true},
		{"auto", "en", true},
		{"zhen", "zhen", true},
		{"yue-CN", "zh", true},
		{"sc", "en", true},
		{"nl", "zh", true},
		{"zh", "ja", true},
		{"zh", "nl", false}, // non-clone language allowed with fixed speaker
		{"en", "es", true},
	} {
		if err := ValidateDoubaoLangPair(tc.src, tc.tgt, tc.clone); err != nil {
			t.Errorf("ValidateDoubaoLangPair(%q, %q, %v) unexpected err: %v", tc.src, tc.tgt, tc.clone, err)
		}
	}

	// Invalid cases
	for _, tc := range []struct {
		src, tgt string
		clone    bool
	}{
		{"es", "ja", true},     // neither is zh or en
		{"auto", "ja", true},   // auto only allows zh/en
		{"yue-CN", "ja", true}, // dialect only allows zh/en
		{"zh", "nl", true},     // nl not in 16 voice-clone targets
		{"zhen", "zh", true},   // zhen must be paired with zhen
	} {
		if err := ValidateDoubaoLangPair(tc.src, tc.tgt, tc.clone); err == nil {
			t.Errorf("ValidateDoubaoLangPair(%q, %q, %v) expected error, got nil", tc.src, tc.tgt, tc.clone)
		}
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
		IsCustomSpeaker:            true,
		TTSResourceID:              "seed-icl-2.0",
		HotWords:                   []string{"SimCallHub", "VoWiFi"},
		Glossary:                   map[string]string{"验证码": "verification code"},
		Denoise:                    true,
	})
	if len(reqBytes) == 0 {
		t.Fatal("empty StartSession protobuf")
	}
	if !bytes.Contains(reqBytes, []byte("SimCallHub")) || !bytes.Contains(reqBytes, []byte("verification code")) {
		t.Fatal("StartSession protobuf missing encoded corpus hot_words_list or glossary_list")
	}

	// Build a mock TranslateResponse with detected_language (field 10) and muted_duration_ms (field 8)
	meta := appendStringField(nil, 1, "sess-1")
	meta = appendVarintField(meta, 3, 20000000)
	var respBytes []byte
	respBytes = appendBytesField(respBytes, 1, meta)
	respBytes = appendVarintField(respBytes, 2, astEventSourceSubtitleEnd)
	respBytes = appendBytesField(respBytes, 3, []byte{1, 2, 3, 4})
	respBytes = appendStringField(respBytes, 4, "hello")
	respBytes = appendVarintField(respBytes, 8, 2000)
	respBytes = appendStringField(respBytes, 10, "en")

	resp, err := decodeASTResponse(respBytes)
	if err != nil {
		t.Fatal(err)
	}
	if resp.SessionID != "sess-1" || resp.Event != astEventSourceSubtitleEnd || resp.Text != "hello" || len(resp.Data) != 4 || resp.MutedDurationMs != 2000 || resp.DetectedLanguage != "en" {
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
		sess, _ := req["session"].(map[string]any)
		audio, _ := sess["audio"].(map[string]any)
		in, _ := audio["input"].(map[string]any)
		fmtObj, ok := in["format"].(map[string]any)
		if !ok || fmtObj["type"] != "pcm" {
			_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","error":{"code":"invalid_value","message":"Invalid value for field 'session.audio.input.format'."}}`))
			return
		}
		_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.updated"}`))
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

	// 2. Mock Doubao AST 2.0 server (verifies new-console X-Api-Key without APP ID,
	// 80ms paced keepalive chunks, detected_language subtitle, and FinishSession).
	var gotAudioChunk sync.WaitGroup
	gotAudioChunk.Add(1)
	var chunkOnce sync.Once
	var sawFinish atomicBool

	doubaoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tt-Logid", "test-log-123")
		okNew := r.Header.Get("X-Api-Key") == "volc-key" && r.Header.Get("X-Api-App-Id") == ""
		okLegacy := r.Header.Get("X-Api-App-Id") == "1234567890" && r.Header.Get("X-Api-Access-Key") == "legacy-token"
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

		var subEnd []byte
		subEnd = appendVarintField(subEnd, 2, astEventSourceSubtitleEnd)
		subEnd = appendStringField(subEnd, 4, "hello")
		subEnd = appendStringField(subEnd, 10, "en")
		_ = ws.Write(r.Context(), websocket.MessageBinary, subEnd)

		var trEnd []byte
		trEnd = appendVarintField(trEnd, 2, astEventTranslationSubtitleEnd)
		trEnd = appendStringField(trEnd, 4, "你好")
		_ = ws.Write(r.Context(), websocket.MessageBinary, trEnd)

		for {
			_, frame, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			// Check event varint (field 2) in TranslateRequest
			if bytes.Contains(frame, []byte{0x10, 0xc8, 0x01}) { // tag=2 (0x10), varint 200 (0xc8 0x01)
				chunkOnce.Do(func() { gotAudioChunk.Done() })
			}
			if bytes.Contains(frame, []byte{0x10, astEventFinishSession}) {
				sawFinish.Store(true)
				var finished []byte
				finished = appendVarintField(finished, 2, astEventSessionFinished)
				_ = ws.Write(r.Context(), websocket.MessageBinary, finished)
				return
			}
		}
	}))
	defer doubaoSrv.Close()

	dbCfg := Config{
		Model:              DoubaoDefaultModel,
		VoiceClone:         true,
		Denoise:            true,
		DefaultOrigVolume:  0.25,
		DefaultTransVolume: 1,
		HotWords:           []string{"SimCallHub"},
		Phrases:            map[string]string{"验证码": "OTP"},
	}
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
	// Verify subtitle receives DetectedLang = "en"
	var sawDetected bool
	deadline := time.After(2 * time.Second)
	for !sawDetected {
		select {
		case sub := <-ds.Subtitles():
			if sub.DetectedLang == "en" && sub.Final && sub.Translated == "你好" {
				sawDetected = true
			}
		case <-deadline:
			t.Fatal("timeout waiting for doubao subtitle with detectedLang")
		}
	}
	// Verify 80ms pacer sends keepalive TaskRequest even without SendPCM8k calls.
	chunkDone := make(chan struct{})
	go func() {
		gotAudioChunk.Wait()
		close(chunkDone)
	}()
	select {
	case <-chunkDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("80ms pacer did not send keepalive TaskRequest chunk")
	}
	_ = ds.Close()
	if !sawFinish.Load() {
		t.Fatal("Close did not send FinishSession(102)")
	}

	// 2b. Verify Doubao legacy APP ID + Access Token auth headers still work.
	legacyCfg := dbCfg
	legacyCfg.AppID = "1234567890"
	dsLegacy, err := OpenStream(context.Background(), legacyCfg, legacyCfg.URL, "legacy-token", StreamParams{Role: "caller", SourceLang: "auto", TargetLang: "zh"})
	if err != nil {
		t.Fatalf("OpenStream doubao legacy auth: %v", err)
	}
	_ = dsLegacy.Close()

	// 2c. Verify 401 error includes X-Tt-Logid.
	if _, err := OpenStream(context.Background(), dbCfg, dbCfg.URL, "bad-key", StreamParams{Role: "caller", SourceLang: "auto", TargetLang: "zh"}); err == nil || !strings.Contains(err.Error(), "test-log-123") {
		t.Fatalf("expected 401 error with LogID, got: %v", err)
	}
}

type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (a *atomicBool) Store(v bool) {
	a.mu.Lock()
	a.v = v
	a.mu.Unlock()
}

func (a *atomicBool) Load() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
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
