package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDashboardAccountingE2EInBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		browserTestUnavailable(t, "Node.js", err)
	}
	chrome, err := resolveBrowserTestChrome()
	if err != nil {
		browserTestUnavailable(t, "Google Chrome (set CHROME_PATH to its executable)", err)
	}
	if _, err := os.Stat(filepath.Join("..", "..", "node_modules", "playwright-core", "package.json")); err != nil {
		browserTestUnavailable(t, "playwright-core (run npm ci)", err)
	}

	htmlPath := filepath.Join(t.TempDir(), "dashboard.html")
	if err := os.WriteFile(htmlPath, []byte(dashboardHTML), 0o600); err != nil {
		t.Fatalf("write full dashboard response body: %v", err)
	}

	command := exec.Command(node, filepath.Join("..", "..", "test", "dashboard_accounting_e2e.mjs"), htmlPath, chrome)
	command.Env = append(os.Environ(), "TZ=America/New_York")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("accounting browser E2E regression failed: %v\n%s", err, output)
	}
}

func TestDashboardLinkedRegressionsInBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		browserTestUnavailable(t, "Node.js", err)
	}
	chrome, err := resolveBrowserTestChrome()
	if err != nil {
		browserTestUnavailable(t, "Google Chrome (set CHROME_PATH to its executable)", err)
	}
	if _, err := os.Stat(filepath.Join("..", "..", "node_modules", "playwright-core", "package.json")); err != nil {
		browserTestUnavailable(t, "playwright-core (run npm ci)", err)
	}

	htmlPath := filepath.Join(t.TempDir(), "dashboard.html")
	if err := os.WriteFile(htmlPath, []byte(dashboardHTML), 0o600); err != nil {
		t.Fatalf("write full dashboard response body: %v", err)
	}

	command := exec.Command(node, filepath.Join("..", "..", "test", "dashboard_linked_regressions.mjs"), htmlPath, chrome)
	command.Env = append(os.Environ(), "TZ=UTC")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("linked browser E2E regression failed: %v\n%s", err, output)
	}
}
