package vault

// DetectedVault describes a candidate Huey encrypted SQLite file found on disk.
type DetectedVault struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	SizeBytes  int64  `json:"sizeBytes"`
	ModifiedAt string `json:"modifiedAt"`
	Source     string `json:"source"` // "recent", "app_data", "workspace"
	Encrypted  bool   `json:"encrypted"`
	Compatible bool   `json:"compatible"`
	Note       string `json:"note,omitempty"`
}

// VaultInfo summarizes the currently unlocked encrypted vault.
type VaultInfo struct {
	Path          string `json:"path"`
	Name          string `json:"name"`
	SizeBytes     int64  `json:"sizeBytes"`
	SchemaVersion string `json:"schemaVersion"`
	Cipher        string `json:"cipher"`
	CreatedAt     string `json:"createdAt"`
	BudgetCount   int    `json:"budgetCount"`
}

// Budget represents an independent budget inside a Huey vault (e.g., CHF, SGD, USD).
type Budget struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	CurrencyCode     string `json:"currencyCode"`
	CurrencyLocale   string `json:"currencyLocale"`
	DateLocale       string `json:"dateLocale"`
	SourceType       string `json:"sourceType"` // "native" or "ynab4"
	SourcePath       string `json:"sourcePath,omitempty"`
	CreatedAt        string `json:"createdAt"`
	LatestMonth      string `json:"latestMonth"`
	TransactionCount int    `json:"transactionCount"`
	AccountCount     int    `json:"accountCount"`
}

// FXRate defines the conversion multiplier from a currency into the vault's Base Currency.
// Example: if Base Currency is USD and CHF has RateToBase = 1.13, then 1 CHF = 1.13 USD.
type FXRate struct {
	CurrencyCode string  `json:"currencyCode"`
	RateToBase   float64 `json:"rateToBase"`
	UpdatedAt    string  `json:"updatedAt"`
}

// Account represents a financial account within the unified multi-currency budget.
type Account struct {
	ID               string `json:"id"`
	BudgetID         string `json:"budgetId"`
	Name             string `json:"name"`
	AccountType      string `json:"accountType"` // Checking, Savings, CreditCard, Cash, InvestmentAccount, OtherAsset, OtherLiability
	CurrencyCode     string `json:"currencyCode"`
	DecimalPlaces    int    `json:"decimalPlaces"`
	OnBudget         bool   `json:"onBudget"`
	Hidden           bool   `json:"hidden"`
	SortableIndex    int64  `json:"sortableIndex"`
	Note             string `json:"note,omitempty"`
	Balance          int64  `json:"balance"`          // native currency milliunits (1000 = 1.00)
	BalanceInBase    int64  `json:"balanceInBase"`    // base currency milliunits
	ClearedBalance   int64  `json:"clearedBalance"`   // native currency milliunits
	UnclearedBalance int64  `json:"unclearedBalance"` // native currency milliunits

	// Real-time market value (open off-budget Holdings-Valued accounts with priced holdings). Balance stays
	// strictly ledger (Cleared + Uncleared); Sidebar / Net Worth use EffectiveBalance(InBase).
	HasMarketValue         bool   `json:"hasMarketValue"`
	MarketValue            int64  `json:"marketValue"`            // native currency milliunits
	MarketValueInBase      int64  `json:"marketValueInBase"`      // base currency milliunits
	EffectiveBalance       int64  `json:"effectiveBalance"`       // MarketValue when HasMarketValue else Balance
	EffectiveBalanceInBase int64  `json:"effectiveBalanceInBase"` // MarketValueInBase when HasMarketValue else BalanceInBase
	AllocationMode         string `json:"allocationMode"`         // holdings_valued | ledger_remainder
}

// MasterCategory groups subcategories in the budget grid.
type MasterCategory struct {
	ID            string     `json:"id"`
	BudgetID      string     `json:"budgetId"`
	Name          string     `json:"name"`
	Hidden        bool       `json:"hidden"`
	SortableIndex int64      `json:"sortableIndex"`
	Categories    []Category `json:"categories"`
}

// Category autofill mode constants.
const (
	AutofillModeNone      = ""
	AutofillModeTarget    = "target"
	AutofillModeRecurring = "recurring"
	AutofillModeAvg       = "avg"
)

// Category represents a budget envelope.
type Category struct {
	ID                string `json:"id"`
	BudgetID          string `json:"budgetId"`
	MasterCategoryID  string `json:"masterCategoryId"`
	Name              string `json:"name"`
	Hidden            bool   `json:"hidden"`
	SortableIndex     int64  `json:"sortableIndex"`
	Note              string `json:"note,omitempty"`
	TargetAmount      *int64 `json:"targetAmount"`      // optional fixed monthly target in base currency milliunits (nil = no target)
	AutofillMode      string `json:"autofillMode"`      // "", "target", "recurring", "avg"
	AutofillAvgMonths int    `json:"autofillAvgMonths"` // lookback N months when autofillMode == "avg"
}

// Payee represents a merchant, person, or transfer counterparty.
type Payee struct {
	ID              string `json:"id"`
	BudgetID        string `json:"budgetId"`
	Name            string `json:"name"`
	TargetAccountID string `json:"targetAccountId,omitempty"`
	AutoFillCatID   string `json:"autoFillCategoryId,omitempty"`
}

// SubTransaction represents one split line inside a split transaction (including optional sub-payee or cross-currency transfer leg).
type SubTransaction struct {
	ID                string  `json:"id"`
	TransactionID     string  `json:"transactionId"`
	CategoryID        string  `json:"categoryId"`
	CategoryName      string  `json:"categoryName,omitempty"`
	Amount            int64   `json:"amount"`
	AmountMinor       int64   `json:"amountMinor,omitempty"`
	DecimalPlaces     int     `json:"decimalPlaces,omitempty"`
	BaseAmountMinor   int64   `json:"baseAmountMinor,omitempty"`
	BaseDecimalPlaces int     `json:"baseDecimalPlaces,omitempty"`
	Memo              string  `json:"memo,omitempty"`
	Flag              string  `json:"flag,omitempty"`
	PayeeID           string  `json:"payeeId,omitempty"`
	PayeeName         string  `json:"payeeName,omitempty"`
	TransferAccountID string  `json:"transferAccountId,omitempty"`
	TransferTxID      string  `json:"transferTransactionId,omitempty"`
	TransferCurrency  string  `json:"transferCurrency,omitempty"`
	ExchangeRate      float64 `json:"exchangeRate,omitempty"`
	TransferAmount    int64   `json:"transferAmount,omitempty"`
}

// Transaction represents a ledger entry in an account register (amounts in AccountCurrency milliunits).
type Transaction struct {
	ID                string           `json:"id"`
	BudgetID          string           `json:"budgetId"`
	AccountID         string           `json:"accountId"`
	AccountName       string           `json:"accountName,omitempty"`
	AccountCurrency   string           `json:"accountCurrency"`
	Date              string           `json:"date"` // YYYY-MM-DD
	Amount            int64            `json:"amount"`
	AmountMinor       int64            `json:"amountMinor"`
	DecimalPlaces     int              `json:"decimalPlaces"`
	BaseAmountMinor   int64            `json:"baseAmountMinor"`
	BaseDecimalPlaces int              `json:"baseDecimalPlaces"`
	PayeeID           string           `json:"payeeId,omitempty"`
	PayeeName         string           `json:"payeeName,omitempty"`
	CategoryID        string           `json:"categoryId,omitempty"`
	CategoryName      string           `json:"categoryName,omitempty"`
	MasterCatName     string           `json:"masterCategoryName,omitempty"`
	Memo              string           `json:"memo,omitempty"`
	Cleared           string           `json:"cleared"` // Uncleared, Cleared, Reconciled
	Flag              string           `json:"flag,omitempty"`
	TransferAccountID string           `json:"transferAccountId,omitempty"`
	TransferTxID      string           `json:"transferTransactionId,omitempty"`
	TransferCurrency  string           `json:"transferCurrency,omitempty"`
	ExchangeRate      float64          `json:"exchangeRate"`
	FXRate            float64          `json:"fxRate"`
	TransferAmount    int64            `json:"transferAmount,omitempty"`
	MatchedTxID       string           `json:"matchedTxId,omitempty"`
	SubTransactions   []SubTransaction `json:"subTransactions,omitempty"`
}

// SaveTransactionRequest is the payload for creating or updating a transaction.
type SaveTransactionRequest struct {
	ID                string           `json:"id,omitempty"`
	BudgetID          string           `json:"budgetId"`
	AccountID         string           `json:"accountId"`
	Date              string           `json:"date"`
	Amount            int64            `json:"amount"` // native currency milliunits (negative = outflow, positive = inflow)
	PayeeName         string           `json:"payeeName"`
	CategoryID        string           `json:"categoryId"`
	Memo              string           `json:"memo"`
	Cleared           string           `json:"cleared"`
	Flag              string           `json:"flag"`
	TransferAccountID string           `json:"transferAccountId,omitempty"`
	ExchangeRate      float64          `json:"exchangeRate,omitempty"`   // 1 source currency = exchangeRate target currency
	TransferAmount    int64            `json:"transferAmount,omitempty"` // signed target-leg native milliunits (opposite sign to Amount)
	SubTransactions   []SubTransaction `json:"subTransactions,omitempty"`
}

// CategoryBudgetRow represents one category's figures for a specific month.
type CategoryBudgetRow struct {
	CategoryID           string `json:"categoryId"`
	MasterCategoryID     string `json:"masterCategoryId"`
	Name                 string `json:"name"`
	Hidden               bool   `json:"hidden"`
	SortableIndex        int64  `json:"sortableIndex"`
	Budgeted             int64  `json:"budgeted"`
	Activity             int64  `json:"activity"`
	Available            int64  `json:"available"`
	OverspendingHandling string `json:"overspendingHandling,omitempty"`
	TargetAmount         *int64 `json:"targetAmount"`      // optional fixed monthly target in base currency milliunits (nil = no target)
	AutofillMode         string `json:"autofillMode"`      // "", "target", "recurring", "avg"
	AutofillAvgMonths    int    `json:"autofillAvgMonths"` // lookback N months when autofillMode == "avg"
}

// AutoBudgetResult summarizes the outcome of auto-budgeting a month from category targets.
type AutoBudgetResult struct {
	Month          string `json:"month"`
	UpdatedCount   int    `json:"updatedCount"`
	SkippedCount   int    `json:"skippedCount"`
	TotalAllocated int64  `json:"totalAllocated"` // wire milliunits sum of newly set budgeted amounts
}

// MasterCategoryBudgetGroup represents a master category row with rolled-up totals.
type MasterCategoryBudgetGroup struct {
	MasterCategoryID string              `json:"masterCategoryId"`
	Name             string              `json:"name"`
	Hidden           bool                `json:"hidden"`
	SortableIndex    int64               `json:"sortableIndex"`
	Budgeted         int64               `json:"budgeted"`
	Activity         int64               `json:"activity"`
	Available        int64               `json:"available"`
	Categories       []CategoryBudgetRow `json:"categories"`
}

// BudgetMonthView contains the full monthly zero-based budget state for a given YYYY-MM.
type BudgetMonthView struct {
	BudgetID         string                      `json:"budgetId"`
	Month            string                      `json:"month"` // YYYY-MM
	CurrencyCode     string                      `json:"currencyCode"`
	DecimalPlaces    int                         `json:"decimalPlaces"`
	ToBeBudgeted     int64                       `json:"toBeBudgeted"`
	IncomeThisMonth  int64                       `json:"incomeThisMonth"`
	TotalBudgeted    int64                       `json:"totalBudgeted"`
	TotalActivity    int64                       `json:"totalActivity"`
	TotalAvailable   int64                       `json:"totalAvailable"`
	OverspentLastMon int64                       `json:"overspentLastMonth"`
	OnBudgetCash     int64                       `json:"onBudgetCash"`
	TrackingBalance  int64                       `json:"trackingBalance"`
	NetWorth         int64                       `json:"netWorth"`
	AvailableMonths  []string                    `json:"availableMonths"`
	Groups           []MasterCategoryBudgetGroup `json:"groups"`
}

// TransactionListResult holds paginated transactions and summary counts.
type TransactionListResult struct {
	Transactions    []Transaction `json:"transactions"`
	CurrencyCode    string        `json:"currencyCode"` // Account currency when filtered by account, Base Currency when All Accounts
	TotalCount      int           `json:"totalCount"`
	TotalInflow     int64         `json:"totalInflow"`
	TotalOutflow    int64         `json:"totalOutflow"`
	AvailableMonths []string      `json:"availableMonths,omitempty"` // Distinct YYYY-MM months in budget, descending
}

// ScheduledTransaction represents a recurring or upcoming scheduled ledger entry.
type ScheduledTransaction struct {
	ID              string `json:"id"`
	BudgetID        string `json:"budgetId"`
	AccountID       string `json:"accountId"`
	AccountName     string `json:"accountName,omitempty"`
	AccountCurrency string `json:"accountCurrency"`
	Date            string `json:"date"`      // YYYY-MM-DD
	Frequency       string `json:"frequency"` // Once, Weekly, EveryOtherWeek, TwiceAMonth, Monthly, EveryOtherMonth, Quarterly, TwiceAYear, Yearly
	Amount          int64  `json:"amount"`    // native currency milliunits
	PayeeID         string `json:"payeeId,omitempty"`
	PayeeName       string `json:"payeeName,omitempty"`
	CategoryID      string `json:"categoryId,omitempty"`
	CategoryName    string `json:"categoryName,omitempty"`
	Memo            string `json:"memo,omitempty"`
}

// SaveScheduledTransactionRequest is the payload for creating or updating a scheduled transaction.
type SaveScheduledTransactionRequest struct {
	ID         string `json:"id,omitempty"`
	BudgetID   string `json:"budgetId"`
	AccountID  string `json:"accountId"`
	Date       string `json:"date"`
	Frequency  string `json:"frequency"`
	Amount     int64  `json:"amount"`
	PayeeName  string `json:"payeeName"`
	CategoryID string `json:"categoryId"`
	Memo       string `json:"memo"`
}

// MonthlyTrendPoint summarizes one month for charts.
type MonthlyTrendPoint struct {
	Month   string `json:"month"` // YYYY-MM
	Income  int64  `json:"income"`
	Expense int64  `json:"expense"` // positive magnitude
	Net     int64  `json:"net"`
}

// NetWorthPoint summarizes cumulative end-of-month balances in Base Currency milliunits.
type NetWorthPoint struct {
	Month    string `json:"month"` // YYYY-MM
	OnBudget int64  `json:"onBudget"`
	Tracking int64  `json:"tracking"`
	NetWorth int64  `json:"netWorth"`
}

// CategorySpendItem summarizes spending for a category or master category.
type CategorySpendItem struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Amount     int64   `json:"amount"` // positive magnitude of outflow
	Percentage float64 `json:"percentage"`
}

// ReportData powers the Analytics & Reports view.
type ReportData struct {
	BudgetID         string              `json:"budgetId"`
	CurrencyCode     string              `json:"currencyCode"`
	StartMonth       string              `json:"startMonth"`
	EndMonth         string              `json:"endMonth"`
	TotalIncome      int64               `json:"totalIncome"`
	TotalExpense     int64               `json:"totalExpense"`
	NetSavings       int64               `json:"netSavings"`
	SavingsRate      float64             `json:"savingsRate"`
	OnBudgetBalance  int64               `json:"onBudgetBalance"`
	TrackingBalance  int64               `json:"trackingBalance"`
	NetWorth         int64               `json:"netWorth"`
	MonthlyTrends    []MonthlyTrendPoint `json:"monthlyTrends"`
	NetWorthTrends   []NetWorthPoint     `json:"netWorthTrends"`
	CategorySpending []CategorySpendItem `json:"categorySpending"`
	TopPayees        []CategorySpendItem `json:"topPayees"`
	AvailableMonths  []string            `json:"availableMonths,omitempty"` // Distinct YYYY-MM months in budget, descending
}

// Special category constants compatible with classic YNAB4 semantics.
const (
	CatImmediateIncome = "Category/__ImmediateIncome__"
	CatDeferredIncome  = "Category/__DeferredIncome__"
	CatSplit           = "Category/__Split__"

	EventTransactionAdded   = "on_transaction_added"
	EventTransactionUpdated = "on_transaction_updated"
)

// BulkTransactionPatch specifies optional field updates for BulkUpdateTransactions.
// Nil pointer fields are left untouched.
type BulkTransactionPatch struct {
	Cleared    *string `json:"cleared,omitempty"`
	CategoryID *string `json:"categoryId,omitempty"`
	PayeeName  *string `json:"payeeName,omitempty"`
	Memo       *string `json:"memo,omitempty"`
	AccountID  *string `json:"accountId,omitempty"`
	Flag       *string `json:"flag,omitempty"`
}

// PayeeStats summarizes a payee with usage statistics for Payee Management.
type PayeeStats struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsTransfer bool   `json:"isTransfer"`
	TxCount    int    `json:"txCount"`
	LastDate   string `json:"lastDate"`
}

// PayeeCluster groups duplicate or textually similar payees for deterministic cleanup/merging.
type PayeeCluster struct {
	Key             string       `json:"key"`
	RecommendedName string       `json:"recommendedName"`
	TotalTx         int          `json:"totalTx"`
	Payees          []PayeeStats `json:"payees"`
}

// AutomationHook represents a user-defined event-driven Starlark automation script.
type AutomationHook struct {
	ID        string `json:"id"`
	BudgetID  string `json:"budgetId"`
	Name      string `json:"name"`
	EventType string `json:"eventType"`
	Script    string `json:"script"`
	Enabled   bool   `json:"enabled"`
	Priority  int    `json:"priority"`
	SortOrder int    `json:"sortOrder"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// AutomationTxEvent is the transaction payload exposed to Starlark automation hooks as `tx`.
type AutomationTxEvent struct {
	ID         string  `json:"id"`
	Date       string  `json:"date"`
	Payee      string  `json:"payee"`
	Account    string  `json:"account"`
	Category   string  `json:"category"`
	Memo       string  `json:"memo"`
	Amount     float64 `json:"amount"`
	Cleared    string  `json:"cleared"`
	IsTransfer bool    `json:"isTransfer"`
}

// AutomationTestResult is the dry-run result returned by TestAutomationHook.
type AutomationTestResult struct {
	Matched         bool              `json:"matched"`
	Before          AutomationTxEvent `json:"before"`
	After           AutomationTxEvent `json:"after"`
	Changes         map[string]string `json:"changes"`
	ResolvedCatID   string            `json:"resolvedCategoryId,omitempty"`
	ResolvedCatName string            `json:"resolvedCategoryName,omitempty"`
	Error           string            `json:"error,omitempty"`
}
