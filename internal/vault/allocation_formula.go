package vault

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

const maxFormulaDepth = 32

type formulaParser struct {
	src   string
	pos   int
	age   float64
	depth int
}

// EvaluateTargetFormula safely parses and evaluates a target allocation percentage formula
// (e.g. "110 - age", "age - 10", "min(40, age)", "clamp(110 - age, 20, 80)", "0")
// using a recursive-descent parser with zero dynamic code execution.
// Returns basis points clamped to [0, 10000] (0.00%..100.00%).
func EvaluateTargetFormula(formula string, age float64) (int64, error) {
	if math.IsNaN(age) || math.IsInf(age, 0) {
		return 0, fmt.Errorf("invalid age value")
	}
	trimmed := strings.TrimSpace(formula)
	if trimmed == "" {
		return 0, fmt.Errorf("formula is empty")
	}
	p := &formulaParser{src: trimmed, age: age}
	val, err := p.parseExpr()
	if err != nil {
		return 0, err
	}
	p.skipSpaces()
	if p.pos < len(p.src) {
		return 0, fmt.Errorf("unexpected character %q at position %d", p.src[p.pos], p.pos)
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, fmt.Errorf("formula evaluated to non-finite number")
	}
	bps := int64(math.Round(val * 100.0))
	if bps < 0 {
		bps = 0
	} else if bps > 10000 {
		bps = 10000
	}
	return bps, nil
}

func (p *formulaParser) skipSpaces() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *formulaParser) enterDepth() error {
	p.depth++
	if p.depth > maxFormulaDepth {
		return fmt.Errorf("formula nesting exceeds maximum depth (%d)", maxFormulaDepth)
	}
	return nil
}

func (p *formulaParser) leaveDepth() {
	p.depth--
}

// expr := term ( ('+' | '-') term )*
func (p *formulaParser) parseExpr() (float64, error) {
	left, err := p.parseTerm()
	if err != nil {
		return 0, err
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
		p.pos++
		right, err := p.parseTerm()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			left += right
		} else {
			left -= right
		}
		if math.IsNaN(left) || math.IsInf(left, 0) {
			return 0, fmt.Errorf("arithmetic overflow in formula")
		}
	}
	return left, nil
}

// term := unary ( ('*' | '/') unary )*
func (p *formulaParser) parseTerm() (float64, error) {
	left, err := p.parseUnary()
	if err != nil {
		return 0, err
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
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return 0, err
		}
		if op == '*' {
			left *= right
		} else {
			if right == 0 || math.Abs(right) < 1e-12 {
				return 0, fmt.Errorf("division by zero in formula")
			}
			left /= right
		}
		if math.IsNaN(left) || math.IsInf(left, 0) {
			return 0, fmt.Errorf("arithmetic overflow in formula")
		}
	}
	return left, nil
}

// unary := ('+' | '-') unary | primary
func (p *formulaParser) parseUnary() (float64, error) {
	p.skipSpaces()
	if p.pos >= len(p.src) {
		return 0, fmt.Errorf("unexpected end of formula")
	}
	ch := p.src[p.pos]
	if ch == '+' || ch == '-' {
		if err := p.enterDepth(); err != nil {
			return 0, err
		}
		p.pos++
		val, err := p.parseUnary()
		p.leaveDepth()
		if err != nil {
			return 0, err
		}
		if ch == '-' {
			return -val, nil
		}
		return val, nil
	}
	return p.parsePrimary()
}

// primary := number | '(' expr ')' | ident [ '(' argList ')' ]
func (p *formulaParser) parsePrimary() (float64, error) {
	p.skipSpaces()
	if p.pos >= len(p.src) {
		return 0, fmt.Errorf("unexpected end of formula")
	}
	ch := p.src[p.pos]

	// Parenthesized expression
	if ch == '(' {
		if err := p.enterDepth(); err != nil {
			return 0, err
		}
		p.pos++
		val, err := p.parseExpr()
		if err != nil {
			p.leaveDepth()
			return 0, err
		}
		p.skipSpaces()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			p.leaveDepth()
			return 0, fmt.Errorf("missing closing parenthesis")
		}
		p.pos++
		p.leaveDepth()
		return val, nil
	}

	// Number literal (digits and optional decimal point)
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
					return 0, fmt.Errorf("invalid number literal at position %d", start)
				}
				p.pos++
			} else {
				break
			}
		}
		token := p.src[start:p.pos]
		if token == "." {
			return 0, fmt.Errorf("invalid number literal %q", token)
		}
		num, err := strconv.ParseFloat(token, 64)
		if err != nil || math.IsNaN(num) || math.IsInf(num, 0) {
			return 0, fmt.Errorf("invalid number literal %q", token)
		}
		return num, nil
	}

	// Identifier (variable "age" or function "min", "max", "clamp")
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
		ident := strings.ToLower(p.src[start:p.pos])
		p.skipSpaces()
		if p.pos < len(p.src) && p.src[p.pos] == '(' {
			return p.parseFuncCall(ident)
		}
		if ident == "age" {
			return p.age, nil
		}
		return 0, fmt.Errorf("unknown identifier %q (supported variable: age)", p.src[start:p.pos])
	}

	return 0, fmt.Errorf("unexpected character %q at position %d", ch, p.pos)
}

func (p *formulaParser) parseFuncCall(name string) (float64, error) {
	if err := p.enterDepth(); err != nil {
		return 0, err
	}
	defer p.leaveDepth()

	// Consume '('
	p.pos++
	var args []float64
	p.skipSpaces()
	if p.pos >= len(p.src) {
		return 0, fmt.Errorf("unterminated function call %s(", name)
	}
	if p.src[p.pos] != ')' {
		for {
			arg, err := p.parseExpr()
			if err != nil {
				return 0, err
			}
			args = append(args, arg)
			p.skipSpaces()
			if p.pos >= len(p.src) {
				return 0, fmt.Errorf("missing closing parenthesis in %s(...)", name)
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.src[p.pos] == ')' {
				break
			}
			return 0, fmt.Errorf("expected ',' or ')' in %s(...), got %q", name, p.src[p.pos])
		}
	}
	p.pos++ // consume ')'

	switch name {
	case "min":
		if len(args) < 2 {
			return 0, fmt.Errorf("min() requires at least 2 arguments")
		}
		best := args[0]
		for _, a := range args[1:] {
			if a < best {
				best = a
			}
		}
		return best, nil
	case "max":
		if len(args) < 2 {
			return 0, fmt.Errorf("max() requires at least 2 arguments")
		}
		best := args[0]
		for _, a := range args[1:] {
			if a > best {
				best = a
			}
		}
		return best, nil
	case "clamp":
		if len(args) != 3 {
			return 0, fmt.Errorf("clamp(x, lo, hi) requires exactly 3 arguments")
		}
		x, lo, hi := args[0], args[1], args[2]
		if lo > hi {
			return 0, fmt.Errorf("clamp() requires lo <= hi")
		}
		if x < lo {
			return lo, nil
		}
		if x > hi {
			return hi, nil
		}
		return x, nil
	default:
		return 0, fmt.Errorf("unknown function %q (supported: min, max, clamp)", name)
	}
}
