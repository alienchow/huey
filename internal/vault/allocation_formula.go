package vault

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"
)

const (
	maxFormulaDepth  = 32
	maxFormulaLen    = 1024
	maxFormulaOps    = 512
	maxFormulaExpAbs = 20
	maxFormulaBitLen = 4096
)

type ratFormulaParser struct {
	src   string
	pos   int
	vars  map[string]*big.Rat
	depth int
	ops   int
}

// BuiltInFormulaVariables returns the dynamic built-in variables ({current_year}, {current_month}, {current_day})
// for the given timestamp (using time.Now() if now.IsZero()).
func BuiltInFormulaVariables(now time.Time) map[string]*big.Rat {
	if now.IsZero() {
		now = time.Now()
	}
	return map[string]*big.Rat{
		"current_year":  big.NewRat(int64(now.Year()), 1),
		"current_month": big.NewRat(int64(now.Month()), 1),
		"current_day":   big.NewRat(int64(now.Day()), 1),
	}
}

// EvaluateFormulaRat parses and evaluates a target allocation formula in exact math/big.Rat arithmetic
// with zero floating-point math and strict CPU/memory DoS bounds.
// Supports:
//   - Variables: {var_name} or bare var_name (case-insensitive), plus built-ins {current_year}, {current_month}, {current_day}
//   - Operators: +, -, *, /, ^ (bounded integer exponent), unary +/-, parentheses (...)
//   - Functions: min(...), max(...), clamp(x, lo, hi), abs(x), round(x), floor(x), ceil(x)
func EvaluateFormulaRat(formula string, userVars map[string]*big.Rat, now time.Time) (*big.Rat, error) {
	trimmed := strings.TrimSpace(formula)
	if trimmed == "" {
		return nil, fmt.Errorf("formula is empty")
	}
	if len(trimmed) > maxFormulaLen {
		return nil, fmt.Errorf("formula exceeds maximum length (%d)", maxFormulaLen)
	}

	vars := BuiltInFormulaVariables(now)
	for k, v := range userVars {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk == "" || v == nil {
			continue
		}
		if err := checkRatBounds(v); err != nil {
			return nil, fmt.Errorf("variable %q: %w", k, err)
		}
		vars[nk] = new(big.Rat).Set(v)
	}

	p := &ratFormulaParser{src: trimmed, vars: vars}
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	p.skipSpaces()
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("unexpected character %q at position %d", p.src[p.pos], p.pos)
	}
	if err := checkRatBounds(val); err != nil {
		return nil, err
	}
	return val, nil
}

// EvaluateFormulaDecimal evaluates formula using Decimal variables and returns the result rounded to targetScale.
func EvaluateFormulaDecimal(formula string, userVars map[string]Decimal, now time.Time, targetScale int) (Decimal, error) {
	ratVars := make(map[string]*big.Rat, len(userVars))
	for k, d := range userVars {
		ratVars[k] = d.Rat()
	}
	r, err := EvaluateFormulaRat(formula, ratVars, now)
	if err != nil {
		return Decimal{}, err
	}
	return DecimalFromRat(r, targetScale), nil
}

// EvaluateTargetFormula is the backwards-compatible wrapper evaluating a formula with {age} and returning
// basis points clamped to [0, 10000].
func EvaluateTargetFormula(formula string, age float64) (int64, error) {
	if math.IsNaN(age) || math.IsInf(age, 0) {
		return 0, fmt.Errorf("invalid age value")
	}
	ageDec, err := DecimalFromFloat64Trimmed(age, 6)
	if err != nil {
		return 0, fmt.Errorf("invalid age value")
	}
	r, err := EvaluateFormulaRat(formula, map[string]*big.Rat{"age": ageDec.Rat()}, time.Time{})
	if err != nil {
		return 0, err
	}
	bps := DecimalFromRat(r, 2).Int64AtScale(2)
	if bps < 0 {
		bps = 0
	} else if bps > 10000 {
		bps = 10000
	}
	return bps, nil
}

func checkRatBounds(r *big.Rat) error {
	if r == nil {
		return fmt.Errorf("nil rational value")
	}
	if r.Num().BitLen() > maxFormulaBitLen || r.Denom().BitLen() > maxFormulaBitLen {
		return fmt.Errorf("formula arithmetic exceeds maximum precision bounds")
	}
	return nil
}

func (p *ratFormulaParser) stepOp() error {
	p.ops++
	if p.ops > maxFormulaOps {
		return fmt.Errorf("formula exceeds maximum operation count (%d)", maxFormulaOps)
	}
	return nil
}

func (p *ratFormulaParser) skipSpaces() {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
			p.pos++
		} else {
			break
		}
	}
}

func (p *ratFormulaParser) enterDepth() error {
	p.depth++
	if p.depth > maxFormulaDepth {
		return fmt.Errorf("formula nesting exceeds maximum depth (%d)", maxFormulaDepth)
	}
	return nil
}

func (p *ratFormulaParser) leaveDepth() {
	p.depth--
}

// expr := term ( ('+' | '-') term )*
func (p *ratFormulaParser) parseExpr() (*big.Rat, error) {
	left, err := p.parseTerm()
	if err != nil {
		return nil, err
	}
	for {
		p.skipSpaces()
		if p.pos >= len(p.src) {
			break
		}
		op := p.src[p.pos]
		if op != '+' && op != '-' {
			break
		}
		if err := p.stepOp(); err != nil {
			return nil, err
		}
		p.pos++
		right, err := p.parseTerm()
		if err != nil {
			return nil, err
		}
		if op == '+' {
			left = new(big.Rat).Add(left, right)
		} else {
			left = new(big.Rat).Sub(left, right)
		}
		if err := checkRatBounds(left); err != nil {
			return nil, err
		}
	}
	return left, nil
}

// term := unary ( ('*' | '/') unary )*
func (p *ratFormulaParser) parseTerm() (*big.Rat, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		p.skipSpaces()
		if p.pos >= len(p.src) {
			break
		}
		op := p.src[p.pos]
		if op != '*' && op != '/' {
			break
		}
		if err := p.stepOp(); err != nil {
			return nil, err
		}
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		if op == '*' {
			left = new(big.Rat).Mul(left, right)
		} else {
			if right.Sign() == 0 {
				return nil, fmt.Errorf("division by zero in formula")
			}
			left = new(big.Rat).Quo(left, right)
		}
		if err := checkRatBounds(left); err != nil {
			return nil, err
		}
	}
	return left, nil
}

// unary := ('+' | '-') unary | power
func (p *ratFormulaParser) parseUnary() (*big.Rat, error) {
	p.skipSpaces()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("unexpected end of formula")
	}
	ch := p.src[p.pos]
	if ch == '+' || ch == '-' {
		if err := p.stepOp(); err != nil {
			return nil, err
		}
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		p.pos++
		val, err := p.parseUnary()
		p.leaveDepth()
		if err != nil {
			return nil, err
		}
		if ch == '-' {
			return new(big.Rat).Neg(val), nil
		}
		return val, nil
	}
	return p.parsePower()
}

// power := primary ( '^' unary )?   (binds tighter than unary '-', right-associative)
func (p *ratFormulaParser) parsePower() (*big.Rat, error) {
	base, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	p.skipSpaces()
	if p.pos < len(p.src) && p.src[p.pos] == '^' {
		if err := p.stepOp(); err != nil {
			return nil, err
		}
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		p.pos++
		exp, err := p.parseUnary()
		p.leaveDepth()
		if err != nil {
			return nil, err
		}
		return ratPowBounded(base, exp)
	}
	return base, nil
}

func ratPowBounded(base, exp *big.Rat) (*big.Rat, error) {
	if !exp.IsInt() {
		return nil, fmt.Errorf("exponent must be an integer")
	}
	eBig := exp.Num()
	if !eBig.IsInt64() {
		return nil, fmt.Errorf("exponent out of bounds [-%d, %d]", maxFormulaExpAbs, maxFormulaExpAbs)
	}
	e := eBig.Int64()
	if e < -maxFormulaExpAbs || e > maxFormulaExpAbs {
		return nil, fmt.Errorf("exponent %d out of bounds [-%d, %d]", e, maxFormulaExpAbs, maxFormulaExpAbs)
	}
	if e == 0 {
		return big.NewRat(1, 1), nil
	}
	if e < 0 {
		if base.Sign() == 0 {
			return nil, fmt.Errorf("zero cannot be raised to a negative power")
		}
		base = new(big.Rat).Inv(base)
		e = -e
	}
	res := big.NewRat(1, 1)
	cur := new(big.Rat).Set(base)
	for e > 0 {
		if e&1 == 1 {
			res.Mul(res, cur)
			if err := checkRatBounds(res); err != nil {
				return nil, err
			}
		}
		e >>= 1
		if e > 0 {
			cur.Mul(cur, cur)
			if err := checkRatBounds(cur); err != nil {
				return nil, err
			}
		}
	}
	return res, nil
}

// primary := number | '(' expr ')' | '{' ident '}' | ident [ '(' argList ')' ]
func (p *ratFormulaParser) parsePrimary() (*big.Rat, error) {
	p.skipSpaces()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("unexpected end of formula")
	}
	ch := p.src[p.pos]

	// Parenthesized expression
	if ch == '(' {
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		p.pos++
		val, err := p.parseExpr()
		if err != nil {
			p.leaveDepth()
			return nil, err
		}
		p.skipSpaces()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			p.leaveDepth()
			return nil, fmt.Errorf("missing closing parenthesis")
		}
		p.pos++
		p.leaveDepth()
		return val, nil
	}

	// Braced variable reference: {var_name}
	if ch == '{' {
		p.pos++
		p.skipSpaces()
		start := p.pos
		for p.pos < len(p.src) {
			c := p.src[p.pos]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
				p.pos++
			} else {
				break
			}
		}
		rawIdent := p.src[start:p.pos]
		p.skipSpaces()
		if p.pos >= len(p.src) || p.src[p.pos] != '}' {
			return nil, fmt.Errorf("missing closing '}' for variable %q", rawIdent)
		}
		p.pos++ // consume '}'
		if rawIdent == "" {
			return nil, fmt.Errorf("empty variable reference '{}'")
		}
		return p.lookupVar(rawIdent)
	}

	// Number literal (exact decimal parsed directly into big.Rat)
	if (ch >= '0' && ch <= '9') || ch == '.' {
		start := p.pos
		dots := 0
		for p.pos < len(p.src) {
			c := p.src[p.pos]
			if c >= '0' && c <= '9' {
				p.pos++
			} else if c == '.' {
				dots++
				if dots > 1 {
					return nil, fmt.Errorf("invalid number literal at position %d", start)
				}
				p.pos++
			} else {
				break
			}
		}
		token := p.src[start:p.pos]
		if token == "." {
			return nil, fmt.Errorf("invalid number literal %q", token)
		}
		r, ok := new(big.Rat).SetString(token)
		if !ok {
			return nil, fmt.Errorf("invalid number literal %q", token)
		}
		if err := checkRatBounds(r); err != nil {
			return nil, err
		}
		return r, nil
	}

	// Identifier (bare variable or function call)
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
		start := p.pos
		for p.pos < len(p.src) {
			c := p.src[p.pos]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
				p.pos++
			} else {
				break
			}
		}
		rawIdent := p.src[start:p.pos]
		ident := strings.ToLower(rawIdent)
		p.skipSpaces()
		if p.pos < len(p.src) && p.src[p.pos] == '(' {
			return p.parseFuncCall(ident)
		}
		return p.lookupVar(rawIdent)
	}

	return nil, fmt.Errorf("unexpected character %q at position %d", ch, p.pos)
}

func (p *ratFormulaParser) lookupVar(raw string) (*big.Rat, error) {
	key := strings.ToLower(strings.TrimSpace(raw))
	if val, ok := p.vars[key]; ok {
		return new(big.Rat).Set(val), nil
	}
	return nil, fmt.Errorf("unknown variable %q", raw)
}

func (p *ratFormulaParser) parseFuncCall(name string) (*big.Rat, error) {
	if err := p.stepOp(); err != nil {
		return nil, err
	}
	if err := p.enterDepth(); err != nil {
		return nil, err
	}
	defer p.leaveDepth()

	p.pos++ // consume '('
	var args []*big.Rat
	p.skipSpaces()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("unterminated function call %s(", name)
	}
	if p.src[p.pos] != ')' {
		for {
			arg, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			p.skipSpaces()
			if p.pos >= len(p.src) {
				return nil, fmt.Errorf("missing closing parenthesis in %s(...)", name)
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.src[p.pos] == ')' {
				break
			}
			return nil, fmt.Errorf("expected ',' or ')' in %s(...), got %q", name, p.src[p.pos])
		}
	}
	p.pos++ // consume ')'

	switch name {
	case "min":
		if len(args) < 2 {
			return nil, fmt.Errorf("min() requires at least 2 arguments")
		}
		best := args[0]
		for _, a := range args[1:] {
			if a.Cmp(best) < 0 {
				best = a
			}
		}
		return new(big.Rat).Set(best), nil
	case "max":
		if len(args) < 2 {
			return nil, fmt.Errorf("max() requires at least 2 arguments")
		}
		best := args[0]
		for _, a := range args[1:] {
			if a.Cmp(best) > 0 {
				best = a
			}
		}
		return new(big.Rat).Set(best), nil
	case "clamp":
		if len(args) != 3 {
			return nil, fmt.Errorf("clamp(x, lo, hi) requires exactly 3 arguments")
		}
		x, lo, hi := args[0], args[1], args[2]
		if lo.Cmp(hi) > 0 {
			return nil, fmt.Errorf("clamp() requires lo <= hi")
		}
		if x.Cmp(lo) < 0 {
			return new(big.Rat).Set(lo), nil
		}
		if x.Cmp(hi) > 0 {
			return new(big.Rat).Set(hi), nil
		}
		return new(big.Rat).Set(x), nil
	case "abs":
		if len(args) != 1 {
			return nil, fmt.Errorf("abs(x) requires exactly 1 argument")
		}
		return new(big.Rat).Abs(args[0]), nil
	case "round":
		if len(args) != 1 {
			return nil, fmt.Errorf("round(x) requires exactly 1 argument")
		}
		return DecimalFromRat(args[0], 0).Rat(), nil
	case "floor":
		if len(args) != 1 {
			return nil, fmt.Errorf("floor(x) requires exactly 1 argument")
		}
		return ratFloor(args[0]), nil
	case "ceil":
		if len(args) != 1 {
			return nil, fmt.Errorf("ceil(x) requires exactly 1 argument")
		}
		return ratCeil(args[0]), nil
	default:
		return nil, fmt.Errorf("unknown function %q (supported: min, max, clamp, abs, round, floor, ceil)", name)
	}
}

func ratFloor(r *big.Rat) *big.Rat {
	q, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if r.Sign() < 0 && rem.Sign() != 0 {
		q.Sub(q, big.NewInt(1))
	}
	return new(big.Rat).SetInt(q)
}

func ratCeil(r *big.Rat) *big.Rat {
	q, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if r.Sign() > 0 && rem.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	return new(big.Rat).SetInt(q)
}
