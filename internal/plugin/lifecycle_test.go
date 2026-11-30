package plugin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPluginRegistrationReportsBuildVersion(t *testing.T) {
	oldVersion := version
	version = "test-version"
	defer func() { version = oldVersion }()

	registration := pluginRegistration(1)
	if registration.Metadata.Version != "test-version" {
		t.Fatalf("metadata version = %q, want test-version", registration.Metadata.Version)
	}
}

func TestPluginRegistrationConfigDescriptionsContract(t *testing.T) {
	registration := pluginRegistration(1)
	if len(registration.Metadata.ConfigFields) == 0 {
		t.Fatal("expected non-empty ConfigFields")
	}
	byName := make(map[string]string, len(registration.Metadata.ConfigFields))
	for _, field := range registration.Metadata.ConfigFields {
		if strings.TrimSpace(field.Description) == "" {
			t.Fatalf("config field %q has empty description", field.Name)
		}
		// Registration descriptions are HTML-escaped before plain-text display, so forbid HTML-special ASCII characters.
		if strings.ContainsAny(field.Description, `<>&'"`) {
			t.Fatalf("config field %q description contains HTML-escaped characters: %q", field.Name, field.Description)
		}
		if strings.ContainsAny(field.Description, `;；()（）`) {
			t.Fatalf("config field %q description should avoid semicolons and parentheses: %q", field.Name, field.Description)
		}
		byName[field.Name] = field.Description
	}
	for name, required := range map[string][]string{
		"db":          {"与 plugins 同级的 data/tokens-statistic.db", "未指定时默认"},
		"retention":   {"1-3650", "默认 365"},
		"health_warn": {"health_crit", "默认 95"},
		"health_crit": {"health_warn", "默认 80"},
		"flush":       {"未指定时默认"},
		"secret":      {"在面板留空会回退默认值", "config.yaml", "显式设为空字符串", "默认 123456"},
	} {
		desc := byName[name]
		for _, want := range required {
			if !strings.Contains(desc, want) {
				t.Fatalf("config field %q description = %q, missing %q", name, desc, want)
			}
		}
	}
}

func TestDecodeLifecycleAcceptsConfigYAMLRepresentations(t *testing.T) {
	yamlConfig := []byte("retention: 45\n")
	standard, err := json.Marshal(lifecycleRequest{ConfigYAML: yamlConfig, SchemaVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := json.Marshal(map[string]any{
		"config_yaml":    string(yamlConfig),
		"schema_version": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	byteValues := make([]int, len(yamlConfig))
	for i, value := range yamlConfig {
		byteValues[i] = int(value)
	}
	array, err := json.Marshal(map[string]any{
		"config_yaml":    byteValues,
		"schema_version": 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, raw := range map[string][]byte{
		"base64": standard,
		"plain":  plain,
		"array":  array,
	} {
		t.Run(name, func(t *testing.T) {
			request, config, decodeErr := decodeLifecycle(raw)
			if decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if string(request.ConfigYAML) != string(yamlConfig) {
				t.Fatalf("config yaml = %q", request.ConfigYAML)
			}
			if config.RetentionDays != 45 || !config.SyncOnRecord {
				t.Fatalf("unexpected config: %+v", config)
			}
		})
	}
}

func TestDecodeLifecycleEmptyUsesReliableDefaults(t *testing.T) {
	_, config, err := decodeLifecycle(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !config.SyncOnRecord {
		t.Fatal("per-record sync should default to true")
	}
}
