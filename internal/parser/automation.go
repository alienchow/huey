package parser

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.starlark.net/starlark"
)

const (
	DefaultHookMaxSteps uint64 = 500_000
	DefaultHookTimeout         = 1 * time.Second
	maxRegexPatternLen         = 2048
	maxRegexInputLen           = 64 * 1024
	maxCachedRegexes    int64  = 1024
)

var (
	compiledRegexCache sync.Map
	cachedRegexCount   atomic.Int64
)

// AutomationTxInput is the transaction snapshot passed to Starlark automation hooks as `tx`.
type AutomationTxInput struct {
	ID              string
	Event           string
	Date            string
	Payee           string
	Account         string
	Category        string
	Memo            string
	Amount          float64
	Cleared         string
	IsTransfer      bool
	PositionID      string
	AssetCode       string
	AssetKind       string
	QuantityScaled  int64
	UnitPriceMicros int64
}

// AutomationPatch holds optional field mutations returned by a Starlark automation hook.
type AutomationPatch struct {
	Payee    *string
	Category *string
	Memo     *string
	Cleared  *string
}

// IsEmpty returns true if the patch contains no field updates.
func (p *AutomationPatch) IsEmpty() bool {
	return p == nil || (p.Payee == nil && p.Category == nil && p.Memo == nil && p.Cleared == nil)
}

// ValidateAutomationScript checks that a Starlark automation hook script has valid syntax.
func ValidateAutomationScript(script string) error {
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("automation script cannot be empty")
	}
	opts := starlarkFileOptions()
	_, err := opts.Parse("hook.star", script, 0)
	if err != nil {
		return fmt.Errorf("starlark syntax error: %w", err)
	}
	return nil
}

func compileSafeRegexp(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > maxRegexPatternLen {
		return nil, fmt.Errorf("regex pattern exceeds max length (%d)", maxRegexPatternLen)
	}
	if cached, ok := compiledRegexCache.Load(pattern); ok {
		return cached.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	if cachedRegexCount.Load() < maxCachedRegexes {
		if _, loaded := compiledRegexCache.LoadOrStore(pattern, re); !loaded {
			cachedRegexCount.Add(1)
		}
	}
	return re, nil
}

func buildAutomationPredeclared() starlark.StringDict {
	return starlark.StringDict{
		"re_match": starlark.NewBuiltin("re_match", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var pattern, text string
			if err := starlark.UnpackPositionalArgs(fn.Name(), args, kwargs, 2, &pattern, &text); err != nil {
				return nil, err
			}
			if len(text) > maxRegexInputLen {
				return nil, fmt.Errorf("re_match input exceeds max length")
			}
			re, err := compileSafeRegexp(pattern)
			if err != nil {
				return nil, fmt.Errorf("re_match invalid pattern: %w", err)
			}
			return starlark.Bool(re.MatchString(text)), nil
		}),
		"re_search": starlark.NewBuiltin("re_search", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var pattern, text string
			if err := starlark.UnpackPositionalArgs(fn.Name(), args, kwargs, 2, &pattern, &text); err != nil {
				return nil, err
			}
			if len(text) > maxRegexInputLen {
				return nil, fmt.Errorf("re_search input exceeds max length")
			}
			re, err := compileSafeRegexp(pattern)
			if err != nil {
				return nil, fmt.Errorf("re_search invalid pattern: %w", err)
			}
			return starlark.Bool(re.MatchString(text)), nil
		}),
		"re_sub": starlark.NewBuiltin("re_sub", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var pattern, repl, text string
			if err := starlark.UnpackPositionalArgs(fn.Name(), args, kwargs, 3, &pattern, &repl, &text); err != nil {
				return nil, err
			}
			if len(text) > maxRegexInputLen {
				return nil, fmt.Errorf("re_sub input exceeds max length")
			}
			re, err := compileSafeRegexp(pattern)
			if err != nil {
				return nil, fmt.Errorf("re_sub invalid pattern: %w", err)
			}
			return starlark.String(re.ReplaceAllString(text, repl)), nil
		}),
		"re_findall": starlark.NewBuiltin("re_findall", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var pattern, text string
			if err := starlark.UnpackPositionalArgs(fn.Name(), args, kwargs, 2, &pattern, &text); err != nil {
				return nil, err
			}
			if len(text) > maxRegexInputLen {
				return nil, fmt.Errorf("re_findall input exceeds max length")
			}
			re, err := compileSafeRegexp(pattern)
			if err != nil {
				return nil, fmt.Errorf("re_findall invalid pattern: %w", err)
			}
			matches := re.FindAllString(text, 256)
			elems := make([]starlark.Value, len(matches))
			for i, m := range matches {
				elems[i] = starlark.String(m)
			}
			return starlark.NewList(elems), nil
		}),
	}
}

func normalizeClearedValue(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cleared", "c":
		return "Cleared", nil
	case "uncleared", "u", "open":
		return "Uncleared", nil
	case "reconciled", "r":
		return "Reconciled", nil
	default:
		return "", fmt.Errorf("invalid cleared value %q (expected Cleared, Uncleared, or Reconciled)", raw)
	}
}

// CompiledAutomationHook is a pre-parsed, pre-compiled Starlark hook program that can be
// safely executed concurrently across many goroutines (each Run creates its own starlark.Thread).
type CompiledAutomationHook struct {
	prog *starlark.Program
}

// CompileAutomationHook parses and compiles a Starlark automation script once for repeated concurrent execution.
func CompileAutomationHook(script string) (*CompiledAutomationHook, error) {
	if strings.TrimSpace(script) == "" {
		return nil, fmt.Errorf("automation script is empty")
	}
	opts := starlarkFileOptions()
	f, err := opts.Parse("hook.star", script, 0)
	if err != nil {
		return nil, formatStarlarkErr(err)
	}
	predeclared := buildAutomationPredeclared()
	prog, err := starlark.FileProgram(f, predeclared.Has)
	if err != nil {
		return nil, formatStarlarkErr(err)
	}
	return &CompiledAutomationHook{prog: prog}, nil
}

// Run executes the precompiled automation hook against a single transaction snapshot.
func (c *CompiledAutomationHook) Run(input AutomationTxInput, opts RunOptions) (*AutomationPatch, error) {
	if c == nil || c.prog == nil {
		return nil, fmt.Errorf("automation hook is not compiled")
	}
	if opts.MaxSteps == 0 {
		opts.MaxSteps = DefaultHookMaxSteps
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultHookTimeout
	}

	thread := &starlark.Thread{
		Name: "huey-starlark-automation",
		Load: func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
			return nil, fmt.Errorf("load(%q) is disabled in Huey automation sandbox", module)
		},
	}
	thread.SetMaxExecutionSteps(opts.MaxSteps)

	timer := time.AfterFunc(opts.Timeout, func() {
		thread.Cancel("automation hook execution timed out")
	})
	defer timer.Stop()

	predeclared := buildAutomationPredeclared()
	globals, err := c.prog.Init(thread, predeclared)
	if err != nil {
		return nil, formatStarlarkErr(err)
	}

	var fnVal starlark.Value
	for _, name := range []string{"handle", "on_transaction", "run"} {
		if v, ok := globals[name]; ok {
			fnVal = v
			break
		}
	}
	if fnVal == nil {
		return nil, fmt.Errorf("automation script must define function: def handle(tx):") //nolint:staticcheck // Python def syntax
	}
	fn, ok := fnVal.(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("hook entry point must be a callable function")
	}

	txDict := starlark.NewDict(15)
	_ = txDict.SetKey(starlark.String("id"), starlark.String(input.ID))
	_ = txDict.SetKey(starlark.String("event"), starlark.String(input.Event))
	_ = txDict.SetKey(starlark.String("date"), starlark.String(input.Date))
	_ = txDict.SetKey(starlark.String("payee"), starlark.String(input.Payee))
	_ = txDict.SetKey(starlark.String("account"), starlark.String(input.Account))
	_ = txDict.SetKey(starlark.String("category"), starlark.String(input.Category))
	_ = txDict.SetKey(starlark.String("memo"), starlark.String(input.Memo))
	_ = txDict.SetKey(starlark.String("amount"), starlark.Float(input.Amount))
	_ = txDict.SetKey(starlark.String("cleared"), starlark.String(input.Cleared))
	_ = txDict.SetKey(starlark.String("is_transfer"), starlark.Bool(input.IsTransfer))
	_ = txDict.SetKey(starlark.String("position_id"), starlark.String(input.PositionID))
	_ = txDict.SetKey(starlark.String("asset_code"), starlark.String(input.AssetCode))
	_ = txDict.SetKey(starlark.String("asset_kind"), starlark.String(input.AssetKind))
	_ = txDict.SetKey(starlark.String("quantity_scaled"), starlark.MakeInt64(input.QuantityScaled))
	_ = txDict.SetKey(starlark.String("unit_price_micros"), starlark.MakeInt64(input.UnitPriceMicros))
	txDict.Freeze()

	retVal, err := starlark.Call(thread, fn, starlark.Tuple{txDict}, nil)
	if err != nil {
		return nil, formatStarlarkErr(err)
	}
	if retVal == starlark.None {
		return nil, nil
	}

	retDict, ok := retVal.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("handle(tx) must return None or a dict, got %s", retVal.Type())
	}

	patch := &AutomationPatch{}
	for _, item := range retDict.Items() {
		kStr, ok := starlark.AsString(item[0])
		if !ok {
			return nil, fmt.Errorf("hook return dict keys must be strings, got %s", item[0].Type())
		}
		if item[1] == starlark.None {
			continue
		}
		vStr, ok := starlark.AsString(item[1])
		if !ok {
			return nil, fmt.Errorf("hook return field %q must be a string, got %s", kStr, item[1].Type())
		}
		key := strings.ToLower(strings.TrimSpace(kStr))
		switch key {
		case "payee":
			val := strings.TrimSpace(vStr)
			patch.Payee = &val
		case "category":
			val := strings.TrimSpace(vStr)
			patch.Category = &val
		case "memo":
			val := vStr
			patch.Memo = &val
		case "cleared":
			norm, err := normalizeClearedValue(vStr)
			if err != nil {
				return nil, err
			}
			patch.Cleared = &norm
		default:
			return nil, fmt.Errorf("unsupported hook return field %q (allowed: payee, category, memo, cleared)", kStr)
		}
	}

	if patch.IsEmpty() {
		return nil, nil
	}
	return patch, nil
}

// RunAutomationHook executes a sandboxed Starlark automation hook against a transaction snapshot.
// The script must define `def handle(tx):` (or `on_transaction(tx)` / `run(tx)`) and return
// `None` or a dict containing any of: "payee", "category", "memo", "cleared".
func RunAutomationHook(script string, input AutomationTxInput, opts RunOptions) (*AutomationPatch, error) {
	compiled, err := CompileAutomationHook(script)
	if err != nil {
		return nil, err
	}
	return compiled.Run(input, opts)
}
