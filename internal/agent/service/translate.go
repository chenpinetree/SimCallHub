package service

import (
	"context"
	"errors"
	"io"

	"github.com/chenpinetree/SimCallHub/internal/agent/translate"
)

// TranslateStartRequest configures live call translation on a device.
type TranslateStartRequest struct {
	Enabled      bool
	Config       translate.Config
	Endpoint     string
	APIKey       string
	ListenTarget string
	SpeakEnabled bool
	SpeakTarget  string
	SourceLang   string
	OrigVolume   *float64
	TransVolume  *float64
}

// StartOrUpdateTranslate starts or updates live simultaneous translation for
// the currently active call on this device.
func (s *Service) StartOrUpdateTranslate(ctx context.Context, req TranslateStartRequest) (translate.State, error) {
	if !req.Enabled {
		s.StopTranslate()
		return translate.State{Active: false, Lines: []translate.SubtitleLine{}}, nil
	}

	s.audioMu.Lock()
	b := s.audio
	ai := s.ai
	existing := s.translator
	s.audioMu.Unlock()

	if ai != nil {
		return translate.State{}, errors.New("AI 接听正在通话中，请先点击“我来接”后再开启同声翻译")
	}
	if b == nil {
		return translate.State{}, errors.New("当前没有正在进行的声音通道，请先接听或拨通电话")
	}

	origVol := req.Config.DefaultOrigVolume
	if req.OrigVolume != nil {
		origVol = *req.OrigVolume
	}
	transVol := req.Config.DefaultTransVolume
	if req.TransVolume != nil {
		transVol = *req.TransVolume
	}

	if existing != nil {
		if err := existing.UpdateOptions(ctx, req.ListenTarget, req.SpeakEnabled, req.SpeakTarget, req.SourceLang, req.OrigVolume, req.TransVolume); err != nil {
			return translate.State{}, err
		}
		return existing.State(), nil
	}

	writeModem := func(frame []byte) error {
		s.audioMu.Lock()
		curBridge := s.audio
		s.audioMu.Unlock()
		if curBridge == nil {
			return io.ErrClosedPipe
		}
		select {
		case curBridge.up <- frame:
			return nil
		case <-curBridge.done:
			return io.ErrClosedPipe
		default:
			select {
			case <-curBridge.up:
			default:
			}
			select {
			case curBridge.up <- frame:
				return nil
			case <-curBridge.done:
				return io.ErrClosedPipe
			}
		}
	}

	onState := func(st translate.State) {
		s.update(func(snap *Snapshot) {
			snap.Translate = st
		})
	}

	tr, err := translate.NewBridge(context.Background(), translate.BridgeOptions{
		Config:       req.Config,
		Endpoint:     req.Endpoint,
		APIKey:       req.APIKey,
		ListenTarget: req.ListenTarget,
		SpeakEnabled: req.SpeakEnabled,
		SpeakTarget:  req.SpeakTarget,
		SourceLang:   req.SourceLang,
		OrigVolume:   origVol,
		TransVolume:  transVol,
	}, writeModem, onState)
	if err != nil {
		return translate.State{}, err
	}

	s.audioMu.Lock()
	if s.audio == nil {
		s.audioMu.Unlock()
		_ = tr.Close()
		return translate.State{}, errors.New("通话已结束")
	}
	if prev := s.translator; prev != nil {
		_ = prev.Close()
	}
	s.translator = tr
	s.audioMu.Unlock()

	return tr.State(), nil
}

// StopTranslate tears down live translation if running.
func (s *Service) StopTranslate() {
	s.audioMu.Lock()
	tr := s.translator
	s.translator = nil
	s.audioMu.Unlock()
	if tr != nil {
		_ = tr.Close()
	}
}

// SetTranslateVolumes updates live original/translated volumes immediately.
func (s *Service) SetTranslateVolumes(orig, trans float64) {
	s.audioMu.Lock()
	tr := s.translator
	s.audioMu.Unlock()
	if tr != nil {
		tr.SetVolumes(orig, trans)
	}
}
