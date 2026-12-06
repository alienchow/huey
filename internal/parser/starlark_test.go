package parser

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// buildMinimalPDF generates a valid, standards-compliant PDF 1.4 document with one page of text.
func buildMinimalPDF(lines []string) []byte {
	var stream strings.Builder
	stream.WriteString("BT\n/F1 12 Tf\n72 720 Td\n")
	for i, line := range lines {
		if i > 0 {
			stream.WriteString("0 -18 Td\n")
		}
		escaped := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(line)
		stream.WriteString("(" + escaped + ") Tj\n")
	}
	stream.WriteString("ET\n")
	streamBytes := stream.String()

	objs := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>\nendobj\n",
		fmt.Sprintf("4 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(streamBytes), streamBytes),
		"5 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n",
	}

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, obj := range objs {
		offsets[i+1] = buf.Len()
		buf.WriteString(obj)
	}
	xrefPos := buf.Len()
	buf.WriteString(fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(objs)+1))
	for i := 1; i <= len(objs); i++ {
		buf.WriteString(fmt.Sprintf("%010d 00000 n \n", offsets[i]))
	}
	buf.WriteString(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefPos))
	return buf.Bytes()
}

func TestStarlarkCSVParser(t *testing.T) {
	script := `
def parse(content, meta):
    rows = csv_parse_dicts(content)
    out = []
    for r in rows:
        out.append({
            "date": parse_date(r["Date"], "%d/%m/%Y"),
            "payee": r["Merchant"],
            "memo": r["Notes"],
            "amount": parse_amount(r["Amount"]),
            "category": r["Category"],
            "cleared": "Cleared",
            "external_id": r["Ref"],
        })
    return out
`
	csvInput := "Date,Merchant,Notes,Amount,Category,Ref\n01/12/2026,FairPrice,Weekly groceries,($84.50),Groceries,TX001\n02/12/2026,Employer,December Salary,\"SGD 5,200.00 CR\",Immediate Income,TX002\n"
	res, err := RunStarlarkParser(script, []byte(csvInput), ParseMeta{Filename: "bank.csv", AccountCurrency: "SGD"}, RunOptions{})
	if err != nil {
		t.Fatalf("RunStarlarkParser(CSV): %v", err)
	}
	if len(res.Errors) != 0 || len(res.Rows) != 2 {
		t.Fatalf("rows=%d errors=%v", len(res.Rows), res.Errors)
	}
	if res.Rows[0].Date != "2026-12-01" || res.Rows[0].Amount != -84.50 || res.Rows[0].Payee != "FairPrice" || res.Rows[0].ExternalID != "TX001" {
		t.Fatalf("unexpected row[0]: %+v", res.Rows[0])
	}
	if res.Rows[1].Date != "2026-12-02" || res.Rows[1].Amount != 5200.00 || res.Rows[1].Cleared != "Cleared" {
		t.Fatalf("unexpected row[1]: %+v", res.Rows[1])
	}
}

func TestStarlarkHTMLTableAndTextParser(t *testing.T) {
	script := `
def parse(content, meta):
    rows = html_tables(content)
    plain = html_text(content)
    tag = regex_find(r"Statement\s+\d{4}-\d{2}", plain) or ""
    out = []
    for r in rows[1:]:
        if len(r) < 3:
            continue
        out.append({
            "date": parse_date(r[0]),
            "payee": regex_sub(r"\s+", " ", r[1]),
            "amount": parse_amount(r[2]),
            "memo": tag,
        })
    return out
`
	htmlInput := `
<html><head><script>var secret = 1;</script><style>.x{color:red}</style></head>
<body>
  <h1>Bank Statement 2026-12</h1>
  <table>
    <tr><th>Date</th><th>Description</th><th>Amount</th></tr>
    <tr><td>03 Dec 2026</td><td>Kopitiam   Central</td><td>-$6.80</td></tr>
    <tr><td>04 Dec 2026</td><td>Grab   Transport</td><td>12.50 DR</td></tr>
  </table>
</body></html>`
	res, err := RunStarlarkParser(script, []byte(htmlInput), ParseMeta{Filename: "stmt.html"}, RunOptions{})
	if err != nil {
		t.Fatalf("RunStarlarkParser(HTML): %v", err)
	}
	if len(res.Errors) != 0 || len(res.Rows) != 2 {
		t.Fatalf("rows=%d errors=%v", len(res.Rows), res.Errors)
	}
	if res.Rows[0].Date != "2026-12-03" || res.Rows[0].Payee != "Kopitiam Central" || res.Rows[0].Amount != -6.80 || res.Rows[0].Memo != "Statement 2026-12" {
		t.Fatalf("unexpected HTML row[0]: %+v", res.Rows[0])
	}
	if res.Rows[1].Date != "2026-12-04" || res.Rows[1].Amount != -12.50 {
		t.Fatalf("unexpected HTML row[1]: %+v", res.Rows[1])
	}
}

func TestStarlarkPDFAutoExtractAndBuiltin(t *testing.T) {
	pdfBytes := buildMinimalPDF([]string{
		"2026-12-01 StarbucksCoffee -14.50",
		"2026-12-02 MonthlySalary +5200.00",
	})
	script := `
def parse(content, meta):
    if not meta["is_pdf"]:
        fail("expected is_pdf=True")
    txt = pdf_text(content)
    matches = regex_findall(r"(\d{4}-\d{2}-\d{2})\s+([A-Za-z]+)\s+([-+][\d,.]+)", txt)
    out = []
    for m in matches:
        out.append({
            "date": m[0],
            "payee": m[1],
            "amount": parse_amount(m[2]),
            "memo": "PDF import",
        })
    return out
`
	res, err := RunStarlarkParser(script, pdfBytes, ParseMeta{Filename: "dec2026.pdf"}, RunOptions{})
	if err != nil {
		t.Fatalf("RunStarlarkParser(PDF): %v", err)
	}
	if !res.IsPDF || len(res.Errors) != 0 || len(res.Rows) != 2 {
		t.Fatalf("PDF parse failed: isPDF=%v rows=%d errors=%v extracted=%q", res.IsPDF, len(res.Rows), res.Errors, res.ExtractedText)
	}
	if res.Rows[0].Payee != "StarbucksCoffee" || res.Rows[0].Amount != -14.50 {
		t.Fatalf("unexpected PDF row[0]: %+v", res.Rows[0])
	}
	if res.Rows[1].Payee != "MonthlySalary" || res.Rows[1].Amount != 5200.00 {
		t.Fatalf("unexpected PDF row[1]: %+v", res.Rows[1])
	}

	// Also prove pdf_text(base64_str) works when called explicitly inside Starlark.
	b64Script := `
def parse(content, meta):
    txt = pdf_text(content)
    return [{"date": "2026-12-01", "amount": -1.0, "memo": regex_find(r"StarbucksCoffee", txt) or ""}]
`
	b64Str := base64.StdEncoding.EncodeToString(pdfBytes)
	res2, err := RunStarlarkParser(b64Script, []byte(b64Str), ParseMeta{Filename: "encoded.txt"}, RunOptions{})
	if err != nil || len(res2.Rows) != 1 || res2.Rows[0].Memo != "StarbucksCoffee" {
		t.Fatalf("pdf_text(b64) failed: res=%+v err=%v", res2, err)
	}
}

func TestStarlarkSandboxStepLimitTimeoutAndLoadBlocked(t *testing.T) {
	// 1. load() must be strictly disabled.
	if _, err := RunStarlarkParser(`load("os.star", "system")
def parse(content, meta): return []`, []byte(""), ParseMeta{}, RunOptions{}); err == nil {
		t.Fatal("expected load() to be blocked in sandbox")
	}

	// 2. Infinite loop must fail via MaxSteps.
	infScript := `
def parse(content, meta):
    i = 0
    while True:
        i += 1
    return []
`
	if _, err := RunStarlarkParser(infScript, []byte(""), ParseMeta{}, RunOptions{MaxSteps: 50_000, Timeout: 2 * time.Second}); err == nil {
		t.Fatal("expected infinite loop to hit MaxSteps limit")
	}

	// 3. Wall-clock timeout must cancel slow execution cleanly.
	slowScript := `
def parse(content, meta):
    total = 0
    for i in range(10000000):
        total += i
    return []
`
	start := time.Now()
	if _, err := RunStarlarkParser(slowScript, []byte(""), ParseMeta{}, RunOptions{MaxSteps: 100_000_000, Timeout: 40 * time.Millisecond}); err == nil {
		t.Fatal("expected slow script to hit wall-clock timeout")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("timeout took too long: %v", time.Since(start))
	}

	// 4. json_parse built-in works cleanly.
	jsonScript := `
def parse(content, meta):
    data = json_parse(content)
    return [{"date": x["d"], "amount": x["a"], "payee": x["p"]} for x in data["items"]]
`
	jres, err := RunStarlarkParser(jsonScript, []byte(`{"items":[{"d":"2026-12-05","a":-19.99,"p":"Cloud"}]}`), ParseMeta{Filename: "feed.json"}, RunOptions{})
	if err != nil || len(jres.Rows) != 1 || jres.Rows[0].Amount != -19.99 || jres.Rows[0].Payee != "Cloud" {
		t.Fatalf("json_parse failed: res=%+v err=%v", jres, err)
	}
}

func TestXLSExtractionAndFallbacks(t *testing.T) {
	// 1. Empty input returns empty string without error.
	if txt, err := ExtractXLSText(nil); err != nil || txt != "" {
		t.Fatalf("ExtractXLSText(nil) = (%q, %v), want (\"\", nil)", txt, err)
	}

	// 2. HTML-table .xls file without OLE2 magic header must remain raw text (is_xls = False).
	htmlXLS := []byte(`<table><tr><td>2026-03-01</td><td>Coffee</td><td>-4.50</td></tr></table>`)
	htmlScript := `
def parse(content, meta):
    if meta["is_xls"]:
        fail("expected is_xls=False for HTML .xls")
    table_rows = html_tables(content)
    rows = []
    for r in table_rows:
        rows.append({"date": r[0], "payee": r[1], "amount": parse_amount(r[2])})
    return rows
`
	hres, err := RunStarlarkParser(htmlScript, htmlXLS, ParseMeta{Filename: "export.xls"}, RunOptions{})
	if err != nil || hres.IsXLS || len(hres.Rows) != 1 || hres.Rows[0].Amount != -4.50 {
		t.Fatalf("HTML .xls fallback failed: res=%+v err=%v", hres, err)
	}

	// 3. Truncated / corrupt OLE2 magic bytes must fail cleanly without panicking.
	corruptOLE2 := append(append([]byte(nil), ole2Magic...), []byte("not-a-real-biff8-workbook")...)
	if _, err := ExtractXLSText(corruptOLE2); err == nil {
		t.Fatal("expected error for corrupt OLE2 bytes")
	}
	if _, err := RunStarlarkParser(`def parse(c, m): return []`, corruptOLE2, ParseMeta{Filename: "bad.xls"}, RunOptions{}); err == nil {
		t.Fatal("expected RunStarlarkParser error for corrupt OLE2 bytes")
	}

	// 4. Optional local real-world BIFF8 check when import/ACC_TXN_History_1796517538530.xls is present.
	samplePath := filepath.Join("..", "..", "import", "ACC_TXN_History_1796517538530.xls")
	if raw, err := os.ReadFile(samplePath); err == nil {
		script := `
def parse(content, meta):
    if not meta["is_xls"]:
        fail("expected is_xls=True for binary OLE2 .xls")
    return []
`
		res, err := RunStarlarkParser(script, raw, ParseMeta{Filename: filepath.Base(samplePath)}, RunOptions{})
		if err != nil {
			t.Fatalf("RunStarlarkParser on real XLS failed: %v", err)
		}
		if !res.IsXLS || strings.TrimSpace(res.ExtractedText) == "" {
			t.Fatalf("expected IsXLS=true and non-empty ExtractedText, got IsXLS=%v len=%d", res.IsXLS, len(res.ExtractedText))
		}
		t.Logf("Extracted XLS CSV (%d bytes):\n%s", len(res.ExtractedText), res.ExtractedText)
	}
}
