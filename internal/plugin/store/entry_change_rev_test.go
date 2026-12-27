package store

import (
	"regexp"
	"strings"
	"testing"

	"github.com/Pet-Max/cpa-plugin-tokens-statistic/internal/plugin/errs"
)

// storeEntry saves one price for model on behalf of a page that shows page.
func storeEntry(t *testing.T, s *Store, page ModelPricesResponse, model string, price *ModelPrice) ModelPricesResponse {
	t.Helper()
	book, err := s.SetModelPrice(model, price, page.EntryVersions[model], s.StoreEpoch())
	if err != nil {
		t.Fatalf("store %s: %v", model, err)
	}
	return book
}

var entryVersionPattern = regexp.MustCompile(`^[0-9a-f]{16}:[0-9]+$`)

// An entry version never recurs while the database instance lives. A page that
// loaded a price may not write it again once the entry was changed and changed
// back to the very same content, although the content alone hashes to the
// version that page holds.
func TestEntryVersionDoesNotRecur(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	origin := ModelPrice{Input: 1, Output: 2}
	other := ModelPrice{Input: 7, Output: 8}
	loaded := storeEntry(t, s, mustReadBook(t, s), "m", &origin)
	two := storeEntry(t, s, loaded, "other", &other)
	// The page under test loaded the original price of m.
	page := loaded
	if !entryVersionPattern.MatchString(page.EntryVersions["m"]) {
		t.Fatalf("entry version %q does not name the content and the revision of its last change", page.EntryVersions["m"])
	}

	// Saving the same numbers again keeps the version: it follows the content,
	// not the time of saving.
	same := storeEntry(t, s, two, "m", &origin)
	if same.EntryVersions["m"] != page.EntryVersions["m"] {
		t.Fatalf("saving unchanged numbers moved the version: %q -> %q", page.EntryVersions["m"], same.EntryVersions["m"])
	}
	if same.EntryVersions["other"] != two.EntryVersions["other"] {
		t.Fatalf("saving m moved the version of other: %q -> %q", two.EntryVersions["other"], same.EntryVersions["other"])
	}

	// Changed, then changed back: the content is the one the page loaded, the
	// version is not.
	changed := ModelPrice{Input: 9, Output: 9}
	storeEntry(t, s, same, "m", &changed)
	back := storeEntry(t, s, mustReadBook(t, s), "m", &origin)
	if rates := back.Prices["m"].tokenRates(); rates != origin.tokenRates() {
		t.Fatalf("m was not changed back: %+v", back.Prices["m"])
	}
	if back.EntryVersions["m"] == page.EntryVersions["m"] {
		t.Fatalf("the version of the original price recurred after two changes: %q", back.EntryVersions["m"])
	}
	// The page that still holds the first version is refused, for saving and
	// for deleting alike; the current price stays.
	if _, err := s.SetModelPrice("m", &ModelPrice{Input: 5, Output: 5}, page.EntryVersions["m"], s.StoreEpoch()); errs.Code(err) != "price_entry_conflict" {
		t.Fatalf("a save from the page that loaded the original price was not refused: %v", err)
	}
	if _, err := s.SetModelPrice("m", nil, page.EntryVersions["m"], s.StoreEpoch()); errs.Code(err) != "price_entry_conflict" {
		t.Fatalf("a deletion from the page that loaded the original price was not refused: %v", err)
	}
	if current := mustReadBook(t, s); current.Prices["m"].tokenRates() != origin.tokenRates() || current.EntryVersions["m"] != back.EntryVersions["m"] {
		t.Fatalf("a refused write changed m: %+v", current.Prices["m"])
	}
	// A page that shows the current book can write.
	if _, err := s.SetModelPrice("m", &ModelPrice{Input: 5, Output: 5}, back.EntryVersions["m"], s.StoreEpoch()); err != nil {
		t.Fatalf("a save from the current page was refused: %v", err)
	}

	// Deleting the entry and creating it again with identical content is a
	// new version too.
	current := mustReadBook(t, s)
	removed, err := s.SetModelPrice("m", nil, current.EntryVersions["m"], s.StoreEpoch())
	if err != nil {
		t.Fatal(err)
	}
	recreated := storeEntry(t, s, removed, "m", &ModelPrice{Input: 5, Output: 5})
	if _, err := s.SetModelPrice("m", &ModelPrice{Input: 6, Output: 6}, current.EntryVersions["m"], s.StoreEpoch()); errs.Code(err) != "price_entry_conflict" {
		t.Fatalf("a page from before the deletion was not refused after the entry was recreated: %v", err)
	}
	if recreated.EntryVersions["m"] == current.EntryVersions["m"] {
		t.Fatalf("the version of a deleted and recreated entry recurred: %q", recreated.EntryVersions["m"])
	}
}

// The revision of an entry's last change lives as long as the database
// instance: a restore that fails and falls back to the still-valid database
// keeps it, a successful restore starts over together with the instance.
func TestEntryChangeRevisionFollowsTheInstance(t *testing.T) {
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	epoch := s.StoreEpoch()
	page := storeEntry(t, s, mustReadBook(t, s), "m", &ModelPrice{Input: 1, Output: 2})
	changed := storeEntry(t, s, page, "m", &ModelPrice{Input: 3, Output: 4})
	if !entryVersionPattern.MatchString(changed.EntryVersions["m"]) {
		t.Fatalf("entry version %q does not name the revision of its last change", changed.EntryVersions["m"])
	}

	// A refused restore changes nothing: same handle, same database, same versions.
	if err := s.RestoreBackup([]byte("not a bolt database"), epoch); errs.HTTPStatus(err) != 400 {
		t.Fatalf("an invalid backup was not refused with 400: %v", err)
	}
	after := mustReadBook(t, s)
	if after.StoreEpoch != epoch || after.EntryVersions["m"] != changed.EntryVersions["m"] || after.Revision != changed.Revision {
		t.Fatalf("a refused restore changed the instance or the entry versions: before=%+v after=%+v", changed, after)
	}

	// A successful restore installs a new instance; its entries start with the
	// revision counter of that instance while their content part stays.
	backup, err := s.Backup()
	if err != nil {
		t.Fatal(err)
	}
	storeEntry(t, s, mustReadBook(t, s), "m", &ModelPrice{Input: 9, Output: 9})
	if err := s.RestoreBackup(backup, epoch); err != nil {
		t.Fatal(err)
	}
	restored := mustReadBook(t, s)
	if restored.StoreEpoch == epoch {
		t.Fatal("the restored database kept the epoch of the previous instance")
	}
	if got, want := restored.EntryVersions["m"], changed.EntryVersions["m"]; contentPart(got) != contentPart(want) || !strings.HasSuffix(got, ":0") {
		t.Fatalf("the restored entry carries the content of the backup but the change counter of the new instance: got %q, backup had %q", got, want)
	}
}

// contentPart is the half of an entry version that hashes the entry's content.
func contentPart(version string) string {
	return version[:strings.LastIndex(version, ":")]
}

func mustReadBook(t *testing.T, s *Store) ModelPricesResponse {
	t.Helper()
	book, err := s.QueryPriceBook()
	if err != nil {
		t.Fatal(err)
	}
	return book
}
