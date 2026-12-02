//go:build ignore

// Real-host ABI smoke verifier for tokens-statistic.
//
// This file is copied into a disposable temporary Go module by
// scripts/verify-host-abi.sh (with its CLIProxyAPI import major rewritten to v7
// or v8) so it can load the unmodified baseline plugin artifact through the
// real upstream CLIProxyAPI sdk/pluginhost loader without modifying the plugin
// repository's go.mod.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginhost"
	"gopkg.in/yaml.v3"
)

const pluginID = "tokens-statistic"

type usageDeliverer interface {
	HasUsagePlugins() bool
	HandleUsage(context.Context, pluginapi.UsageRecord) error
}

func main() {
	pluginPath := flag.String("plugin", "", "path to compiled tokens-statistic shared library (.so/.dylib/.dll)")
	sdkMajor := flag.String("sdk-major", "v7", "upstream CLIProxyAPI major version under test (v7 or v8)")
	hostVersion := flag.String("host-version", "", "resolved upstream CLIProxyAPI version label")
	flag.Parse()

	if err := run(*pluginPath, strings.TrimSpace(*sdkMajor), strings.TrimSpace(*hostVersion)); err != nil {
		fmt.Fprintf(os.Stderr, "host-abi-smoke failed: %v\n", err)
		os.Exit(1)
	}
}

func run(pluginPath, sdkMajor, hostVersion string) error {
	if strings.TrimSpace(pluginPath) == "" {
		return fmt.Errorf("-plugin path is required")
	}
	absPlugin, err := filepath.Abs(pluginPath)
	if err != nil {
		return fmt.Errorf("resolve plugin path: %w", err)
	}
	if info, err := os.Stat(absPlugin); err != nil || info.IsDir() {
		return fmt.Errorf("plugin artifact %q is not a regular file", absPlugin)
	}

	tempRoot, err := os.MkdirTemp("", "tokens-statistic-host-abi-*")
	if err != nil {
		return fmt.Errorf("create temp root: %w", err)
	}
	defer func() {
		// On Windows a loaded Go c-shared DLL remains mapped until process exit,
		// so best-effort cleanup ignores busy-file errors on the DLL itself.
		_ = os.RemoveAll(tempRoot)
	}()

	cliProxyRoot := filepath.Join(tempRoot, "CLIProxyAPI")
	pluginsDir := filepath.Join(cliProxyRoot, "plugins")
	platformDir := filepath.Join(pluginsDir, runtime.GOOS, runtime.GOARCH)
	if err := os.MkdirAll(platformDir, 0o755); err != nil {
		return fmt.Errorf("create plugin platform dir: %w", err)
	}
	installedPlugin := filepath.Join(platformDir, pluginID+pluginExtension(runtime.GOOS))
	if err := copyFile(absPlugin, installedPlugin); err != nil {
		return fmt.Errorf("stage plugin artifact: %w", err)
	}

	// On Linux/macOS the plugin resolves its own module path via dladdr, so move
	// cwd to an unrelated empty directory to verify resolution works even under
	// shadow-copy plugin loading. On Windows loadedPluginPath() is not implemented
	// and default data path resolution falls back to the CLIProxyAPI root cwd.
	workDir := cliProxyRoot
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		workDir = filepath.Join(tempRoot, "work")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			return fmt.Errorf("create neutral work dir: %w", err)
		}
	}
	if err := os.Chdir(workDir); err != nil {
		return fmt.Errorf("chdir to work dir: %w", err)
	}

	host := pluginhost.New()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	enabled := true
	host.ApplyConfig(ctx, pluginhost.RuntimeConfig{
		Enabled: true,
		Dir:     pluginsDir,
		Configs: map[string]pluginhost.PluginInstanceConfig{
			pluginID: {Enabled: &enabled},
		},
	})

	registered, ok := findPlugin(host.RegisteredPlugins(), pluginID)
	if !ok {
		return fmt.Errorf("plugin %q was not registered by real CLIProxyAPI %s (%s) host", pluginID, sdkMajor, hostVersion)
	}
	if registered.Metadata.Name != "Tokens Statistic" {
		return fmt.Errorf("unexpected metadata name: %q", registered.Metadata.Name)
	}
	if strings.TrimSpace(registered.Metadata.Version) == "" {
		return fmt.Errorf("registered metadata version is empty")
	}
	if len(registered.Metadata.ConfigFields) == 0 {
		return fmt.Errorf("registered metadata has no config fields")
	}

	expectedDB := filepath.Join(tempRoot, "CLIProxyAPI", "data", "tokens-statistic.db")
	dbInfo, err := os.Stat(expectedDB)
	if err != nil {
		return fmt.Errorf("expected default database at %q after real host registration: %w", expectedDB, err)
	}
	if dbInfo.Size() == 0 {
		return fmt.Errorf("default database %q is empty", expectedDB)
	}

	// Verify live reconfiguration (plugin.reconfigure) keeps the plugin healthy.
	reconfigNode := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enabled"},
			{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "priority"},
			{Kind: yaml.ScalarNode, Tag: "!!int", Value: "0"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "retention"},
			{Kind: yaml.ScalarNode, Tag: "!!int", Value: "30"},
		},
	}
	host.ApplyConfig(ctx, pluginhost.RuntimeConfig{
		Enabled: true,
		Dir:     pluginsDir,
		Configs: map[string]pluginhost.PluginInstanceConfig{
			pluginID: {
				Enabled: &enabled,
				Raw:     *reconfigNode,
			},
		},
	})
	if _, ok := findPlugin(host.RegisteredPlugins(), pluginID); !ok {
		return fmt.Errorf("plugin %q disappeared after ApplyConfig reconfigure", pluginID)
	}

	// Verify synchronous usage delivery when exposed by the host SDK (required on v8).
	usageVerified := false
	if deliverer, ok := any(host).(usageDeliverer); ok {
		if !deliverer.HasUsagePlugins() {
			return fmt.Errorf("host.HasUsagePlugins() = false, want true")
		}
		record := pluginapi.UsageRecord{
			Provider:    "openai",
			Model:       "gpt-4.1-mini",
			Source:      "https://api.openai.com/v1",
			AuthType:    "api_key",
			RequestedAt: time.Now().UTC(),
			Latency:     120 * time.Millisecond,
			TTFT:        40 * time.Millisecond,
			Detail: pluginapi.UsageDetail{
				InputTokens:  120,
				OutputTokens: 35,
				TotalTokens:  155,
			},
		}
		if err := deliverer.HandleUsage(ctx, record); err != nil {
			return fmt.Errorf("host.HandleUsage failed: %w", err)
		}
		usageVerified = true
	} else if sdkMajor == "v8" {
		return fmt.Errorf("expected CLIProxyAPI/v8 sdk/pluginhost.Host to expose HasUsagePlugins and HandleUsage")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	host.ShutdownAllContext(shutdownCtx)
	if host.PluginBusy(pluginID) {
		return fmt.Errorf("plugin %q remained busy after ShutdownAllContext", pluginID)
	}
	if remaining := host.RegisteredPlugins(); len(remaining) != 0 {
		return fmt.Errorf("expected 0 registered plugins after ShutdownAllContext, got %d", len(remaining))
	}

	// Verify the database file was cleanly closed and released on shutdown.
	closedDB := expectedDB + ".closed"
	if err := os.Rename(expectedDB, closedDB); err != nil {
		return fmt.Errorf("database %q was not cleanly released after shutdown: %w", expectedDB, err)
	}
	if info, err := os.Stat(closedDB); err != nil || info.Size() == 0 {
		return fmt.Errorf("closed database %q is missing or empty", closedDB)
	}

	fmt.Printf(
		"PASS: CLIProxyAPI %s (%s) real host verified %s v%s (config_fields=%d, reconfigure=ok, usage_delivery=%t, default_db=ok, shutdown=ok)\n",
		sdkMajor,
		hostVersion,
		registered.ID,
		registered.Metadata.Version,
		len(registered.Metadata.ConfigFields),
		usageVerified,
	)
	return nil
}

func findPlugin(items []pluginhost.RegisteredPluginInfo, id string) (pluginhost.RegisteredPluginInfo, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return pluginhost.RegisteredPluginInfo{}, false
}

func pluginExtension(goos string) string {
	switch goos {
	case "windows":
		return ".dll"
	case "darwin":
		return ".dylib"
	default:
		return ".so"
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
