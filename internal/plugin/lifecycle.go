package plugin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/apikey"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/config"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/store"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

// version is set at build time with:
// -X github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin.version=<version>
var version = "0.6.0"

// maxSupportedRPCSchema is intentionally independent from the SDK's latest
// schema. Future hosts may negotiate down to this verified contract without
// the plugin claiming support for semantics it has not implemented.
const maxSupportedRPCSchema uint32 = 6

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type registration struct {
	SchemaVersion uint32                   `json:"schema_version"`
	Metadata      pluginapi.Metadata       `json:"metadata"`
	Capabilities  registrationCapabilities `json:"capabilities"`
}

type registrationCapabilities struct {
	UsagePlugin   bool `json:"usage_plugin"`
	ManagementAPI bool `json:"management_api"`
}

type pluginRuntime struct {
	lifecycleMu       sync.Mutex
	priceSyncMu       sync.Mutex
	mu                sync.RWMutex
	store             *store.Store
	config            config.Config
	crypto            apikey.CryptoContext
	apiKeyGeneration  uint64
	apiKeyGenerations map[uint64]apikey.APIKeyCryptoGeneration
	routes            registeredRoutes
	modelsDevFetcher  *modelsDevFetcher
	exchangeRates     *exchangeRateService
	authResolver      *authIdentityResolver
	priceSyncing      bool
}

var runtimeState = &pluginRuntime{}

func (r *pluginRuntime) register(raw []byte) (registration, error) {
	request, config, err := decodeLifecycle(raw)
	if err != nil {
		return registration{}, err
	}

	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if err := r.applyConfig(config); err != nil {
		return registration{}, err
	}
	return pluginRegistration(negotiateRPCSchema(request.SchemaVersion)), nil
}

func (r *pluginRuntime) reconfigure(raw []byte) (registration, error) {
	request, config, err := decodeLifecycle(raw)
	if err != nil {
		return registration{}, err
	}

	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if err := r.applyConfig(config); err != nil {
		return registration{}, err
	}
	return pluginRegistration(negotiateRPCSchema(request.SchemaVersion)), nil
}

func negotiateRPCSchema(hostSchema uint32) uint32 {
	if hostSchema == 0 {
		return 1
	}
	if hostSchema < maxSupportedRPCSchema {
		return hostSchema
	}
	return maxSupportedRPCSchema
}

func (r *pluginRuntime) applyConfig(config config.Config) error {
	crypto, err := apikey.DeriveCryptoContext(config.APIKeySecret)
	if err != nil {
		return err
	}
	r.mu.RLock()
	current := r.store
	currentConfig := r.config
	r.mu.RUnlock()

	if current != nil && !current.IsClosed() && currentConfig.DataPath == config.DataPath {
		r.mu.Lock()
		if r.store != current || r.config.DataPath != config.DataPath {
			r.mu.Unlock()
			return errors.New("plugin storage changed during reconfiguration")
		}
		if err := current.ReconfigureWithCrypto(config, crypto); err == nil {
			generation, generations := current.APIKeyCryptoState()
			r.config = config
			r.crypto = crypto
			r.apiKeyGeneration = generation
			r.apiKeyGenerations = generations
			r.mu.Unlock()
			return nil
		} else if !errors.Is(err, store.ErrStoreClosed) {
			r.mu.Unlock()
			return err
		}
		r.mu.Unlock()
	}

	next, err := store.OpenWithCrypto(config, crypto)
	if err != nil {
		return err
	}
	r.mu.Lock()
	old := r.store
	r.store = next
	r.config = config
	r.crypto = crypto
	r.apiKeyGeneration, r.apiKeyGenerations = next.APIKeyCryptoState()
	r.mu.Unlock()
	if old != nil {
		if err := old.Close(); err != nil {
			return fmt.Errorf("close previous store: %w", err)
		}
	}
	return nil
}

func (r *pluginRuntime) handleUsage(raw []byte) (map[string]any, error) {
	usage, err := store.DecodeUsage(raw, nowUTC())
	if err != nil {
		return nil, errs.WithStatus(400, "%v", err)
	}
	r.resolveUsageIdentity(&usage)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.store == nil {
		return nil, errs.WithStatus(503, "plugin storage is not initialized")
	}
	crypto := r.crypto
	generation := r.apiKeyGeneration
	if generation == 0 && crypto.Enabled {
		generation, _ = r.store.APIKeyCryptoState()
	}
	plainKey := usage.RawAPIKey
	if plainKey == "" {
		plainKey = usage.Dimensions.APIKey
	}
	usage.RawAPIKey = ""
	if plainKey != "" && crypto.Enabled {
		if generation == 0 {
			return nil, errors.New("API key tracking has no active crypto generation")
		}
		fingerprint := apikey.Fingerprint(plainKey, crypto.IndexKey)
		ciphertext, err := apikey.EncryptForGeneration(crypto, plainKey, fingerprint, generation)
		if err != nil {
			return nil, fmt.Errorf("encrypt api key: %w", err)
		}
		usage.Dimensions.APIKeyHash = fingerprint
		usage.Dimensions.APIKeyGeneration = generation
		usage.Dimensions.APIKey = ciphertext
		usage.Dimensions.APIKeyStatus = ""
	} else {
		identityStatus := usage.Dimensions.APIKeyStatus
		usage.Dimensions.APIKey = ""
		usage.Dimensions.APIKeyHash = ""
		usage.Dimensions.APIKeyGeneration = 0
		usage.Dimensions.APIKeyStatus = identityStatus
		if crypto.Enabled && identityStatus == "" {
			usage.Dimensions.APIKeyStatus = apikey.StatusSourceMissing
		}
	}
	if err := r.store.Record(usage); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

func (r *pluginRuntime) shutdown() error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()

	r.mu.Lock()
	store := r.store
	r.store = nil
	r.config = config.Config{}
	r.crypto = apikey.CryptoContext{}
	r.apiKeyGeneration = 0
	r.apiKeyGenerations = nil
	r.routes = registeredRoutes{}
	r.exchangeRates = nil
	r.authResolver = nil
	r.mu.Unlock()
	if store == nil {
		return nil
	}
	return store.Close()
}

func decodeLifecycle(raw []byte) (lifecycleRequest, config.Config, error) {
	if len(raw) == 0 {
		raw = []byte(`{}`)
	}
	var envelope struct {
		ConfigYAML    json.RawMessage `json:"config_yaml"`
		SchemaVersion uint32          `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return lifecycleRequest{}, config.Config{}, fmt.Errorf("decode lifecycle request: %w", err)
	}
	configYAML, err := decodeLifecycleConfigYAML(envelope.ConfigYAML)
	if err != nil {
		return lifecycleRequest{}, config.Config{}, err
	}
	request := lifecycleRequest{ConfigYAML: configYAML, SchemaVersion: envelope.SchemaVersion}
	parsed, err := config.Parse(request.ConfigYAML)
	if err != nil {
		return lifecycleRequest{}, config.Config{}, err
	}
	return request, parsed, nil
}

// decodeLifecycleConfigYAML accepts the host's standard base64 encoding of a
// []byte field, while remaining compatible with hosts/tools that send a plain
// YAML string or an explicit JSON byte array.
func decodeLifecycleConfigYAML(raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if decoded, decodeErr := base64.StdEncoding.DecodeString(text); decodeErr == nil && strings.Contains(string(decoded), ":") {
			return decoded, nil
		}
		return []byte(text), nil
	}
	var bytes []byte
	if err := json.Unmarshal(raw, &bytes); err == nil {
		return bytes, nil
	}
	return nil, fmt.Errorf("config_yaml must be a base64/plain string or byte array")
}

func pluginRegistration(schemaVersion uint32) registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             "Tokens Statistic",
			Version:          version,
			Author:           "Pet-Max",
			GitHubRepository: "https://github.com/Pet-Max/cpa-plugin-tokens-statistic",
			Logo:             pluginLogo,
			ConfigFields: []pluginapi.ConfigField{
				{Name: "db", Type: pluginapi.ConfigFieldTypeString, Description: "统计数据库文件路径，填写相对路径时按 CLIProxyAPI 工作目录解析。未指定时默认保存在与 plugins 同级的 data/tokens-statistic.db。"},
				{Name: "retention", Type: pluginapi.ConfigFieldTypeInteger, Description: "分钟级统计与请求明细的保留天数，过期自动清理。支持 1-3650 天，默认 365。高流量部署建议调低至 30-90 天并配合 flush 批量写入。网页导出与导入备份上限为 64 MiB，超出请直接备份宿主机数据库文件。"},
				{Name: "health_warn", Type: pluginapi.ConfigFieldTypeInteger, Description: "服务健康面板的降级阈值，成功率低于该值标黄。取值 0-100 且须大于 health_crit，默认 95。"},
				{Name: "health_crit", Type: pluginapi.ConfigFieldTypeInteger, Description: "服务健康面板的异常阈值，成功率低于该值标红。取值 0-100 且须小于 health_warn，默认 80。"},
				{Name: "flush", Type: pluginapi.ConfigFieldTypeString, Description: "批量写入数据库的间隔，支持 1s-1h，例如 5s，期间攒满 100 条也会提前写入。未指定时默认每条记录到达后立即提交。"},
				{Name: "secret", Type: pluginapi.ConfigFieldTypeString, Description: "API Key 加密与索引密钥，公开部署须设为至少 32 字节随机值，更换后历史保留但旧密文不再解密。在面板留空会回退默认值，仅在 config.yaml 中显式设为空字符串时禁用追踪。默认 123456，仅限本地测试。"},
			},
		},
		Capabilities: registrationCapabilities{UsagePlugin: true, ManagementAPI: true},
	}
}

var nowUTC = func() time.Time { return time.Now().UTC() }
