package translate

import (
	"context"
	"encoding/base64"
	"encoding/json"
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

type qwenStream struct {
	ws        *websocket.Conn
	role      string
	audioOut  chan []byte
	subtitles chan SubtitleLine
	errc      chan error

	up     upsampler8To16
	down   *decimator
	sendMu sync.Mutex
	buf    []byte
	seq    atomic.Int64

	cancel context.CancelFunc
	closed atomic.Bool
}

type qwenServerEvent struct {
	Type       string `json:"type"`
	Delta      string `json:"delta"`
	Text       string `json:"text"`
	Transcript string `json:"transcript"`
	Error      *struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func openQwenStream(ctx context.Context, cfg Config, endpoint, apiKey string, params StreamParams) (Stream, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	ws, resp, err := websocket.Dial(dialCtx, endpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": {"Bearer " + apiKey},
		},
	})
	if err != nil {
		if resp != nil && resp.Body != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if text := strings.TrimSpace(string(body)); text != "" {
				return nil, fmt.Errorf("连接千问同传接口失败（%d）：%s", resp.StatusCode, text)
			}
			return nil, fmt.Errorf("连接千问同传接口失败（%d）", resp.StatusCode)
		}
		return nil, fmt.Errorf("连接千问同传接口失败：%w", err)
	}
	ws.SetReadLimit(8 << 20)

	runCtx, runCancel := context.WithCancel(context.Background())
	s := &qwenStream{
		ws:        ws,
		role:      params.Role,
		audioOut:  make(chan []byte, 128),
		subtitles: make(chan SubtitleLine, 64),
		errc:      make(chan error, 1),
		down:      newDecimator(24000),
		cancel:    runCancel,
	}

	if err := s.configure(ctx, cfg, params.TargetLang); err != nil {
		_ = s.Close()
		return nil, err
	}

	go s.readLoop(runCtx)
	return s, nil
}

func (s *qwenStream) sendEvent(ctx context.Context, ev map[string]any) error {
	ev["event_id"] = fmt.Sprintf("tr_%d_%d", time.Now().UnixMilli(), s.seq.Add(1))
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.ws.Write(wctx, websocket.MessageText, data)
}

func (s *qwenStream) configure(ctx context.Context, cfg Config, targetLang string) error {
	// Per Alibaba Cloud Model Studio docs: wait for session.created first,
	// then send session.update and wait for session.updated.
	createdCtx, createdCancel := context.WithTimeout(ctx, 8*time.Second)
	for {
		_, data, err := s.ws.Read(createdCtx)
		if err != nil {
			createdCancel()
			return fmt.Errorf("等待千问同传连接就绪失败：%w", err)
		}
		var ev qwenServerEvent
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		if ev.Type == "error" {
			createdCancel()
			msg := "未知错误"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
				if ev.Error.Code != "" {
					msg = ev.Error.Code + "：" + msg
				}
			}
			return fmt.Errorf("千问同传初始化失败：%s", msg)
		}
		if ev.Type == "session.created" {
			break
		}
	}
	createdCancel()

	outVoice := "default"
	if !cfg.VoiceClone && strings.TrimSpace(cfg.Voice) != "" {
		outVoice = strings.TrimSpace(cfg.Voice)
	}

	translation := map[string]any{
		"language": targetLang,
	}
	if len(cfg.Phrases) > 0 {
		translation["corpus"] = map[string]any{
			"phrases": cfg.Phrases,
		}
	}

	session := map[string]any{
		"input_modalities":  []string{"audio"},
		"output_modalities": []string{"text", "audio"},
		"audio": map[string]any{
			"input": map[string]any{
				"format": map[string]any{
					"type":        "pcm",
					"sample_rate": 16000,
				},
				"turn_detection": map[string]any{
					"type":      "speaker_detection",
					"threshold": 0.5,
				},
			},
			"output": map[string]any{
				"format": map[string]any{
					"type":        "pcm",
					"sample_rate": 24000,
				},
				"voice": outVoice,
			},
		},
		"enable_voice_clone": cfg.VoiceClone,
		"translation":        translation,
	}
	if cfg.VoiceClone {
		freq := cfg.CloneFrequency
		if freq != "always" {
			freq = "once"
		}
		session["voice_clone_options"] = map[string]any{
			"frequency": freq,
		}
	}

	if err := s.sendEvent(ctx, map[string]any{
		"type":    "session.update",
		"session": session,
	}); err != nil {
		return fmt.Errorf("发送千问同传配置失败：%w", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		_, data, err := s.ws.Read(waitCtx)
		if err != nil {
			return fmt.Errorf("等待千问同传会话就绪失败：%w", err)
		}
		var ev qwenServerEvent
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		if ev.Type == "error" {
			msg := "未知错误"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
				if ev.Error.Code != "" {
					msg = ev.Error.Code + "：" + msg
				}
			}
			return fmt.Errorf("千问同传初始化失败：%s", msg)
		}
		if ev.Type == "session.updated" {
			return nil
		}
	}
}

func (s *qwenStream) SendPCM8k(pcm []byte) error {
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
	// Send in 100ms chunks (3200 bytes at 16kHz PCM16).
	const chunkBytes = 3200
	for len(s.buf) >= chunkBytes {
		chunk := s.buf[:chunkBytes]
		s.buf = append(s.buf[:0], s.buf[chunkBytes:]...)
		if err := s.sendEvent(context.Background(), map[string]any{
			"type":  "input_audio_buffer.append",
			"audio": base64.StdEncoding.EncodeToString(chunk),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *qwenStream) readLoop(ctx context.Context) {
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
		_, data, err := s.ws.Read(ctx)
		if err != nil {
			if !s.closed.Load() {
				select {
				case s.errc <- err:
				default:
				}
			}
			return
		}
		var ev qwenServerEvent
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "error":
			msg := "千问同传报错"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			select {
			case s.errc <- errors.New(msg):
			default:
			}
			return
		case "response.audio.delta":
			if ev.Delta == "" {
				continue
			}
			raw24k, err := base64.StdEncoding.DecodeString(ev.Delta)
			if err != nil || len(raw24k) == 0 {
				continue
			}
			pcm8k := s.down.process(raw24k)
			if len(pcm8k) > 0 {
				select {
				case s.audioOut <- pcm8k:
				case <-ctx.Done():
					return
				}
			}
		case "conversation.item.input_audio_transcription.text", "conversation.item.input_audio_transcription.delta":
			if ev.Delta != "" {
				curOrig.WriteString(ev.Delta)
				emitSub(false)
			} else if ev.Text != "" {
				curOrig.Reset()
				curOrig.WriteString(ev.Text)
				emitSub(false)
			}
		case "conversation.item.input_audio_transcription.completed":
			if ev.Transcript != "" {
				curOrig.Reset()
				curOrig.WriteString(ev.Transcript)
				emitSub(false)
			}
		case "response.audio_transcript.delta", "response.text.delta":
			if ev.Delta != "" {
				curTrans.WriteString(ev.Delta)
				emitSub(false)
			}
		case "response.audio_transcript.done", "response.text.done", "response.done":
			if ev.Transcript != "" && curTrans.Len() == 0 {
				curTrans.WriteString(ev.Transcript)
			}
			emitSub(true)
		}
	}
}

func (s *qwenStream) AudioOut() <-chan []byte       { return s.audioOut }
func (s *qwenStream) Subtitles() <-chan SubtitleLine { return s.subtitles }
func (s *qwenStream) Err() <-chan error              { return s.errc }

func (s *qwenStream) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	_ = s.sendEvent(context.Background(), map[string]any{"type": "session.finish"})
	s.cancel()
	return s.ws.Close(websocket.StatusNormalClosure, "")
}
