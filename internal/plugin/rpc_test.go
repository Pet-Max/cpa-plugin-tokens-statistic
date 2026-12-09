package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
)

func TestSupportedRPCSchemaFitsSDK(t *testing.T) {
	if pluginabi.SchemaVersion < maxSupportedRPCSchema {
		t.Fatalf("CLIProxyAPI SDK schema version = %d, below supported plugin schema %d", pluginabi.SchemaVersion, maxSupportedRPCSchema)
	}
	if pluginabi.ABIVersion != 1 {
		t.Fatalf("CLIProxyAPI SDK ABI version = %d, want 1", pluginabi.ABIVersion)
	}
}

func TestCABISmokeSchemaMatchesNegotiation(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "scripts", "abi-smoke.c"))
	if err != nil {
		t.Fatal(err)
	}
	expected := fmt.Sprintf(`strstr(json, "\"schema_version\":%d")`, negotiateRPCSchema(math.MaxUint32))
	if !strings.Contains(string(source), expected) {
		t.Fatalf("C ABI smoke test must accept the negotiated future-host schema: %s", expected)
	}
}

func TestRPCNegotiatesHostSchemaAndShutdown(t *testing.T) {
	tests := []struct {
		name       string
		hostSchema uint32
		wantSchema uint32
	}{
		{name: "missing legacy schema", hostSchema: 0, wantSchema: 1},
		{name: "schema 1", hostSchema: 1, wantSchema: 1},
		{name: "schema 2", hostSchema: 2, wantSchema: 2},
		{name: "schema 3", hostSchema: 3, wantSchema: 3},
		{name: "schema 4", hostSchema: 4, wantSchema: 4},
		{name: "schema 5", hostSchema: 5, wantSchema: 5},
		{name: "schema 6", hostSchema: 6, wantSchema: 6},
		{name: "future schema 255", hostSchema: 255, wantSchema: 6},
		{name: "future max schema", hostSchema: math.MaxUint32, wantSchema: 6},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_ = runtimeState.shutdown()
			tempDir := t.TempDir()
			t.Cleanup(func() { _ = runtimeState.shutdown() })

			config := []byte("db: " + filepath.ToSlash(filepath.Join(tempDir, "rpc.db")) + "\n")
			request, err := json.Marshal(map[string]any{
				"config_yaml":           config,
				"schema_version":        test.hostSchema,
				"future_optional_field": map[string]any{"enabled": true},
			})
			if err != nil {
				t.Fatal(err)
			}

			for _, method := range []string{pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure} {
				var response rpcEnvelope
				if err := json.Unmarshal(dispatchRPC(method, request), &response); err != nil {
					t.Fatal(err)
				}
				if !response.OK || response.Error != nil {
					t.Fatalf("%s failed: %+v", method, response)
				}
				var registered registration
				if err := json.Unmarshal(response.Result, &registered); err != nil {
					t.Fatal(err)
				}
				if registered.SchemaVersion != test.wantSchema || !registered.Capabilities.UsagePlugin || !registered.Capabilities.ManagementAPI {
					t.Fatalf("unexpected %s registration: %+v", method, registered)
				}
				if registered.Metadata.GitHubRepository != "https://github.com/Pet-Max/cpa-plugin-tokens-statistic" || registered.Metadata.Author != "Pet-Max" || registered.Metadata.Version != version || !strings.HasPrefix(registered.Metadata.Logo, "data:image/svg+xml;base64,") {
					t.Fatalf("unexpected metadata: %+v", registered.Metadata)
				}
			}
		})
	}

	var response rpcEnvelope
	if err := json.Unmarshal(dispatchRPC(pluginabi.MethodPluginShutdown, nil), &response); err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.Error != nil {
		t.Fatalf("shutdown failed: %+v", response)
	}
	if err := json.Unmarshal(dispatchRPC(pluginabi.MethodPluginShutdown, nil), &response); err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.Error != nil {
		t.Fatalf("second shutdown failed: %+v", response)
	}
}

func TestRPCErrorEnvelopes(t *testing.T) {
	var response rpcEnvelope
	if err := json.Unmarshal(dispatchRPC("missing.method", nil), &response); err != nil {
		t.Fatal(err)
	}
	if response.OK || response.Error == nil || response.Error.Code != "unknown_method" || response.Error.HTTPStatus != 404 {
		t.Fatalf("unexpected unknown method response: %+v", response)
	}

	if err := json.Unmarshal(dispatchRPC(pluginabi.MethodPluginRegister, []byte("not-json")), &response); err != nil {
		t.Fatal(err)
	}
	if response.OK || response.Error == nil || response.Error.Code != "plugin_error" {
		t.Fatalf("unexpected malformed request response: %+v", response)
	}
}
