// Package assistant answers phone calls for the owner. A realtime speech
// model (Qwen-Omni-Realtime on Alibaba Cloud Model Studio) talks with the
// caller to find out who is calling and why; afterwards a text model turns
// the conversation into a short note.
package assistant

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/chenpinetree/SimCallHub/internal/agent/classify"
)

// Defaults for a configuration that was never saved.
const (
	DefaultModel          = "qwen3.8-omni-flash-realtime"
	DefaultVoice          = "Tina"
	DoubaoDefaultModel    = "doubao-seeduplex-3.0"
	DoubaoModelVersion    = "1.2.6.1"
	DoubaoDefaultVoice    = "zh_female_vv_jupiter_bigtts"
	DoubaoDefaultEndpoint = "wss://openspeech.bytedance.com/api/v3/duplex/realtime/dialogue"
	QwenDefaultEndpoint   = "wss://dashscope.aliyuncs.com/api-ws/v1/realtime"
	QwenIntlEndpoint      = "wss://dashscope-intl.aliyuncs.com/api-ws/v1/realtime"
	DefaultGreeting       = "喂，您好，请问是哪位呀？"
	DefaultVoicemailText  = "您好，我现在不方便接听电话，请在听到提示音后直接留言，我看到后会尽快给您回电，谢谢。"
	MaxVoicemailItems     = 3
	defaultDelay          = 10
	defaultMaxSec         = 180
	defaultRate           = 1.1
	defaultDaily          = 20
	defaultPerPeer        = 3
	defaultTurns          = 12
	defaultKeepDays       = 90
)

// Config is the assistant setup edited in the admin UI. The API key and the
// workspace come from the classifier configuration.
type Config struct {
	Enabled bool `json:"enabled"`
	// RingDelaySec lets a call ring that long first, so the owner can still
	// answer in the browser.
	RingDelaySec int    `json:"ringDelaySec"`
	Greeting     string `json:"greeting"`
	// Instructions is what the owner wants the assistant to know, e.g.
	// "快递请放门口".
	Instructions   string `json:"instructions"`
	Model          string `json:"model"`
	Voice          string `json:"voice"`
	MaxDurationSec int    `json:"maxDurationSec"`
	// URL is the realtime WebSocket endpoint; empty derives it from the
	// classifier's Base URL.
	URL string `json:"url"`
	// OwnerName is how the assistant refers to the owner ("张先生", "王姐");
	// empty avoids naming them.
	OwnerName string `json:"ownerName"`
	// Style is the manner of speaking: StyleWarm, StyleFormal or StyleBrief.
	Style string `json:"style"`
	// DiscloseAI has the assistant say it is an AI right after the
	// greeting, where the law or the owner wants callers told. Otherwise it
	// only says so when sincerely asked.
	DiscloseAI bool `json:"discloseAI"`

	// SpeechRate speeds the assistant's voice up (1 = as the model speaks).
	SpeechRate float64 `json:"speechRate"`

	// Limits against callers who keep the assistant talking to run up the
	// bill: calls per day, calls per number per day, model replies per call.
	DailyLimit   int `json:"dailyLimit"`
	PerCallerMax int `json:"perCallerMax"`
	MaxTurns     int `json:"maxTurns"`

	// Record keeps a recording of RecordAssistant calls, every call
	// (RecordAll) or none; recordings older than KeepDays are deleted.
	Record   string `json:"record"`
	KeepDays int    `json:"keepDays"`

	// Voicemail configures the AI-synthesized voicemail greeting section.
	Voicemail VoicemailConfig `json:"voicemail"`

	// ModelURLs remembers each model's configured WebSocket endpoint URL so
	// switching models does not lose previously configured endpoints.
	ModelURLs map[string]string `json:"modelUrls,omitempty"`

	// ModelAPIKeys holds each model's decrypted API key in memory (never JSON).
	ModelAPIKeys map[string]string `json:"-"`

	// APIKey is the assistant's own key; empty uses the classifier's. It is
	// stored sealed, never in this JSON.
	APIKey string `json:"-"`
}

// VoicemailItem is one generated WAV voicemail clip stored under data/voicemail/.
type VoicemailItem struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Text        string    `json:"text"`
	FileName    string    `json:"fileName"`
	Voice       string    `json:"voice"`
	SpeechRate  float64   `json:"speechRate"`
	Style       string    `json:"style"`
	DurationSec float64   `json:"durationSec"`
	CreatedAt   time.Time `json:"createdAt"`
}

// VoicemailConfig holds the voicemail feature's independent parameters and up to 3 saved audio clips.
type VoicemailConfig struct {
	Enabled      bool            `json:"enabled"`
	RingDelaySec int             `json:"ringDelaySec"`
	Voice        string          `json:"voice"`
	SpeechRate   float64         `json:"speechRate"`
	Style        string          `json:"style"`
	Text         string          `json:"text"`
	ActiveID     string          `json:"activeId"`
	Items        []VoicemailItem `json:"items"`
}

// RingDelay is how long a call rings before voicemail answers.
func (v VoicemailConfig) RingDelay() time.Duration {
	return time.Duration(v.RingDelaySec) * time.Second
}

// ActiveItem returns the selected voicemail clip, or the first clip if activeId is unset.
func (v VoicemailConfig) ActiveItem() *VoicemailItem {
	for i := range v.Items {
		if v.Items[i].ID == v.ActiveID {
			return &v.Items[i]
		}
	}
	if len(v.Items) > 0 {
		return &v.Items[0]
	}
	return nil
}

// Models lists the realtime speech models offered in the UI.
var Models = []string{
	"doubao-seeduplex-3.0",
	"qwen3.8-omni-flash-realtime",
	"qwen3.5-omni-plus-realtime",
	"qwen3.5-omni-flash-realtime",
	"qwen3-omni-flash-realtime",
}

// IsDoubao reports whether the model or URL points to ByteDance Volcano Engine Doubao.
func (c Config) IsDoubao() bool {
	m := strings.ToLower(c.Model)
	u := strings.ToLower(c.URL)
	return strings.Contains(m, "doubao") || strings.Contains(m, "seeduplex") ||
		strings.Contains(u, "bytedance.com") || strings.Contains(u, "volces.com") ||
		strings.Contains(u, "volcengine.com")
}

// IsBailianHost reports whether host belongs to Alibaba Cloud Model Studio (Bailian).
func IsBailianHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return strings.HasSuffix(h, ".aliyuncs.com") || strings.HasSuffix(h, ".alibabacloud.com")
}

func isBailianURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Host != "" && IsBailianHost(u.Host)
}

func isPresetQwenModel(model string) bool {
	for _, m := range Models {
		if m == model && !strings.Contains(strings.ToLower(m), "doubao") && !strings.Contains(strings.ToLower(m), "seeduplex") {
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
		m = DefaultModel
	}
	if c.IsDoubao() {
		return m
	}
	rawURL := strings.TrimSpace(c.URL)
	if rawURL == "" {
		return m
	}
	if !isPresetQwenModel(m) {
		return m
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return m + "@custom"
	}
	host := strings.ToLower(u.Host)
	switch {
	case strings.Contains(host, ".cn-beijing.maas.aliyuncs.com") || host == "dashscope.aliyuncs.com":
		return m + "@cn-beijing"
	case strings.Contains(host, ".ap-southeast-1.maas.aliyuncs.com") || host == "dashscope-intl.aliyuncs.com":
		return m + "@ap-southeast-1"
	default:
		return m + "@custom"
	}
}

// Key returns the API key to use: the model/region's own key first, else the
// classifier's key (only for Qwen models in "follow classifier" mode when URL is empty).
func (c Config) Key(llm classify.Config) string {
	if c.APIKey != "" {
		return c.APIKey
	}
	if c.IsDoubao() || strings.TrimSpace(c.URL) != "" {
		return ""
	}
	if llm.Provider == classify.ProviderOpenAI && isBailianURL(llm.BaseURL) {
		return llm.APIKey
	}
	return ""
}

// turnDetection picks the voice activity detection: semantic VAD ignores
// "嗯" and background noise, but only Qwen3.5 and later have it.
func (c Config) turnDetection() map[string]any {
	if strings.HasPrefix(c.Model, "qwen3-omni") {
		return map[string]any{"type": "server_vad", "silence_duration_ms": 800}
	}
	return map[string]any{"type": "semantic_vad", "silence_duration_ms": 700}
}

// DefaultConfig is used until the user saves a configuration.
func DefaultConfig() Config {
	return Config{
		RingDelaySec: defaultDelay, Greeting: DefaultGreeting, Model: DefaultModel,
		Voice: DefaultVoice, MaxDurationSec: defaultMaxSec, SpeechRate: defaultRate,
		DailyLimit: defaultDaily, PerCallerMax: defaultPerPeer, MaxTurns: defaultTurns,
		Record: RecordAssistant, KeepDays: defaultKeepDays, Style: StyleWarm,
		Voicemail: VoicemailConfig{
			RingDelaySec: defaultDelay,
			Voice:        DefaultVoice,
			SpeechRate:   defaultRate,
			Style:        StyleWarm,
			Text:         DefaultVoicemailText,
			Items:        []VoicemailItem{},
		},
	}
}

// Speaking styles.
const (
	StyleWarm   = "warm"   // friendly, like a thoughtful assistant
	StyleFormal = "formal" // polite and businesslike
	StyleBrief  = "brief"  // courteous but short
)

// Recording choices.
const (
	RecordOff       = "off"
	RecordAssistant = "assistant"
	RecordAll       = "all"
)

// ShouldRecord reports whether a call is kept as a recording.
func (c Config) ShouldRecord(byAssistant bool) bool {
	return c.Record == RecordAll || (c.Record == RecordAssistant && byAssistant)
}

// Normalize fills in defaults for empty fields.
func (c *Config) Normalize() {
	d := DefaultConfig()
	if strings.TrimSpace(c.Greeting) == "" {
		c.Greeting = d.Greeting
	}
	if c.Model == "" {
		c.Model = d.Model
	}
	if c.IsDoubao() {
		if c.Voice == "" || c.Voice == DefaultVoice {
			c.Voice = DoubaoDefaultVoice
		}
	} else {
		if c.Voice == "" || c.Voice == DoubaoDefaultVoice {
			c.Voice = d.Voice
		}
	}
	if c.MaxDurationSec == 0 {
		c.MaxDurationSec = d.MaxDurationSec
	}
	// Settings saved before these existed get the defaults.
	if c.SpeechRate == 0 {
		c.SpeechRate = d.SpeechRate
	}
	if c.DailyLimit == 0 {
		c.DailyLimit = d.DailyLimit
	}
	if c.PerCallerMax == 0 {
		c.PerCallerMax = d.PerCallerMax
	}
	if c.MaxTurns == 0 {
		c.MaxTurns = d.MaxTurns
	}
	if c.Record == "" {
		c.Record = d.Record
	}
	if c.Style == "" {
		c.Style = StyleWarm
	}
	c.OwnerName = strings.TrimSpace(c.OwnerName)
	if c.KeepDays == 0 {
		c.KeepDays = d.KeepDays
	}
	if c.Voicemail.SpeechRate == 0 && c.Voicemail.Style == "" && c.Voicemail.RingDelaySec == 0 {
		c.Voicemail.RingDelaySec = d.Voicemail.RingDelaySec
	}
	if c.Voicemail.SpeechRate == 0 {
		c.Voicemail.SpeechRate = d.Voicemail.SpeechRate
	}
	if c.Voicemail.Style == "" {
		c.Voicemail.Style = StyleWarm
	}
	if c.IsDoubao() {
		if c.Voicemail.Voice == "" || c.Voicemail.Voice == DefaultVoice {
			c.Voicemail.Voice = DoubaoDefaultVoice
		}
	} else {
		if c.Voicemail.Voice == "" || c.Voicemail.Voice == DoubaoDefaultVoice {
			c.Voicemail.Voice = d.Voice
		}
	}
	if strings.TrimSpace(c.Voicemail.Text) == "" {
		c.Voicemail.Text = DefaultVoicemailText
	}
	if c.Voicemail.Items == nil {
		c.Voicemail.Items = []VoicemailItem{}
	}
	if c.Voicemail.ActiveID != "" {
		found := false
		for _, it := range c.Voicemail.Items {
			if it.ID == c.Voicemail.ActiveID {
				found = true
				break
			}
		}
		if !found {
			c.Voicemail.ActiveID = ""
		}
	}
	if c.Voicemail.ActiveID == "" && len(c.Voicemail.Items) > 0 {
		c.Voicemail.ActiveID = c.Voicemail.Items[0].ID
	}
	if c.ModelURLs == nil {
		c.ModelURLs = map[string]string{}
	}
	if c.Model != "" {
		c.ModelURLs[c.Model] = strings.TrimSpace(c.URL)
	}
}

// Validate checks a configuration before it is saved.
func (c Config) Validate() error {
	if c.Enabled && c.Voicemail.Enabled {
		return errors.New("“语音留言”与“AI 接听助手”功能冲突，不能同时开启，请先关闭其中一个")
	}
	if c.Voicemail.Enabled && c.Record != RecordAll {
		return errors.New("开启“语音留言”时，“通话录音”必须设置为“录下所有通话”")
	}
	switch {
	case c.RingDelaySec < 0 || c.RingDelaySec > 60:
		return errors.New("响铃等待时间需要在 0 到 60 秒之间")
	case c.Voicemail.RingDelaySec < 0 || c.Voicemail.RingDelaySec > 60:
		return errors.New("语音留言响铃等待时间需要在 0 到 60 秒之间")
	case c.MaxDurationSec < 30 || c.MaxDurationSec > 600:
		return errors.New("单次通话时长需要在 30 到 600 秒之间")
	case c.SpeechRate < 0.8 || c.SpeechRate > 1.5:
		return errors.New("语速需要在 0.8 到 1.5 倍之间")
	case c.Voicemail.SpeechRate < 0.8 || c.Voicemail.SpeechRate > 1.5:
		return errors.New("语音留言语速需要在 0.8 到 1.5 倍之间")
	case c.DailyLimit < 1 || c.DailyLimit > 500:
		return errors.New("每天最多接听次数需要在 1 到 500 之间")
	case c.PerCallerMax < 1 || c.PerCallerMax > 50:
		return errors.New("同一号码每天最多接听次数需要在 1 到 50 之间")
	case c.MaxTurns < 3 || c.MaxTurns > 50:
		return errors.New("每通电话最多回复次数需要在 3 到 50 之间")
	case c.Style != StyleWarm && c.Style != StyleFormal && c.Style != StyleBrief:
		return errors.New("未知的说话风格")
	case c.Voicemail.Style != StyleWarm && c.Voicemail.Style != StyleFormal && c.Voicemail.Style != StyleBrief:
		return errors.New("未知的语音留言说话风格")
	case len(c.Voicemail.Items) > MaxVoicemailItems:
		return fmt.Errorf("最多只能保存 %d 段语音留言", MaxVoicemailItems)
	case len([]rune(c.OwnerName)) > 20:
		return errors.New("称呼不能超过 20 个字")
	case c.Record != RecordOff && c.Record != RecordAssistant && c.Record != RecordAll:
		return errors.New("未知的录音选项")
	case c.KeepDays < 1 || c.KeepDays > 3650:
		return errors.New("录音保留天数需要在 1 到 3650 之间")
	case len([]rune(c.Greeting)) > 200:
		return errors.New("开场白不能超过 200 字")
	case len([]rune(c.Instructions)) > 2000:
		return errors.New("补充说明不能超过 2000 字")
	}
	if strings.TrimSpace(c.Model) == "" || strings.ContainsAny(c.Model, " /?&") {
		return errors.New("请填写正确的实时语音模型名称")
	}
	// Speech synthesis, recognition and translation models share the
	// realtime endpoint but cannot hold a conversation.
	if !c.IsDoubao() && (!strings.Contains(c.Model, "omni") || !strings.Contains(c.Model, "realtime")) {
		return fmt.Errorf("%s 不是实时对话模型。请选择 Qwen Omni Realtime 系列或豆包 Seeduplex 系列，例如 %s（语音合成 TTS、语音识别 ASR、同传 LiveTranslate 模型不能接电话）", c.Model, DefaultModel)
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
	return nil
}

// RingDelay is how long a call rings before the assistant answers.
func (c Config) RingDelay() time.Duration { return time.Duration(c.RingDelaySec) * time.Second }

// Endpoint returns the realtime WebSocket URL including the model. Without
// an explicit URL it uses the host of the classifier's OpenAI-compatible
// Base URL when it belongs to Alibaba Cloud Model Studio (Bailian), or falls
// back to the public Bailian endpoint QwenDefaultEndpoint.
// For Doubao, it defaults to DoubaoDefaultEndpoint.
func (c Config) Endpoint(llm classify.Config) (string, error) {
	raw := strings.TrimSpace(c.URL)
	if raw == "" {
		if c.IsDoubao() {
			raw = DoubaoDefaultEndpoint
		} else {
			if llm.Provider == classify.ProviderOpenAI {
				if base, err := url.Parse(llm.BaseURL); err == nil && base.Host != "" && IsBailianHost(base.Host) {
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
