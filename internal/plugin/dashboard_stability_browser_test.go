package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// runDashboardBrowserScript runs one browser scenario the way the other
// dashboard browser tests do: the served dashboard, the installed Google
// Chrome, UTC, and no downloaded browser.
func runDashboardBrowserScript(t *testing.T, script string, args ...string) {
	t.Helper()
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

	command := exec.Command(node, append([]string{filepath.Join("..", "..", "test", script), htmlPath, chrome}, args...)...)
	command.Env = append(os.Environ(), "TZ=UTC")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v\n%s\nInstall the pinned browser-test dependency with `npm ci`; this test uses the installed Google Chrome and does not download a browser.", script, err, output)
	}
}

func dashboardLocalesDir(t *testing.T) string {
	t.Helper()
	localesDir, err := filepath.Abs(filepath.Join("web", "locales"))
	if err != nil {
		t.Fatalf("resolve locales directory: %v", err)
	}
	return localesDir
}

// Reset, restore, the store epoch of every write, and the API-key label races
// of the dashboard.
func TestDashboardLifecycleInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_lifecycle.mjs", dashboardLocalesDir(t))
}

// Sorting of both tables: alias and upstream model, hidden sort columns, and
// corrected preferences.
func TestDashboardSortingInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_sorting.mjs")
}

// CSV export: the page's grouping and filters, the anonymous API key code,
// and the settings fixed at the start of an export.
func TestDashboardExportGroupingInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_export_grouping.mjs", dashboardLocalesDir(t))
}

// PNG export: the axis titles and tick labels of every axis combination stay
// inside the chart panel in each of the seven languages.
func TestDashboardPNGAxesInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_png_axes.mjs")
}

// Store instance lifecycle: own restore/reset with in-flight reads, third-page
// replacement, lost answers, stale retirement, and sign-in reset.
func TestDashboardInstanceInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_instance.mjs", dashboardLocalesDir(t))
}

// Load rounds: price revision skew recovery, API-key label sync, foreground
// paging after background poll, stale reload isolation, and poll suppression
// during price writes.
func TestDashboardRoundsInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_rounds.mjs", dashboardLocalesDir(t))
}

// Price editing conflicts, in-place reload (including deleted and add-mode
// entries), delete/restore version snapshots, monotonic price book, lost-write
// verification, and sync settings conflict/cost refresh.
func TestDashboardConflictsInBrowser(t *testing.T) {
	runDashboardBrowserScript(t, "dashboard_conflicts.mjs", dashboardLocalesDir(t))
}
