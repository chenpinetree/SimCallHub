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

type doubaoStream struct {
	ws        *websocket.Conn
	sessionID string
	role      string
	audioOut  chan []byte
	subtitles chan SubtitleLine
	errc      chan error

	up     upsampler8To16
	down   *decimator
	sendMu sync.Mutex
	buf    []byte

	cancel context.CancelFunc
	closed atomic.Bool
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

func openDoubaoStream(ctx context.Context, cfg Config, endpoint, apiKey string, params StreamParams) (Stream, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	connID := newUUID()
	key := strings.TrimSpace(apiKey)
	key = strings.TrimPrefix(key, "Bearer ")
	key = strings.TrimSpace(key)
	appID := strings.TrimSpace(cfg.AppID)

	// Support both Volcengine new-console API Key (X-Api-Key) and legacy console
	// APP ID + Access Token (X-Api-App-Id / X-Api-App-Key + X-Api-Access-Key).
	// Also allow pasting "APPID:AccessToken" directly into the API Key field.
	if appID == "" {
		if id, tok, ok := strings.Cut(key, ":"); ok && len(id) >= 6 && len(tok) >= 8 && !strings.ContainsAny(id, " -") {
			appID, key = strings.TrimSpace(id), strings.TrimSpace(tok)
		}
	}

	headers := http.Header{
		"X-Api-Resource-Id": {DoubaoResourceID},
		"X-Api-Connect-Id":  {connID},
		"X-Api-Request-Id":  {connID},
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
	if err != nil {
		if resp != nil && resp.Body != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			text := strings.TrimSpace(string(body))
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				if appID == "" {
					return nil, fmt.Errorf("连接豆包同声传译接口失败（%d）：%s。请确认填写的是「豆包语音新版控制台 → API Key 管理」中的 API Key（非火山方舟 Ark Key），且所属项目已开通「豆包同声传译大模型」；若使用旧版控制台的 Access Token，请同时填写对应的 APP ID", resp.StatusCode, text)
				}
				return nil, fmt.Errorf("连接豆包同声传译接口失败（%d）：%s。请确认 APP ID 与 Access Token 正确，且该应用已开通「豆包同声传译大模型」", resp.StatusCode, text)
			}
			if text != "" {
				return nil, fmt.Errorf("连接豆包同声传译接口失败（%d）：%s", resp.StatusCode, text)
			}
			return nil, fmt.Errorf("连接豆包同声传译接口失败（%d）", resp.StatusCode)
		}
		return nil, fmt.Errorf("连接豆包同声传译接口失败：%w", err)
	}
	ws.SetReadLimit(8 << 20)

	runCtx, runCancel := context.WithCancel(context.Background())
	s := &doubaoStream{
		ws:        ws,
		sessionID: newUUID(),
		role:      params.Role,
		audioOut:  make(chan []byte, 128),
		subtitles: make(chan SubtitleLine, 64),
		errc:      make(chan error, 1),
		down:      newDecimator(16000),
		cancel:    runCancel,
	}

	if err := s.startSession(ctx, cfg, params); err != nil {
		_ = s.Close()
		return nil, err
	}

	go s.readLoop(runCtx)
	return s, nil
}

func (s *doubaoStream) startSession(ctx context.Context, cfg Config, params StreamParams) error {
	srcLang := strings.TrimSpace(params.SourceLang)
	if srcLang == "" {
		if params.Role == "me" {
			srcLang = "zh"
		} else {
			srcLang = "auto"
		}
	}
	// Per Doubao AST 2.0 doc: when source_language="auto", target_language only
	// supports "zh" or "en". If target is neither, default source to "zh"/"en".
	if srcLang == "auto" && params.TargetLang != "zh" && params.TargetLang != "en" {
		if params.Role == "me" {
			srcLang = "zh"
		} else {
			srcLang = "en"
		}
	}

	startReq := astStartSessionParams{
		SessionID:                  s.sessionID,
		UID:                        "simcallhub",
		Mode:                       "s2s",
		SourceLang:                 srcLang,
		TargetLang:                 params.TargetLang,
		SpeechRate:                 int32(cfg.SpeechRate),
		EnableSourceLanguageDetect: true,
	}
	if !cfg.VoiceClone && strings.TrimSpace(cfg.Voice) != "" {
		startReq.SpeakerID = strings.TrimSpace(cfg.Voice)
		startReq.TTSResourceID = strings.TrimSpace(cfg.TTSResourceID)
		if startReq.TTSResourceID == "" {
			startReq.TTSResourceID = "seed-tts-2.0"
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
			msg := resp.Message
			if msg == "" {
				msg = fmt.Sprintf("status=%d", resp.StatusCode)
			}
			return fmt.Errorf("豆包同传会话初始化失败：%s", msg)
		}
	}
}

func (s *doubaoStream) SendPCM8k(pcm []byte) error {
	if s.closed.Load() || len(pcm) == 0 {
		return nil
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.closed.Load() {
		return errors.New("stream closed")
	}
	up := s.up.process(pcm)
	s.buf = append(s.buf, up...)
	// Per Doubao AST 2.0 PDF: recommend 80ms chunks (2560 bytes at 16kHz PCM16).
	const chunkBytes = 2560
	for len(s.buf) >= chunkBytes {
		chunk := s.buf[:chunkBytes]
		s.buf = append(s.buf[:0], s.buf[chunkBytes:]...)
		frame := encodeASTAudioChunk(s.sessionID, chunk)
		wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := s.ws.Write(wctx, websocket.MessageBinary, frame)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *doubaoStream) readLoop(ctx context.Context) {
	defer close(s.audioOut)
	defer close(s.subtitles)
	defer close(s.errc)

	var curOrig, curTrans strings.Builder
	emitSub := func(final bool) {
		orig := strings.TrimSpace(curOrig.String())
		trans := strings.TrimSpace(curTrans.String())
		if orig == "" && trans == "" {
			return
		}
		line := SubtitleLine{
			Role:       s.role,
			Original:   orig,
			Translated: trans,
			Final:      final,
			At:         time.Now(),
		}
		select {
		case s.subtitles <- line:
		default:
		}
		if final {
			curOrig.Reset()
			curTrans.Reset()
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
			msg := resp.Message
			if msg == "" {
				msg = fmt.Sprintf("豆包同传异常结束（status=%d）", resp.StatusCode)
			}
			select {
			case s.errc <- errors.New(msg):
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
	wctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_ = s.ws.Write(wctx, websocket.MessageBinary, encodeASTFinishSession(s.sessionID))
	cancel()
	s.cancel()
	return s.ws.Close(websocket.StatusNormalClosure, "")
}
