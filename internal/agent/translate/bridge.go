package translate

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// BridgeOptions configures a live call translation Bridge.
type BridgeOptions struct {
	Config       Config
	Endpoint     string
	APIKey       string
	ListenTarget string  // language code for caller -> me (default "zh")
	SpeakEnabled bool    // whether me -> caller translation is active (default true)
	SpeakTarget  string  // language code for me -> caller (default "en")
	SourceLang   string  // optional source language override (used by Doubao)
	OrigVolume   float64 // 0..1 caller original audio level
	TransVolume  float64 // 0..1 translated caller audio level
}

// State is the live translation status pushed to the UI via SSE.
type State struct {
	Active       bool           `json:"active"`
	Model        string         `json:"model"`
	ListenTarget string         `json:"listenTarget"`
	SpeakEnabled bool           `json:"speakEnabled"`
	SpeakTarget  string         `json:"speakTarget"`
	SourceLang   string         `json:"sourceLang"`
	OrigVolume   float64        `json:"origVolume"`
	TransVolume  float64        `json:"transVolume"`
	Error        string         `json:"error,omitempty"`
	Lines        []SubtitleLine `json:"lines"`
}

type pcmBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (p *pcmBuffer) push(data []byte) {
	if len(data) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// Cap buffered translated audio at ~3 seconds (48000 bytes at 8kHz)
	const maxBuf = 48000
	p.buf = append(p.buf, data...)
	if len(p.buf) > maxBuf {
		p.buf = append(p.buf[:0], p.buf[len(p.buf)-maxBuf:]...)
	}
}

func (p *pcmBuffer) pull(n int) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.buf) == 0 {
		return nil
	}
	if len(p.buf) <= n {
		out := append([]byte(nil), p.buf...)
		p.buf = p.buf[:0]
		return out
	}
	out := append([]byte(nil), p.buf[:n]...)
	p.buf = append(p.buf[:0], p.buf[n:]...)
	return out
}

func (p *pcmBuffer) clear() {
	p.mu.Lock()
	p.buf = p.buf[:0]
	p.mu.Unlock()
}

// Bridge manages bidirectional real-time speech translation during an active call.
type Bridge struct {
	mu          sync.Mutex
	opts        BridgeOptions
	origVolBits atomic.Uint64
	transVolBit atomic.Uint64

	rxStream Stream
	txStream Stream
	rxInCh   chan []byte
	txInCh   chan []byte
	rxOutBuf pcmBuffer

	writeModem func([]byte) error
	onState    func(State)

	lines  []SubtitleLine
	errMsg string
	closed atomic.Bool
	cancel context.CancelFunc
}

// NewBridge starts a bidirectional call translation Bridge.
func NewBridge(ctx context.Context, opts BridgeOptions, writeModem func([]byte) error, onState func(State)) (*Bridge, error) {
	if opts.ListenTarget == "" {
		opts.ListenTarget = "zh"
	}
	if opts.SpeakTarget == "" {
		opts.SpeakTarget = "en"
	}
	if opts.SourceLang == "" {
		opts.SourceLang = "auto"
	}

	bCtx, cancel := context.WithCancel(ctx)
	b := &Bridge{
		opts:       opts,
		rxInCh:     make(chan []byte, 64),
		txInCh:     make(chan []byte, 64),
		writeModem: writeModem,
		onState:    onState,
		cancel:     cancel,
	}
	b.SetVolumes(opts.OrigVolume, opts.TransVolume)

	if err := b.openRX(bCtx); err != nil {
		cancel()
		return nil, err
	}
	if opts.SpeakEnabled {
		if err := b.openTX(bCtx); err != nil {
			_ = b.Close()
			return nil, err
		}
	}

	go b.pumpInputs(bCtx)
	b.emitState()
	return b, nil
}

func (b *Bridge) openRX(ctx context.Context) error {
	rx, err := OpenStream(ctx, b.opts.Config, b.opts.Endpoint, b.opts.APIKey, StreamParams{
		Role:       "caller",
		SourceLang: b.opts.SourceLang,
		TargetLang: b.opts.ListenTarget,
	})
	if err != nil {
		return err
	}
	b.mu.Lock()
	old := b.rxStream
	b.rxStream = rx
	b.rxOutBuf.clear()
	b.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	go b.consumeStream(ctx, rx, false)
	return nil
}

func (b *Bridge) openTX(ctx context.Context) error {
	tx, err := OpenStream(ctx, b.opts.Config, b.opts.Endpoint, b.opts.APIKey, StreamParams{
		Role:       "me",
		SourceLang: "zh",
		TargetLang: b.opts.SpeakTarget,
	})
	if err != nil {
		return err
	}
	b.mu.Lock()
	old := b.txStream
	b.txStream = tx
	b.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	go b.consumeStream(ctx, tx, true)
	return nil
}

func (b *Bridge) consumeStream(ctx context.Context, s Stream, isTX bool) {
	var txPending []byte
	const frameBytes = 320 // 20ms at 8kHz PCM16

	for {
		select {
		case <-ctx.Done():
			return
		case pcm, ok := <-s.AudioOut():
			if !ok {
				return
			}
			if !isTX {
				b.rxOutBuf.push(pcm)
				continue
			}
			if b.writeModem == nil {
				continue
			}
			txPending = append(txPending, pcm...)
			for len(txPending) >= frameBytes {
				frame := append([]byte(nil), txPending[:frameBytes]...)
				txPending = append(txPending[:0], txPending[frameBytes:]...)
				if err := b.writeModem(frame); err != nil {
					return
				}
				time.Sleep(18 * time.Millisecond)
			}
		case sub, ok := <-s.Subtitles():
			if !ok {
				return
			}
			b.addSubtitle(sub)
		case err, ok := <-s.Err():
			if ok && err != nil && !b.closed.Load() {
				b.mu.Lock()
				b.errMsg = err.Error()
				b.mu.Unlock()
				b.emitState()
			}
			return
		}
	}
}

func (b *Bridge) pumpInputs(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case pcm := <-b.rxInCh:
			b.mu.Lock()
			rx := b.rxStream
			b.mu.Unlock()
			if rx != nil {
				_ = rx.SendPCM8k(pcm)
			}
		case pcm := <-b.txInCh:
			b.mu.Lock()
			tx := b.txStream
			b.mu.Unlock()
			if tx != nil {
				_ = tx.SendPCM8k(pcm)
			}
		}
	}
}

func (b *Bridge) addSubtitle(line SubtitleLine) {
	b.mu.Lock()
	n := len(b.lines)
	if n > 0 && !b.lines[n-1].Final && b.lines[n-1].Role == line.Role {
		b.lines[n-1] = line
	} else {
		b.lines = append(b.lines, line)
		if len(b.lines) > 40 {
			b.lines = append([]SubtitleLine(nil), b.lines[len(b.lines)-40:]...)
		}
	}
	b.mu.Unlock()
	b.emitState()
}

// SetVolumes updates original and translated audio gains immediately.
func (b *Bridge) SetVolumes(orig, trans float64) {
	orig = max(0, min(1, orig))
	trans = max(0, min(1, trans))
	b.origVolBits.Store(math.Float64bits(orig))
	b.transVolBit.Store(math.Float64bits(trans))
	b.mu.Lock()
	b.opts.OrigVolume = orig
	b.opts.TransVolume = trans
	b.mu.Unlock()
	b.emitState()
}

// UpdateOptions updates translation languages or speak toggle on the fly.
func (b *Bridge) UpdateOptions(ctx context.Context, listenTarget string, speakEnabled bool, speakTarget, sourceLang string, origVol, transVol *float64) error {
	if origVol != nil || transVol != nil {
		b.mu.Lock()
		ov, tv := b.opts.OrigVolume, b.opts.TransVolume
		b.mu.Unlock()
		if origVol != nil {
			ov = *origVol
		}
		if transVol != nil {
			tv = *transVol
		}
		b.SetVolumes(ov, tv)
	}

	b.mu.Lock()
	prev := b.opts
	if listenTarget != "" {
		b.opts.ListenTarget = listenTarget
	}
	if speakTarget != "" {
		b.opts.SpeakTarget = speakTarget
	}
	if sourceLang != "" {
		b.opts.SourceLang = sourceLang
	}
	b.opts.SpeakEnabled = speakEnabled
	next := b.opts
	b.errMsg = ""
	b.mu.Unlock()

	if next.ListenTarget != prev.ListenTarget || next.SourceLang != prev.SourceLang {
		if err := b.openRX(ctx); err != nil {
			return err
		}
	}
	if !next.SpeakEnabled {
		b.mu.Lock()
		tx := b.txStream
		b.txStream = nil
		b.mu.Unlock()
		if tx != nil {
			_ = tx.Close()
		}
	} else if !prev.SpeakEnabled || next.SpeakTarget != prev.SpeakTarget {
		if err := b.openTX(ctx); err != nil {
			return err
		}
	}
	b.emitState()
	return nil
}

// ProcessRX feeds caller 8kHz audio to the RX stream and mixes caller original
// audio with translated speech according to the current volume sliders.
func (b *Bridge) ProcessRX(modemPCM []byte) []byte {
	if b.closed.Load() || len(modemPCM) == 0 {
		return modemPCM
	}
	cp := append([]byte(nil), modemPCM...)
	select {
	case b.rxInCh <- cp:
	default:
	}
	origVol := math.Float64frombits(b.origVolBits.Load())
	transVol := math.Float64frombits(b.transVolBit.Load())
	transPCM := b.rxOutBuf.pull(len(modemPCM))
	return mixPCM16(modemPCM, origVol, transPCM, transVol)
}

// ProcessTX intercepts microphone 8kHz audio. When SpeakEnabled is true, it
// forwards mic audio exclusively to the TX translation stream and returns nil
// so the remote party ONLY hears the translated speech (never raw voice).
func (b *Bridge) ProcessTX(micPCM []byte) []byte {
	if b.closed.Load() || len(micPCM) == 0 {
		return micPCM
	}
	b.mu.Lock()
	speakOn := b.opts.SpeakEnabled
	b.mu.Unlock()
	if !speakOn {
		return micPCM
	}
	cp := append([]byte(nil), micPCM...)
	select {
	case b.txInCh <- cp:
	default:
	}
	return nil
}

// State returns a snapshot of the live translation state.
func (b *Bridge) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := make([]SubtitleLine, len(b.lines))
	copy(lines, b.lines)
	return State{
		Active:       !b.closed.Load(),
		Model:        b.opts.Config.Model,
		ListenTarget: b.opts.ListenTarget,
		SpeakEnabled: b.opts.SpeakEnabled,
		SpeakTarget:  b.opts.SpeakTarget,
		SourceLang:   b.opts.SourceLang,
		OrigVolume:   b.opts.OrigVolume,
		TransVolume:  b.opts.TransVolume,
		Error:        b.errMsg,
		Lines:        lines,
	}
}

func (b *Bridge) emitState() {
	if b.onState != nil {
		b.onState(b.State())
	}
}

// Close shuts down both translation streams and resets state.
func (b *Bridge) Close() error {
	if b.closed.Swap(true) {
		return nil
	}
	b.cancel()
	b.mu.Lock()
	rx := b.rxStream
	tx := b.txStream
	b.rxStream = nil
	b.txStream = nil
	b.mu.Unlock()
	if rx != nil {
		_ = rx.Close()
	}
	if tx != nil {
		_ = tx.Close()
	}
	if b.onState != nil {
		b.onState(State{Active: false, Lines: []SubtitleLine{}})
	}
	return nil
}
