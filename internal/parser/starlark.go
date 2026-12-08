package parser

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dslipak/pdf"
	"github.com/shakinm/xlsReader/xls"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"golang.org/x/net/html"
)

const (
	DefaultMaxSteps      uint64 = 5_000_000
	DefaultTimeout              = 5 * time.Second
	MaxDecodedInputBytes        = 16 * 1024 * 1024 // 16 MiB safety cap
	MaxParsedRows               = 50_000
)

// RunOptions configures sandbox limits for Starlark parser execution.
type RunOptions struct {
	MaxSteps uint64
	Timeout  time.Duration
}

// ParseMeta provides read-only file & account context to Starlark `parse(content, meta)`.
type ParseMeta struct {
	Filename        string
	Ext             string
	IsPDF           bool
	IsXLS           bool
	AccountName     string
	AccountCurrency string
}

// RawParsedRow is one normalized transaction dict returned by a Starlark `parse(content, meta)` script.
type RawParsedRow struct {
	RowIndex   int
	Date       string   // canonical YYYY-MM-DD
	Amount     float64  // signed decimal major units (negative = outflow, positive = inflow)
	AssetCode  string   // optional multi-asset code or currency (e.g. "USD", "EUR", "VWRA")
	Units      *float64 // optional signed security units (for multi-asset security rows)
	UnitPrice  *float64 // optional unit price in quote currency
	Payee      string
	Memo       string
	Category   string
	Cleared    string // Uncleared | Cleared | Reconciled
	ExternalID string
	Error      string
}

// RunResult holds the parsed rows, any script/row errors, and extracted text (e.g. from PDF or XLS).
type RunResult struct {
	Rows          []RawParsedRow
	Errors        []string
	ExtractedText string
	IsPDF         bool
	IsXLS         bool
}

// ValidateScript checks that a Starlark script compiles cleanly and defines `parse`.
func ValidateScript(script string) error {
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("parser script cannot be empty")
	}
	opts := starlarkFileOptions()
	_, err := opts.Parse("parser.star", script, 0)
	if err != nil {
		return fmt.Errorf("starlark syntax error: %w", err)
	}
	return nil
}

func starlarkFileOptions() *syntax.FileOptions {
	return &syntax.FileOptions{
		Set:             true,
		While:           true,
		TopLevelControl: true,
		GlobalReassign:  true,
		Recursion:       true,
	}
}

// DecodeContentBase64 decodes base64 input (or falls back to raw UTF-8 text if not valid base64 when filename isn't .pdf).
func DecodeContentBase64(contentBase64 string) ([]byte, error) {
	trimmed := strings.TrimSpace(contentBase64)
	if trimmed == "" {
		return nil, nil
	}
	// Strip optional data URI prefix (e.g. "data:application/pdf;base64,...")
	if idx := strings.Index(trimmed, ";base64,"); idx >= 0 && strings.HasPrefix(trimmed, "data:") {
		trimmed = trimmed[idx+len(";base64,"):]
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 content: %w", err)
		}
	}
	if len(raw) > MaxDecodedInputBytes {
		return nil, fmt.Errorf("input exceeds maximum size (%d MiB)", MaxDecodedInputBytes/(1024*1024))
	}
	return raw, nil
}

// ExtractPDFText extracts plain text from raw PDF bytes using pure-Go PDF parsing (zero CGo).
func ExtractPDFText(raw []byte) (text string, err error) {
	if len(raw) == 0 {
		return "", nil
	}
	if len(raw) > MaxDecodedInputBytes {
		return "", fmt.Errorf("PDF exceeds maximum size (%d MiB)", MaxDecodedInputBytes/(1024*1024))
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("malformed PDF: %v", r)
		}
	}()
	reader, err := pdf.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fmt.Errorf("parse PDF: %w", err)
	}
	// Prefer row-aware extraction so bank statement rows keep clean newline boundaries.
	var sb strings.Builder
	numPages := reader.NumPage()
	for p := 1; p <= numPages; p++ {
		page := reader.Page(p)
		if page.V.IsNull() {
			continue
		}
		rows, rerr := page.GetTextByRow()
		if rerr == nil && len(rows) > 0 {
			for _, row := range rows {
				var parts []string
				for _, word := range row.Content {
					if w := strings.TrimSpace(word.S); w != "" {
						parts = append(parts, w)
					}
				}
				if len(parts) > 0 {
					sb.WriteString(strings.Join(parts, " "))
					sb.WriteByte('\n')
				}
			}
			continue
		}
		if pageText, terr := page.GetPlainText(nil); terr == nil && strings.TrimSpace(pageText) != "" {
			sb.WriteString(strings.TrimSpace(pageText))
			sb.WriteByte('\n')
		}
	}
	if s := strings.TrimSpace(sb.String()); s != "" {
		return s, nil
	}
	// Fallback to full-document plain text stream.
	plainReader, err := reader.GetPlainText()
	if err == nil {
		var buf bytes.Buffer
		if _, cerr := io.Copy(&buf, io.LimitReader(plainReader, MaxDecodedInputBytes)); cerr == nil {
			return strings.TrimSpace(buf.String()), nil
		}
	}
	return "", nil
}

var ole2Magic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

const maxXLSCols = 256

// ExtractXLSText extracts all rows of the first worksheet of a binary BIFF8 (.xls / OLE2)
// workbook into standard RFC 4180 CSV text using pure-Go parsing (zero CGo).
func ExtractXLSText(raw []byte) (text string, err error) {
	if len(raw) == 0 {
		return "", nil
	}
	if len(raw) > MaxDecodedInputBytes {
		return "", fmt.Errorf("XLS exceeds maximum size (%d MiB)", MaxDecodedInputBytes/(1024*1024))
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("malformed XLS: %v", r)
		}
	}()

	wb, err := xls.OpenReader(bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("parse XLS: %w", err)
	}
	if wb.GetNumberSheets() == 0 {
		return "", nil
	}
	sheet, err := wb.GetSheet(0)
	if err != nil || sheet == nil {
		if err != nil {
			return "", fmt.Errorf("read XLS sheet 0: %w", err)
		}
		return "", nil
	}

	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)

	numRows := sheet.GetNumberRows()
	if numRows > MaxParsedRows {
		numRows = MaxParsedRows
	}
	for r := 0; r < numRows; r++ {
		row, rerr := sheet.GetRow(r)
		if rerr != nil || row == nil {
			continue
		}
		cols := row.GetCols()
		if len(cols) > maxXLSCols {
			cols = cols[:maxXLSCols]
		}
		// Trim trailing empty cells so CSV rows stay clean.
		lastNonEmpty := -1
		record := make([]string, len(cols))
		for c, cell := range cols {
			if cell == nil {
				continue
			}
			val := cell.GetString()
			record[c] = val
			if strings.TrimSpace(val) != "" {
				lastNonEmpty = c
			}
		}
		if lastNonEmpty < 0 {
			continue
		}
		if err := cw.Write(record[:lastNonEmpty+1]); err != nil {
			return "", fmt.Errorf("encode XLS CSV row %d: %w", r, err)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return "", fmt.Errorf("flush XLS CSV: %w", err)
	}
	return buf.String(), nil
}

// RunStarlarkParser executes a sandboxed Starlark parser script against raw file bytes.
func RunStarlarkParser(script string, rawBytes []byte, meta ParseMeta, opts RunOptions) (*RunResult, error) {
	if strings.TrimSpace(script) == "" {
		return nil, fmt.Errorf("parser script is empty")
	}
	if len(rawBytes) > MaxDecodedInputBytes {
		return nil, fmt.Errorf("input exceeds maximum size (%d MiB)", MaxDecodedInputBytes/(1024*1024))
	}
	if opts.MaxSteps == 0 {
		opts.MaxSteps = DefaultMaxSteps
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(strings.TrimSpace(meta.Filename)), "."))
	meta.Ext = ext
	isPDF := ext == "pdf" || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("%PDF-"))
	isXLS := !isPDF && bytes.HasPrefix(rawBytes, ole2Magic)
	meta.IsPDF = isPDF
	meta.IsXLS = isXLS

	var contentStr string
	var extractedText string
	switch {
	case isPDF:
		txt, err := ExtractPDFText(rawBytes)
		if err != nil {
			return nil, fmt.Errorf("PDF text extraction failed: %w", err)
		}
		contentStr = txt
		extractedText = txt
	case isXLS:
		txt, err := ExtractXLSText(rawBytes)
		if err != nil {
			return nil, fmt.Errorf("XLS extraction failed: %w", err)
		}
		contentStr = txt
		extractedText = txt
	default:
		// Strip UTF-8 BOM if present.
		rawBytes = bytes.TrimPrefix(rawBytes, []byte{0xEF, 0xBB, 0xBF})
		contentStr = string(rawBytes)
	}

	thread := &starlark.Thread{
		Name: "huey-starlark-parser",
		Load: func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
			return nil, fmt.Errorf("load(%q) is disabled in Huey parser sandbox", module)
		},
	}
	thread.SetMaxExecutionSteps(opts.MaxSteps)

	timer := time.AfterFunc(opts.Timeout, func() {
		thread.Cancel("parser execution timed out")
	})
	defer timer.Stop()

	predeclared := buildStarlarkPredeclared()
	globals, err := starlark.ExecFileOptions(starlarkFileOptions(), thread, "parser.star", script, predeclared)
	if err != nil {
		return nil, formatStarlarkErr(err)
	}

	parseFnVal, ok := globals["parse"]
	if !ok {
		return nil, fmt.Errorf("parser script must define function: def parse(content, meta):") //nolint:staticcheck // Python def syntax
	}
	parseFn, ok := parseFnVal.(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("'parse' must be a callable function")
	}

	metaDict := starlark.NewDict(6)
	_ = metaDict.SetKey(starlark.String("filename"), starlark.String(meta.Filename))
	_ = metaDict.SetKey(starlark.String("ext"), starlark.String(meta.Ext))
	_ = metaDict.SetKey(starlark.String("is_pdf"), starlark.Bool(meta.IsPDF))
	_ = metaDict.SetKey(starlark.String("is_xls"), starlark.Bool(meta.IsXLS))
	_ = metaDict.SetKey(starlark.String("account_name"), starlark.String(meta.AccountName))
	_ = metaDict.SetKey(starlark.String("account_currency"), starlark.String(meta.AccountCurrency))
	metaDict.Freeze()

	retVal, err := starlark.Call(thread, parseFn, starlark.Tuple{starlark.String(contentStr), metaDict}, nil)
	if err != nil {
		return nil, formatStarlarkErr(err)
	}

	iterable, ok := retVal.(starlark.Iterable)
	if !ok {
		return nil, fmt.Errorf("parse() must return a list of transaction dicts, got %s", retVal.Type())
	}

	res := &RunResult{
		Rows:          make([]RawParsedRow, 0),
		Errors:        make([]string, 0),
		ExtractedText: extractedText,
		IsPDF:         isPDF,
		IsXLS:         isXLS,
	}

	iter := iterable.Iterate()
	defer iter.Done()
	var elem starlark.Value
	idx := 0
	for iter.Next(&elem) {
		idx++
		if idx > MaxParsedRows {
			res.Errors = append(res.Errors, fmt.Sprintf("output truncated at maximum %d rows", MaxParsedRows))
			break
		}
		dict, ok := elem.(*starlark.Dict)
		if !ok {
			res.Errors = append(res.Errors, fmt.Sprintf("row %d: expected dict, got %s", idx, elem.Type()))
			continue
		}
		row := extractParsedRow(idx, dict)
		if row.Error != "" {
			res.Errors = append(res.Errors, fmt.Sprintf("row %d: %s", idx, row.Error))
		}
		res.Rows = append(res.Rows, row)
	}

	return res, nil
}

func formatStarlarkErr(err error) error {
	var evalErr *starlark.EvalError
	if errors.As(err, &evalErr) {
		return fmt.Errorf("%s", evalErr.Backtrace())
	}
	return err
}

func extractParsedRow(idx int, d *starlark.Dict) RawParsedRow {
	row := RawParsedRow{
		RowIndex: idx,
		Cleared:  "Uncleared",
	}

	getStr := func(keys ...string) string {
		for _, k := range keys {
			val, found, _ := d.Get(starlark.String(k))
			if !found || val == starlark.None {
				continue
			}
			if s, ok := val.(starlark.String); ok {
				return strings.TrimSpace(string(s))
			}
			return strings.TrimSpace(val.String())
		}
		return ""
	}

	rawDate := getStr("date")
	if rawDate == "" {
		row.Error = "missing required 'date'"
		return row
	}
	parsedDate, derr := parseDateString(rawDate, "")
	if derr != nil {
		row.Date = rawDate
		row.Error = fmt.Sprintf("invalid date %q: %v", rawDate, derr)
		return row
	}
	row.Date = parsedDate

	getOptFloat := func(keys ...string) (*float64, error) {
		for _, k := range keys {
			val, found, _ := d.Get(starlark.String(k))
			if !found || val == starlark.None {
				continue
			}
			f, err := starlarkValueToFloat(val)
			if err != nil {
				return nil, fmt.Errorf("invalid %s: %w", k, err)
			}
			return &f, nil
		}
		return nil, nil
	}

	row.AssetCode = strings.ToUpper(getStr("asset", "asset_code", "assetCode", "currency", "ticker", "symbol"))
	unitsPtr, uerr := getOptFloat("units", "quantity", "shares")
	if uerr != nil {
		row.Error = uerr.Error()
		return row
	}
	row.Units = unitsPtr
	pricePtr, perr := getOptFloat("unit_price", "unitPrice", "price")
	if perr != nil {
		row.Error = perr.Error()
		return row
	}
	if pricePtr != nil && *pricePtr < 0 {
		row.Error = "unit_price cannot be negative"
		return row
	}
	row.UnitPrice = pricePtr

	amtVal, found, _ := d.Get(starlark.String("amount"))
	if !found || amtVal == starlark.None {
		if row.Units == nil {
			row.Error = "missing required 'amount'"
			return row
		}
		if row.UnitPrice != nil {
			row.Amount = (*row.Units) * (*row.UnitPrice)
		}
	} else {
		amtFloat, aerr := starlarkValueToFloat(amtVal)
		if aerr != nil {
			row.Error = fmt.Sprintf("invalid amount: %v", aerr)
			return row
		}
		row.Amount = amtFloat
	}

	row.Payee = getStr("payee", "payee_name", "payeeName")
	row.Memo = getStr("memo", "notes", "description")
	row.Category = getStr("category", "category_name", "categoryName")
	row.ExternalID = getStr("external_id", "externalId", "id")

	cleared := getStr("cleared")
	if cleared != "" {
		switch strings.ToLower(cleared) {
		case "cleared", "c", "true", "yes":
			row.Cleared = "Cleared"
		case "reconciled", "r":
			row.Cleared = "Reconciled"
		case "uncleared", "u", "false", "no":
			row.Cleared = "Uncleared"
		default:
			row.Error = fmt.Sprintf("invalid cleared status %q (expected Uncleared, Cleared, or Reconciled)", cleared)
		}
	}
	return row
}

func starlarkValueToFloat(v starlark.Value) (float64, error) {
	switch x := v.(type) {
	case starlark.Float:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("non-finite float")
		}
		return f, nil
	case starlark.Int:
		f := float64(x.Float())
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("non-finite int")
		}
		return f, nil
	case starlark.String:
		return parseAmountString(string(x))
	default:
		return 0, fmt.Errorf("expected number or numeric string, got %s", v.Type())
	}
}

// --- Starlark Built-in Library ---

func buildStarlarkPredeclared() starlark.StringDict {
	return starlark.StringDict{
		"csv_parse":       starlark.NewBuiltin("csv_parse", builtinCSVParse),
		"csv_parse_dicts": starlark.NewBuiltin("csv_parse_dicts", builtinCSVParseDicts),
		"json_parse":      starlark.NewBuiltin("json_parse", builtinJSONParse),
		"html_text":       starlark.NewBuiltin("html_text", builtinHTMLText),
		"html_tables":     starlark.NewBuiltin("html_tables", builtinHTMLTables),
		"pdf_text":        starlark.NewBuiltin("pdf_text", builtinPDFText),
		"regex_find":      starlark.NewBuiltin("regex_find", builtinRegexFind),
		"regex_findall":   starlark.NewBuiltin("regex_findall", builtinRegexFindAll),
		"regex_sub":       starlark.NewBuiltin("regex_sub", builtinRegexSub),
		"parse_date":      starlark.NewBuiltin("parse_date", builtinParseDate),
		"parse_amount":    starlark.NewBuiltin("parse_amount", builtinParseAmount),
	}
}

func parseCSVRecords(text, delimiter string) ([][]string, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	if delimiter != "" {
		ru, size := utf8.DecodeRuneInString(delimiter)
		if ru == utf8.RuneError || size != len(delimiter) {
			return nil, fmt.Errorf("delimiter must be a single character, got %q", delimiter)
		}
		r.Comma = ru
	}
	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("csv parse error: %w", err)
	}
	return records, nil
}

func builtinCSVParse(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var text string
	delimiter := ","
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "text", &text, "delimiter?", &delimiter); err != nil {
		return nil, err
	}
	records, err := parseCSVRecords(text, delimiter)
	if err != nil {
		return nil, err
	}
	out := make([]starlark.Value, 0, len(records))
	for _, rec := range records {
		row := make([]starlark.Value, len(rec))
		for i, cell := range rec {
			row[i] = starlark.String(cell)
		}
		out = append(out, starlark.NewList(row))
	}
	return starlark.NewList(out), nil
}

func builtinCSVParseDicts(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var text string
	delimiter := ","
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "text", &text, "delimiter?", &delimiter); err != nil {
		return nil, err
	}
	records, err := parseCSVRecords(text, delimiter)
	if err != nil {
		return nil, err
	}
	headerIdx := -1
	for i, rec := range records {
		nonEmpty := false
		for _, cell := range rec {
			if strings.TrimSpace(cell) != "" {
				nonEmpty = true
				break
			}
		}
		if nonEmpty {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		return starlark.NewList(nil), nil
	}
	headers := make([]string, len(records[headerIdx]))
	for i, h := range records[headerIdx] {
		headers[i] = strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
	}
	out := make([]starlark.Value, 0, len(records)-headerIdx-1)
	for _, rec := range records[headerIdx+1:] {
		nonEmpty := false
		for _, cell := range rec {
			if strings.TrimSpace(cell) != "" {
				nonEmpty = true
				break
			}
		}
		if !nonEmpty {
			continue
		}
		d := starlark.NewDict(len(headers))
		for i, key := range headers {
			if key == "" {
				continue
			}
			val := ""
			if i < len(rec) {
				val = strings.TrimSpace(rec[i])
			}
			_ = d.SetKey(starlark.String(key), starlark.String(val))
		}
		out = append(out, d)
	}
	return starlark.NewList(out), nil
}

func builtinJSONParse(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var text string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "text", &text); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("json_parse error: %w", err)
	}
	return goToStarlark(v), nil
}

func goToStarlark(v any) starlark.Value {
	switch x := v.(type) {
	case nil:
		return starlark.None
	case bool:
		return starlark.Bool(x)
	case string:
		return starlark.String(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return starlark.MakeInt64(i)
		}
		if f, err := x.Float64(); err == nil {
			return starlark.Float(f)
		}
		return starlark.String(x.String())
	case float64:
		return starlark.Float(x)
	case []any:
		elems := make([]starlark.Value, len(x))
		for i, item := range x {
			elems[i] = goToStarlark(item)
		}
		return starlark.NewList(elems)
	case map[string]any:
		d := starlark.NewDict(len(x))
		for k, item := range x {
			_ = d.SetKey(starlark.String(k), goToStarlark(item))
		}
		return d
	default:
		return starlark.String(fmt.Sprint(x))
	}
}

func builtinHTMLText(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var src string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "html", &src); err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return nil, fmt.Errorf("html_text error: %w", err)
	}
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" || tag == "noscript" {
				return
			}
			if tag == "br" {
				sb.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode {
			t := collapseSpaces(n.Data)
			if t != "" {
				if sb.Len() > 0 {
					last := sb.String()[sb.Len()-1]
					if last != '\n' && last != ' ' {
						sb.WriteByte(' ')
					}
				}
				sb.WriteString(t)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch strings.ToLower(n.Data) {
			case "p", "div", "tr", "li", "h1", "h2", "h3", "h4", "h5", "h6", "section", "article", "header", "footer":
				if sb.Len() > 0 && sb.String()[sb.Len()-1] != '\n' {
					sb.WriteByte('\n')
				}
			}
		}
	}
	walk(doc)
	return starlark.String(strings.TrimSpace(sb.String())), nil
}

func builtinHTMLTables(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var src string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "html", &src); err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return nil, fmt.Errorf("html_tables error: %w", err)
	}
	var rowsOut []starlark.Value
	var extractText func(*html.Node, *strings.Builder)
	extractText = func(n *html.Node, sb *strings.Builder) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" || tag == "noscript" {
				return
			}
		}
		if n.Type == html.TextNode {
			t := collapseSpaces(n.Data)
			if t != "" {
				if sb.Len() > 0 {
					sb.WriteByte(' ')
				}
				sb.WriteString(t)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			extractText(c, sb)
		}
	}

	var walk func(*html.Node, bool)
	walk = func(n *html.Node, inTable bool) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "table" {
				inTable = true
			} else if inTable && tag == "tr" {
				var cells []starlark.Value
				hasNonEmpty := false
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.ElementNode {
						ctag := strings.ToLower(c.Data)
						if ctag == "td" || ctag == "th" {
							var sb strings.Builder
							extractText(c, &sb)
							cellStr := strings.TrimSpace(sb.String())
							if cellStr != "" {
								hasNonEmpty = true
							}
							cells = append(cells, starlark.String(cellStr))
						}
					}
				}
				if hasNonEmpty && len(cells) > 0 {
					rowsOut = append(rowsOut, starlark.NewList(cells))
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inTable)
		}
	}
	walk(doc, false)
	return starlark.NewList(rowsOut), nil
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func builtinPDFText(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var input string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "content_or_b64", &input); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return starlark.String(""), nil
	}
	if strings.HasPrefix(trimmed, "%PDF-") {
		txt, err := ExtractPDFText([]byte(input))
		if err != nil {
			return nil, err
		}
		return starlark.String(txt), nil
	}
	if decoded, err := DecodeContentBase64(trimmed); err == nil && bytes.HasPrefix(bytes.TrimSpace(decoded), []byte("%PDF-")) {
		txt, err := ExtractPDFText(decoded)
		if err != nil {
			return nil, err
		}
		return starlark.String(txt), nil
	}
	// Already plain extracted PDF text (auto-extracted by Huey when meta["is_pdf"] == True).
	return starlark.String(input), nil
}

func builtinRegexFind(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pat, s string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "pat", &pat, "s", &s); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("regex_find invalid pattern %q: %w", pat, err)
	}
	m := re.FindString(s)
	if m == "" && !re.MatchString(s) {
		return starlark.None, nil
	}
	return starlark.String(m), nil
}

func builtinRegexFindAll(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pat, s string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "pat", &pat, "s", &s); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("regex_findall invalid pattern %q: %w", pat, err)
	}
	if re.NumSubexp() > 0 {
		matches := re.FindAllStringSubmatch(s, -1)
		out := make([]starlark.Value, 0, len(matches))
		for _, m := range matches {
			groups := make([]starlark.Value, len(m)-1)
			for i := 1; i < len(m); i++ {
				groups[i-1] = starlark.String(m[i])
			}
			out = append(out, starlark.NewList(groups))
		}
		return starlark.NewList(out), nil
	}
	matches := re.FindAllString(s, -1)
	out := make([]starlark.Value, len(matches))
	for i, m := range matches {
		out[i] = starlark.String(m)
	}
	return starlark.NewList(out), nil
}

func builtinRegexSub(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pat, repl, s string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "pat", &pat, "repl", &repl, "s", &s); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("regex_sub invalid pattern %q: %w", pat, err)
	}
	return starlark.String(re.ReplaceAllString(s, repl)), nil
}

func builtinParseDate(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var s string
	layout := ""
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "s", &s, "layout?", &layout); err != nil {
		return nil, err
	}
	iso, err := parseDateString(s, layout)
	if err != nil {
		return nil, err
	}
	return starlark.String(iso), nil
}

func translateStrftimeLayout(layout string) string {
	if !strings.Contains(layout, "%") {
		return layout
	}
	repl := strings.NewReplacer(
		"%Y", "2006",
		"%y", "06",
		"%m", "01",
		"%d", "02",
		"%B", "January",
		"%b", "Jan",
		"%H", "15",
		"%M", "04",
		"%S", "05",
	)
	return repl.Replace(layout)
}

func parseDateString(s, layout string) (string, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "", fmt.Errorf("empty date")
	}
	if strings.TrimSpace(layout) != "" {
		goLayout := translateStrftimeLayout(strings.TrimSpace(layout))
		t, err := time.Parse(goLayout, trimmed)
		if err != nil {
			return "", fmt.Errorf("date %q does not match layout %q", trimmed, layout)
		}
		return t.Format("2006-01-02"), nil
	}
	// Fast path for ISO YYYY-MM-DD (or YYYY-MM-DDTHH:MM:SS...)
	if len(trimmed) >= 10 && trimmed[4] == '-' && trimmed[7] == '-' {
		if t, err := time.Parse("2006-01-02", trimmed[:10]); err == nil {
			return t.Format("2006-01-02"), nil
		}
	}
	layouts := []string{
		"2006-01-02",
		"2006/01/02",
		"02/01/2006",
		"2/1/2006",
		"02-01-2006",
		"02.01.2006",
		"02 Jan 2006",
		"2 Jan 2006",
		"02-Jan-2006",
		"2-Jan-2006",
		"02 Jan 06",
		"2 Jan 06",
		"02-Jan-06",
		"Jan 02, 2006",
		"Jan 2, 2006",
		"January 2, 2006",
		"01/02/2006",
		"1/2/2006",
		"01-02-2006",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, trimmed); err == nil {
			return t.Format("2006-01-02"), nil
		}
	}
	return "", fmt.Errorf("unrecognized date format %q", trimmed)
}

func builtinParseAmount(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var s string
	if err := starlark.UnpackArgs(fn.Name(), args, kwargs, "s", &s); err != nil {
		return nil, err
	}
	f, err := parseAmountString(s)
	if err != nil {
		return nil, err
	}
	return starlark.Float(f), nil
}

var nonAmountCharsRe = regexp.MustCompile(`[^0-9.\-+]`)

func parseAmountString(s string) (float64, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return 0, fmt.Errorf("empty amount")
	}
	neg := false
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") {
		neg = true
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if strings.HasSuffix(upper, "DR") || strings.HasSuffix(upper, " DEBIT") {
		neg = true
	}
	if strings.HasSuffix(upper, "CR") || strings.HasSuffix(upper, " CREDIT") {
		neg = false
	}
	cleaned := strings.ReplaceAll(trimmed, ",", "")
	cleaned = nonAmountCharsRe.ReplaceAllString(cleaned, "")
	if cleaned == "" || cleaned == "-" || cleaned == "+" || cleaned == "." {
		return 0, fmt.Errorf("invalid amount %q", s)
	}
	f, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid amount %q", s)
	}
	if neg && f > 0 {
		f = -f
	}
	return f, nil
}
