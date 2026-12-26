// Package settings persists what the admin UI configures: the SIM PIN used
// for automatic unlocking and the classification model. Secrets are sealed
// with a local key before they reach the database.
package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/chenpinetree/SimCallHub/internal/agent/assistant"
	"github.com/chenpinetree/SimCallHub/internal/agent/classify"
	"github.com/chenpinetree/SimCallHub/internal/agent/cloudrelay"
	"github.com/chenpinetree/SimCallHub/internal/agent/notify"
	"github.com/chenpinetree/SimCallHub/internal/agent/secret"
	"github.com/chenpinetree/SimCallHub/internal/agent/store"
	"github.com/chenpinetree/SimCallHub/internal/agent/translate"
)

const (
	// keySIM and keySIMPIN hold the settings saved before devices had their
	// own; a device without settings of its own still uses them.
	keySIM             = "sim"
	keySIMPIN          = "sim.pin"
	keyLLM             = "llm"
	keyLLMAPIKey       = "llm.api_key"
	keyAssistant       = "assistant"
	keyAssistantAPIKey = "assistant.api_key"
	keyTranslate       = "translate"
	keyTranslateAPIKey = "translate.api_key"
	keyTelegram        = "notify.telegram"
	keyTelegramToken   = "notify.telegram.token"
	// keyNotifyRules holds what is pushed. Before there were several
	// channels the rules were part of keyTelegram, and are read from there
	// until saved.
	keyNotifyRules     = "notify.rules"
	keyNotifyRingingV1 = "notify.ringing_v1"
	keyCloud           = "cloud"
	keyCloudSecret     = "cloud.device_secret"
)

// webhookKeys are where a group-bot channel's settings, URL and secret live.
func webhookKeys(kind notify.Kind) (settingsKey, urlKey, secretKey string) {
	base := "notify." + string(kind)
	return base, base + ".url", base + ".secret"
}

func simKeys(deviceID string) (settingsKey, pinKey string) {
	return keySIM + "." + deviceID, keySIMPIN + "." + deviceID
}

// SIM controls automatic unlocking.
type SIM struct {
	AutoUnlock bool `json:"autoUnlock"`
	HasPIN     bool `json:"hasPin"` // read-only: a PIN is stored
}

type Settings struct {
	store *store.Store
	box   *secret.Box

	mu    sync.Mutex
	llm   *classify.Config // cache; the worker reads it for every batch
	push  *notify.Config   // cache; read for every notification
	cloud *cloudrelay.Config
}

func New(st *store.Store, box *secret.Box) *Settings {
	return &Settings{store: st, box: box}
}

func (s *Settings) getJSON(ctx context.Context, key string, out any) (bool, error) {
	raw, err := s.store.Setting(ctx, key)
	if err != nil || raw == "" {
		return false, err
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return false, fmt.Errorf("设置 %s 已损坏：%w", key, err)
	}
	return true, nil
}

func (s *Settings) setJSON(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.store.SetSetting(ctx, key, string(raw))
}

func (s *Settings) secret(ctx context.Context, key string) (string, error) {
	sealed, err := s.store.Setting(ctx, key)
	if err != nil {
		return "", err
	}
	return s.box.Open(sealed)
}

func (s *Settings) setSecret(ctx context.Context, key, value string) error {
	sealed, err := s.box.Seal(value)
	if err != nil {
		return err
	}
	return s.store.SetSetting(ctx, key, sealed)
}

// SIM returns a device's unlock settings.
func (s *Settings) SIM(ctx context.Context, deviceID string) (SIM, error) {
	key, pinKey := s.simKeysFor(ctx, deviceID)
	var sim SIM
	if _, err := s.getJSON(ctx, key, &sim); err != nil {
		return sim, err
	}
	sealed, err := s.store.Setting(ctx, pinKey)
	sim.HasPIN = sealed != ""
	return sim, err
}

// simKeysFor picks the device's own keys, or the legacy global ones when the
// device has none yet.
func (s *Settings) simKeysFor(ctx context.Context, deviceID string) (string, string) {
	key, pinKey := simKeys(deviceID)
	if own, err := s.store.Setting(ctx, key); err == nil && own == "" {
		if legacy, err := s.store.Setting(ctx, keySIM); err == nil && legacy != "" {
			return keySIM, keySIMPIN
		}
	}
	return key, pinKey
}

// SetSIM saves a device's unlock settings. pin replaces the stored PIN unless
// it is nil; an empty pin removes it. The first save copies a legacy PIN over
// so the device keeps it.
func (s *Settings) SetSIM(ctx context.Context, deviceID string, autoUnlock bool, pin *string) error {
	key, pinKey := simKeys(deviceID)
	if pin == nil {
		if usedKey, usedPIN := s.simKeysFor(ctx, deviceID); usedKey == keySIM {
			legacy, err := s.store.Setting(ctx, usedPIN)
			if err != nil {
				return err
			}
			if err := s.store.SetSetting(ctx, pinKey, legacy); err != nil {
				return err
			}
		}
	} else if err := s.setSecret(ctx, pinKey, *pin); err != nil {
		return err
	}
	return s.setJSON(ctx, key, SIM{AutoUnlock: autoUnlock})
}

// SIMPIN returns a device's stored PIN when automatic unlocking is on.
func (s *Settings) SIMPIN(ctx context.Context, deviceID string) (string, error) {
	sim, err := s.SIM(ctx, deviceID)
	if err != nil || !sim.AutoUnlock {
		return "", err
	}
	_, pinKey := s.simKeysFor(ctx, deviceID)
	return s.secret(ctx, pinKey)
}

// VoWiFi holds per-device always-on VoWiFi settings.
type VoWiFi struct {
	Enabled      bool   `json:"enabled"`
	EPDG         string `json:"epdg"`
	AKAPrime     bool   `json:"akaPrime"`
	AutoAirplane bool   `json:"autoAirplane"`
}

func vowifiKey(deviceID string) string {
	return "vowifi." + strings.TrimSpace(deviceID)
}

// VoWiFi returns a device's VoWiFi configuration.
func (s *Settings) VoWiFi(ctx context.Context, deviceID string) (VoWiFi, error) {
	var cfg VoWiFi
	if strings.TrimSpace(deviceID) == "" {
		return cfg, nil
	}
	_, err := s.getJSON(ctx, vowifiKey(deviceID), &cfg)
	return cfg, err
}

// SetVoWiFi persists a device's VoWiFi configuration.
func (s *Settings) SetVoWiFi(ctx context.Context, deviceID string, cfg VoWiFi) error {
	if strings.TrimSpace(deviceID) == "" {
		return fmt.Errorf("missing device ID")
	}
	cfg.EPDG = strings.TrimSpace(cfg.EPDG)
	return s.setJSON(ctx, vowifiKey(deviceID), cfg)
}

// LLM returns the classification configuration including the API key.
func (s *Settings) LLM(ctx context.Context) (classify.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.llm != nil {
		return *s.llm, nil
	}
	cfg := classify.DefaultConfig()
	if _, err := s.getJSON(ctx, keyLLM, &cfg); err != nil {
		return cfg, err
	}
	if len(cfg.Categories) == 0 {
		cfg.Categories = classify.DefaultCategories()
	}
	key, err := s.secret(ctx, keyLLMAPIKey)
	if err != nil {
		return cfg, fmt.Errorf("读取 API Key：%w", err)
	}
	cfg.APIKey = key
	s.llm = &cfg
	return cfg, nil
}

// SetLLM saves the configuration. apiKey replaces the stored key unless it
// is nil; an empty key removes it.
func (s *Settings) SetLLM(ctx context.Context, cfg classify.Config, apiKey *string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if apiKey != nil {
		if err := s.setSecret(ctx, keyLLMAPIKey, *apiKey); err != nil {
			return err
		}
	}
	if err := s.setJSON(ctx, keyLLM, cfg); err != nil {
		return err
	}
	s.llm = nil
	return nil
}

func deviceKey(deviceID, name string) string { return "device." + deviceID + "." + name }

// AutoRecover reports whether the agent may reconnect, reboot or USB-reset a
// device on its own. It is on unless turned off.
func (s *Settings) AutoRecover(ctx context.Context, deviceID string) bool {
	value, err := s.store.Setting(ctx, deviceKey(deviceID, "autorecover"))
	return err != nil || value != "off"
}

func (s *Settings) SetAutoRecover(ctx context.Context, deviceID string, on bool) error {
	value := "off"
	if on {
		value = "" // the default; deleting the row means on
	}
	return s.store.SetSetting(ctx, deviceKey(deviceID, "autorecover"), value)
}

// SelfTestTarget is the number the last self-test sent to.
func (s *Settings) SelfTestTarget(ctx context.Context, deviceID string) (string, error) {
	return s.store.Setting(ctx, deviceKey(deviceID, "selftest_to"))
}

func (s *Settings) SetSelfTestTarget(ctx context.Context, deviceID, number string) error {
	return s.store.SetSetting(ctx, deviceKey(deviceID, "selftest_to"), number)
}

func assistantModelAPIKey(model string) string {
	return keyAssistantAPIKey + "." + strings.ToLower(strings.TrimSpace(model))
}

// Assistant returns the call assistant configuration.
func (s *Settings) Assistant(ctx context.Context) (assistant.Config, error) {
	cfg := assistant.DefaultConfig()
	if _, err := s.getJSON(ctx, keyAssistant, &cfg); err != nil {
		return cfg, err
	}
	cfg.Normalize()

	seen := map[string]struct{}{}
	candidates := make([]string, 0, len(assistant.Models)+len(cfg.ModelURLs)+1)
	addCandidate := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" {
			return
		}
		if _, ok := seen[m]; ok {
			return
		}
		seen[m] = struct{}{}
		candidates = append(candidates, m)
	}
	for _, m := range assistant.Models {
		addCandidate(m)
		if !strings.Contains(strings.ToLower(m), "doubao") && !strings.Contains(strings.ToLower(m), "seeduplex") {
			addCandidate(m + "@cn-beijing")
			addCandidate(m + "@ap-southeast-1")
			addCandidate(m + "@custom")
		}
	}
	addCandidate(cfg.Model)
	addCandidate(cfg.KeySlot())
	for m := range cfg.ModelURLs {
		if strings.HasPrefix(m, "__") {
			continue
		}
		addCandidate(m)
	}

	cfg.ModelAPIKeys = make(map[string]string)
	for _, m := range candidates {
		k, err := s.secret(ctx, assistantModelAPIKey(m))
		if err != nil {
			return cfg, fmt.Errorf("读取 AI 接听的 API Key：%w", err)
		}
		if k != "" {
			cfg.ModelAPIKeys[m] = k
		}
	}

	slot := cfg.KeySlot()
	// Legacy fallback: migrate/read old single-slot key for the active model only
	// when using its default ("auto") slot and no per-model key is stored yet.
	if slot == cfg.Model && cfg.Model != "" && cfg.ModelAPIKeys[slot] == "" {
		legacyKey, err := s.secret(ctx, keyAssistantAPIKey)
		if err != nil {
			return cfg, fmt.Errorf("读取 AI 接听的 API Key：%w", err)
		}
		if legacyKey != "" {
			cfg.ModelAPIKeys[slot] = legacyKey
		}
	}

	cfg.APIKey = cfg.ModelAPIKeys[slot]
	return cfg, nil
}

// SetAssistant saves the call assistant configuration. apiKey replaces the
// active model's own key unless it is nil; an empty key removes it.
func (s *Settings) SetAssistant(ctx context.Context, cfg assistant.Config, apiKey *string) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if apiKey != nil {
		if err := s.setSecret(ctx, assistantModelAPIKey(cfg.KeySlot()), *apiKey); err != nil {
			return err
		}
		if *apiKey == "" {
			if legacyKey, err := s.secret(ctx, keyAssistantAPIKey); err == nil && legacyKey != "" {
				if err := s.setSecret(ctx, keyAssistantAPIKey, ""); err != nil {
					return err
				}
			}
		}
	}
	return s.setJSON(ctx, keyAssistant, cfg)
}

// SetAssistantModelKeys persists per-model API keys without modifying other
// assistant settings. An empty value clears that model's stored key.
func (s *Settings) SetAssistantModelKeys(ctx context.Context, keys map[string]string) error {
	for model, val := range keys {
		m := strings.TrimSpace(model)
		if m == "" {
			continue
		}
		if err := s.setSecret(ctx, assistantModelAPIKey(m), strings.TrimSpace(val)); err != nil {
			return err
		}
	}
	return nil
}

func translateModelAPIKey(model string) string {
	return keyTranslateAPIKey + "." + strings.ToLower(strings.TrimSpace(model))
}

// Translate returns the real-time call translation configuration.
func (s *Settings) Translate(ctx context.Context) (translate.Config, error) {
	cfg := translate.DefaultConfig()
	if _, err := s.getJSON(ctx, keyTranslate, &cfg); err != nil {
		return cfg, err
	}
	cfg.Normalize()

	seen := map[string]struct{}{}
	candidates := make([]string, 0, len(translate.Models)+len(cfg.ModelURLs)+1)
	addCandidate := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" {
			return
		}
		if _, ok := seen[m]; ok {
			return
		}
		seen[m] = struct{}{}
		candidates = append(candidates, m)
	}
	for _, m := range translate.Models {
		addCandidate(m)
		if !translate.IsDoubaoModel(m) {
			addCandidate(m + "@cn-beijing")
			addCandidate(m + "@ap-southeast-1")
			addCandidate(m + "@custom")
		}
	}
	addCandidate(cfg.Model)
	addCandidate(cfg.KeySlot())
	for m := range cfg.ModelURLs {
		if strings.HasPrefix(m, "__") {
			continue
		}
		addCandidate(m)
	}

	cfg.ModelAPIKeys = make(map[string]string)
	for _, m := range candidates {
		k, err := s.secret(ctx, translateModelAPIKey(m))
		if err != nil {
			return cfg, fmt.Errorf("读取同声翻译的 API Key：%w", err)
		}
		if k != "" {
			cfg.ModelAPIKeys[m] = k
		}
	}
	cfg.APIKey = cfg.ModelAPIKeys[cfg.KeySlot()]
	return cfg, nil
}

// SetTranslate saves the real-time call translation configuration.
func (s *Settings) SetTranslate(ctx context.Context, cfg translate.Config, apiKey *string) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if apiKey != nil {
		if err := s.setSecret(ctx, translateModelAPIKey(cfg.KeySlot()), *apiKey); err != nil {
			return err
		}
	}
	return s.setJSON(ctx, keyTranslate, cfg)
}

// SetTranslateModelKeys persists per-model API keys for translation models.
func (s *Settings) SetTranslateModelKeys(ctx context.Context, keys map[string]string) error {
	for model, val := range keys {
		m := strings.TrimSpace(model)
		if m == "" {
			continue
		}
		if err := s.setSecret(ctx, translateModelAPIKey(m), strings.TrimSpace(val)); err != nil {
			return err
		}
	}
	return nil
}

// Notify returns the push configuration, with the rules and every
// channel's secrets.
func (s *Settings) Notify(ctx context.Context) (notify.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.push != nil {
		return *s.push, nil
	}
	var cfg notify.Config
	cfg.Rules = notify.DefaultRules()
	found, err := s.getJSON(ctx, keyNotifyRules, &cfg.Rules)
	if err != nil {
		return cfg, err
	}
	if !found {
		if _, err := s.getJSON(ctx, keyTelegram, &cfg.Rules); err != nil {
			return cfg, err
		}
	}
	if mig, err := s.store.Setting(ctx, keyNotifyRingingV1); err == nil && mig == "" {
		cfg.Rules.Ringing = true
		cfg.Rules.RingingRepeat = true
		if found {
			_ = s.setJSON(ctx, keyNotifyRules, cfg.Rules)
		}
		_ = s.store.SetSetting(ctx, keyNotifyRingingV1, "1")
	}
	if cfg.Rules.SkipCategories == nil {
		cfg.Rules.SkipCategories = []string{}
	}
	if cfg.Rules.SkipCallCategories == nil {
		cfg.Rules.SkipCallCategories = []string{}
	}
	if _, err := s.getJSON(ctx, keyTelegram, &cfg.Telegram); err != nil {
		return cfg, err
	}
	if cfg.Telegram.Token, err = s.secret(ctx, keyTelegramToken); err != nil {
		return cfg, fmt.Errorf("读取 Telegram Bot Token：%w", err)
	}
	for _, kind := range notify.Kinds[1:] {
		key, urlKey, secretKey := webhookKeys(kind)
		var w notify.Webhook
		if _, err := s.getJSON(ctx, key, &w); err != nil {
			return cfg, err
		}
		if w.URL, err = s.secret(ctx, urlKey); err != nil {
			return cfg, fmt.Errorf("读取%s Webhook：%w", kind.Label(), err)
		}
		if w.Secret, err = s.secret(ctx, secretKey); err != nil {
			return cfg, fmt.Errorf("读取%s签名密钥：%w", kind.Label(), err)
		}
		switch kind {
		case notify.KindFeishu:
			cfg.Feishu = w
		case notify.KindDingTalk:
			cfg.DingTalk = w
		case notify.KindWeCom:
			cfg.WeCom = w
		}
	}
	s.push = &cfg
	return cfg, nil
}

// SetNotifyRules saves what is pushed.
func (s *Settings) SetNotifyRules(ctx context.Context, rules notify.Rules) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rules.SkipCategories == nil {
		rules.SkipCategories = []string{}
	}
	if rules.SkipCallCategories == nil {
		rules.SkipCallCategories = []string{}
	}
	if err := s.setJSON(ctx, keyNotifyRules, rules); err != nil {
		return err
	}
	_ = s.store.SetSetting(ctx, keyNotifyRingingV1, "1")
	s.push = nil
	return nil
}

// SetTelegram saves the Telegram channel. token replaces the stored one
// unless it is nil; an empty token removes it.
func (s *Settings) SetTelegram(ctx context.Context, cfg notify.TelegramConfig, token *string) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The rules used to live here; keep them in their own key before this
	// overwrites them.
	if err := s.adoptLegacyRules(ctx); err != nil {
		return err
	}
	if token != nil {
		if err := s.setSecret(ctx, keyTelegramToken, *token); err != nil {
			return err
		}
	}
	if err := s.setJSON(ctx, keyTelegram, cfg); err != nil {
		return err
	}
	s.push = nil
	return nil
}

func (s *Settings) adoptLegacyRules(ctx context.Context) error {
	if raw, err := s.store.Setting(ctx, keyNotifyRules); err != nil || raw != "" {
		return err
	}
	rules := notify.DefaultRules()
	found, err := s.getJSON(ctx, keyTelegram, &rules)
	if err != nil || !found {
		return err
	}
	return s.setJSON(ctx, keyNotifyRules, rules)
}

// SetWebhook saves a group-bot channel. url and secret replace the stored
// values unless nil; empty removes them.
func (s *Settings) SetWebhook(ctx context.Context, kind notify.Kind, w notify.Webhook, url, secret *string) error {
	key, urlKey, secretKey := webhookKeys(kind)
	s.mu.Lock()
	defer s.mu.Unlock()
	if url != nil {
		if err := s.setSecret(ctx, urlKey, *url); err != nil {
			return err
		}
	}
	if secret != nil {
		if err := s.setSecret(ctx, secretKey, *secret); err != nil {
			return err
		}
	}
	if err := s.setJSON(ctx, key, struct {
		Enabled bool `json:"enabled"`
	}{w.Enabled}); err != nil {
		return err
	}
	s.push = nil
	return nil
}

const keySIPConfig = "sip_config"

// SIPConfig reads the stored SIP configuration JSON, decrypting it via secret.Box
// while transparently supporting legacy plaintext JSON records.
func (s *Settings) SIPConfig(ctx context.Context) (string, bool, error) {
	raw, err := s.store.Setting(ctx, keySIPConfig)
	if err != nil || raw == "" {
		return "", false, err
	}
	if strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return raw, true, nil
	}
	plain, err := s.box.Open(raw)
	if err != nil {
		return "", false, fmt.Errorf("解密 SIP 配置：%w", err)
	}
	return plain, true, nil
}

// SetSIPConfig encrypts and persists the SIP configuration JSON.
func (s *Settings) SetSIPConfig(ctx context.Context, rawJSON string) error {
	return s.setSecret(ctx, keySIPConfig, rawJSON)
}

// Cloud returns the dual-mode access configuration (direct vs cloud relay)
// with the sealed deviceSecret decrypted.
func (s *Settings) Cloud(ctx context.Context) (cloudrelay.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cloud != nil {
		return *s.cloud, nil
	}
	cfg := cloudrelay.DefaultConfig()
	if _, err := s.getJSON(ctx, keyCloud, &cfg); err != nil {
		return cfg, err
	}
	sec, err := s.secret(ctx, keyCloudSecret)
	if err != nil {
		return cfg, fmt.Errorf("读取云端设备密钥：%w", err)
	}
	cfg.DeviceSecret = sec
	cfg.Normalize()
	s.cloud = &cfg
	return cfg, nil
}

// SetCloud saves the cloud relay configuration. deviceSecret replaces the stored
// secret unless nil; "" clears it.
func (s *Settings) SetCloud(ctx context.Context, cfg cloudrelay.Config, deviceSecret *string) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if deviceSecret != nil {
		if err := s.setSecret(ctx, keyCloudSecret, *deviceSecret); err != nil {
			return err
		}
	}
	if err := s.setJSON(ctx, keyCloud, cfg); err != nil {
		return err
	}
	s.cloud = nil
	return nil
}

// ClearCloudDevice removes local cloud device credentials and reverts mode to direct.
func (s *Settings) ClearCloudDevice(ctx context.Context) error {
	cfg, err := s.Cloud(ctx)
	if err != nil {
		cfg = cloudrelay.DefaultConfig()
	}
	cfg.Mode = cloudrelay.ModeDirect
	cfg.DeviceID = ""
	empty := ""
	return s.SetCloud(ctx, cfg, &empty)
}
