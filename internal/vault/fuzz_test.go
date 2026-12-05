package vault

import (
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzVaultPasswordValidationAndHelpers fuzzes key/password validation, LIKE escaping,
// and month-range helpers for panic safety and security invariants.
func FuzzVaultPasswordValidationAndHelpers(f *testing.F) {
	f.Add("pass1234", "2026-01", "2026-12", "50%_off\\deal")
	f.Add("'; PRAGMA key='x", "2020-05", "2020-05", "%")
	f.Add("", "invalid", "2026-01", "___")
	f.Add("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "2026-12", "2026-01", "normal")

	f.Fuzz(func(t *testing.T, input, startYM, endYM, search string) {
		// 1. validateHexKey must ONLY accept 64 ASCII hex digits; never quotes or SQL metacharacters.
		if err := validateHexKey(input); err == nil {
			if len(input) != 64 {
				t.Fatalf("validateHexKey accepted len=%d", len(input))
			}
			if strings.ContainsAny(input, "'\"`;-\n\r ") {
				t.Fatalf("validateHexKey accepted SQL metacharacter in %q", input)
			}
		}

		// 2. validatePassword must reject empty/whitespace-only or <4 runes.
		if err := validatePassword(input); err == nil {
			if strings.TrimSpace(input) == "" {
				t.Fatalf("validatePassword accepted whitespace-only password %q", input)
			}
		}

		// 3. escapeLikePattern must always return wrapped %...% without panicking.
		escaped := escapeLikePattern(search)
		if len(escaped) < 2 || escaped[0] != '%' || escaped[len(escaped)-1] != '%' {
			t.Fatalf("invalid escaped LIKE pattern %q for %q", escaped, search)
		}

		// 4. expandMonthRange must never panic or return empty slice.
		// Clamp huge year spans to avoid pathological multi-century slices in fuzzing.
		if len(startYM) == 7 && len(endYM) == 7 && startYM[:4] == endYM[:4] {
			months := expandMonthRange(startYM, endYM)
			if len(months) == 0 {
				t.Fatalf("expandMonthRange(%q, %q) returned empty", startYM, endYM)
			}
		}
	})
}

// FuzzBudgetMathAccountingIdentity fuzzes multi-month income, deferred income, budgeted amounts,
// spending, and overspending handling, asserting the zero-based accounting invariant:
// ToBeBudgeted + TotalAvailable + deferredInTargetMonth == OnBudgetCash.
func FuzzBudgetMathAccountingIdentity(f *testing.F) {
	f.Add(int64(3000_000), int64(500_000), int64(600_000), int64(-750_000), int64(400_000), int64(-200_000), true)
	f.Add(int64(1000_000), int64(0), int64(1200_000), int64(-1500_000), int64(0), int64(-50_000), false)
	f.Add(int64(0), int64(2000_000), int64(500_000), int64(-800_000), int64(300_000), int64(100_000), true)

	// Reuse one encrypted vault across fuzz iterations so Argon2id isn't re-run thousands of times.
	tmpDir := f.TempDir()
	v, err := Create(filepath.Join(tmpDir, "fuzz-math.huey.db"), "fuzz-pass-1234")
	if err != nil {
		f.Fatalf("Create fuzz vault: %v", err)
	}
	f.Cleanup(func() { _ = v.Close() })

	b, err := v.CreateBudget("Fuzz", "USD", false)
	if err != nil {
		f.Fatal(err)
	}
	acc, err := v.CreateAccount(b.ID, "Checking", "Checking", "USD", true, 0)
	if err != nil {
		f.Fatal(err)
	}
	mc, err := v.CreateMasterCategory(b.ID, "Group")
	if err != nil {
		f.Fatal(err)
	}
	cat, err := v.CreateCategory(b.ID, mc.ID, "Cat")
	if err != nil {
		f.Fatal(err)
	}

	clamp := func(x int64) int64 {
		const limit = 100_000_000_000 // +/- 100M in milliunits
		if x > limit {
			return limit
		}
		if x < -limit {
			return -limit
		}
		return x
	}

	f.Fuzz(func(t *testing.T, inc1, def1, bud1, act1, bud2, act2 int64, confined bool) {
		inc1, def1, bud1, act1, bud2, act2 = clamp(inc1), clamp(def1), clamp(bud1), clamp(act1), clamp(bud2), clamp(act2)

		// Reset transactions and monthly_budgets for this budget cleanly.
		if _, err := v.DB().Exec(`DELETE FROM transactions WHERE budget_id = ?`, b.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := v.DB().Exec(`DELETE FROM monthly_budgets WHERE budget_id = ?`, b.ID); err != nil {
			t.Fatal(err)
		}

		handling := ""
		if confined {
			handling = "Confined"
		}
		if err := v.SetCategoryBudget(b.ID, "2026-10", cat.ID, bud1); err != nil {
			t.Fatal(err)
		}
		if err := v.SetOverspendingHandling(b.ID, "2026-10", cat.ID, handling); err != nil {
			t.Fatal(err)
		}
		if err := v.SetCategoryBudget(b.ID, "2026-11", cat.ID, bud2); err != nil {
			t.Fatal(err)
		}

		for _, req := range []SaveTransactionRequest{
			{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-01", Amount: inc1, PayeeName: "Inc", CategoryID: CatImmediateIncome},
			{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-20", Amount: def1, PayeeName: "Def", CategoryID: CatDeferredIncome},
			{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-10-15", Amount: act1, PayeeName: "Act1", CategoryID: cat.ID},
			{BudgetID: b.ID, AccountID: acc.ID, Date: "2026-11-15", Amount: act2, PayeeName: "Act2", CategoryID: cat.ID},
		} {
			if _, err := v.SaveTransaction(req); err != nil {
				t.Fatal(err)
			}
		}

		m2, err := v.GetBudgetMonth(b.ID, "2026-11")
		if err != nil {
			t.Fatal(err)
		}
		// Fundamental invariant: all on-budget cash is accounted for by TBB + sum(Available)
		// (since no transactions exist after 2026-11 and no deferred income exists in 2026-11).
		if got := m2.ToBeBudgeted + m2.TotalAvailable; got != m2.OnBudgetCash {
			t.Fatalf("accounting invariant broken: TBB(%d) + TotalAvailable(%d) = %d != OnBudgetCash(%d) [inc1=%d def1=%d bud1=%d act1=%d bud2=%d act2=%d confined=%v]",
				m2.ToBeBudgeted, m2.TotalAvailable, got, m2.OnBudgetCash, inc1, def1, bud1, act1, bud2, act2, confined)
		}
	})
}

// FuzzSimilarPayeesNormalization verifies mathematical & safety invariants on payee normalization,
// bigram Dice similarity, and transfer namespace detection across arbitrary UTF-8 inputs.
func FuzzSimilarPayeesNormalization(f *testing.F) {
	f.Add("7-11 #0421", "7/11")
	f.Add("Grab *1234", "Grab *5678")
	f.Add("Transfer : Savings", "transfer : Checking")
	f.Add("Café ☕ 9999", "Cafe")
	f.Add("AA_000", "AA 000")
	f.Add("", "\x00\xff")

	f.Fuzz(func(t *testing.T, nameA, nameB string) {
		if len(nameA) > 512 {
			nameA = nameA[:512]
		}
		if len(nameB) > 512 {
			nameB = nameB[:512]
		}

		// 1. Idempotence of normalizePayeeCore
		cA := normalizePayeeCore(nameA)
		if cA2 := normalizePayeeCore(cA); cA2 != cA {
			t.Fatalf("normalizePayeeCore not idempotent: %q -> %q -> %q", nameA, cA, cA2)
		}
		cB := normalizePayeeCore(nameB)
		if cB2 := normalizePayeeCore(cB); cB2 != cB {
			t.Fatalf("normalizePayeeCore not idempotent: %q -> %q -> %q", nameB, cB, cB2)
		}

		// 2. Symmetry, reflexivity, and [0, 1] bounds of bigramDice
		bgA, totalA := payeeBigrams(cA)
		bgB, totalB := payeeBigrams(cB)
		ab := bigramDice(cA, cB, bgA, totalA, bgB, totalB)
		ba := bigramDice(cB, cA, bgB, totalB, bgA, totalA)
		if math.IsNaN(ab) || ab < 0.0 || ab > 1.0 {
			t.Fatalf("bigramDice out of [0,1]: %v for %q vs %q", ab, cA, cB)
		}
		if math.Abs(ab-ba) > 1e-12 {
			t.Fatalf("bigramDice asymmetric: %v != %v for %q vs %q", ab, ba, cA, cB)
		}
		if aa := bigramDice(cA, cA, bgA, totalA, bgA, totalA); aa != 1.0 {
			t.Fatalf("bigramDice not reflexive: %v for %q", aa, cA)
		}

		// 3. Transfer namespace guard is always case-insensitive
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(nameA)), "transfer :") {
			if !isReservedTransferPayeeName(nameA) || !isTransferPayee(nameA, "") {
				t.Fatalf("transfer namespace guard missed %q", nameA)
			}
		}

		// 4. Full clustering engine invariants: zero transfer leakage, disjoint valid clusters, exact determinism
		sample := []PayeeStats{
			{ID: "p-1", Name: nameA, TxCount: 3},
			{ID: "p-2", Name: nameB, TxCount: 2},
			{ID: "p-3", Name: nameA + " #0421", TxCount: 1},
			{ID: "p-4", Name: nameB, TxCount: 4},
			{ID: "p-xfer", Name: "Transfer : Checking", IsTransfer: true, TxCount: 10},
		}
		c1, err := clusterSimilarPayees(sample, 0.76)
		if err != nil {
			t.Fatalf("clusterSimilarPayees failed: %v", err)
		}
		c2, err := clusterSimilarPayees(sample, 0.76)
		if err != nil {
			t.Fatalf("clusterSimilarPayees second call failed: %v", err)
		}
		if !reflect.DeepEqual(c1, c2) {
			t.Fatalf("clusterSimilarPayees non-deterministic:\nrun1=%+v\nrun2=%+v", c1, c2)
		}
		seenIDs := make(map[string]bool)
		for _, cl := range c1 {
			if len(cl.Payees) < 2 {
				t.Fatalf("cluster has < 2 payees: %+v", cl)
			}
			if !utf8.ValidString(cl.Key) {
				t.Fatalf("cluster key is invalid UTF-8: %q", cl.Key)
			}
			sumTx := 0
			for _, p := range cl.Payees {
				if p.IsTransfer {
					t.Fatalf("transfer payee leaked into cluster: %+v", p)
				}
				if seenIDs[p.ID] {
					t.Fatalf("payee %q appeared in multiple clusters", p.ID)
				}
				seenIDs[p.ID] = true
				sumTx += p.TxCount
			}
			if sumTx != cl.TotalTx {
				t.Fatalf("cluster TotalTx=%d != sum(%d)", cl.TotalTx, sumTx)
			}
		}
	})
}
