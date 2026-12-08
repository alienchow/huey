package ynab4

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	MasterCatHidden      = "MasterCategory/__Hidden__"
	MasterCatIncome      = "MasterCategory/__Income__"
	MasterCatInternal    = "MasterCategory/__Internal__"
	MasterCatPreYNABDebt = "MasterCategory/__PreYNABDebtMaster__"
	CatImmediateIncome   = "Category/__ImmediateIncome__"
	CatDeferredIncome    = "Category/__DeferredIncome__"
	CatSplit             = "Category/__Split__"
	PreYNABDebtCatPrefix = "Category/PreYNABDebt/"
	maxJSONFileSizeBytes = 256 * 1024 * 1024 // 256 MiB safety cap
)

var (
	ErrMissingYMeta = errors.New("missing or unreadable Budget.ymeta")
	ErrInvalidYMeta = errors.New("invalid Budget.ymeta")
	ErrMissingYFull = errors.New("no Budget.yfull found in YNAB4 bundle")
	ErrCorruptYFull = errors.New("corrupt Budget.yfull")
	ErrCorruptYDiff = errors.New("corrupt .ydiff file")
	ErrUnsafeBundle = errors.New("unsafe path inside YNAB4 bundle")
)

// VectorClock maps short device IDs (e.g., "A", "B") to monotonically increasing sequence numbers.
type VectorClock map[string]int64

// ParseVectorClock parses a YNAB4 knowledge string like "A-12169,B-2567,C-11".
// Malformed tokens are safely skipped so arbitrary inputs never panic.
func ParseVectorClock(s string) VectorClock {
	vc := make(VectorClock)
	s = strings.TrimSpace(s)
	if s == "" {
		return vc
	}
	for _, part := range strings.Split(s, ",") {
		dev, seq, ok := ParseEntityVersion(part)
		if !ok {
			continue
		}
		if existing, exists := vc[dev]; !exists || seq > existing {
			vc[dev] = seq
		}
	}
	return vc
}

// ParseEntityVersion parses a single device version like "A-12169".
func ParseEntityVersion(s string) (device string, seq int64, ok bool) {
	s = strings.TrimSpace(s)
	idx := strings.Index(s, "-")
	if idx <= 0 || idx >= len(s)-1 {
		return "", 0, false
	}
	dev := strings.TrimSpace(s[:idx])
	numStr := strings.TrimSpace(s[idx+1:])
	if dev == "" {
		return "", 0, false
	}
	for i := 0; i < len(dev); i++ {
		c := dev[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "", 0, false
		}
	}
	n, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil || n < 0 {
		return "", 0, false
	}
	return dev, n, true
}

// Total returns the sum of all device counters (saturated on overflow).
func (vc VectorClock) Total() int64 {
	var sum int64
	for _, v := range vc {
		if v > 0 && sum > math.MaxInt64-v {
			return math.MaxInt64
		}
		sum += v
	}
	return sum
}

// Dominates returns true if vc >= other for every device and strictly greater for at least one.
func (vc VectorClock) Dominates(other VectorClock) bool {
	strictlyGreater := false
	for k, ov := range other {
		if vc[k] < ov {
			return false
		}
		if vc[k] > ov {
			strictlyGreater = true
		}
	}
	for k, vv := range vc {
		if vv > other[k] {
			strictlyGreater = true
		}
	}
	return strictlyGreater
}

// HasNewerThan returns true if vc has at least one device counter strictly greater than base.
func (vc VectorClock) HasNewerThan(base VectorClock) bool {
	for k, v := range vc {
		if v > base[k] {
			return true
		}
	}
	return false
}

// KnowsVersion returns true if vc already incorporates (dev, seq).
func (vc VectorClock) KnowsVersion(dev string, seq int64) bool {
	if dev == "" || seq <= 0 {
		return false
	}
	return vc[dev] >= seq
}

// Merge takes the element-wise maximum of vc and other into vc.
func (vc VectorClock) Merge(other VectorClock) {
	for k, v := range other {
		if v > vc[k] {
			vc[k] = v
		}
	}
}

// CompareVectorClocks compares a and b: returns +1 if a dominates b, -1 if b dominates a,
// otherwise breaks ties by Total(), returning 0 if equal.
func CompareVectorClocks(a, b VectorClock) int {
	if a.Dominates(b) {
		return 1
	}
	if b.Dominates(a) {
		return -1
	}
	ta, tb := a.Total(), b.Total()
	if ta > tb {
		return 1
	}
	if ta < tb {
		return -1
	}
	return 0
}

// ToMilliunits converts a YNAB4 decimal currency amount to Huey Finance int64 milliunits (1000 = 1.00).
func ToMilliunits(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	scaled := math.Round(v * 1000.0)
	if scaled >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if scaled <= float64(math.MinInt64) {
		return math.MinInt64
	}
	return int64(scaled)
}

// NormalizeMonth extracts a YYYY-MM month key from formats like "2019-12-01", "2019-12",
// "MB/2019-12", or "MCB/2019-12/<catId>".
func NormalizeMonth(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "MB/") {
		s = strings.TrimPrefix(s, "MB/")
	} else if strings.HasPrefix(s, "MCB/") {
		s = strings.TrimPrefix(s, "MCB/")
		if idx := strings.Index(s, "/"); idx > 0 {
			s = s[:idx]
		}
	}
	if len(s) >= 7 {
		ym := s[:7]
		if len(ym) == 7 && ym[4] == '-' {
			if y, err1 := strconv.Atoi(ym[:4]); err1 == nil && y >= 1900 && y <= 2999 {
				if m, err2 := strconv.Atoi(ym[5:7]); err2 == nil && m >= 1 && m <= 12 {
					return ym
				}
			}
		}
	}
	return ""
}

// BundleDisplayName extracts a clean display name from a YNAB4 bundle directory name.
// Example: "CHF~DEFA788F.ynab4" -> "CHF", "My Budget~1234ABCD.ynab4" -> "My Budget".
func BundleDisplayName(bundlePath string) string {
	base := filepath.Base(filepath.Clean(bundlePath))
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".ynab4") {
		base = base[:len(base)-len(".ynab4")]
	}
	if idx := strings.Index(base, "~"); idx > 0 {
		base = base[:idx]
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return "YNAB4 Budget"
	}
	return base
}

var regionToCurrency = map[string]string{
	"CH": "CHF", "LI": "CHF",
	"SG": "SGD",
	"US": "USD", "PR": "USD", "EC": "USD",
	"GB": "GBP", "UK": "GBP",
	"DE": "EUR", "FR": "EUR", "IT": "EUR", "ES": "EUR", "NL": "EUR",
	"BE": "EUR", "AT": "EUR", "IE": "EUR", "PT": "EUR", "FI": "EUR",
	"GR": "EUR", "LU": "EUR", "EE": "EUR", "LV": "EUR", "LT": "EUR",
	"SK": "EUR", "SI": "EUR", "MT": "EUR", "CY": "EUR", "HR": "EUR",
	"JP": "JPY",
	"AU": "AUD",
	"CA": "CAD",
	"NZ": "NZD",
	"CN": "CNY",
	"HK": "HKD",
	"TW": "TWD",
	"KR": "KRW",
	"IN": "INR",
	"MY": "MYR",
	"TH": "THB",
	"ID": "IDR",
	"PH": "PHP",
	"VN": "VND",
	"SE": "SEK",
	"NO": "NOK",
	"DK": "DKK",
	"PL": "PLN",
	"CZ": "CZK",
	"HU": "HUF",
	"RO": "RON",
	"BR": "BRL",
	"MX": "MXN",
	"ZA": "ZAR",
	"AE": "AED",
	"SA": "SAR",
	"IL": "ILS",
	"TR": "TRY",
}

var knownCurrencies = map[string]bool{
	"USD": true, "EUR": true, "GBP": true, "CHF": true, "SGD": true,
	"JPY": true, "AUD": true, "CAD": true, "NZD": true, "CNY": true,
	"HKD": true, "TWD": true, "KRW": true, "INR": true, "MYR": true,
	"THB": true, "IDR": true, "PHP": true, "VND": true, "SEK": true,
	"NOK": true, "DKK": true, "PLN": true, "CZK": true, "HUF": true,
	"RON": true, "BRL": true, "MXN": true, "ZAR": true, "AED": true,
	"SAR": true, "ILS": true, "TRY": true,
}

// InferCurrencyCode resolves the ISO 4217 currency code from YNAB4 metadata and bundle name.
func InferCurrencyCode(isoSymbol, currencyLocale, bundleName string) string {
	iso := strings.ToUpper(strings.TrimSpace(isoSymbol))
	if len(iso) == 3 && isASCIIAlpha(iso) {
		return iso
	}

	loc := strings.TrimSpace(currencyLocale)
	if loc != "" {
		normalized := strings.ReplaceAll(loc, "-", "_")
		parts := strings.Split(normalized, "_")
		if len(parts) >= 2 {
			region := strings.ToUpper(parts[len(parts)-1])
			if cc, ok := regionToCurrency[region]; ok {
				return cc
			}
		}
	}

	name := strings.ToUpper(strings.TrimSpace(BundleDisplayName(bundleName)))
	if len(name) == 3 && knownCurrencies[name] {
		return name
	}
	if len(name) >= 3 && knownCurrencies[name[:3]] && (len(name) == 3 || name[3] == ' ' || name[3] == '-' || name[3] == '_') {
		return name[:3]
	}

	return "USD"
}

func isASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return len(s) > 0
}

// --- Raw JSON structures ---

type rawYMeta struct {
	FormatVersion          string `json:"formatVersion"`
	RelativeDataFolderName string `json:"relativeDataFolderName"`
}

type rawYDevice struct {
	ShortDeviceID             string `json:"shortDeviceId"`
	DeviceGUID                string `json:"deviceGUID"`
	FriendlyName              string `json:"friendlyName"`
	HasFullKnowledge          bool   `json:"hasFullKnowledge"`
	Knowledge                 string `json:"knowledge"`
	KnowledgeInFullBudgetFile string `json:"knowledgeInFullBudgetFile"`
}

type rawFileMetaData struct {
	CurrentKnowledge  string `json:"currentKnowledge"`
	BudgetDataVersion string `json:"budgetDataVersion"`
}

type rawBudgetMetaData struct {
	EntityID          string `json:"entityId"`
	EntityVersion     string `json:"entityVersion"`
	CurrencyISOSymbol string `json:"currencyISOSymbol"`
	CurrencyLocale    string `json:"currencyLocale"`
	DateLocale        string `json:"dateLocale"`
}

type rawAccount struct {
	EntityID      string `json:"entityId"`
	EntityVersion string `json:"entityVersion"`
	AccountName   string `json:"accountName"`
	AccountType   string `json:"accountType"`
	OnBudget      bool   `json:"onBudget"`
	Hidden        bool   `json:"hidden"`
	SortableIndex int64  `json:"sortableIndex"`
	Note          string `json:"note"`
	IsTombstone   bool   `json:"isTombstone"`
}

type rawCategory struct {
	EntityID         string `json:"entityId"`
	EntityVersion    string `json:"entityVersion"`
	MasterCategoryID string `json:"masterCategoryId"`
	Name             string `json:"name"`
	Hidden           bool   `json:"hidden"`
	SortableIndex    int64  `json:"sortableIndex"`
	Note             string `json:"note"`
	IsTombstone      bool   `json:"isTombstone"`
}

type rawMasterCategory struct {
	EntityID      string        `json:"entityId"`
	EntityVersion string        `json:"entityVersion"`
	Name          string        `json:"name"`
	Type          string        `json:"type"`
	SortableIndex int64         `json:"sortableIndex"`
	IsTombstone   bool          `json:"isTombstone"`
	SubCategories []rawCategory `json:"subCategories"`
}

type rawPayee struct {
	EntityID           string `json:"entityId"`
	EntityVersion      string `json:"entityVersion"`
	Name               string `json:"name"`
	TargetAccountID    string `json:"targetAccountId"`
	AutoFillCategoryID string `json:"autoFillCategoryId"`
	IsTombstone        bool   `json:"isTombstone"`
}

type rawMonthlySubCatBudget struct {
	EntityID              string  `json:"entityId"`
	EntityVersion         string  `json:"entityVersion"`
	ParentMonthlyBudgetID string  `json:"parentMonthlyBudgetId"`
	CategoryID            string  `json:"categoryId"`
	Budgeted              float64 `json:"budgeted"`
	OverspendingHandling  string  `json:"overspendingHandling"`
	IsTombstone           bool    `json:"isTombstone"`
}

type rawMonthlyBudget struct {
	EntityID                  string                   `json:"entityId"`
	EntityVersion             string                   `json:"entityVersion"`
	Month                     string                   `json:"month"`
	IsTombstone               bool                     `json:"isTombstone"`
	MonthlySubCategoryBudgets []rawMonthlySubCatBudget `json:"monthlySubCategoryBudgets"`
}

type rawSubTransaction struct {
	EntityID              string  `json:"entityId"`
	EntityVersion         string  `json:"entityVersion"`
	ParentTransactionID   string  `json:"parentTransactionId"`
	CategoryID            string  `json:"categoryId"`
	Amount                float64 `json:"amount"`
	Memo                  string  `json:"memo"`
	TargetAccountID       string  `json:"targetAccountId"`
	TransferTransactionID string  `json:"transferTransactionId"`
	IsTombstone           bool    `json:"isTombstone"`
}

type rawTransaction struct {
	EntityID              string              `json:"entityId"`
	EntityVersion         string              `json:"entityVersion"`
	AccountID             string              `json:"accountId"`
	Date                  string              `json:"date"`
	Amount                float64             `json:"amount"`
	PayeeID               string              `json:"payeeId"`
	CategoryID            string              `json:"categoryId"`
	Memo                  string              `json:"memo"`
	Cleared               string              `json:"cleared"`
	Flag                  string              `json:"flag"`
	TargetAccountID       string              `json:"targetAccountId"`
	TransferTransactionID string              `json:"transferTransactionId"`
	IsTombstone           bool                `json:"isTombstone"`
	SubTransactions       []rawSubTransaction `json:"subTransactions"`
}

type rawScheduledTransaction struct {
	EntityID      string  `json:"entityId"`
	EntityVersion string  `json:"entityVersion"`
	AccountID     string  `json:"accountId"`
	Date          string  `json:"date"`
	Frequency     string  `json:"frequency"`
	Amount        float64 `json:"amount"`
	PayeeID       string  `json:"payeeId"`
	CategoryID    string  `json:"categoryId"`
	Memo          string  `json:"memo"`
	IsTombstone   bool    `json:"isTombstone"`
}

type rawBudgetYFull struct {
	FileMetaData          rawFileMetaData           `json:"fileMetaData"`
	BudgetMetaData        rawBudgetMetaData         `json:"budgetMetaData"`
	Accounts              []rawAccount              `json:"accounts"`
	MasterCategories      []rawMasterCategory       `json:"masterCategories"`
	Payees                []rawPayee                `json:"payees"`
	MonthlyBudgets        []rawMonthlyBudget        `json:"monthlyBudgets"`
	Transactions          []rawTransaction          `json:"transactions"`
	ScheduledTransactions []rawScheduledTransaction `json:"scheduledTransactions"`
}

type rawYDiff struct {
	ShortDeviceID string            `json:"shortDeviceId"`
	StartVersion  string            `json:"startVersion"`
	EndVersion    string            `json:"endVersion"`
	PublishTime   string            `json:"publishTime"`
	Items         []json.RawMessage `json:"items"`
}

type rawEntityHeader struct {
	EntityType    string `json:"entityType"`
	EntityID      string `json:"entityId"`
	EntityVersion string `json:"entityVersion"`
}

// --- Normalized Parsed Output ---

type Account struct {
	EntityID      string
	Name          string
	AccountType   string
	OnBudget      bool
	Hidden        bool
	SortableIndex int64
	Note          string
}

type MasterCategory struct {
	EntityID      string
	Name          string
	Hidden        bool
	SortableIndex int64
}

type Category struct {
	EntityID         string
	MasterCategoryID string
	Name             string
	Hidden           bool
	SortableIndex    int64
	Note             string
}

type Payee struct {
	EntityID           string
	Name               string
	TargetAccountID    string
	AutoFillCategoryID string
}

type MonthlyCategoryBudget struct {
	Month                string // YYYY-MM
	CategoryID           string
	Budgeted             int64 // milliunits
	OverspendingHandling string
}

type SubTransaction struct {
	EntityID   string
	CategoryID string
	Amount     int64 // milliunits
	Memo       string
}

type Transaction struct {
	EntityID              string
	AccountID             string
	Date                  string // YYYY-MM-DD
	Amount                int64  // milliunits
	PayeeID               string
	CategoryID            string
	Memo                  string
	Cleared               string
	Flag                  string
	TargetAccountID       string
	TransferTransactionID string
	SubTransactions       []SubTransaction
}

type ScheduledTransaction struct {
	EntityID   string
	AccountID  string
	Date       string
	Frequency  string
	Amount     int64 // milliunits
	PayeeID    string
	CategoryID string
	Memo       string
}

// ParsedBudget is the complete, reconciled in-memory representation of a classic YNAB4 budget.
type ParsedBudget struct {
	Path                  string
	Name                  string
	CurrencyCode          string
	CurrencyLocale        string
	DateLocale            string
	Knowledge             VectorClock
	Accounts              []Account
	MasterCategories      []MasterCategory
	Categories            []Category
	Payees                []Payee
	MonthlyBudgets        []MonthlyCategoryBudget
	Transactions          []Transaction
	ScheduledTransactions []ScheduledTransaction
	EarliestDate          string
	LatestDate            string
	YDiffsReplayed        int
}

// budgetState accumulates entity maps with version tracking across Budget.yfull and .ydiff replays.
type budgetState struct {
	knowledge VectorClock

	metaVer string
	meta    rawBudgetMetaData

	accounts   map[string]rawAccount
	masterCats map[string]rawMasterCategory
	categories map[string]rawCategory
	payees     map[string]rawPayee
	mcb        map[string]rawMonthlySubCatBudget
	mbMonths   map[string]string // monthlyBudget entityId -> YYYY-MM
	txs        map[string]rawTransaction
	subTxs     map[string]rawSubTransaction
	schedTxs   map[string]rawScheduledTransaction

	ydiffsReplayed int
}

func newBudgetState() *budgetState {
	return &budgetState{
		knowledge:  make(VectorClock),
		accounts:   make(map[string]rawAccount),
		masterCats: make(map[string]rawMasterCategory),
		categories: make(map[string]rawCategory),
		payees:     make(map[string]rawPayee),
		mcb:        make(map[string]rawMonthlySubCatBudget),
		mbMonths:   make(map[string]string),
		txs:        make(map[string]rawTransaction),
		subTxs:     make(map[string]rawSubTransaction),
		schedTxs:   make(map[string]rawScheduledTransaction),
	}
}

// shouldReplace returns true if incomingVer should supersede existingVer given the incoming file's endClock.
func shouldReplace(existingVer, incomingVer string, incomingClock VectorClock) bool {
	if existingVer == "" {
		return true
	}
	if incomingVer == "" {
		return false
	}
	if existingVer == incomingVer {
		return false
	}
	eDev, eSeq, eOK := ParseEntityVersion(existingVer)
	iDev, iSeq, iOK := ParseEntityVersion(incomingVer)
	if !eOK {
		return iOK
	}
	if !iOK {
		return false
	}
	if eDev == iDev {
		return iSeq > eSeq
	}
	// If the incoming ydiff causally knows the existing entity's version, incoming supersedes it.
	if incomingClock != nil && incomingClock.KnowsVersion(eDev, eSeq) {
		return true
	}
	// Deterministic tie-break for concurrent edits across devices.
	if iSeq != eSeq {
		return iSeq > eSeq
	}
	return iDev > eDev
}

func (s *budgetState) loadYFull(yf *rawBudgetYFull) {
	s.knowledge = ParseVectorClock(yf.FileMetaData.CurrentKnowledge)
	s.meta = yf.BudgetMetaData
	s.metaVer = yf.BudgetMetaData.EntityVersion

	for _, a := range yf.Accounts {
		if a.EntityID == "" {
			continue
		}
		if cur, ok := s.accounts[a.EntityID]; !ok || shouldReplace(cur.EntityVersion, a.EntityVersion, s.knowledge) {
			s.accounts[a.EntityID] = a
		}
	}

	for _, mc := range yf.MasterCategories {
		if mc.EntityID == "" {
			continue
		}
		subs := mc.SubCategories
		mcCopy := mc
		mcCopy.SubCategories = nil
		if cur, ok := s.masterCats[mc.EntityID]; !ok || shouldReplace(cur.EntityVersion, mc.EntityVersion, s.knowledge) {
			s.masterCats[mc.EntityID] = mcCopy
		}
		for _, c := range subs {
			if c.EntityID == "" {
				continue
			}
			if c.MasterCategoryID == "" {
				c.MasterCategoryID = mc.EntityID
			}
			if cur, ok := s.categories[c.EntityID]; !ok || shouldReplace(cur.EntityVersion, c.EntityVersion, s.knowledge) {
				s.categories[c.EntityID] = c
			}
		}
	}

	for _, p := range yf.Payees {
		if p.EntityID == "" {
			continue
		}
		if cur, ok := s.payees[p.EntityID]; !ok || shouldReplace(cur.EntityVersion, p.EntityVersion, s.knowledge) {
			s.payees[p.EntityID] = p
		}
	}

	for _, mb := range yf.MonthlyBudgets {
		if mb.EntityID != "" {
			if ym := NormalizeMonth(mb.Month); ym != "" {
				s.mbMonths[mb.EntityID] = ym
			} else if ym := NormalizeMonth(mb.EntityID); ym != "" {
				s.mbMonths[mb.EntityID] = ym
			}
		}
		for _, sub := range mb.MonthlySubCategoryBudgets {
			if sub.EntityID == "" {
				continue
			}
			if sub.ParentMonthlyBudgetID == "" {
				sub.ParentMonthlyBudgetID = mb.EntityID
			}
			if cur, ok := s.mcb[sub.EntityID]; !ok || shouldReplace(cur.EntityVersion, sub.EntityVersion, s.knowledge) {
				s.mcb[sub.EntityID] = sub
			}
		}
	}

	for _, t := range yf.Transactions {
		if t.EntityID == "" {
			continue
		}
		subs := t.SubTransactions
		tCopy := t
		tCopy.SubTransactions = nil
		if cur, ok := s.txs[t.EntityID]; !ok || shouldReplace(cur.EntityVersion, t.EntityVersion, s.knowledge) {
			s.txs[t.EntityID] = tCopy
		}
		for _, st := range subs {
			if st.EntityID == "" {
				continue
			}
			if st.ParentTransactionID == "" {
				st.ParentTransactionID = t.EntityID
			}
			if cur, ok := s.subTxs[st.EntityID]; !ok || shouldReplace(cur.EntityVersion, st.EntityVersion, s.knowledge) {
				s.subTxs[st.EntityID] = st
			}
		}
	}

	for _, st := range yf.ScheduledTransactions {
		if st.EntityID == "" {
			continue
		}
		if cur, ok := s.schedTxs[st.EntityID]; !ok || shouldReplace(cur.EntityVersion, st.EntityVersion, s.knowledge) {
			s.schedTxs[st.EntityID] = st
		}
	}
}

func (s *budgetState) applyYDiff(yd *rawYDiff) error {
	endClock := ParseVectorClock(yd.EndVersion)
	for _, rawItem := range yd.Items {
		var hdr rawEntityHeader
		if err := json.Unmarshal(rawItem, &hdr); err != nil {
			return fmt.Errorf("%w: invalid item header: %w", ErrCorruptYDiff, err)
		}
		switch hdr.EntityType {
		case "budgetMetaData":
			var m rawBudgetMetaData
			if err := json.Unmarshal(rawItem, &m); err != nil {
				return fmt.Errorf("%w: budgetMetaData: %w", ErrCorruptYDiff, err)
			}
			if shouldReplace(s.metaVer, m.EntityVersion, endClock) {
				s.meta = m
				s.metaVer = m.EntityVersion
			}

		case "account":
			var a rawAccount
			if err := json.Unmarshal(rawItem, &a); err != nil {
				return fmt.Errorf("%w: account: %w", ErrCorruptYDiff, err)
			}
			if a.EntityID == "" {
				continue
			}
			if cur, ok := s.accounts[a.EntityID]; !ok || shouldReplace(cur.EntityVersion, a.EntityVersion, endClock) {
				s.accounts[a.EntityID] = a
			}

		case "masterCategory":
			var mc rawMasterCategory
			if err := json.Unmarshal(rawItem, &mc); err != nil {
				return fmt.Errorf("%w: masterCategory: %w", ErrCorruptYDiff, err)
			}
			if mc.EntityID == "" {
				continue
			}
			subs := mc.SubCategories
			mc.SubCategories = nil
			if cur, ok := s.masterCats[mc.EntityID]; !ok || shouldReplace(cur.EntityVersion, mc.EntityVersion, endClock) {
				s.masterCats[mc.EntityID] = mc
			}
			for _, c := range subs {
				if c.EntityID == "" {
					continue
				}
				if c.MasterCategoryID == "" {
					c.MasterCategoryID = mc.EntityID
				}
				if cur, ok := s.categories[c.EntityID]; !ok || shouldReplace(cur.EntityVersion, c.EntityVersion, endClock) {
					s.categories[c.EntityID] = c
				}
			}

		case "category":
			var c rawCategory
			if err := json.Unmarshal(rawItem, &c); err != nil {
				return fmt.Errorf("%w: category: %w", ErrCorruptYDiff, err)
			}
			if c.EntityID == "" {
				continue
			}
			if cur, ok := s.categories[c.EntityID]; !ok || shouldReplace(cur.EntityVersion, c.EntityVersion, endClock) {
				s.categories[c.EntityID] = c
			}

		case "payee":
			var p rawPayee
			if err := json.Unmarshal(rawItem, &p); err != nil {
				return fmt.Errorf("%w: payee: %w", ErrCorruptYDiff, err)
			}
			if p.EntityID == "" {
				continue
			}
			if cur, ok := s.payees[p.EntityID]; !ok || shouldReplace(cur.EntityVersion, p.EntityVersion, endClock) {
				s.payees[p.EntityID] = p
			}

		case "monthlyBudget":
			var mb rawMonthlyBudget
			if err := json.Unmarshal(rawItem, &mb); err != nil {
				return fmt.Errorf("%w: monthlyBudget: %w", ErrCorruptYDiff, err)
			}
			if mb.EntityID != "" {
				if ym := NormalizeMonth(mb.Month); ym != "" {
					s.mbMonths[mb.EntityID] = ym
				} else if ym := NormalizeMonth(mb.EntityID); ym != "" {
					s.mbMonths[mb.EntityID] = ym
				}
			}
			for _, sub := range mb.MonthlySubCategoryBudgets {
				if sub.EntityID == "" {
					continue
				}
				if sub.ParentMonthlyBudgetID == "" {
					sub.ParentMonthlyBudgetID = mb.EntityID
				}
				if cur, ok := s.mcb[sub.EntityID]; !ok || shouldReplace(cur.EntityVersion, sub.EntityVersion, endClock) {
					s.mcb[sub.EntityID] = sub
				}
			}

		case "monthlyCategoryBudget":
			var sub rawMonthlySubCatBudget
			if err := json.Unmarshal(rawItem, &sub); err != nil {
				return fmt.Errorf("%w: monthlyCategoryBudget: %w", ErrCorruptYDiff, err)
			}
			if sub.EntityID == "" {
				continue
			}
			if cur, ok := s.mcb[sub.EntityID]; !ok || shouldReplace(cur.EntityVersion, sub.EntityVersion, endClock) {
				s.mcb[sub.EntityID] = sub
			}

		case "transaction":
			var t rawTransaction
			if err := json.Unmarshal(rawItem, &t); err != nil {
				return fmt.Errorf("%w: transaction: %w", ErrCorruptYDiff, err)
			}
			if t.EntityID == "" {
				continue
			}
			subs := t.SubTransactions
			t.SubTransactions = nil
			if cur, ok := s.txs[t.EntityID]; !ok || shouldReplace(cur.EntityVersion, t.EntityVersion, endClock) {
				s.txs[t.EntityID] = t
			}
			for _, st := range subs {
				if st.EntityID == "" {
					continue
				}
				if st.ParentTransactionID == "" {
					st.ParentTransactionID = t.EntityID
				}
				if cur, ok := s.subTxs[st.EntityID]; !ok || shouldReplace(cur.EntityVersion, st.EntityVersion, endClock) {
					s.subTxs[st.EntityID] = st
				}
			}

		case "subTransaction":
			var st rawSubTransaction
			if err := json.Unmarshal(rawItem, &st); err != nil {
				return fmt.Errorf("%w: subTransaction: %w", ErrCorruptYDiff, err)
			}
			if st.EntityID == "" {
				continue
			}
			if cur, ok := s.subTxs[st.EntityID]; !ok || shouldReplace(cur.EntityVersion, st.EntityVersion, endClock) {
				s.subTxs[st.EntityID] = st
			}

		case "scheduledTransaction":
			var st rawScheduledTransaction
			if err := json.Unmarshal(rawItem, &st); err != nil {
				return fmt.Errorf("%w: scheduledTransaction: %w", ErrCorruptYDiff, err)
			}
			if st.EntityID == "" {
				continue
			}
			if cur, ok := s.schedTxs[st.EntityID]; !ok || shouldReplace(cur.EntityVersion, st.EntityVersion, endClock) {
				s.schedTxs[st.EntityID] = st
			}
		}
	}
	s.knowledge.Merge(endClock)
	s.ydiffsReplayed++
	return nil
}

func (s *budgetState) finalize(bundlePath string) *ParsedBudget {
	pb := &ParsedBudget{
		Path:           bundlePath,
		Name:           BundleDisplayName(bundlePath),
		CurrencyLocale: s.meta.CurrencyLocale,
		DateLocale:     s.meta.DateLocale,
		Knowledge:      s.knowledge,
		YDiffsReplayed: s.ydiffsReplayed,
	}
	if pb.CurrencyLocale == "" {
		pb.CurrencyLocale = "en_US"
	}
	if pb.DateLocale == "" {
		pb.DateLocale = "en_US"
	}
	pb.CurrencyCode = InferCurrencyCode(s.meta.CurrencyISOSymbol, s.meta.CurrencyLocale, bundlePath)

	// Accounts (active only)
	activeAccounts := make(map[string]bool)
	for _, a := range s.accounts {
		if a.IsTombstone {
			continue
		}
		activeAccounts[a.EntityID] = true
		accType := strings.TrimSpace(a.AccountType)
		if accType == "" {
			accType = "Checking"
		}
		pb.Accounts = append(pb.Accounts, Account{
			EntityID:      a.EntityID,
			Name:          strings.TrimSpace(a.AccountName),
			AccountType:   accType,
			OnBudget:      a.OnBudget,
			Hidden:        a.Hidden,
			SortableIndex: a.SortableIndex,
			Note:          a.Note,
		})
	}
	sort.Slice(pb.Accounts, func(i, j int) bool {
		if pb.Accounts[i].SortableIndex != pb.Accounts[j].SortableIndex {
			return pb.Accounts[i].SortableIndex < pb.Accounts[j].SortableIndex
		}
		return pb.Accounts[i].EntityID < pb.Accounts[j].EntityID
	})

	// Master categories (exclude system income/internal groups; mark __Hidden__ as hidden)
	activeMasterCats := make(map[string]bool)
	for _, mc := range s.masterCats {
		if mc.IsTombstone {
			continue
		}
		if mc.EntityID == MasterCatIncome || mc.EntityID == MasterCatInternal || strings.EqualFold(mc.Type, "INFLOW") {
			continue
		}
		hidden := mc.EntityID == MasterCatHidden
		name := strings.TrimSpace(mc.Name)
		if name == "" {
			if hidden {
				name = "Hidden Categories"
			} else {
				name = "Category Group"
			}
		}
		activeMasterCats[mc.EntityID] = true
		pb.MasterCategories = append(pb.MasterCategories, MasterCategory{
			EntityID:      mc.EntityID,
			Name:          name,
			Hidden:        hidden,
			SortableIndex: mc.SortableIndex,
		})
	}
	sort.Slice(pb.MasterCategories, func(i, j int) bool {
		if pb.MasterCategories[i].SortableIndex != pb.MasterCategories[j].SortableIndex {
			return pb.MasterCategories[i].SortableIndex < pb.MasterCategories[j].SortableIndex
		}
		return pb.MasterCategories[i].EntityID < pb.MasterCategories[j].EntityID
	})

	// Subcategories (skip tombstones and system income/internal children)
	for _, c := range s.categories {
		if c.IsTombstone {
			continue
		}
		if c.EntityID == CatImmediateIncome || c.EntityID == CatDeferredIncome || c.EntityID == CatSplit {
			continue
		}
		if !activeMasterCats[c.MasterCategoryID] {
			continue
		}
		hidden := c.Hidden || c.MasterCategoryID == MasterCatHidden
		pb.Categories = append(pb.Categories, Category{
			EntityID:         c.EntityID,
			MasterCategoryID: c.MasterCategoryID,
			Name:             strings.TrimSpace(c.Name),
			Hidden:           hidden,
			SortableIndex:    c.SortableIndex,
			Note:             c.Note,
		})
	}
	sort.Slice(pb.Categories, func(i, j int) bool {
		if pb.Categories[i].MasterCategoryID != pb.Categories[j].MasterCategoryID {
			return pb.Categories[i].MasterCategoryID < pb.Categories[j].MasterCategoryID
		}
		if pb.Categories[i].SortableIndex != pb.Categories[j].SortableIndex {
			return pb.Categories[i].SortableIndex < pb.Categories[j].SortableIndex
		}
		return pb.Categories[i].EntityID < pb.Categories[j].EntityID
	})

	// Payees
	for _, p := range s.payees {
		if p.IsTombstone {
			continue
		}
		pb.Payees = append(pb.Payees, Payee{
			EntityID:           p.EntityID,
			Name:               strings.TrimSpace(p.Name),
			TargetAccountID:    p.TargetAccountID,
			AutoFillCategoryID: p.AutoFillCategoryID,
		})
	}
	sort.Slice(pb.Payees, func(i, j int) bool {
		return pb.Payees[i].EntityID < pb.Payees[j].EntityID
	})

	// Monthly category budgets (normalize month to YYYY-MM)
	type mbKey struct {
		month string
		catID string
	}
	mbMerged := make(map[mbKey]MonthlyCategoryBudget)
	for _, sub := range s.mcb {
		if sub.IsTombstone || sub.CategoryID == "" {
			continue
		}
		ym := ""
		if sub.ParentMonthlyBudgetID != "" {
			ym = s.mbMonths[sub.ParentMonthlyBudgetID]
			if ym == "" {
				ym = NormalizeMonth(sub.ParentMonthlyBudgetID)
			}
		}
		if ym == "" {
			ym = NormalizeMonth(sub.EntityID)
		}
		if ym == "" {
			continue
		}
		handling := ""
		if strings.EqualFold(strings.TrimSpace(sub.OverspendingHandling), "Confined") {
			handling = "Confined"
		}
		budgeted := ToMilliunits(sub.Budgeted)
		if budgeted == 0 && handling == "" {
			continue
		}
		mbMerged[mbKey{month: ym, catID: sub.CategoryID}] = MonthlyCategoryBudget{
			Month:                ym,
			CategoryID:           sub.CategoryID,
			Budgeted:             budgeted,
			OverspendingHandling: handling,
		}
	}
	for _, m := range mbMerged {
		pb.MonthlyBudgets = append(pb.MonthlyBudgets, m)
	}
	sort.Slice(pb.MonthlyBudgets, func(i, j int) bool {
		if pb.MonthlyBudgets[i].Month != pb.MonthlyBudgets[j].Month {
			return pb.MonthlyBudgets[i].Month < pb.MonthlyBudgets[j].Month
		}
		return pb.MonthlyBudgets[i].CategoryID < pb.MonthlyBudgets[j].CategoryID
	})

	// Group active sub-transactions by parentTransactionId (ignores orphans whose parent is missing/tombstoned).
	subsByParent := make(map[string][]SubTransaction)
	for _, st := range s.subTxs {
		if st.IsTombstone || st.ParentTransactionID == "" {
			continue
		}
		subsByParent[st.ParentTransactionID] = append(subsByParent[st.ParentTransactionID], SubTransaction{
			EntityID:   st.EntityID,
			CategoryID: st.CategoryID,
			Amount:     ToMilliunits(st.Amount),
			Memo:       st.Memo,
		})
	}
	for pid := range subsByParent {
		sort.Slice(subsByParent[pid], func(i, j int) bool {
			return subsByParent[pid][i].EntityID < subsByParent[pid][j].EntityID
		})
	}

	// Transactions (active accounts & non-tombstone only)
	for _, t := range s.txs {
		if t.IsTombstone {
			continue
		}
		if !activeAccounts[t.AccountID] {
			continue
		}
		date := normalizeDate(t.Date)
		if date != "" {
			if pb.EarliestDate == "" || date < pb.EarliestDate {
				pb.EarliestDate = date
			}
			if pb.LatestDate == "" || date > pb.LatestDate {
				pb.LatestDate = date
			}
		}
		cleared := normalizeCleared(t.Cleared)
		subs := subsByParent[t.EntityID]
		catID := t.CategoryID
		if len(subs) > 0 {
			catID = CatSplit
		}
		targetAccID := t.TargetAccountID
		if targetAccID != "" && !activeAccounts[targetAccID] {
			targetAccID = ""
		}
		pb.Transactions = append(pb.Transactions, Transaction{
			EntityID:              t.EntityID,
			AccountID:             t.AccountID,
			Date:                  date,
			Amount:                ToMilliunits(t.Amount),
			PayeeID:               t.PayeeID,
			CategoryID:            catID,
			Memo:                  t.Memo,
			Cleared:               cleared,
			Flag:                  t.Flag,
			TargetAccountID:       targetAccID,
			TransferTransactionID: t.TransferTransactionID,
			SubTransactions:       subs,
		})
	}
	sort.Slice(pb.Transactions, func(i, j int) bool {
		if pb.Transactions[i].Date != pb.Transactions[j].Date {
			return pb.Transactions[i].Date < pb.Transactions[j].Date
		}
		return pb.Transactions[i].EntityID < pb.Transactions[j].EntityID
	})

	// Scheduled transactions
	for _, st := range s.schedTxs {
		if st.IsTombstone || !activeAccounts[st.AccountID] {
			continue
		}
		pb.ScheduledTransactions = append(pb.ScheduledTransactions, ScheduledTransaction{
			EntityID:   st.EntityID,
			AccountID:  st.AccountID,
			Date:       normalizeDate(st.Date),
			Frequency:  st.Frequency,
			Amount:     ToMilliunits(st.Amount),
			PayeeID:    st.PayeeID,
			CategoryID: st.CategoryID,
			Memo:       st.Memo,
		})
	}
	sort.Slice(pb.ScheduledTransactions, func(i, j int) bool {
		return pb.ScheduledTransactions[i].EntityID < pb.ScheduledTransactions[j].EntityID
	})

	return pb
}

func normalizeDate(d string) string {
	d = strings.TrimSpace(d)
	if len(d) >= 10 {
		return d[:10]
	}
	return d
}

func normalizeCleared(c string) string {
	switch strings.TrimSpace(c) {
	case "Cleared":
		return "Cleared"
	case "Reconciled":
		return "Reconciled"
	default:
		return "Uncleared"
	}
}

// ParseYFullJSON parses raw Budget.yfull JSON bytes into a ParsedBudget (without filesystem I/O).
func ParseYFullJSON(data []byte, name string) (*ParsedBudget, error) {
	var yf rawBudgetYFull
	if err := json.Unmarshal(data, &yf); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorruptYFull, err)
	}
	state := newBudgetState()
	state.loadYFull(&yf)
	return state.finalize(name), nil
}

// ParseYFullWithDiffsJSON parses a Budget.yfull JSON payload and replays the given .ydiff JSON payloads.
func ParseYFullWithDiffsJSON(yfullData []byte, ydiffPayloads [][]byte, name string) (*ParsedBudget, error) {
	var yf rawBudgetYFull
	if err := json.Unmarshal(yfullData, &yf); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorruptYFull, err)
	}
	state := newBudgetState()
	state.loadYFull(&yf)

	type parsedDiff struct {
		idx   int
		diff  rawYDiff
		start VectorClock
		end   VectorClock
	}
	var pending []parsedDiff
	for i, payload := range ydiffPayloads {
		var yd rawYDiff
		if err := json.Unmarshal(payload, &yd); err != nil {
			return nil, fmt.Errorf("%w: payload #%d: %w", ErrCorruptYDiff, i, err)
		}
		endClock := ParseVectorClock(yd.EndVersion)
		if !endClock.HasNewerThan(state.knowledge) {
			continue
		}
		pending = append(pending, parsedDiff{
			idx:   i,
			diff:  yd,
			start: ParseVectorClock(yd.StartVersion),
			end:   endClock,
		})
	}
	sort.SliceStable(pending, func(i, j int) bool {
		if c := CompareVectorClocks(pending[i].start, pending[j].start); c != 0 {
			return c < 0
		}
		if c := CompareVectorClocks(pending[i].end, pending[j].end); c != 0 {
			return c < 0
		}
		if pending[i].diff.PublishTime != pending[j].diff.PublishTime {
			return pending[i].diff.PublishTime < pending[j].diff.PublishTime
		}
		return pending[i].idx < pending[j].idx
	})
	for i := range pending {
		if err := state.applyYDiff(&pending[i].diff); err != nil {
			return nil, err
		}
	}
	return state.finalize(name), nil
}

func safeSubPath(baseDir, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: empty or absolute relative path %q", ErrUnsafeBundle, rel)
	}
	cleanBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	joined := filepath.Clean(filepath.Join(cleanBase, rel))
	if joined != cleanBase && !strings.HasPrefix(joined, cleanBase+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: path %q escapes bundle", ErrUnsafeBundle, rel)
	}
	return joined, nil
}

func readBoundedFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxJSONFileSizeBytes {
		return nil, fmt.Errorf("file %s exceeds safety size limit", filepath.Base(path))
	}
	return os.ReadFile(path)
}

// ParseBundle reads a complete classic .ynab4 directory bundle, selecting the freshest device
// Budget.yfull and replaying all newer .ydiff files across device folders.
func ParseBundle(bundlePath string) (*ParsedBudget, error) {
	cleanBundle := filepath.Clean(bundlePath)
	ymetaPath := filepath.Join(cleanBundle, "Budget.ymeta")
	ymetaBytes, err := readBoundedFile(ymetaPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMissingYMeta, err)
	}
	var ym rawYMeta
	if err := json.Unmarshal(ymetaBytes, &ym); err != nil || strings.TrimSpace(ym.RelativeDataFolderName) == "" {
		return nil, fmt.Errorf("%w: missing relativeDataFolderName", ErrInvalidYMeta)
	}

	dataDir, err := safeSubPath(cleanBundle, ym.RelativeDataFolderName)
	if err != nil {
		return nil, err
	}

	yfullPath, err := selectBestYFull(dataDir)
	if err != nil {
		return nil, err
	}

	yfullBytes, err := readBoundedFile(yfullPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMissingYFull, err)
	}
	var yf rawBudgetYFull
	if err := json.Unmarshal(yfullBytes, &yf); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorruptYFull, err)
	}

	state := newBudgetState()
	state.loadYFull(&yf)

	if err := replayNewerYDiffs(dataDir, state); err != nil {
		return nil, err
	}

	return state.finalize(cleanBundle), nil
}

func selectBestYFull(dataDir string) (string, error) {
	type candidate struct {
		path      string
		knowledge VectorClock
		shortID   string
		modUnix   int64
	}

	var candidates []candidate
	devicesDir := filepath.Join(dataDir, "devices")
	if entries, err := os.ReadDir(devicesDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".ydevice") {
				continue
			}
			data, err := readBoundedFile(filepath.Join(devicesDir, e.Name()))
			if err != nil {
				continue
			}
			var dev rawYDevice
			if err := json.Unmarshal(data, &dev); err != nil {
				continue
			}
			if !dev.HasFullKnowledge || strings.TrimSpace(dev.DeviceGUID) == "" {
				continue
			}
			devDir, err := safeSubPath(dataDir, dev.DeviceGUID)
			if err != nil {
				continue
			}
			yfPath := filepath.Join(devDir, "Budget.yfull")
			st, err := os.Stat(yfPath)
			if err != nil || st.IsDir() {
				continue
			}
			kStr := dev.KnowledgeInFullBudgetFile
			if kStr == "" {
				kStr = dev.Knowledge
			}
			candidates = append(candidates, candidate{
				path:      yfPath,
				knowledge: ParseVectorClock(kStr),
				shortID:   dev.ShortDeviceID,
				modUnix:   st.ModTime().UnixNano(),
			})
		}
	}

	// Fallback: scan all subdirectories for Budget.yfull if devices/*.ydevice yielded no match.
	if len(candidates) == 0 {
		entries, err := os.ReadDir(dataDir)
		if err != nil {
			return "", fmt.Errorf("%w: cannot read data dir: %w", ErrMissingYFull, err)
		}
		for _, e := range entries {
			if !e.IsDir() || e.Name() == "devices" {
				continue
			}
			yfPath := filepath.Join(dataDir, e.Name(), "Budget.yfull")
			st, err := os.Stat(yfPath)
			if err != nil || st.IsDir() {
				continue
			}
			var hdr struct {
				FileMetaData rawFileMetaData `json:"fileMetaData"`
			}
			if data, rerr := readBoundedFile(yfPath); rerr == nil {
				_ = json.Unmarshal(data, &hdr)
			}
			candidates = append(candidates, candidate{
				path:      yfPath,
				knowledge: ParseVectorClock(hdr.FileMetaData.CurrentKnowledge),
				shortID:   e.Name(),
				modUnix:   st.ModTime().UnixNano(),
			})
		}
	}

	if len(candidates) == 0 {
		return "", ErrMissingYFull
	}

	sort.Slice(candidates, func(i, j int) bool {
		if c := CompareVectorClocks(candidates[i].knowledge, candidates[j].knowledge); c != 0 {
			return c > 0
		}
		if candidates[i].modUnix != candidates[j].modUnix {
			return candidates[i].modUnix > candidates[j].modUnix
		}
		return candidates[i].shortID > candidates[j].shortID
	})
	return candidates[0].path, nil
}

// filenameAlreadyKnown returns true if a standard YNAB4 .ydiff filename (`<startClock>_<dev>-<seq>.ydiff`)
// is provably already incorporated in baseKnowledge, avoiding unnecessary disk reads on thousands of old diffs.
func filenameAlreadyKnown(name string, baseKnowledge VectorClock) bool {
	if !strings.HasSuffix(strings.ToLower(name), ".ydiff") {
		return false
	}
	stem := name[:len(name)-len(".ydiff")]
	idx := strings.LastIndex(stem, "_")
	if idx <= 0 || idx >= len(stem)-1 {
		return false
	}
	startStr := stem[:idx]
	endDeltaStr := stem[idx+1:]
	dev, seq, ok := ParseEntityVersion(endDeltaStr)
	if !ok {
		return false
	}
	startClock := ParseVectorClock(startStr)
	if len(startClock) == 0 {
		return false
	}
	if startClock.HasNewerThan(baseKnowledge) {
		return false
	}
	return baseKnowledge.KnowsVersion(dev, seq)
}

func replayNewerYDiffs(dataDir string, state *budgetState) error {
	baseKnowledge := make(VectorClock, len(state.knowledge))
	for k, v := range state.knowledge {
		baseKnowledge[k] = v
	}

	type diffEntry struct {
		path  string
		diff  rawYDiff
		start VectorClock
		end   VectorClock
	}

	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return nil //nolint:nilerr // no diff dirs to replay if dataDir unreadable
	}

	var newer []diffEntry
	for _, dir := range entries {
		if !dir.IsDir() || dir.Name() == "devices" {
			continue
		}
		subPath := filepath.Join(dataDir, dir.Name())
		files, err := os.ReadDir(subPath)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(strings.ToLower(f.Name()), ".ydiff") {
				continue
			}
			if filenameAlreadyKnown(f.Name(), baseKnowledge) {
				continue
			}
			fullPath := filepath.Join(subPath, f.Name())
			rawBytes, err := readBoundedFile(fullPath)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", ErrCorruptYDiff, f.Name(), err)
			}
			var yd rawYDiff
			if err := json.Unmarshal(rawBytes, &yd); err != nil {
				return fmt.Errorf("%w: %s: %w", ErrCorruptYDiff, f.Name(), err)
			}
			endClock := ParseVectorClock(yd.EndVersion)
			if !endClock.HasNewerThan(baseKnowledge) {
				continue
			}
			newer = append(newer, diffEntry{
				path:  fullPath,
				diff:  yd,
				start: ParseVectorClock(yd.StartVersion),
				end:   endClock,
			})
		}
	}

	if len(newer) == 0 {
		return nil
	}

	sort.SliceStable(newer, func(i, j int) bool {
		if c := CompareVectorClocks(newer[i].start, newer[j].start); c != 0 {
			return c < 0
		}
		if c := CompareVectorClocks(newer[i].end, newer[j].end); c != 0 {
			return c < 0
		}
		if newer[i].diff.PublishTime != newer[j].diff.PublishTime {
			return newer[i].diff.PublishTime < newer[j].diff.PublishTime
		}
		return newer[i].path < newer[j].path
	})

	for i := range newer {
		if err := state.applyYDiff(&newer[i].diff); err != nil {
			return err
		}
	}
	return nil
}
