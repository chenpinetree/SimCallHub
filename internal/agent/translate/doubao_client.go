package translate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// doubaoChunkBytes is 80ms of 16kHz 16-bit mono PCM (16000 * 2 * 0.08).
// Per official Volcengine Doubao AST 2.0 docs, clients should send 80ms audio
// packets every 80ms in real-time cadence to avoid 45000081 wait-packet timeout.
const (
	doubaoChunkBytes    = 2560
	doubaoPaceInterval  = 80 * time.Millisecond
	doubaoMaxBuffered   = doubaoChunkBytes * 20 // ~1.6s cap to keep latency low
)

type doubaoStream struct {
	ws        *websocket.Conn
	sessionID string
	logID     string
	role      string
	audioOut  chan []byte
	subtitles chan SubtitleLine
	errc      chan error

	up     upsampler8To16
	down   *decimator
	bufMu  sync.Mutex
	buf    []byte
	writeM sync.Mutex

	sendStop   chan struct{}
	sendDone   chan struct{}
	readDone   chan struct{}
	cancel     context.CancelFunc
	closed     atomic.Bool
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

func formatDoubaoError(status int32, msg, logID string) string {
	var hint string
	switch {
	case status == 45000001:
		hint = "请求参数无效（请检查源/目标语种组合是否至少包含中/英文，或音色配置是否正确）"
	case status == 45000002:
		hint = "空音频输入"
	case status == 45000081:
		hint = "音频发包超时（网络抖动或发包中断）"
	case status == 45000151:
		hint = "音频格式不正确"
	case status == 55000031:
		hint = "豆包服务器繁忙，请稍后重试"
	case status >= 55000000 && status < 56000000:
		hint = "豆包服务端内部处理错误，请稍后重试"
	}
	var parts []string
	if hint != "" {
		parts = append(parts, fmt.Sprintf("%s（%d）", hint, status))
	} else if status != 0 {
		parts = append(parts, fmt.Sprintf("错误码 %d", status))
	}
	if m := strings.TrimSpace(msg); m != "" {
		parts = append(parts, m)
	}
	if len(parts) == 0 {
		parts = append(parts, "未知错误")
	}
	out := strings.Join(parts, "：")
	if logID != "" {
		out += fmt.Sprintf(" [LogID=%s]", logID)
	}
	return out
}

func openDoubaoStream(ctx context.Context, cfg Config, endpoint, apiKey string, params StreamParams) (Stream, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	connID := newUUID()
	key := strings.TrimSpace(apiKey)
	key = strings.TrimPrefix(key, "Bearer ")
	key = strings.TrimSpace(key)
	appID := strings.TrimSpace(cfg.AppID)

	// New Volcengine Speech console (primary): only X-Api-Key + X-Api-Resource-Id
	// (no APP ID required). Legacy console fallback: X-Api-App-Id/Key + X-Api-Access-Key
	// when AppID is explicitly provided (or pasted as "APPID:AccessToken").
	if appID == "" {
		if id, tok, ok := strings.Cut(key, ":"); ok && len(id) >= 6 && len(tok) >= 8 && !strings.ContainsAny(id, " -") {
			appID, key = strings.TrimSpace(id), strings.TrimSpace(tok)
		}
	}

	headers := http.Header{
		"X-Api-Resource-Id": {DoubaoResourceID},
		"X-Api-Connect-Id":  {connID},
	}
	if appID != "" {
		headers.Set("X-Api-App-Id", appID)
		headers.Set("X-Api-App-Key", appID)
		headers.Set("X-Api-Access-Key", key)
	} else {
		headers.Set("X-Api-Key", key)
	}

	ws, resp, err := websocket.Dial(dialCtx, endpoint, &websocket.DialOptions{
		HTTPHeader: headers,
	})
	logID := ""
	if resp != nil {
		logID = strings.TrimSpace(resp.Header.Get("X-Tt-Logid"))
	}
	if err != nil {
		logSuffix := ""
		if logID != "" {
			logSuffix = fmt.Sprintf(" [LogID=%s]", logID)
		}
		if resp != nil && resp.Body != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			text := strings.TrimSpace(string(body))
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				if appID == "" {
					return nil, fmt.Errorf("连接豆包同声传译 2.0 失败（%d）：%s%s。请确认填写的是「豆包语音新版控制台 → API Key 管理」中的 API Key（非火山方舟 Ark Key），且对应项目已开通「同声传译 2.0」", resp.StatusCode, text, logSuffix)
				}
				return nil, fmt.Errorf("连接豆包同声传译 2.0 失败（%d）：%s%s。请确认旧版控制台的 APP ID 与 Access Token 正确，且该应用已开通「同声传译 2.0」", resp.StatusCode, text, logSuffix)
			}
			if text != "" {
				return nil, fmt.Errorf("连接豆包同声传译 2.0 失败（%d）：%s%s", resp.StatusCode, text, logSuffix)
			}
			return nil, fmt.Errorf("连接豆包同声传译 2.0 失败（%d）%s", resp.StatusCode, logSuffix)
		}
		return nil, fmt.Errorf("连接豆包同声传译 2.0 失败：%w%s", err, logSuffix)
	}
	ws.SetReadLimit(8 << 20)

	runCtx, runCancel := context.WithCancel(context.Background())
	s := &doubaoStream{
		ws:        ws,
		sessionID: newUUID(),
		logID:     logID,
		role:      params.Role,
		audioOut:  make(chan []byte, 128),
		subtitles: make(chan SubtitleLine, 64),
		errc:      make(chan error, 1),
		down:      newDecimator(16000),
		sendStop:  make(chan struct{}),
		sendDone:  make(chan struct{}),
		readDone:  make(chan struct{}),
		cancel:    runCancel,
	}

	if err := s.startSession(ctx, cfg, params); err != nil {
		close(s.sendDone)
		close(s.readDone)
		_ = s.ws.Close(websocket.StatusNormalClosure, "")
		s.cancel()
		return nil, err
	}

	go s.sendLoop(runCtx)
	go s.readLoop(runCtx)
	return s, nil
}

func (s *doubaoStream) startSession(ctx context.Context, cfg Config, params StreamParams) error {
	srcLang := strings.TrimSpace(params.SourceLang)
	tgtLang := strings.TrimSpace(params.TargetLang)
	if srcLang == "" {
		if params.Role == "me" {
			srcLang = "zh"
		} else {
			srcLang = "auto"
		}
	}
	if tgtLang == "" {
		if params.Role == "me" {
			tgtLang = "en"
		} else {
			tgtLang = "zh"
		}
	}
	// Official zhen mode: source_language and target_language must both be "zhen".
	if srcLang == "zhen" || tgtLang == "zhen" {
		srcLang, tgtLang = "zhen", "zhen"
	}
	// Per Doubao AST 2.0 doc: when source_language="auto", target_language only
	// supports "zh" or "en". If target is neither, default source to "zh"/"en".
	if srcLang == "auto" && tgtLang != "zh" && tgtLang != "en" {
		if params.Role == "me" {
			srcLang = "zh"
		} else {
			srcLang = "en"
		}
	}

	useVoiceClone := cfg.VoiceClone || strings.TrimSpace(cfg.Voice) == ""
	if err := ValidateDoubaoLangPair(srcLang, tgtLang, useVoiceClone); err != nil {
		return err
	}

	startReq := astStartSessionParams{
		SessionID:                  s.sessionID,
		UID:                        "simcallhub",
		Mode:                       "s2s",
		SourceLang:                 srcLang,
		TargetLang:                 tgtLang,
		SpeechRate:                 int32(cfg.SpeechRate),
		EnableSourceLanguageDetect: true,
		HotWords:                   cfg.HotWords,
		Glossary:                   cfg.Phrases,
		Denoise:                    cfg.Denoise,
	}
	if !useVoiceClone {
		startReq.SpeakerID = strings.TrimSpace(cfg.Voice)
		startReq.TTSResourceID = strings.TrimSpace(cfg.TTSResourceID)
		if startReq.TTSResourceID == "" {
			startReq.TTSResourceID = "seed-tts-2.0"
		}
		if strings.HasPrefix(strings.ToLower(startReq.TTSResourceID), "seed-icl-") {
			startReq.IsCustomSpeaker = true
		}
	}

	wctx, wcancel := context.WithTimeout(ctx, 5*time.Second)
	err := s.ws.Write(wctx, websocket.MessageBinary, encodeASTStartSession(startReq))
	wcancel()
	if err != nil {
		return fmt.Errorf("发送豆包同传 StartSession 失败：%w", err)
	}

	rctx, rcancel := context.WithTimeout(ctx, 8*time.Second)
	defer rcancel()
	for {
		mt, frame, err := s.ws.Read(rctx)
		if err != nil {
			if s.logID != "" {
				return fmt.Errorf("等待豆包同传会话就绪失败：%w [LogID=%s]", err, s.logID)
			}
			return fmt.Errorf("等待豆包同传会话就绪失败：%w", err)
		}
		if mt != websocket.MessageBinary && mt != websocket.MessageText {
			continue
		}
		resp, err := decodeASTResponse(frame)
		if err != nil {
			continue
		}
		switch resp.Event {
		case astEventSessionStarted:
			return nil
		case astEventSessionFailed, astEventSessionCanceled:
			return fmt.Errorf("豆包同传会话初始化失败：%s", formatDoubaoError(resp.StatusCode, resp.Message, s.logID))
		}
	}
}

func (s *doubaoStream) SendPCM8k(pcm []byte) error {
	if s.closed.Load() || len(pcm) == 0 {
		return nil
	}
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	if s.closed.Load() {
		return errors.New("stream closed")
	}
	up := s.up.process(pcm)
	s.buf = append(s.buf, up...)
	if len(s.buf) > doubaoMaxBuffered {
		s.buf = append(s.buf[:0], s.buf[len(s.buf)-doubaoMaxBuffered:]...)
	}
	return nil
}

// sendLoop paces outgoing 16kHz PCM audio strictly at 80ms (2560-byte) intervals,
// padding with silence whenever microphone/modem frames pause (e.g. muted mic),
// so Volcengine AST 2.0 never disconnects with 45000081 wait-packet timeout.
func (s *doubaoStream) sendLoop(ctx context.Context) {
	defer close(s.sendDone)
	ticker := time.NewTicker(doubaoPaceInterval)
	defer ticker.Stop()

	chunk := make([]byte, doubaoChunkBytes)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.sendStop:
			return
		case <-ticker.C:
			if s.closed.Load() {
				return
			}
			s.bufMu.Lock()
			n := copy(chunk, s.buf)
			if n > 0 {
				s.buf = append(s.buf[:0], s.buf[n:]...)
			}
			s.bufMu.Unlock()
			if n < doubaoChunkBytes {
				clear(chunk[n:])
			}

			frame := encodeASTAudioChunk(s.sessionID, chunk)
			s.writeM.Lock()
			if s.closed.Load() {
				s.writeM.Unlock()
				return
			}
			wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := s.ws.Write(wctx, websocket.MessageBinary, frame)
			cancel()
			s.writeM.Unlock()
			if err != nil {
				if !s.closed.Load() {
					select {
					case s.errc <- err:
					default:
					}
				}
				return
			}
		}
	}
}

func (s *doubaoStream) readLoop(ctx context.Context) {
	defer close(s.readDone)
	defer close(s.audioOut)
	defer close(s.subtitles)
	defer close(s.errc)

	var curOrig, curTrans strings.Builder
	var curDetectedLang string
	emitSub := func(final bool) {
		orig := strings.TrimSpace(curOrig.String())
		trans := strings.TrimSpace(curTrans.String())
		if orig == "" && trans == "" {
			return
		}
		line := SubtitleLine{
			Role:         s.role,
			Original:     orig,
			Translated:   trans,
			DetectedLang: curDetectedLang,
			Final:        final,
			At:           time.Now(),
		}
		select {
		case s.subtitles <- line:
		default:
		}
		if final {
			curOrig.Reset()
			curTrans.Reset()
			curDetectedLang = ""
		}
	}

	for {
		mt, frame, err := s.ws.Read(ctx)
		if err != nil {
			if !s.closed.Load() {
				select {
				case s.errc <- err:
				default:
				}
			}
			return
		}
		if mt != websocket.MessageBinary && mt != websocket.MessageText {
			continue
		}
		resp, err := decodeASTResponse(frame)
		if err != nil {
			continue
		}
		switch resp.Event {
		case astEventSessionFailed, astEventSessionCanceled:
			select {
			case s.errc <- errors.New(formatDoubaoError(resp.StatusCode, resp.Message, s.logID)):
			default:
			}
			return
		case astEventSessionFinished:
			return
		case astEventTTSResponse:
			if len(resp.Data) == 0 {
				continue
			}
			pcm8k := s.down.process(resp.Data)
			if len(pcm8k) > 0 {
				select {
				case s.audioOut <- pcm8k:
				case <-ctx.Done():
					return
				}
			}
		case astEventSourceSubtitleStart:
			curOrig.Reset()
			curDetectedLang = ""
			if resp.Text != "" {
				curOrig.WriteString(resp.Text)
				emitSub(false)
			}
		case astEventSourceSubtitleResponse:
			if resp.Text != "" {
				curOrig.WriteString(resp.Text)
				emitSub(false)
			}
		case astEventSourceSubtitleEnd:
			if resp.Text != "" {
				curOrig.Reset()
				curOrig.WriteString(resp.Text)
			}
			if resp.DetectedLanguage != "" {
				curDetectedLang = resp.DetectedLanguage
			}
			emitSub(false)
		case astEventTranslationSubtitleStart:
			curTrans.Reset()
			if resp.Text != "" {
				curTrans.WriteString(resp.Text)
				emitSub(false)
			}
		case astEventTranslationSubtitleResp:
			if resp.Text != "" {
				curTrans.WriteString(resp.Text)
				emitSub(false)
			}
		case astEventTranslationSubtitleEnd:
			if resp.Text != "" {
				curTrans.Reset()
				curTrans.WriteString(resp.Text)
			}
			emitSub(true)
		}
	}
}

func (s *doubaoStream) AudioOut() <-chan []byte       { return s.audioOut }
func (s *doubaoStream) Subtitles() <-chan SubtitleLine { return s.subtitles }
func (s *doubaoStream) Err() <-chan error              { return s.errc }

func (s *doubaoStream) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	close(s.sendStop)
	<-s.sendDone

	s.writeM.Lock()
	wctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_ = s.ws.Write(wctx, websocket.MessageBinary, encodeASTFinishSession(s.sessionID))
	cancel()
	s.writeM.Unlock()

	// Briefly wait for server SessionFinished(152) per official protocol lifecycle.
	select {
	case <-s.readDone:
	case <-time.After(300 * time.Millisecond):
	}
	s.cancel()
	return s.ws.Close(websocket.StatusNormalClosure, "")
}
