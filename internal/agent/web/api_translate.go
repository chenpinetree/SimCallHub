package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/chenpinetree/SimCallHub/internal/agent/assistant"
	"github.com/chenpinetree/SimCallHub/internal/agent/classify"
	"github.com/chenpinetree/SimCallHub/internal/agent/service"
	"github.com/chenpinetree/SimCallHub/internal/agent/translate"
)

type translateSettingsJSON struct {
	translate.Config
	Endpoint              string                                `json:"endpoint"`
	DerivedEndpoint       string                                `json:"derivedEndpoint"`
	WorkspaceID           string                                `json:"workspaceId"`
	Models                []string                              `json:"models"`
	HasOwnKey             bool                                  `json:"hasOwnKey"`
	OwnKeyHint            string                                `json:"ownKeyHint"`
	ModelKeyHints         map[string]string                     `json:"modelKeyHints"`
	HasSharedKey          bool                                  `json:"hasSharedKey"`
	SupportedLanguages    map[string][]translate.LanguageOption `json:"supportedLanguages"`
	DoubaoSourceLanguages []translate.LanguageOption            `json:"doubaoSourceLanguages"`
	Problem               string                                `json:"problem"`
}

type translateRequest struct {
	translate.Config
	APIKey       *string           `json:"apiKey"`
	ModelAPIKeys map[string]string `json:"modelApiKeys,omitempty"`
}

func supportedLanguagesMap(extraModel string) map[string][]translate.LanguageOption {
	out := map[string][]translate.LanguageOption{}
	for _, m := range translate.Models {
		out[m] = translate.SupportedLanguages(m)
	}
	if extraModel != "" {
		if _, ok := out[extraModel]; !ok {
			out[extraModel] = translate.SupportedLanguages(extraModel)
		}
	}
	return out
}

func (s *Server) translateSettings(r *http.Request, cfg translate.Config) translateSettingsJSON {
	modelKeyHints := map[string]string{}
	for m, k := range cfg.ModelAPIKeys {
		if k != "" {
			modelKeyHints[m] = keyHint(k)
		}
	}
	out := translateSettingsJSON{
		Config:                cfg,
		Models:                translate.Models,
		HasOwnKey:             cfg.APIKey != "",
		OwnKeyHint:            keyHint(cfg.APIKey),
		ModelKeyHints:         modelKeyHints,
		SupportedLanguages:    supportedLanguagesMap(cfg.Model),
		DoubaoSourceLanguages: translate.DoubaoSourceLanguages(),
	}
	llm, err := s.Settings.LLM(r.Context())
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	out.HasSharedKey = llm.APIKey != "" && llm.Provider == classify.ProviderOpenAI && assistant.IsBailianHost(hostOf(llm.BaseURL))
	derived := translate.Config{Model: translate.QwenDefaultModel}
	if d, err := derived.Endpoint(llm); err == nil {
		out.DerivedEndpoint = d
		if u, err := url.Parse(d); err == nil {
			if id, _, ok := strings.Cut(u.Host, "."); ok && strings.HasPrefix(id, "ws-") {
				out.WorkspaceID = id
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		out.Problem = err.Error()
	} else if out.Endpoint, err = cfg.Endpoint(llm); err != nil {
		out.Problem = err.Error()
	} else if cfg.Key(llm) == "" {
		if cfg.IsDoubao() {
			out.Problem = "还没有 API Key：请在“模型与接口”中填写豆包语音新版控制台的 API Key"
		} else {
			out.Problem = "还没有 API Key：请在这里填写该模型的 API Key，或在“智能分类”里配置阿里云百炼 Key"
		}
	} else if cfg.IsDoubao() {
		useClone := cfg.VoiceClone || strings.TrimSpace(cfg.Voice) == ""
		speakSrc := "zh"
		if cfg.DefaultSpeakTarget == "zhen" {
			speakSrc = "zhen"
		}
		if err := translate.ValidateDoubaoLangPair(cfg.DefaultSourceLang, cfg.DefaultListenTarget, useClone); err != nil {
			out.Problem = err.Error()
		} else if err := translate.ValidateDoubaoLangPair(speakSrc, cfg.DefaultSpeakTarget, useClone); err != nil {
			out.Problem = err.Error()
		}
	}
	return out
}

func (s *Server) withTranslateKey(r *http.Request, req translateRequest) (translate.Config, error) {
	cfg := req.Config
	cfg.Normalize()
	cfg.URL = strings.TrimSpace(cfg.URL)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if req.APIKey != nil {
		cfg.APIKey = strings.TrimSpace(*req.APIKey)
		return cfg, nil
	}
	slot := cfg.KeySlot()
	if v, ok := req.ModelAPIKeys[slot]; ok {
		cfg.APIKey = strings.TrimSpace(v)
		return cfg, nil
	}
	if v, ok := req.ModelAPIKeys[cfg.Model]; ok && slot == cfg.Model {
		cfg.APIKey = strings.TrimSpace(v)
		return cfg, nil
	}
	stored, err := s.Settings.Translate(r.Context())
	if err != nil {
		return cfg, err
	}
	cfg.APIKey = stored.ModelAPIKeys[slot]
	llm, err := s.Settings.LLM(r.Context())
	if err != nil {
		return cfg, err
	}
	if cfg.Key(llm) == "" {
		return cfg, nil
	}
	target, err := cfg.Endpoint(llm)
	if err != nil {
		return cfg, nil
	}
	host := hostOf(target)
	prevModelCfg := translate.Config{Model: cfg.Model, URL: stored.ModelURLs[cfg.Model]}
	if prevModelCfg.URL == "" && cfg.Model == stored.Model {
		prevModelCfg.URL = stored.URL
	}
	was, _ := prevModelCfg.Endpoint(llm)
	derived := translate.Config{Model: cfg.Model}
	from, _ := derived.Endpoint(llm)
	if host != hostOf(was) && host != hostOf(from) && !assistant.IsBailianHost(host) && host != hostOf(translate.DoubaoDefaultEndpoint) {
		return cfg, errRetypeKey
	}
	return cfg, nil
}

func (s *Server) getTranslate(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.Settings.Translate(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.translateSettings(r, cfg))
}

// getTranslateCallOptions returns non-secret model/language defaults for users
// with call permission so CallBar can render the in-call translation controls.
func (s *Server) getTranslateCallOptions(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.Settings.Translate(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	st := s.translateSettings(r, cfg)
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":               cfg.Enabled,
		"model":                 cfg.Model,
		"isDoubao":              cfg.IsDoubao(),
		"voiceClone":            cfg.VoiceClone,
		"defaultListenTarget":   cfg.DefaultListenTarget,
		"defaultSpeakTarget":    cfg.DefaultSpeakTarget,
		"defaultSourceLang":     cfg.DefaultSourceLang,
		"defaultOrigVolume":     cfg.DefaultOrigVolume,
		"defaultTransVolume":    cfg.DefaultTransVolume,
		"showSubtitles":         cfg.ShowSubtitles,
		"supportedLanguages":    translate.SupportedLanguages(cfg.Model),
		"doubaoSourceLanguages": translate.DoubaoSourceLanguages(),
		"problem":               st.Problem,
	})
}

func (s *Server) putTranslate(w http.ResponseWriter, r *http.Request) {
	var req translateRequest
	if !decode(w, r, &req) {
		return
	}
	stored, err := s.Settings.Translate(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	cfg, err := s.withTranslateKey(r, req)
	if err != nil {
		s.keyError(w, err)
		return
	}
	mergedURLs := map[string]string{}
	for m, u := range stored.ModelURLs {
		mergedURLs[m] = u
	}
	for m, u := range req.ModelURLs {
		mergedURLs[m] = strings.TrimSpace(u)
	}
	cfg.ModelURLs = mergedURLs
	cfg.Normalize()
	if err := validateOutboundURL(r.Context(), cfg.URL); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := cfg.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var key *string
	if req.APIKey != nil {
		key = &cfg.APIKey
	}
	if err := s.Settings.SetTranslate(r.Context(), cfg, key); err != nil {
		s.serverError(w, err)
		return
	}
	if len(req.ModelAPIKeys) > 0 {
		slot := cfg.KeySlot()
		otherKeys := map[string]string{}
		for m, v := range req.ModelAPIKeys {
			if m == slot && req.APIKey != nil {
				continue
			}
			otherKeys[m] = v
		}
		if len(otherKeys) > 0 {
			if err := s.Settings.SetTranslateModelKeys(r.Context(), otherKeys); err != nil {
				s.serverError(w, err)
				return
			}
		}
	}
	fresh, err := s.Settings.Translate(r.Context())
	if err != nil {
		fresh = cfg
	}
	writeJSON(w, http.StatusOK, s.translateSettings(r, fresh))
}

func (s *Server) testTranslate(w http.ResponseWriter, r *http.Request) {
	var req translateRequest
	if !decode(w, r, &req) {
		return
	}
	cfg, err := s.withTranslateKey(r, req)
	if err != nil {
		s.keyError(w, err)
		return
	}
	if err := validateOutboundURL(r.Context(), cfg.URL); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := cfg.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	llm, err := s.Settings.LLM(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	endpoint, err := cfg.Endpoint(llm)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	apiKey := cfg.Key(llm)
	if apiKey == "" {
		writeError(w, http.StatusUnprocessableEntity, "请先填写当前模型的 API Key")
		return
	}
	latency, err := translate.Test(r.Context(), cfg, endpoint, apiKey)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"latencyMs": latency.Milliseconds()})
}

func (s *Server) callTranslate(w http.ResponseWriter, r *http.Request) {
	svc, found := s.device(w, r)
	if !found {
		return
	}
	var body struct {
		Enabled      bool     `json:"enabled"`
		ListenTarget string   `json:"listenTarget"`
		SpeakEnabled *bool    `json:"speakEnabled"`
		SpeakTarget  string   `json:"speakTarget"`
		SourceLang   string   `json:"sourceLang"`
		OrigVolume   *float64 `json:"origVolume"`
		TransVolume  *float64 `json:"transVolume"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !body.Enabled {
		svc.StopTranslate()
		writeJSON(w, http.StatusOK, translate.State{Active: false, Lines: []translate.SubtitleLine{}})
		return
	}
	cfg, err := s.Settings.Translate(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	llm, err := s.Settings.LLM(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	endpoint, err := cfg.Endpoint(llm)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	apiKey := cfg.Key(llm)
	if apiKey == "" {
		writeError(w, http.StatusUnprocessableEntity, "尚未配置同声翻译 API Key，请前往「设置 → 同声翻译」配置")
		return
	}
	listenTarget := strings.TrimSpace(body.ListenTarget)
	if listenTarget == "" {
		listenTarget = cfg.DefaultListenTarget
	}
	speakEnabled := true
	if body.SpeakEnabled != nil {
		speakEnabled = *body.SpeakEnabled
	}
	speakTarget := strings.TrimSpace(body.SpeakTarget)
	if speakTarget == "" {
		speakTarget = cfg.DefaultSpeakTarget
	}
	sourceLang := strings.TrimSpace(body.SourceLang)
	if sourceLang == "" {
		sourceLang = cfg.DefaultSourceLang
	}
	st, err := svc.StartOrUpdateTranslate(r.Context(), service.TranslateStartRequest{
		Enabled:      true,
		Config:       cfg,
		Endpoint:     endpoint,
		APIKey:       apiKey,
		ListenTarget: listenTarget,
		SpeakEnabled: speakEnabled,
		SpeakTarget:  speakTarget,
		SourceLang:   sourceLang,
		OrigVolume:   body.OrigVolume,
		TransVolume:  body.TransVolume,
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) routeTranslate(translatePerm, callPerm func(string, http.HandlerFunc)) {
	translatePerm("GET /api/settings/translate", s.getTranslate)
	translatePerm("PUT /api/settings/translate", s.putTranslate)
	translatePerm("POST /api/settings/translate/test", s.testTranslate)
	callPerm("GET /api/translate/options", s.getTranslateCallOptions)
	callPerm("POST /api/devices/{id}/call/translate", s.callTranslate)
}
