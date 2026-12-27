package store

import (
	"testing"
)

// costScans counts how often costs were really computed for the store.
func costScans(s *Store) func() int {
	scans := 0
	s.costMu.Lock()
	s.costScanHook = func() { scans++ }
	s.costMu.Unlock()
	return func() int {
		s.costMu.Lock()
		defer s.costMu.Unlock()
		return scans
	}
}

// A restore that is refused before anything was touched leaves the cost cache
// as it is: the handle, the database, and its prices are the same, so the
// cached costs stay valid. A restore that replaces the database, or that fails
// late and falls back to a reopened handle, starts with an empty cache.
func TestRefusedRestoreKeepsCostCache(t *testing.T) {
	s := missingPriceDiagnosticFixture(t)
	scans := costScans(s)
	if _, err := s.QueryCosts("24h"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueryCosts("24h"); err != nil || scans() != 1 {
		t.Fatalf("the second cost query was not served from the cache: scans=%d err=%v", scans(), err)
	}
	epoch := s.StoreEpoch()
	if err := s.RestoreBackup([]byte("not a bolt database"), epoch); err == nil {
		t.Fatal("an invalid backup was restored")
	}
	if _, err := s.QueryCosts("24h"); err != nil || scans() != 1 {
		t.Fatalf("a refused restore invalidated cached costs of the unchanged database: scans=%d err=%v", scans(), err)
	}
	if s.StoreEpoch() != epoch {
		t.Fatal("a refused restore replaced the database instance")
	}
}

// A successful restore replaces the database: its costs differ, so nothing of
// the previous cache may be served.
func TestSuccessfulRestoreEmptiesCostCache(t *testing.T) {
	s := missingPriceDiagnosticFixture(t)
	scans := costScans(s)
	if _, err := s.QueryCosts("24h"); err != nil {
		t.Fatal(err)
	}
	backup, err := s.Backup()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueryCosts("24h"); err != nil || scans() != 1 {
		t.Fatalf("the second cost query was not served from the cache: scans=%d err=%v", scans(), err)
	}
	if err := s.RestoreBackup(backup, s.StoreEpoch()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueryCosts("24h"); err != nil || scans() != 2 {
		t.Fatalf("costs cached before the restore were served after it: scans=%d err=%v", scans(), err)
	}
}
