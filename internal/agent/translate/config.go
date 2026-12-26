// Package translate implements real-time bidirectional call simultaneous
// translation over Alibaba Cloud Qwen LiveTranslate and Volcengine Doubao AST 2.0.
package translate

import (
	"errors"
	"fmt"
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

// LanguageOption describes a language or dialect option supported by a model.
type LanguageOption struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	Native     string `json:"native,omitempty"`
	VoiceClone bool   `json:"voiceClone,omitempty"` // S2S zero-shot real-time voice cloning supported
	Dialect    bool   `json:"dialect,omitempty"`    // source-only Chinese dialect
}

var qwenLanguages = []LanguageOption{
	{Code: "zh", Name: "中文（普通话）", Native: "中文", VoiceClone: true},
	{Code: "yue", Name: "粤语", Native: "粵語", VoiceClone: true},
	{Code: "en", Name: "英语", Native: "English", VoiceClone: true},
	{Code: "ja", Name: "日语", Native: "日本語", VoiceClone: true},
	{Code: "ko", Name: "韩语", Native: "한국어", VoiceClone: true},
	{Code: "fr", Name: "法语", Native: "Français", VoiceClone: true},
	{Code: "de", Name: "德语", Native: "Deutsch", VoiceClone: true},
	{Code: "es", Name: "西班牙语", Native: "Español", VoiceClone: true},
	{Code: "pt", Name: "葡萄牙语", Native: "Português", VoiceClone: true},
	{Code: "ru", Name: "俄语", Native: "Русский", VoiceClone: true},
	{Code: "it", Name: "意大利语", Native: "Italiano", VoiceClone: true},
	{Code: "ar", Name: "阿拉伯语", Native: "العربية", VoiceClone: true},
	{Code: "nl", Name: "荷兰语", Native: "Nederlands", VoiceClone: true},
	{Code: "pl", Name: "波兰语", Native: "Polski", VoiceClone: true},
	{Code: "tr", Name: "土耳其语", Native: "Türkçe", VoiceClone: true},
	{Code: "vi", Name: "越南语", Native: "Tiếng Việt", VoiceClone: true},
	{Code: "sv", Name: "瑞典语", Native: "Svenska", VoiceClone: true},
	{Code: "da", Name: "丹麦语", Native: "Dansk", VoiceClone: true},
	{Code: "no", Name: "挪威语", Native: "Norsk", VoiceClone: true},
	{Code: "fi", Name: "芬兰语", Native: "Suomi", VoiceClone: true},
	{Code: "cs", Name: "捷克语", Native: "Čeština", VoiceClone: true},
	{Code: "el", Name: "希腊语", Native: "Ελληνικά", VoiceClone: true},
	{Code: "he", Name: "希伯来语", Native: "עברית", VoiceClone: true},
	{Code: "hi", Name: "印地语", Native: "हिन्दी", VoiceClone: true},
	{Code: "hu", Name: "匈牙利语", Native: "Magyar", VoiceClone: true},
	{Code: "ro", Name: "罗马尼亚语", Native: "Română", VoiceClone: true},
	{Code: "uk", Name: "乌克兰语", Native: "Українська", VoiceClone: true},
	{Code: "ms", Name: "马来语", Native: "Bahasa Melayu", VoiceClone: true},
	{Code: "fa", Name: "波斯语", Native: "فارسی", VoiceClone: true},
}

// doubaoLanguages lists all 48 standard languages officially supported by
// Volcengine Doubao Simultaneous Interpretation 2.0 (volc.service_type.10053).
// The first 16 languages (VoiceClone: true) support S2S zero-shot real-time
// speaker voice cloning when speaker_id is omitted.
var doubaoLanguages = []LanguageOption{
	// 16 real-time zero-shot voice-cloning languages
	{Code: "zh", Name: "中文（普通话）", Native: "中文", VoiceClone: true},
	{Code: "en", Name: "英语", Native: "English", VoiceClone: true},
	{Code: "ja", Name: "日语", Native: "日本語", VoiceClone: true},
	{Code: "ko", Name: "韩语", Native: "한국어", VoiceClone: true},
	{Code: "es", Name: "西班牙语（墨西哥）", Native: "Español", VoiceClone: true},
	{Code: "pt", Name: "葡萄牙语（巴西）", Native: "Português", VoiceClone: true},
	{Code: "de", Name: "德语", Native: "Deutsch", VoiceClone: true},
	{Code: "fr", Name: "法语", Native: "Français", VoiceClone: true},
	{Code: "ru", Name: "俄语", Native: "Русский", VoiceClone: true},
	{Code: "it", Name: "意大利语", Native: "Italiano", VoiceClone: true},
	{Code: "ar", Name: "阿拉伯语", Native: "العربية", VoiceClone: true},
	{Code: "id", Name: "印度尼西亚语", Native: "Bahasa Indonesia", VoiceClone: true},
	{Code: "ms", Name: "马来语", Native: "Bahasa Melayu", VoiceClone: true},
	{Code: "th", Name: "泰语", Native: "ไทย", VoiceClone: true},
	{Code: "vi", Name: "越南语", Native: "Tiếng Việt", VoiceClone: true},
	{Code: "fil", Name: "菲律宾语", Native: "Filipino", VoiceClone: true},

	// Additional 32 supported languages (total 48; as target require fixed speaker_id)
	{Code: "nl", Name: "荷兰语", Native: "Nederlands"},
	{Code: "ro", Name: "罗马尼亚语", Native: "Română"},
	{Code: "pl", Name: "波兰语", Native: "Polski"},
	{Code: "cs", Name: "捷克语", Native: "Čeština"},
	{Code: "sk", Name: "斯洛伐克语", Native: "Slovenčina"},
	{Code: "bg", Name: "保加利亚语", Native: "Български"},
	{Code: "uk", Name: "乌克兰语", Native: "Українська"},
	{Code: "lt", Name: "立陶宛语", Native: "Lietuvių"},
	{Code: "lv", Name: "拉脱维亚语", Native: "Latviešu"},
	{Code: "el", Name: "希腊语", Native: "Ελληνικά"},
	{Code: "ga", Name: "爱尔兰语", Native: "Gaeilge"},
	{Code: "ca", Name: "加泰罗尼亚语", Native: "Català"},
	{Code: "is", Name: "冰岛语", Native: "Íslenska"},
	{Code: "da", Name: "丹麦语", Native: "Dansk"},
	{Code: "sv", Name: "瑞典语", Native: "Svenska"},
	{Code: "no", Name: "挪威语", Native: "Norsk"},
	{Code: "fi", Name: "芬兰语", Native: "Suomi"},
	{Code: "et", Name: "爱沙尼亚语", Native: "Eesti"},
	{Code: "hu", Name: "匈牙利语", Native: "Magyar"},
	{Code: "tr", Name: "土耳其语", Native: "Türkçe"},
	{Code: "fa", Name: "波斯语", Native: "فارسی"},
	{Code: "hi", Name: "印地语", Native: "हिन्दी"},
	{Code: "ur", Name: "乌尔都语", Native: "اردو"},
	{Code: "bn", Name: "孟加拉语", Native: "বাংলা"},
	{Code: "pa", Name: "旁遮普语", Native: "ਪੰਜਾਬੀ"},
	{Code: "kk", Name: "哈萨克语", Native: "Қазақ"},
	{Code: "uz", Name: "乌兹别克语", Native: "Oʻzbek"},
	{Code: "az", Name: "阿塞拜疆语", Native: "Azərbaycan"},
	{Code: "my", Name: "缅甸语", Native: "မြန်မာ"},
	{Code: "km", Name: "高棉语", Native: "ខ្មែរ"},
	{Code: "jv", Name: "爪哇语", Native: "Basa Jawa"},
	{Code: "sw", Name: "斯瓦希里语", Native: "Kiswahili"},
}

// doubaoDialects lists the 9 Chinese dialects officially supported as
// source_language by Doubao AST 2.0 (target_language must be zh or en).
var doubaoDialects = []LanguageOption{
	{Code: "yue-CN", Name: "粤语", Dialect: true},
	{Code: "sh-CN", Name: "上海话", Dialect: true},
	{Code: "nan", Name: "闽南语", Dialect: true},
	{Code: "sc", Name: "四川话", Dialect: true},
	{Code: "hak", Name: "客家话", Dialect: true},
	{Code: "lany", Name: "兰银官话", Dialect: true},
	{Code: "shaanxi", Name: "中原官话", Dialect: true},
	{Code: "jilu", Name: "冀鲁官话", Dialect: true},
	{Code: "jlua", Name: "江淮官话", Dialect: true},
}

// IsDoubaoModel reports whether the given model ID targets Volcengine Doubao AST.
func IsDoubaoModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(m, "doubao") || strings.Contains(m, "ast")
}

// SupportedLanguages returns the target languages supported by model.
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

// DoubaoSourceLanguages returns all source language options for Doubao AST 2.0:
// auto, zhen, 48 standard languages, and 9 Chinese dialects.
func DoubaoSourceLanguages() []LanguageOption {
	out := make([]LanguageOption, 0, 2+len(doubaoLanguages)+len(doubaoDialects))
	out = append(out,
		LanguageOption{Code: "auto", Name: "中英混合自动识别", VoiceClone: true},
		LanguageOption{Code: "zhen", Name: "中英文自动反转互译", VoiceClone: true},
	)
	out = append(out, doubaoLanguages...)
	out = append(out, doubaoDialects...)
	return out
}

// IsDoubaoDialect reports whether code is one of the 9 source-only Chinese dialects.
func IsDoubaoDialect(code string) bool {
	c := strings.TrimSpace(code)
	for _, d := range doubaoDialects {
		if d.Code == c {
			return true
		}
	}
	return false
}

// IsDoubaoVoiceCloneTarget reports whether target supports zero-shot real-time
// speaker voice cloning in Doubao AST 2.0 S2S mode (16 official languages + zhen).
func IsDoubaoVoiceCloneTarget(target string) bool {
	t := strings.TrimSpace(target)
	if t == "zhen" {
		return true
	}
	for _, l := range doubaoLanguages {
		if l.Code == t {
			return l.VoiceClone
		}
	}
	return false
}

// ValidateDoubaoLangPair checks whether a (source, target) pair obeys the
// official Volcengine Doubao AST 2.0 language matrix constraints.
func ValidateDoubaoLangPair(source, target string, voiceClone bool) error {
	src := strings.TrimSpace(source)
	tgt := strings.TrimSpace(target)
	if src == "" || tgt == "" {
		return errors.New("豆包同声传译 2.0 必须指定源语种和目标语种")
	}
	if src == "zhen" || tgt == "zhen" {
		if src != "zhen" || tgt != "zhen" {
			return errors.New("使用中英文自动反转互译（zhen）时，源语种和目标语种须同时设为 zhen")
		}
		return nil
	}
	if src == "auto" {
		if tgt != "zh" && tgt != "en" {
			return fmt.Errorf("豆包源语种设为中英自动识别（auto）时，目标语种仅支持中文（zh）或英语（en），当前为 %s", tgt)
		}
		return nil
	}
	if IsDoubaoDialect(src) {
		if tgt != "zh" && tgt != "en" {
			return fmt.Errorf("豆包中文方言（%s）目前仅支持翻译为中文（zh）或英语（en），当前目标语种为 %s", src, tgt)
		}
		return nil
	}
	if src != "zh" && src != "en" && tgt != "zh" && tgt != "en" {
		return fmt.Errorf("豆包同声传译 2.0 要求源语种（%s）和目标语种（%s）至少有一方为中文（zh）或英语（en）", src, tgt)
	}
	if voiceClone && !IsDoubaoVoiceCloneTarget(tgt) {
		return fmt.Errorf("豆包实时声音复刻暂不支持目标语种 %s（仅支持中/英/日/韩/西/葡/德/法/俄/意/阿/印尼/马来/泰/越/菲律宾等 16 种）；请切换为支持的语种，或关闭实时复刻并指定固定音色", tgt)
	}
	return nil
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
	TTSResourceID       string            `json:"ttsResourceId"`  // Doubao resource ID when VoiceClone is false
	SpeechRate          int               `json:"speechRate"`     // Doubao [-50, 100]
	Denoise             bool              `json:"denoise"`        // Doubao audio denoise
	DefaultListenTarget string            `json:"defaultListenTarget"`
	DefaultSpeakTarget  string            `json:"defaultSpeakTarget"`
	DefaultSourceLang   string            `json:"defaultSourceLang"` // "auto", "zhen", or explicit language/dialect for Doubao
	DefaultOrigVolume   float64           `json:"defaultOrigVolume"`
	DefaultTransVolume  float64           `json:"defaultTransVolume"`
	ShowSubtitles       bool              `json:"showSubtitles"`
	Phrases             map[string]string `json:"phrases,omitempty"`  // Qwen corpus / Doubao corpus.glossary_list
	HotWords            []string          `json:"hotWords,omitempty"` // Doubao corpus.hot_words_list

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
		Denoise:             true,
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
	if len(c.HotWords) > 0 {
		cleaned := make([]string, 0, len(c.HotWords))
		seen := make(map[string]struct{}, len(c.HotWords))
		for _, w := range c.HotWords {
			w = strings.TrimSpace(w)
			if w == "" {
				continue
			}
			if _, ok := seen[w]; ok {
				continue
			}
			seen[w] = struct{}{}
			cleaned = append(cleaned, w)
		}
		c.HotWords = cleaned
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

func isPresetQwenTranslateModel(model string) bool {
	for _, m := range Models {
		if m == model && !IsDoubaoModel(m) {
			return true
		}
	}
	return false
}

// KeySlot returns the secret storage slot for the active model and region.
// Preset Qwen models keep separate keys for "auto" (follow classifier),
// Beijing ("@cn-beijing"), Singapore ("@ap-southeast-1"), and custom URL
// ("@custom"). Custom models keep their own key under the model name.
func (c Config) KeySlot() string {
	m := strings.TrimSpace(c.Model)
	if m == "" {
		m = QwenDefaultModel
	}
	if IsDoubaoModel(m) {
		return m
	}
	rawURL := strings.TrimSpace(c.URL)
	if rawURL == "" {
		return m
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		if isPresetQwenTranslateModel(m) {
			return m + "@custom"
		}
		return m
	}
	host := strings.ToLower(u.Host)
	switch {
	case strings.Contains(host, ".cn-beijing.maas.aliyuncs.com") || host == "dashscope.aliyuncs.com":
		return m + "@cn-beijing"
	case strings.Contains(host, ".ap-southeast-1.maas.aliyuncs.com") || host == "dashscope-intl.aliyuncs.com":
		return m + "@ap-southeast-1"
	default:
		if isPresetQwenTranslateModel(m) {
			return m + "@custom"
		}
		return m
	}
}

// isBailianHost reports whether host belongs to Alibaba Cloud Model Studio (Bailian).
func isBailianHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return strings.HasSuffix(h, ".aliyuncs.com") || strings.HasSuffix(h, ".alibabacloud.com")
}

// Key returns the API key for the active model/region. Region/custom URLs
// never fall back to the classifier's key; Qwen "follow classifier" mode
// (empty URL) falls back only when the classifier uses Bailian.
func (c Config) Key(llm classify.Config) string {
	if c.APIKey != "" {
		return c.APIKey
	}
	if c.IsDoubao() || strings.TrimSpace(c.URL) != "" {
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
