package translate

import (
	"context"
	"time"
)

// SubtitleLine represents one spoken/translated utterance for live display.
type SubtitleLine struct {
	Role         string    `json:"role"` // "caller" or "me"
	Original     string    `json:"original"`
	Translated   string    `json:"translated"`
	DetectedLang string    `json:"detectedLang,omitempty"`
	Final        bool      `json:"final"`
	At           time.Time `json:"at"`
}

// StreamParams configures one direction of real-time translation.
type StreamParams struct {
	Role       string // "caller" or "me"
	SourceLang string // "auto" or explicit code (used by Doubao)
	TargetLang string // target speech output language code
}

// Stream represents a single-direction real-time speech-to-speech session.
type Stream interface {
	SendPCM8k(pcm []byte) error
	AudioOut() <-chan []byte
	Subtitles() <-chan SubtitleLine
	Err() <-chan error
	Close() error
}

// OpenStream opens either a Qwen LiveTranslate or Doubao AST 2.0 stream.
func OpenStream(ctx context.Context, cfg Config, endpoint, apiKey string, params StreamParams) (Stream, error) {
	if cfg.IsDoubao() {
		return openDoubaoStream(ctx, cfg, endpoint, apiKey, params)
	}
	return openQwenStream(ctx, cfg, endpoint, apiKey, params)
}

// Test verifies connectivity and session initialization against the configured
// endpoint and API key, returning the handshake latency.
func Test(ctx context.Context, cfg Config, endpoint, apiKey string) (time.Duration, error) {
	start := time.Now()
	s, err := OpenStream(ctx, cfg, endpoint, apiKey, StreamParams{
		Role:       "caller",
		SourceLang: cfg.DefaultSourceLang,
		TargetLang: cfg.DefaultListenTarget,
	})
	if err != nil {
		return 0, err
	}
	_ = s.Close()
	return time.Since(start), nil
}
