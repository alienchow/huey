package vault

import (
	"math"
	"math/big"
	"reflect"
	"testing"
	"time"
)

func FuzzDecimalParseFormatAndArithmetic(f *testing.F) {
	f.Add("0", "0", 2)
	f.Add("1.123456789012345678", "0.000000000000000001", 18)
	f.Add("-999999999999999999999.12345678", "12345678901234567890.87654322", 8)
	f.Add("0.000000000000000000000001", "1000000000000000000000000", 24)
	f.Add("NaN", "Inf", 2)

	f.Fuzz(func(t *testing.T, aStr, bStr string, scale int) {
		a, errA := ParseDecimal(aStr)
		b, errB := ParseDecimal(bStr)
		if errA != nil || errB != nil {
			return
		}
		if a.Scale < MinDecimalScale || a.Scale > MaxDecimalScale {
			t.Fatalf("scale out of bounds: %d", a.Scale)
		}
		// Round-trip invariant: ParseDecimal(a.String()) == a.
		rt, err := ParseDecimal(a.String())
		if err != nil || !rt.Equal(a) {
			t.Fatalf("round-trip failed for %q -> %q (err=%v)", aStr, a.String(), err)
		}
		// Commutativity: a + b == b + a, a * b == b * a.
		if !a.Add(b).Equal(b.Add(a)) {
			t.Fatalf("addition not commutative: %s + %s", a.String(), b.String())
		}
		if !a.Mul(b).Equal(b.Mul(a)) {
			t.Fatalf("multiplication not commutative: %s * %s", a.String(), b.String())
		}
		// Identity: (a + b) - b == a.
		if !a.Add(b).Sub(b).Equal(a) {
			t.Fatalf("(a+b)-b != a for %s, %s", a.String(), b.String())
		}
		// Scale clamping invariant.
		r := a.Rescale(scale)
		if r.Scale < MinDecimalScale || r.Scale > MaxDecimalScale {
			t.Fatalf("rescaled out of bounds: %d", r.Scale)
		}
	})
}

func FuzzEarmarkAllocatorInvariants(f *testing.F) {
	f.Add(int64(6000), int64(4000), int64(5000), int64(3000), int64(4000), int64(60), 4)
	f.Add(int64(100), int64(0), int64(33), int64(33), int64(34), int64(100), 2)
	f.Add(int64(1), int64(2), int64(100), int64(100), int64(100), int64(50), 18)
	f.Add(int64(0), int64(0), int64(50), int64(50), int64(0), int64(100), 8)

	f.Fuzz(func(t *testing.T, acc1Raw, acc2Raw, r1, r2, r3, pctRaw int64, prec int) {
		nonNeg := func(x int64) int64 {
			if x == math.MinInt64 {
				return 0
			}
			if x < 0 {
				return -x
			}
			return x
		}
		acc1Raw = nonNeg(acc1Raw)
		acc2Raw = nonNeg(acc2Raw)
		r1 = nonNeg(r1)
		r2 = nonNeg(r2)
		r3 = nonNeg(r3)
		pct := nonNeg(pctRaw) % 101
		sc := clampScale(prec)

		acc1 := DecimalFromInt64(acc1Raw, sc)
		acc2 := DecimalFromInt64(acc2Raw, sc)
		total := acc1.Add(acc2).Rescale(sc)

		// 1. Single-stage ResolveEarmarksExact invariants.
		reqs := []*big.Rat{
			DecimalFromInt64(r1, sc).Rat(),
			DecimalFromInt64(r2, sc).Rat(),
			DecimalFromInt64(r3, sc).Rat(),
		}
		eff1, scaled1, err1 := ResolveEarmarksExact(total, reqs, sc)
		if err1 != nil {
			t.Fatalf("ResolveEarmarksExact error: %v", err1)
		}
		eff2, scaled2, err2 := ResolveEarmarksExact(total, reqs, sc)
		if err2 != nil || scaled1 != scaled2 || !reflect.DeepEqual(eff1, eff2) {
			t.Fatalf("ResolveEarmarksExact is not deterministic")
		}
		sum := ZeroDecimal(sc)
		for _, e := range eff1 {
			if e.IsNeg() {
				t.Fatalf("negative effective earmark: %s", e.String())
			}
			sum = sum.Add(e)
		}
		if sum.Cmp(total) > 0 {
			t.Fatalf("double-counting violation: sum=%s > total=%s", sum.String(), total.String())
		}
		if scaled1 && total.IsPos() && !sum.Equal(total) {
			t.Fatalf("proportional scaling must sum to 100%% of total: sum=%s != total=%s", sum.String(), total.String())
		}

		// 2. Two-stage ResolveEarmarksTwoStage invariants (mixed account-scoped + asset-level pool).
		supplies := []TwoStageAccountSupply{
			{AccountID: "acc-1", Units: acc1},
			{AccountID: "acc-2", Units: acc2},
		}
		twoStageReqs := []TwoStageEarmarkRequest{
			{AccountID: "acc-1", IsPercent: true, Percent: big.NewRat(pct, 1)},
			{AccountID: "acc-1", IsPercent: false, FixedUnits: DecimalFromInt64(r1, sc).Rat()},
			{AccountID: "acc-2", IsPercent: false, FixedUnits: DecimalFromInt64(r2, sc).Rat()},
			{AccountID: "", IsPercent: true, Percent: big.NewRat(pct, 1)},
			{AccountID: "", IsPercent: false, FixedUnits: DecimalFromInt64(r3, sc).Rat()},
		}
		res1, err := ResolveEarmarksTwoStage(supplies, twoStageReqs, sc)
		if err != nil {
			t.Fatalf("ResolveEarmarksTwoStage error: %v", err)
		}
		res2, err := ResolveEarmarksTwoStage(supplies, twoStageReqs, sc)
		if err != nil || !reflect.DeepEqual(res1.EffectiveUnits, res2.EffectiveUnits) || res1.AnyScaled != res2.AnyScaled {
			t.Fatalf("ResolveEarmarksTwoStage is not deterministic")
		}
		sumAcc1 := res1.EffectiveUnits[0].Add(res1.EffectiveUnits[1]).Rescale(sc)
		sumAcc2 := res1.EffectiveUnits[2].Rescale(sc)
		sumPool := res1.EffectiveUnits[3].Add(res1.EffectiveUnits[4]).Rescale(sc)
		sumAll := ZeroDecimal(sc)
		for _, e := range res1.EffectiveUnits {
			if e.IsNeg() {
				t.Fatalf("negative 2-stage effective earmark: %s", e.String())
			}
			sumAll = sumAll.Add(e).Rescale(sc)
		}
		if sumAcc1.Cmp(acc1) > 0 {
			t.Fatalf("acc-1 double-counting violation: sum=%s > acc1=%s", sumAcc1.String(), acc1.String())
		}
		if sumAcc2.Cmp(acc2) > 0 {
			t.Fatalf("acc-2 double-counting violation: sum=%s > acc2=%s", sumAcc2.String(), acc2.String())
		}
		if sumPool.Cmp(res1.PoolRemainingUnits) > 0 {
			t.Fatalf("stage-2 pool violation: sumPool=%s > poolRem=%s", sumPool.String(), res1.PoolRemainingUnits.String())
		}
		if sumAll.Cmp(total) > 0 {
			t.Fatalf("global 2-stage double-counting violation: sumAll=%s > total=%s", sumAll.String(), total.String())
		}
		if !sumAll.Equal(res1.TotalEarmarkedUnits) {
			t.Fatalf("TotalEarmarkedUnits mismatch: sumAll=%s != %s", sumAll.String(), res1.TotalEarmarkedUnits.String())
		}
	})
}

func FuzzFormulaParserAndEvaluator(f *testing.F) {
	f.Add("110 - {age}")
	f.Add("max(({university} - {current_year}) / 18 * 100, 0)")
	f.Add("clamp(age * 1.5 + 10, 0, 100)")
	f.Add("2 ^ 10 - round(3.7) + floor(-2.1) + ceil(1.2)")
	f.Add("((((1+2)*3)/4)-5)")

	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	vars := map[string]*big.Rat{
		"age":        big.NewRat(35, 1),
		"university": big.NewRat(2040, 1),
	}

	f.Fuzz(func(t *testing.T, expr string) {
		r1, err1 := EvaluateFormulaRat(expr, vars, now)
		r2, err2 := EvaluateFormulaRat(expr, vars, now)
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("non-deterministic error for %q", expr)
		}
		if err1 == nil {
			if r1 == nil || r2 == nil || r1.Cmp(r2) != 0 {
				t.Fatalf("non-deterministic result for %q", expr)
			}
			if r1.Num().BitLen() > maxFormulaBitLen || r1.Denom().BitLen() > maxFormulaBitLen {
				t.Fatalf("formula exceeded bit length bound")
			}
		}
	})
}
