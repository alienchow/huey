package vault

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

const (
	// MinDecimalScale is the minimum allowed base-10 scale (integer units).
	MinDecimalScale = 0
	// MaxDecimalScale is the maximum allowed base-10 scale (24 decimal places, covering BTC 8dp, ETH 18dp, and micro-cap tokens up to 24dp).
	MaxDecimalScale = 24
	// DefaultRateScale is the canonical decimal scale used when storing FX rates and prices with high precision.
	DefaultRateScale = 12
)

var (
	ErrInvalidDecimal  = errors.New("invalid decimal value")
	ErrScaleOutOfRange = errors.New("decimal scale out of range [0, 24]")
	ErrDivisionByZero  = errors.New("division by zero")
)

// pow10Table caches 10^0 .. 10^48 as *big.Int for zero-allocation scaling.
var pow10Table [MaxDecimalScale*2 + 1]*big.Int

func init() {
	ten := big.NewInt(10)
	pow10Table[0] = big.NewInt(1)
	for i := 1; i < len(pow10Table); i++ {
		pow10Table[i] = new(big.Int).Mul(pow10Table[i-1], ten)
	}
}

func pow10Big(n int) *big.Int {
	if n >= 0 && n < len(pow10Table) {
		return pow10Table[n]
	}
	if n < 0 {
		return big.NewInt(1)
	}
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

// Decimal represents an exact arbitrary-precision base-10 number as Int * 10^(-Scale),
// where Scale is in [0, 24]. Zero value is 0 with scale 0.
type Decimal struct {
	Int   *big.Int
	Scale int
}

// ZeroDecimal returns 0 at the given scale (clamped to [0, 24]).
func ZeroDecimal(scale int) Decimal {
	return Decimal{Int: big.NewInt(0), Scale: clampScale(scale)}
}

func clampScale(scale int) int {
	if scale < MinDecimalScale {
		return MinDecimalScale
	}
	if scale > MaxDecimalScale {
		return MaxDecimalScale
	}
	return scale
}

func (d Decimal) intVal() *big.Int {
	if d.Int == nil {
		return big.NewInt(0)
	}
	return d.Int
}

// Clone returns an independent copy of d.
func (d Decimal) Clone() Decimal {
	return Decimal{
		Int:   new(big.Int).Set(d.intVal()),
		Scale: clampScale(d.Scale),
	}
}

// DecimalFromInt64 constructs an exact Decimal from an int64 unscaled integer and scale.
func DecimalFromInt64(unscaled int64, scale int) Decimal {
	return Decimal{
		Int:   big.NewInt(unscaled),
		Scale: clampScale(scale),
	}
}

// DecimalFromIntScale parses an unscaled base-10 integer string and scale (as stored in SQLite TEXT+INTEGER columns).
func DecimalFromIntScale(intStr string, scale int) (Decimal, error) {
	if scale < MinDecimalScale || scale > MaxDecimalScale {
		return Decimal{}, fmt.Errorf("%w: %d", ErrScaleOutOfRange, scale)
	}
	s := strings.TrimSpace(intStr)
	if s == "" {
		return Decimal{Int: big.NewInt(0), Scale: scale}, nil
	}
	bi, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return Decimal{}, fmt.Errorf("%w: %q", ErrInvalidDecimal, intStr)
	}
	return Decimal{Int: bi, Scale: scale}, nil
}

// MustDecimalFromDB parses SQLite TEXT+INTEGER columns, returning 0 on empty/malformed values.
func MustDecimalFromDB(intStr string, scale int) Decimal {
	d, err := DecimalFromIntScale(intStr, clampScale(scale))
	if err != nil {
		return ZeroDecimal(clampScale(scale))
	}
	return d
}

// DecimalFromFloat64 converts a finite float64 to an exact Decimal rounded to scale.
// Rejects NaN and Inf.
func DecimalFromFloat64(f float64, scale int) (Decimal, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return Decimal{}, fmt.Errorf("%w: non-finite float", ErrInvalidDecimal)
	}
	if scale < MinDecimalScale || scale > MaxDecimalScale {
		return Decimal{}, fmt.Errorf("%w: %d", ErrScaleOutOfRange, scale)
	}
	// Format via strconv.FormatFloat('f', -1, 64) to get shortest exact decimal representation,
	// then parse as big.Rat and round to target scale.
	s := strconv.FormatFloat(f, 'f', -1, 64)
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return Decimal{}, fmt.Errorf("%w: %v", ErrInvalidDecimal, f)
	}
	return DecimalFromRat(r, scale), nil
}

// DecimalFromFloat64Trimmed converts a finite float64 to a trimmed Decimal with up to maxScale decimals.
func DecimalFromFloat64Trimmed(f float64, maxScale int) (Decimal, error) {
	d, err := DecimalFromFloat64(f, clampScale(maxScale))
	if err != nil {
		return Decimal{}, err
	}
	return d.Normalize(), nil
}

// ParseDecimal parses a base-10 decimal string (e.g. "-1234.567890123456789012", "0.00000001", "100").
// Rejects NaN, Inf, empty strings, invalid characters, and strings with more than MaxDecimalScale (24) fractional digits.
func ParseDecimal(raw string) (Decimal, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Decimal{}, fmt.Errorf("%w: empty string", ErrInvalidDecimal)
	}
	lower := strings.ToLower(s)
	if lower == "nan" || lower == "inf" || lower == "+inf" || lower == "-inf" || lower == "infinity" || lower == "+infinity" || lower == "-infinity" {
		return Decimal{}, fmt.Errorf("%w: %q", ErrInvalidDecimal, raw)
	}

	neg := false
	switch s[0] {
	case '+':
		s = s[1:]
	case '-':
		neg = true
		s = s[1:]
	}
	if s == "" {
		return Decimal{}, fmt.Errorf("%w: %q", ErrInvalidDecimal, raw)
	}

	// Reject scientific notation or unexpected characters; allow only digits and at most one '.'.
	dotIdx := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '.' {
			if dotIdx >= 0 {
				return Decimal{}, fmt.Errorf("%w: multiple decimal points in %q", ErrInvalidDecimal, raw)
			}
			dotIdx = i
		} else if c < '0' || c > '9' {
			return Decimal{}, fmt.Errorf("%w: unexpected character %q in %q", ErrInvalidDecimal, c, raw)
		}
	}

	var intPart, fracPart string
	if dotIdx < 0 {
		intPart = s
	} else {
		intPart = s[:dotIdx]
		fracPart = s[dotIdx+1:]
	}
	if intPart == "" && fracPart == "" {
		return Decimal{}, fmt.Errorf("%w: %q", ErrInvalidDecimal, raw)
	}
	if len(fracPart) > MaxDecimalScale {
		return Decimal{}, fmt.Errorf("%w: exceeds %d decimal places in %q", ErrScaleOutOfRange, MaxDecimalScale, raw)
	}
	if len(intPart)+len(fracPart) > 128 {
		return Decimal{}, fmt.Errorf("%w: exceeds maximum digit length (128)", ErrInvalidDecimal)
	}

	combined := intPart + fracPart
	bi, ok := new(big.Int).SetString(combined, 10)
	if !ok {
		return Decimal{}, fmt.Errorf("%w: %q", ErrInvalidDecimal, raw)
	}
	if neg && bi.Sign() != 0 {
		bi.Neg(bi)
	}
	return Decimal{Int: bi, Scale: len(fracPart)}, nil
}

// ParseDecimalAtScale parses raw and rescales to targetScale (rounding half-away-from-zero if needed).
func ParseDecimalAtScale(raw string, targetScale int) (Decimal, error) {
	if targetScale < MinDecimalScale || targetScale > MaxDecimalScale {
		return Decimal{}, fmt.Errorf("%w: %d", ErrScaleOutOfRange, targetScale)
	}
	d, err := ParseDecimal(raw)
	if err != nil {
		return Decimal{}, err
	}
	return d.Rescale(targetScale), nil
}

// DecimalFromRat converts an exact *big.Rat to Decimal at targetScale using round-half-away-from-zero.
func DecimalFromRat(r *big.Rat, targetScale int) Decimal {
	sc := clampScale(targetScale)
	if r == nil || r.Sign() == 0 {
		return ZeroDecimal(sc)
	}
	// Multiply numerator by 10^sc, then divide by denominator with half-away-from-zero rounding.
	neg := r.Sign() < 0
	num := new(big.Int).Abs(r.Num())
	den := new(big.Int).Set(r.Denom())
	if sc > 0 {
		num.Mul(num, pow10Big(sc))
	}
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	// Round half away from zero: if 2*rem >= den, increment q.
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg && q.Sign() != 0 {
		q.Neg(q)
	}
	return Decimal{Int: q, Scale: sc}
}

// Rat returns the exact rational representation of d.
func (d Decimal) Rat() *big.Rat {
	iv := d.intVal()
	if iv.Sign() == 0 {
		return new(big.Rat)
	}
	return new(big.Rat).SetFrac(new(big.Int).Set(iv), new(big.Int).Set(pow10Big(clampScale(d.Scale))))
}

// IntString returns the canonical base-10 integer string for SQLite storage.
func (d Decimal) IntString() string {
	return d.intVal().String()
}

// ScaleInt returns the scale clamped to [0, 24].
func (d Decimal) ScaleInt() int {
	return clampScale(d.Scale)
}

// Sign returns -1, 0, or +1.
func (d Decimal) Sign() int {
	return d.intVal().Sign()
}

// IsZero reports whether d == 0.
func (d Decimal) IsZero() bool {
	return d.intVal().Sign() == 0
}

// IsNeg reports whether d < 0.
func (d Decimal) IsNeg() bool {
	return d.intVal().Sign() < 0
}

// IsPos reports whether d > 0.
func (d Decimal) IsPos() bool {
	return d.intVal().Sign() > 0
}

// Abs returns |d|.
func (d Decimal) Abs() Decimal {
	return Decimal{
		Int:   new(big.Int).Abs(d.intVal()),
		Scale: clampScale(d.Scale),
	}
}

// Neg returns -d.
func (d Decimal) Neg() Decimal {
	iv := d.intVal()
	if iv.Sign() == 0 {
		return ZeroDecimal(d.Scale)
	}
	return Decimal{
		Int:   new(big.Int).Neg(iv),
		Scale: clampScale(d.Scale),
	}
}

// Normalize strips trailing fractional zeros (e.g. 1.500 -> 1.5, 0.00 -> 0).
func (d Decimal) Normalize() Decimal {
	iv := new(big.Int).Set(d.intVal())
	sc := clampScale(d.Scale)
	if iv.Sign() == 0 {
		return Decimal{Int: big.NewInt(0), Scale: 0}
	}
	ten := big.NewInt(10)
	rem := new(big.Int)
	for sc > 0 {
		q, _ := new(big.Int).QuoRem(iv, ten, rem)
		if rem.Sign() != 0 {
			break
		}
		iv = q
		sc--
	}
	return Decimal{Int: iv, Scale: sc}
}

// Rescale returns d represented at targetScale (clamped to [0, 24]), rounding half-away-from-zero when reducing scale.
func (d Decimal) Rescale(targetScale int) Decimal {
	sc := clampScale(targetScale)
	cur := clampScale(d.Scale)
	iv := d.intVal()
	if cur == sc {
		return Decimal{Int: new(big.Int).Set(iv), Scale: sc}
	}
	if iv.Sign() == 0 {
		return ZeroDecimal(sc)
	}
	if sc > cur {
		scaled := new(big.Int).Mul(iv, pow10Big(sc-cur))
		return Decimal{Int: scaled, Scale: sc}
	}
	// Reducing scale: round half-away-from-zero.
	neg := iv.Sign() < 0
	abs := new(big.Int).Abs(iv)
	div := pow10Big(cur - sc)
	q, rem := new(big.Int).QuoRem(abs, div, new(big.Int))
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(div) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg && q.Sign() != 0 {
		q.Neg(q)
	}
	return Decimal{Int: q, Scale: sc}
}

// alignPair scales two Decimals to the common scale max(a.Scale, b.Scale).
func alignPair(a, b Decimal) (*big.Int, *big.Int, int) {
	sa := clampScale(a.Scale)
	sb := clampScale(b.Scale)
	ai := a.intVal()
	bi := b.intVal()
	if sa == sb {
		return ai, bi, sa
	}
	if sa < sb {
		return new(big.Int).Mul(ai, pow10Big(sb-sa)), bi, sb
	}
	return ai, new(big.Int).Mul(bi, pow10Big(sa-sb)), sa
}

// Cmp compares d and other: returns -1 if d < other, 0 if d == other, +1 if d > other.
func (d Decimal) Cmp(other Decimal) int {
	ai, bi, _ := alignPair(d, other)
	return ai.Cmp(bi)
}

// Equal reports whether d and other represent the same numerical value.
func (d Decimal) Equal(other Decimal) bool {
	return d.Cmp(other) == 0
}

// Add returns the exact sum d + other at scale max(d.Scale, other.Scale).
func (d Decimal) Add(other Decimal) Decimal {
	ai, bi, sc := alignPair(d, other)
	return Decimal{
		Int:   new(big.Int).Add(ai, bi),
		Scale: sc,
	}
}

// Sub returns the exact difference d - other at scale max(d.Scale, other.Scale).
func (d Decimal) Sub(other Decimal) Decimal {
	ai, bi, sc := alignPair(d, other)
	return Decimal{
		Int:   new(big.Int).Sub(ai, bi),
		Scale: sc,
	}
}

// Mul returns d * other. If d.Scale + other.Scale <= 24, the result is exact;
// otherwise it is rounded half-away-from-zero to MaxDecimalScale (24).
func (d Decimal) Mul(other Decimal) Decimal {
	prod := new(big.Int).Mul(d.intVal(), other.intVal())
	totalScale := clampScale(d.Scale) + clampScale(other.Scale)
	if totalScale <= MaxDecimalScale {
		return Decimal{Int: prod, Scale: totalScale}
	}
	// Round down to MaxDecimalScale.
	excess := totalScale - MaxDecimalScale
	neg := prod.Sign() < 0
	abs := new(big.Int).Abs(prod)
	div := pow10Big(excess)
	q, rem := new(big.Int).QuoRem(abs, div, new(big.Int))
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(div) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg && q.Sign() != 0 {
		q.Neg(q)
	}
	return Decimal{Int: q, Scale: MaxDecimalScale}
}

// Div returns d / other rounded half-away-from-zero to targetScale.
func (d Decimal) Div(other Decimal, targetScale int) (Decimal, error) {
	if other.IsZero() {
		return Decimal{}, ErrDivisionByZero
	}
	if targetScale < MinDecimalScale || targetScale > MaxDecimalScale {
		return Decimal{}, fmt.Errorf("%w: %d", ErrScaleOutOfRange, targetScale)
	}
	q := new(big.Rat).Quo(d.Rat(), other.Rat())
	return DecimalFromRat(q, targetScale), nil
}

// Int64AtScale rescales d to targetScale and returns the unscaled int64 (clamped on overflow).
// Used solely for backwards-compatible legacy int64 JSON fields.
func (d Decimal) Int64AtScale(targetScale int) int64 {
	r := d.Rescale(targetScale)
	if r.Int.IsInt64() {
		return r.Int.Int64()
	}
	if r.Int.Sign() < 0 {
		return math.MinInt64
	}
	return math.MaxInt64
}

// Float64 returns the nearest float64 approximation of d.
func (d Decimal) Float64() float64 {
	if d.IsZero() {
		return 0
	}
	f, _ := d.Rat().Float64()
	return f
}

// String formats d with exactly d.Scale fractional digits (e.g. "-0.05", "100.00", "42").
func (d Decimal) String() string {
	iv := d.intVal()
	sc := clampScale(d.Scale)
	if sc == 0 {
		return iv.String()
	}
	neg := iv.Sign() < 0
	digits := new(big.Int).Abs(iv).String()
	if len(digits) <= sc {
		digits = strings.Repeat("0", sc-len(digits)+1) + digits
	}
	split := len(digits) - sc
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	b.WriteString(digits[:split])
	b.WriteByte('.')
	b.WriteString(digits[split:])
	return b.String()
}

// TrimString formats d with trailing fractional zeros removed (e.g. "1.500" -> "1.5", "10.00" -> "10").
func (d Decimal) TrimString() string {
	return d.Normalize().String()
}

// LargestRemainderAllocateRat distributes total (at targetScale) proportionally according to non-negative weights
// using Hamilton's largest-remainder method in exact math/big.Rat arithmetic.
// Invariant: sum(result) == DecimalFromRat(total, targetScale) exactly, every result >= 0 when total >= 0.
func LargestRemainderAllocateRat(total *big.Rat, weights []*big.Rat, targetScale int) ([]Decimal, error) {
	sc := clampScale(targetScale)
	n := len(weights)
	out := make([]Decimal, n)
	if n == 0 {
		return out, nil
	}
	for i := range out {
		out[i] = ZeroDecimal(sc)
	}
	if total == nil || total.Sign() == 0 {
		return out, nil
	}

	weightSum := new(big.Rat)
	for _, w := range weights {
		if w == nil {
			continue
		}
		if w.Sign() < 0 {
			return nil, fmt.Errorf("negative weight in largest-remainder allocation")
		}
		weightSum.Add(weightSum, w)
	}
	if weightSum.Sign() == 0 {
		return out, nil
	}

	totalDec := DecimalFromRat(total, sc)
	neg := totalDec.IsNeg()
	totalUnits := new(big.Int).Abs(totalDec.Int)

	type item struct {
		idx int
		flo *big.Int
		rem *big.Rat
	}
	items := make([]item, n)
	allocated := new(big.Int)
	totalUnitsRat := new(big.Rat).SetInt(totalUnits)

	for i, w := range weights {
		if w == nil || w.Sign() == 0 {
			items[i] = item{idx: i, flo: big.NewInt(0), rem: new(big.Rat)}
			continue
		}
		// exactShare = totalUnits * (w / weightSum)
		exactShare := new(big.Rat).Mul(totalUnitsRat, w)
		exactShare.Quo(exactShare, weightSum)
		// floor = num / denom (non-negative)
		flo := new(big.Int).Quo(exactShare.Num(), exactShare.Denom())
		rem := new(big.Rat).Sub(exactShare, new(big.Rat).SetInt(flo))
		items[i] = item{idx: i, flo: flo, rem: rem}
		allocated.Add(allocated, flo)
	}

	leftover := new(big.Int).Sub(totalUnits, allocated)
	if leftover.Sign() > 0 {
		// Sort indices by largest remainder descending, tie-break by original index ascending (deterministic).
		order := make([]int, n)
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool {
			cmp := items[order[a]].rem.Cmp(items[order[b]].rem)
			if cmp != 0 {
				return cmp > 0
			}
			return order[a] < order[b]
		})
		one := big.NewInt(1)
		// leftover is strictly < n because each remainder is < 1.
		for k := 0; leftover.Sign() > 0 && k < len(order); k++ {
			idx := order[k]
			items[idx].flo.Add(items[idx].flo, one)
			leftover.Sub(leftover, one)
		}
	}

	for _, it := range items {
		val := it.flo
		if neg && val.Sign() != 0 {
			val = new(big.Int).Neg(val)
		}
		out[it.idx] = Decimal{Int: val, Scale: sc}
	}
	return out, nil
}

// LargestRemainderAllocate distributes total Decimal proportionally according to non-negative weights.
func LargestRemainderAllocate(total Decimal, weights []*big.Rat, targetScale int) ([]Decimal, error) {
	return LargestRemainderAllocateRat(total.Rat(), weights, targetScale)
}

// ConvertDecimalWithFX converts amount using fxRate (both exact Decimals) into targetScale.
func ConvertDecimalWithFX(amount, fxRate Decimal, targetScale int) Decimal {
	if amount.IsZero() || fxRate.IsZero() {
		return ZeroDecimal(targetScale)
	}
	prod := new(big.Rat).Mul(amount.Rat(), fxRate.Rat())
	return DecimalFromRat(prod, targetScale)
}

// SplitDecimalWithFX converts split amounts using fxRate into targetScale while guaranteeing
// sum(subBase) == parentBase via largest-remainder reconciliation.
func SplitDecimalWithFX(parentAmt Decimal, subAmts []Decimal, fxRate Decimal, targetScale int) []Decimal {
	sc := clampScale(targetScale)
	n := len(subAmts)
	out := make([]Decimal, n)
	if n == 0 {
		return out
	}
	parentBase := ConvertDecimalWithFX(parentAmt, fxRate, sc)
	sumSub := ZeroDecimal(sc)
	for i, s := range subAmts {
		out[i] = ConvertDecimalWithFX(s, fxRate, sc)
		sumSub = sumSub.Add(out[i])
	}
	diff := parentBase.Sub(sumSub)
	if !diff.IsZero() {
		// Reconcile rounding residue onto the largest-magnitude split line for determinism.
		bestIdx := 0
		bestAbs := out[0].Abs()
		for i := 1; i < n; i++ {
			if a := out[i].Abs(); a.Cmp(bestAbs) > 0 {
				bestAbs = a
				bestIdx = i
			}
		}
		out[bestIdx] = out[bestIdx].Add(diff).Rescale(sc)
	}
	return out
}
