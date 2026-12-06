package vault

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestPluginOrder_AllTypes_ReorderAndSort(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "plugin-order"+VaultExtension), "test-passphrase-123")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Main", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}
	otherBud, err := v.CreateBudget("Other", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget other: %v", err)
	}

	parserScript := "def parse(text):\n    return []\n"
	hookScript := "def on_transaction(tx):\n    return None\n"
	fetcherScript := "def fetch_price(ticker, params, currency):\n    return {'price': 10.0, 'currency': currency}\n"

	// 1. Import parsers
	pC, err := v.SaveImportParser(bud.ID, "", "zeta bank", "", "", "csv", parserScript)
	if err != nil {
		t.Fatalf("SaveImportParser pC: %v", err)
	}
	pA, err := v.SaveImportParser(bud.ID, "", "Alpha Card", "", "", "csv", parserScript)
	if err != nil {
		t.Fatalf("SaveImportParser pA: %v", err)
	}
	pB, err := v.SaveImportParser(bud.ID, "", "beta Checking", "", "", "csv", parserScript)
	if err != nil {
		t.Fatalf("SaveImportParser pB: %v", err)
	}
	pOther, err := v.SaveImportParser(otherBud.ID, "", "Other Budget Parser", "", "", "csv", parserScript)
	if err != nil {
		t.Fatalf("SaveImportParser pOther: %v", err)
	}

	parserNames := func() []string {
		list, err := v.ListImportParsers(bud.ID)
		if err != nil {
			t.Fatalf("ListImportParsers: %v", err)
		}
		out := make([]string, len(list))
		for i, p := range list {
			if p.SortOrder != i {
				t.Fatalf("parser %q sortOrder=%d, want %d", p.Name, p.SortOrder, i)
			}
			out[i] = p.Name
		}
		return out
	}

	// Creation order: zeta, Alpha, beta (sort_order 0, 1, 2)
	if got, want := parserNames(), []string{"zeta bank", "Alpha Card", "beta Checking"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("initial parser order = %v, want %v", got, want)
	}

	// Sort A-Z (case-insensitive)
	if err := v.SortPlugins(bud.ID, "parser", "asc"); err != nil {
		t.Fatalf("SortPlugins asc: %v", err)
	}
	if got, want := parserNames(), []string{"Alpha Card", "beta Checking", "zeta bank"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("asc parser order = %v, want %v", got, want)
	}

	// Sort Z-A (case-insensitive)
	if err := v.SortPlugins(bud.ID, "parser", "desc"); err != nil {
		t.Fatalf("SortPlugins desc: %v", err)
	}
	if got, want := parserNames(), []string{"zeta bank", "beta Checking", "Alpha Card"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("desc parser order = %v, want %v", got, want)
	}

	// Reorder: move Alpha Card (index 2) to index 0
	if err := v.ReorderPlugin(bud.ID, "parser", pA.ID, 0); err != nil {
		t.Fatalf("ReorderPlugin to 0: %v", err)
	}
	if got, want := parserNames(), []string{"Alpha Card", "zeta bank", "beta Checking"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after move pA->0: %v, want %v", got, want)
	}

	// Clamp negative and overflow indices
	if err := v.ReorderPlugin(bud.ID, "parser", pB.ID, -99); err != nil {
		t.Fatalf("ReorderPlugin negative clamp: %v", err)
	}
	if got, want := parserNames(), []string{"beta Checking", "Alpha Card", "zeta bank"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after negative clamp: %v, want %v", got, want)
	}
	if err := v.ReorderPlugin(bud.ID, "parser", pB.ID, 999); err != nil {
		t.Fatalf("ReorderPlugin overflow clamp: %v", err)
	}
	if got, want := parserNames(), []string{"Alpha Card", "zeta bank", "beta Checking"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after overflow clamp: %v, want %v", got, want)
	}

	// Cross-budget rejection & invalid pluginType / direction rejection
	if err := v.ReorderPlugin(bud.ID, "parser", pOther.ID, 0); err == nil {
		t.Fatalf("expected cross-budget ReorderPlugin to fail")
	}
	if err := v.ReorderPlugin(bud.ID, "invalid_type", pA.ID, 0); err == nil {
		t.Fatalf("expected invalid pluginType ReorderPlugin to fail")
	}
	if err := v.SortPlugins(bud.ID, "parser", "sideways"); err == nil {
		t.Fatalf("expected invalid direction SortPlugins to fail")
	}
	if err := v.SortPlugins(bud.ID, "unknown", "asc"); err == nil {
		t.Fatalf("expected invalid pluginType SortPlugins to fail")
	}

	// Updating a parser preserves its sort_order
	if _, err := v.SaveImportParser(bud.ID, pC.ID, "zeta bank", "updated", "", "csv", parserScript); err != nil {
		t.Fatalf("update pC: %v", err)
	}
	if got, want := parserNames(), []string{"Alpha Card", "zeta bank", "beta Checking"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after update pC order changed: %v, want %v", got, want)
	}

	// 2. Automation hooks: UI list respects sort_order, execution still respects priority ASC
	h1, err := v.SaveAutomationHook(bud.ID, "", "Charlie Hook", EventTransactionAdded, hookScript, true, 30)
	if err != nil {
		t.Fatalf("SaveAutomationHook h1: %v", err)
	}
	h2, err := v.SaveAutomationHook(bud.ID, "", "alpha hook", EventTransactionAdded, hookScript, true, 10)
	if err != nil {
		t.Fatalf("SaveAutomationHook h2: %v", err)
	}
	h3, err := v.SaveAutomationHook(bud.ID, "", "Bravo Hook", EventTransactionAdded, hookScript, true, 20)
	if err != nil {
		t.Fatalf("SaveAutomationHook h3: %v", err)
	}

	hookNames := func() []string {
		list, err := v.ListAutomationHooks(bud.ID)
		if err != nil {
			t.Fatalf("ListAutomationHooks: %v", err)
		}
		out := make([]string, len(list))
		for i, h := range list {
			out[i] = h.Name
		}
		return out
	}

	if err := v.SortPlugins(bud.ID, "hook", "asc"); err != nil {
		t.Fatalf("SortPlugins hook asc: %v", err)
	}
	if got, want := hookNames(), []string{"alpha hook", "Bravo Hook", "Charlie Hook"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("hook asc = %v, want %v", got, want)
	}
	if err := v.ReorderPlugin(bud.ID, "hook", h1.ID, 1); err != nil {
		t.Fatalf("ReorderPlugin hook: %v", err)
	}
	if got, want := hookNames(), []string{"alpha hook", "Charlie Hook", "Bravo Hook"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("hook after move h1->1 = %v, want %v", got, want)
	}
	_ = h2
	_ = h3

	// 3. Price fetchers
	f1, err := v.SavePriceFetcher(bud.ID, "", "Yahoo Custom", fetcherScript)
	if err != nil {
		t.Fatalf("SavePriceFetcher f1: %v", err)
	}
	f2, err := v.SavePriceFetcher(bud.ID, "", "alpha NAV", fetcherScript)
	if err != nil {
		t.Fatalf("SavePriceFetcher f2: %v", err)
	}
	f3, err := v.SavePriceFetcher(bud.ID, "", "Mas Bond", fetcherScript)
	if err != nil {
		t.Fatalf("SavePriceFetcher f3: %v", err)
	}

	fetcherNames := func() []string {
		list, err := v.ListPriceFetchers(bud.ID)
		if err != nil {
			t.Fatalf("ListPriceFetchers: %v", err)
		}
		out := make([]string, len(list))
		for i, f := range list {
			out[i] = f.Name
		}
		return out
	}

	if err := v.SortPlugins(bud.ID, "price_fetcher", "desc"); err != nil {
		t.Fatalf("SortPlugins price_fetcher desc: %v", err)
	}
	if got, want := fetcherNames(), []string{"Yahoo Custom", "Mas Bond", "alpha NAV"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fetcher desc = %v, want %v", got, want)
	}
	if err := v.ReorderPlugin(bud.ID, "price_fetcher", f2.ID, 0); err != nil {
		t.Fatalf("ReorderPlugin fetcher: %v", err)
	}
	if got, want := fetcherNames(), []string{"alpha NAV", "Yahoo Custom", "Mas Bond"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fetcher after move f2->0 = %v, want %v", got, want)
	}
	_ = f1
	_ = f3

	// Persistence across vault reopen
	vaultPath := v.Path()
	if err := v.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	v2, err := Open(vaultPath, "test-passphrase-123")
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer v2.Close()

	reopenedParsers, err := v2.ListImportParsers(bud.ID)
	if err != nil {
		t.Fatalf("reopened ListImportParsers: %v", err)
	}
	gotReopened := []string{reopenedParsers[0].Name, reopenedParsers[1].Name, reopenedParsers[2].Name}
	if want := []string{"Alpha Card", "zeta bank", "beta Checking"}; !reflect.DeepEqual(gotReopened, want) {
		t.Fatalf("reopened parser order = %v, want %v", gotReopened, want)
	}
}

func TestPluginOrder_ConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	v, err := Create(filepath.Join(dir, "plugin-race"+VaultExtension), "test-passphrase-123")
	if err != nil {
		t.Fatalf("Create vault: %v", err)
	}
	defer v.Close()

	bud, err := v.CreateBudget("Race", "USD", false)
	if err != nil {
		t.Fatalf("CreateBudget: %v", err)
	}

	parserScript := "def parse(text):\n    return []\n"
	ids := make([]string, 5)
	for i := range ids {
		p, err := v.SaveImportParser(bud.ID, "", fmt.Sprintf("Parser %d", i), "", "", "csv", parserScript)
		if err != nil {
			t.Fatalf("SaveImportParser %d: %v", i, err)
		}
		ids[i] = p.ID
	}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for step := 0; step < 10; step++ {
				switch (worker + step) % 3 {
				case 0:
					_ = v.ReorderPlugin(bud.ID, "parser", ids[step%len(ids)], (worker+step)%len(ids))
				case 1:
					dir := "asc"
					if step%2 == 1 {
						dir = "desc"
					}
					_ = v.SortPlugins(bud.ID, "parser", dir)
				case 2:
					_, _ = v.ListImportParsers(bud.ID)
				}
			}
		}(g)
	}
	wg.Wait()

	list, err := v.ListImportParsers(bud.ID)
	if err != nil {
		t.Fatalf("final ListImportParsers: %v", err)
	}
	if len(list) != len(ids) {
		t.Fatalf("final len = %d, want %d", len(list), len(ids))
	}
	for i, p := range list {
		if p.SortOrder != i {
			t.Fatalf("final sortOrder[%d] = %d, want %d", i, p.SortOrder, i)
		}
	}
}
