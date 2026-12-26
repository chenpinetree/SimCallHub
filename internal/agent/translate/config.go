// Package translate implements real-time bidirectional call simultaneous
// translation over Alibaba Cloud Qwen LiveTranslate and Volcengine Doubao AST 2.0.
package translate

import (
	"errors"
	"net/url"
	"strings"

	"github.com/chenpinetree/SimCallHub/internal/agent/classify"
)

const (
	QwenDefaultModel      = "qwen3.8-livetranslate-flash-realtime"
	QwenDefaultEndpoint   = "wss://dashscope.aliyuncs.com/api-ws/v1/realtime"
	QwenIntlEndpoint      = "wss://dashscope-intl.aliyuncs.com/api-ws/v1/realtime"
	DoubaoDefaultModel    = "doubao-ast-2.0"
	DoubaoDefaultEndpoint = "wss://openspeech.bytedance.com/api/v4/ast/v2/translate"
	DoubaoResourceID      = "volc.service_type.10053"
)

// Models lists the built-in real-time speech translation models.
var Models = []string{
	QwenDefaultModel,
	DoubaoDefaultModel,
}

// LanguageOption describes a target speech-output language supported by a model.
type LanguageOption struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Native string `json:"native,omitempty"`
}

var qwenLanguages = []LanguageOption{
	{Code: "zh", Name: "中文（普通话）", Native: "中文"},
	{Code: "yue", Name: "粤语", Native: "粵語"},
	{Code: "en", Name: "英语", Native: "English"},
	{Code: "ja", Name: "日语", Native: "日本語"},
	{Code: "ko", Name: "韩语", Native: "한국어"},
	{Code: "fr", Name: "法语", Native: "Français"},
	{Code: "de", Name: "德语", Native: "Deutsch"},
	{Code: "es", Name: "西班牙语", Native: "Español"},
	{Code: "pt", Name: "葡萄牙语", Native: "Português"},
	{Code: "ru", Name: "俄语", Native: "Русский"},
	{Code: "it", Name: "意大利语", Native: "Italiano"},
	{Code: "ar", Name: "阿拉伯语", Native: "العربية"},
	{Code: "nl", Name: "荷兰语", Native: "Nederlands"},
	{Code: "pl", Name: "波兰语", Native: "Polski"},
	{Code: "tr", Name: "土耳其语", Native: "Türkçe"},
	{Code: "vi", Name: "越南语", Native: "Tiếng Việt"},
	{Code: "sv", Name: "瑞典语", Native: "Svenska"},
	{Code: "da", Name: "丹麦语", Native: "Dansk"},
	{Code: "no", Name: "挪威语", Native: "Norsk"},
	{Code: "fi", Name: "芬兰语", Native: "Suomi"},
	{Code: "cs", Name: "捷克语", Native: "Čeština"},
	{Code: "el", Name: "希腊语", Native: "Ελληνικά"},
	{Code: "he", Name: "希伯来语", Native: "עברית"},
	{Code: "hi", Name: "印地语", Native: "हिन्दी"},
	{Code: "hu", Name: "匈牙利语", Native: "Magyar"},
	{Code: "ro", Name: "罗马尼亚语", Native: "Română"},
	{Code: "uk", Name: "乌克兰语", Native: "Українська"},
	{Code: "ms", Name: "马来语", Native: "Bahasa Melayu"},
	{Code: "fa", Name: "波斯语", Native: "فارسی"},
}

var doubaoLanguages = []LanguageOption{
	{Code: "zh", Name: "中文（普通话）", Native: "中文"},
	{Code: "en", Name: "英语", Native: "English"},
	{Code: "ja", Name: "日语", Native: "日本語"},
	{Code: "ko", Name: "韩语", Native: "한국어"},
	{Code: "es", Name: "西班牙语", Native: "Español"},
	{Code: "pt", Name: "葡萄牙语", Native: "Português"},
	{Code: "de", Name: "德语", Native: "Deutsch"},
	{Code: "fr", Name: "法语", Native: "Français"},
	{Code: "ru", Name: "俄语", Native: "Русский"},
	{Code: "it", Name: "意大利语", Native: "Italiano"},
	{Code: "ar", Name: "阿拉伯语", Native: "العربية"},
	{Code: "id", Name: "印度尼西亚语", Native: "Bahasa Indonesia"},
	{Code: "ms", Name: "马来语", Native: "Bahasa Melayu"},
	{Code: "th", Name: "泰语", Native: "ไทย"},
	{Code: "vi", Name: "越南语", Native: "Tiếng Việt"},
	{Code: "fil", Name: "菲律宾语", Native: "Filipino"},
}

// IsDoubaoModel reports whether the given model ID targets Volcengine Doubao AST.
func IsDoubaoModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(m, "doubao") || strings.Contains(m, "ast")
}

// SupportedLanguages returns the speech-output target languages for model.
func SupportedLanguages(model string) []LanguageOption {
	if IsDoubaoModel(model) {
		out := make([]LanguageOption, len(doubaoLanguages))
		copy(out, doubaoLanguages)
		return out
	}
	out := make([]LanguageOption, len(qwenLanguages))
	copy(out, qwenLanguages)
	return out
}

// Config is the real-time call translation setup edited in Settings.
type Config struct {
	Enabled             bool              `json:"enabled"`
	Model               string            `json:"model"`
	URL                 string            `json:"url"`
	AppID               string            `json:"appId,omitempty"` // optional Doubao legacy console APP ID
	ModelURLs           map[string]string `json:"modelUrls,omitempty"`
	VoiceClone          bool              `json:"voiceClone"`
	CloneFrequency      string            `json:"cloneFrequency"` // "once" or "always" (Qwen)
	Voice               string            `json:"voice"`          // fixed voice when VoiceClone is false
	TTSResourceID       string            `json:"ttsResourceId"`  // Doubao optional resource ID when VoiceClone is false
	SpeechRate          int               `json:"speechRate"`     // Doubao [-50, 100]
	DefaultListenTarget string            `json:"defaultListenTarget"`
	DefaultSpeakTarget  string            `json:"defaultSpeakTarget"`
	DefaultSourceLang   string            `json:"defaultSourceLang"` // "auto" or explicit language for Doubao
	DefaultOrigVolume   float64           `json:"defaultOrigVolume"`
	DefaultTransVolume  float64           `json:"defaultTransVolume"`
	ShowSubtitles       bool              `json:"showSubtitles"`
	Phrases             map[string]string `json:"phrases,omitempty"`

	// Decrypted in-memory only; never written to JSON settings.
	ModelAPIKeys map[string]string `json:"-"`
	APIKey       string            `json:"-"`
}

// DefaultConfig returns sensible defaults before the user saves any settings.
func DefaultConfig() Config {
	return Config{
		Model:               QwenDefaultModel,
		VoiceClone:          true,
		CloneFrequency:      "once",
		Voice:               "Cherry",
		DefaultListenTarget: "zh",
		DefaultSpeakTarget:  "en",
		DefaultSourceLang:   "auto",
		DefaultOrigVolume:   0.25,
		DefaultTransVolume:  1.0,
		ShowSubtitles:       true,
		ModelURLs:           map[string]string{},
	}
}

// IsDoubao reports whether the active config targets Volcengine Doubao AST.
func (c Config) IsDoubao() bool {
	if IsDoubaoModel(c.Model) {
		return true
	}
	u := strings.ToLower(strings.TrimSpace(c.URL))
	return strings.Contains(u, "bytedance.com") || strings.Contains(u, "volces.com") || strings.Contains(u, "volcengine.com")
}

// Normalize fills in missing defaults and clamps numeric fields.
func (c *Config) Normalize() {
	if strings.TrimSpace(c.Model) == "" {
		c.Model = QwenDefaultModel
	} else {
		c.Model = strings.TrimSpace(c.Model)
	}
	c.URL = strings.TrimSpace(c.URL)
	c.AppID = strings.TrimSpace(c.AppID)
	if c.CloneFrequency != "always" {
		c.CloneFrequency = "once"
	}
	if strings.TrimSpace(c.Voice) == "" {
		if !c.IsDoubao() {
			c.Voice = "Cherry"
		}
	}
	if strings.TrimSpace(c.DefaultListenTarget) == "" {
		c.DefaultListenTarget = "zh"
	}
	if strings.TrimSpace(c.DefaultSpeakTarget) == "" {
		c.DefaultSpeakTarget = "en"
	}
	if strings.TrimSpace(c.DefaultSourceLang) == "" {
		c.DefaultSourceLang = "auto"
	}
	if c.DefaultOrigVolume < 0 {
		c.DefaultOrigVolume = 0
	} else if c.DefaultOrigVolume > 1 {
		c.DefaultOrigVolume = 1
	}
	if c.DefaultTransVolume < 0 {
		c.DefaultTransVolume = 0
	} else if c.DefaultTransVolume > 1 {
		c.DefaultTransVolume = 1
	}
	if c.SpeechRate < -50 {
		c.SpeechRate = -50
	} else if c.SpeechRate > 100 {
		c.SpeechRate = 100
	}
	if c.ModelURLs == nil {
		c.ModelURLs = map[string]string{}
	}
	if c.Model != "" {
		c.ModelURLs[c.Model] = c.URL
	}
}

// Validate checks the configuration before saving or dialing.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Model) == "" || strings.ContainsAny(c.Model, " /?&") {
		return errors.New("请填写正确的实时同声翻译模型名称")
	}
	if c.URL != "" {
		if strings.Contains(c.URL, "{") {
			return errors.New("请把实时接口地址里的 {WorkspaceId} 换成你的业务空间 ID")
		}
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "wss" && u.Scheme != "ws") || u.Host == "" {
			return errors.New("实时接口地址需要以 wss:// 开头")
		}
	}
	if c.SpeechRate < -50 || c.SpeechRate > 100 {
		return errors.New("语速需要在 -50 到 100 之间")
	}
	if c.DefaultOrigVolume < 0 || c.DefaultOrigVolume > 1 || c.DefaultTransVolume < 0 || c.DefaultTransVolume > 1 {
		return errors.New("默认音量需要在 0 到 100% 之间")
	}
	return nil
}

// isBailianHost reports whether host belongs to Alibaba Cloud Model Studio (Bailian).
func isBailianHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return strings.HasSuffix(h, ".aliyuncs.com") || strings.HasSuffix(h, ".alibabacloud.com")
}

// Key returns the API key for the active model. Doubao never falls back to the
// classifier's key; Qwen falls back only when the classifier uses Bailian.
func (c Config) Key(llm classify.Config) string {
	if c.APIKey != "" {
		return c.APIKey
	}
	if c.IsDoubao() {
		return ""
	}
	if llm.Provider == classify.ProviderOpenAI {
		if u, err := url.Parse(strings.TrimSpace(llm.BaseURL)); err == nil && u.Host != "" && isBailianHost(u.Host) {
			return llm.APIKey
		}
	}
	return ""
}

// Endpoint returns the resolved WebSocket URL for the active model.
func (c Config) Endpoint(llm classify.Config) (string, error) {
	raw := strings.TrimSpace(c.URL)
	if raw == "" {
		if c.IsDoubao() {
			raw = DoubaoDefaultEndpoint
		} else {
			if llm.Provider == classify.ProviderOpenAI {
				if base, err := url.Parse(strings.TrimSpace(llm.BaseURL)); err == nil && base.Host != "" && isBailianHost(base.Host) {
					raw = "wss://" + base.Host + "/api-ws/v1/realtime"
				}
			}
			if raw == "" {
				raw = QwenDefaultEndpoint
			}
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if !c.IsDoubao() {
		q := u.Query()
		if q.Get("model") == "" {
			q.Set("model", c.Model)
			u.RawQuery = q.Encode()
		}
	}
	return u.String(), nil
}
