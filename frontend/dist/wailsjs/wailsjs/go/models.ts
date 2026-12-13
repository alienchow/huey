export namespace main {
	
	export class StartupState {
	    detectedVaults: vault.DetectedVault[];
	    defaultVaultPath: string;
	    detectedYNAB: ynab4.DetectedYNAB[];
	    appVersion: string;
	    vaultUnlocked: boolean;
	    vaultInfo?: vault.VaultInfo;
	
	    static createFrom(source: any = {}) {
	        return new StartupState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.detectedVaults = this.convertValues(source["detectedVaults"], vault.DetectedVault);
	        this.defaultVaultPath = source["defaultVaultPath"];
	        this.detectedYNAB = this.convertValues(source["detectedYNAB"], ynab4.DetectedYNAB);
	        this.appVersion = source["appVersion"];
	        this.vaultUnlocked = source["vaultUnlocked"];
	        this.vaultInfo = this.convertValues(source["vaultInfo"], vault.VaultInfo);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace vault {
	
	export class Account {
	    id: string;
	    budgetId: string;
	    name: string;
	    accountType: string;
	    currencyCode: string;
	    decimalPlaces: number;
	    onBudget: boolean;
	    hidden: boolean;
	    sortableIndex: number;
	    note?: string;
	    balance: number;
	    balanceInBase: number;
	    clearedBalance: number;
	    unclearedBalance: number;
	    hasMarketValue: boolean;
	    marketValue: number;
	    marketValueInBase: number;
	    effectiveBalance: number;
	    effectiveBalanceInBase: number;
	    allocationMode: string;
	
	    static createFrom(source: any = {}) {
	        return new Account(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.accountType = source["accountType"];
	        this.currencyCode = source["currencyCode"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.onBudget = source["onBudget"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.note = source["note"];
	        this.balance = source["balance"];
	        this.balanceInBase = source["balanceInBase"];
	        this.clearedBalance = source["clearedBalance"];
	        this.unclearedBalance = source["unclearedBalance"];
	        this.hasMarketValue = source["hasMarketValue"];
	        this.marketValue = source["marketValue"];
	        this.marketValueInBase = source["marketValueInBase"];
	        this.effectiveBalance = source["effectiveBalance"];
	        this.effectiveBalanceInBase = source["effectiveBalanceInBase"];
	        this.allocationMode = source["allocationMode"];
	    }
	}
	export class AggregatedAssetAccountBreakdown {
	    positionId: string;
	    accountId: string;
	    accountName: string;
	    accountType: string;
	    budgetId: string;
	    budgetName: string;
	    onBudget: boolean;
	    unitsDecimal: string;
	    valueQuoteDecimal: string;
	    valueBaseDecimal: string;
	    earmarkedUnitsDecimal: string;
	    earmarkedPctDecimal: string;
	    earmarkedValueBaseDecimal: string;
	    unmarkedUnitsDecimal: string;
	    unmarkedPctDecimal: string;
	    unmarkedValueBaseDecimal: string;
	    overEarmarked: boolean;
	    overEarmarkWarning?: string;
	
	    static createFrom(source: any = {}) {
	        return new AggregatedAssetAccountBreakdown(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.positionId = source["positionId"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.accountType = source["accountType"];
	        this.budgetId = source["budgetId"];
	        this.budgetName = source["budgetName"];
	        this.onBudget = source["onBudget"];
	        this.unitsDecimal = source["unitsDecimal"];
	        this.valueQuoteDecimal = source["valueQuoteDecimal"];
	        this.valueBaseDecimal = source["valueBaseDecimal"];
	        this.earmarkedUnitsDecimal = source["earmarkedUnitsDecimal"];
	        this.earmarkedPctDecimal = source["earmarkedPctDecimal"];
	        this.earmarkedValueBaseDecimal = source["earmarkedValueBaseDecimal"];
	        this.unmarkedUnitsDecimal = source["unmarkedUnitsDecimal"];
	        this.unmarkedPctDecimal = source["unmarkedPctDecimal"];
	        this.unmarkedValueBaseDecimal = source["unmarkedValueBaseDecimal"];
	        this.overEarmarked = source["overEarmarked"];
	        this.overEarmarkWarning = source["overEarmarkWarning"];
	    }
	}
	export class AggregatedAssetEarmarkSlice {
	    earmarkId: string;
	    portfolioId: string;
	    portfolioName: string;
	    assetClassId: string;
	    assetClassName: string;
	    assetClassColor: string;
	    accountId: string;
	    accountName?: string;
	    mode: string;
	    amountDecimal: string;
	    currencyCode: string;
	    withinClassFormula: string;
	    requestedUnitsDecimal: string;
	    effectiveUnitsDecimal: string;
	    effectivePctDecimal: string;
	    effectiveValueBaseDecimal: string;
	    wasScaled: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AggregatedAssetEarmarkSlice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.earmarkId = source["earmarkId"];
	        this.portfolioId = source["portfolioId"];
	        this.portfolioName = source["portfolioName"];
	        this.assetClassId = source["assetClassId"];
	        this.assetClassName = source["assetClassName"];
	        this.assetClassColor = source["assetClassColor"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.mode = source["mode"];
	        this.amountDecimal = source["amountDecimal"];
	        this.currencyCode = source["currencyCode"];
	        this.withinClassFormula = source["withinClassFormula"];
	        this.requestedUnitsDecimal = source["requestedUnitsDecimal"];
	        this.effectiveUnitsDecimal = source["effectiveUnitsDecimal"];
	        this.effectivePctDecimal = source["effectivePctDecimal"];
	        this.effectiveValueBaseDecimal = source["effectiveValueBaseDecimal"];
	        this.wasScaled = source["wasScaled"];
	    }
	}
	export class AggregatedAssetView {
	    assetCode: string;
	    assetName: string;
	    assetKind: string;
	    quoteCurrency: string;
	    baseCurrency: string;
	    precision: number;
	    unitPriceDecimal: string;
	    totalUnitsDecimal: string;
	    totalValueQuoteDecimal: string;
	    totalValueBaseDecimal: string;
	    earmarkedUnitsDecimal: string;
	    earmarkedPctDecimal: string;
	    earmarkedValueBaseDecimal: string;
	    unmarkedUnitsDecimal: string;
	    unmarkedPctDecimal: string;
	    unmarkedValueBaseDecimal: string;
	    overEarmarked: boolean;
	    overEarmarkWarning?: string;
	    accounts: AggregatedAssetAccountBreakdown[];
	    earmarks: AggregatedAssetEarmarkSlice[];
	
	    static createFrom(source: any = {}) {
	        return new AggregatedAssetView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.assetCode = source["assetCode"];
	        this.assetName = source["assetName"];
	        this.assetKind = source["assetKind"];
	        this.quoteCurrency = source["quoteCurrency"];
	        this.baseCurrency = source["baseCurrency"];
	        this.precision = source["precision"];
	        this.unitPriceDecimal = source["unitPriceDecimal"];
	        this.totalUnitsDecimal = source["totalUnitsDecimal"];
	        this.totalValueQuoteDecimal = source["totalValueQuoteDecimal"];
	        this.totalValueBaseDecimal = source["totalValueBaseDecimal"];
	        this.earmarkedUnitsDecimal = source["earmarkedUnitsDecimal"];
	        this.earmarkedPctDecimal = source["earmarkedPctDecimal"];
	        this.earmarkedValueBaseDecimal = source["earmarkedValueBaseDecimal"];
	        this.unmarkedUnitsDecimal = source["unmarkedUnitsDecimal"];
	        this.unmarkedPctDecimal = source["unmarkedPctDecimal"];
	        this.unmarkedValueBaseDecimal = source["unmarkedValueBaseDecimal"];
	        this.overEarmarked = source["overEarmarked"];
	        this.overEarmarkWarning = source["overEarmarkWarning"];
	        this.accounts = this.convertValues(source["accounts"], AggregatedAssetAccountBreakdown);
	        this.earmarks = this.convertValues(source["earmarks"], AggregatedAssetEarmarkSlice);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class InvestmentHolding {
	    id: string;
	    budgetId: string;
	    accountId: string;
	    accountName?: string;
	    name: string;
	    ticker: string;
	    assetClassId: string;
	    assetClassName?: string;
	    assetClassColor?: string;
	    assetClassKind?: string;
	    currencyCode: string;
	    valueMinor: number;
	    decimalPlaces: number;
	    units: number;
	    unitPriceMinor: number;
	    baseValueMinor: number;
	    baseDecimalPlaces: number;
	    fxRate: number;
	    useAccountBalance: boolean;
	    notes: string;
	    valuationMode: string;
	    unitPriceMicros: number;
	    pricePluginId: string;
	    priceParamsJson: string;
	    categoryId: string;
	    categoryName?: string;
	    priceUpdatedAt: string;
	    priceError: string;
	    virtual?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new InvestmentHolding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.name = source["name"];
	        this.ticker = source["ticker"];
	        this.assetClassId = source["assetClassId"];
	        this.assetClassName = source["assetClassName"];
	        this.assetClassColor = source["assetClassColor"];
	        this.assetClassKind = source["assetClassKind"];
	        this.currencyCode = source["currencyCode"];
	        this.valueMinor = source["valueMinor"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.units = source["units"];
	        this.unitPriceMinor = source["unitPriceMinor"];
	        this.baseValueMinor = source["baseValueMinor"];
	        this.baseDecimalPlaces = source["baseDecimalPlaces"];
	        this.fxRate = source["fxRate"];
	        this.useAccountBalance = source["useAccountBalance"];
	        this.notes = source["notes"];
	        this.valuationMode = source["valuationMode"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.pricePluginId = source["pricePluginId"];
	        this.priceParamsJson = source["priceParamsJson"];
	        this.categoryId = source["categoryId"];
	        this.categoryName = source["categoryName"];
	        this.priceUpdatedAt = source["priceUpdatedAt"];
	        this.priceError = source["priceError"];
	        this.virtual = source["virtual"];
	    }
	}
	export class AllocationAccountSummary {
	    id: string;
	    accountId: string;
	    name: string;
	    accountType: string;
	    currencyCode: string;
	    decimalPlaces: number;
	    onBudget: boolean;
	    allocationMode: string;
	    hasMarketValue: boolean;
	    marketValueMinor: number;
	    balanceMinor: number;
	    balanceBaseMinor: number;
	    assignedMinor: number;
	    assignedBaseMinor: number;
	    marketValueBaseMinor: number;
	    unassignedBaseMinor: number;
	    unrealizedGainBaseMinor: number;
	    holdings: InvestmentHolding[];
	
	    static createFrom(source: any = {}) {
	        return new AllocationAccountSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.accountId = source["accountId"];
	        this.name = source["name"];
	        this.accountType = source["accountType"];
	        this.currencyCode = source["currencyCode"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.onBudget = source["onBudget"];
	        this.allocationMode = source["allocationMode"];
	        this.hasMarketValue = source["hasMarketValue"];
	        this.marketValueMinor = source["marketValueMinor"];
	        this.balanceMinor = source["balanceMinor"];
	        this.balanceBaseMinor = source["balanceBaseMinor"];
	        this.assignedMinor = source["assignedMinor"];
	        this.assignedBaseMinor = source["assignedBaseMinor"];
	        this.marketValueBaseMinor = source["marketValueBaseMinor"];
	        this.unassignedBaseMinor = source["unassignedBaseMinor"];
	        this.unrealizedGainBaseMinor = source["unrealizedGainBaseMinor"];
	        this.holdings = this.convertValues(source["holdings"], InvestmentHolding);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class Asset {
	    id: string;
	    budgetId: string;
	    code: string;
	    name: string;
	    kind: string;
	    quoteCurrency: string;
	    precision: number;
	    assetClassId?: string;
	    assetClassName?: string;
	    ticker?: string;
	    valuationMode: string;
	    unitPriceMicros: number;
	    unitPriceDecimal?: string;
	    pricePluginId?: string;
	    priceParamsJson?: string;
	    priceUpdatedAt?: string;
	    priceError?: string;
	    notes?: string;
	    totalQuantityScaled?: number;
	    totalUnits?: number;
	    totalUnitsDecimal?: string;
	    totalMarketBaseMinor?: number;
	    positionCount?: number;
	
	    static createFrom(source: any = {}) {
	        return new Asset(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.code = source["code"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.quoteCurrency = source["quoteCurrency"];
	        this.precision = source["precision"];
	        this.assetClassId = source["assetClassId"];
	        this.assetClassName = source["assetClassName"];
	        this.ticker = source["ticker"];
	        this.valuationMode = source["valuationMode"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.unitPriceDecimal = source["unitPriceDecimal"];
	        this.pricePluginId = source["pricePluginId"];
	        this.priceParamsJson = source["priceParamsJson"];
	        this.priceUpdatedAt = source["priceUpdatedAt"];
	        this.priceError = source["priceError"];
	        this.notes = source["notes"];
	        this.totalQuantityScaled = source["totalQuantityScaled"];
	        this.totalUnits = source["totalUnits"];
	        this.totalUnitsDecimal = source["totalUnitsDecimal"];
	        this.totalMarketBaseMinor = source["totalMarketBaseMinor"];
	        this.positionCount = source["positionCount"];
	    }
	}
	export class RebalanceAction {
	    fromClassId: string;
	    fromClassName: string;
	    toClassId: string;
	    toClassName: string;
	    amountBaseMinor: number;
	
	    static createFrom(source: any = {}) {
	        return new RebalanceAction(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fromClassId = source["fromClassId"];
	        this.fromClassName = source["fromClassName"];
	        this.toClassId = source["toClassId"];
	        this.toClassName = source["toClassName"];
	        this.amountBaseMinor = source["amountBaseMinor"];
	    }
	}
	export class AssetClassSummary {
	    id: string;
	    budgetId: string;
	    name: string;
	    color: string;
	    assetKind: string;
	    targetPctBps: number;
	    targetFormula: string;
	    isAutoSplit: boolean;
	    formulaError?: string;
	    sortOrder: number;
	    currentBaseMinor: number;
	    currentPctBps: number;
	    driftPctBps: number;
	    targetBaseMinor: number;
	    deltaBaseMinor: number;
	    holdings: InvestmentHolding[];
	
	    static createFrom(source: any = {}) {
	        return new AssetClassSummary(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.color = source["color"];
	        this.assetKind = source["assetKind"];
	        this.targetPctBps = source["targetPctBps"];
	        this.targetFormula = source["targetFormula"];
	        this.isAutoSplit = source["isAutoSplit"];
	        this.formulaError = source["formulaError"];
	        this.sortOrder = source["sortOrder"];
	        this.currentBaseMinor = source["currentBaseMinor"];
	        this.currentPctBps = source["currentPctBps"];
	        this.driftPctBps = source["driftPctBps"];
	        this.targetBaseMinor = source["targetBaseMinor"];
	        this.deltaBaseMinor = source["deltaBaseMinor"];
	        this.holdings = this.convertValues(source["holdings"], InvestmentHolding);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AssetAllocationView {
	    budgetId: string;
	    baseCurrency: string;
	    baseDecimalPlaces: number;
	    totalBaseMinor: number;
	    newCashMinor: number;
	    projectedBaseMinor: number;
	    fixedBaseMinor: number;
	    variableBaseMinor: number;
	    fixedPctBps: number;
	    variablePctBps: number;
	    fixedTargetPctBps: number;
	    variableTargetPctBps: number;
	    userAge: number;
	    ageRule: string;
	    targetSumBps: number;
	    classes: AssetClassSummary[];
	    actions: RebalanceAction[];
	    accounts: AllocationAccountSummary[];
	    unlinkedHoldings: InvestmentHolding[];
	    warnings: string[];
	
	    static createFrom(source: any = {}) {
	        return new AssetAllocationView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.baseCurrency = source["baseCurrency"];
	        this.baseDecimalPlaces = source["baseDecimalPlaces"];
	        this.totalBaseMinor = source["totalBaseMinor"];
	        this.newCashMinor = source["newCashMinor"];
	        this.projectedBaseMinor = source["projectedBaseMinor"];
	        this.fixedBaseMinor = source["fixedBaseMinor"];
	        this.variableBaseMinor = source["variableBaseMinor"];
	        this.fixedPctBps = source["fixedPctBps"];
	        this.variablePctBps = source["variablePctBps"];
	        this.fixedTargetPctBps = source["fixedTargetPctBps"];
	        this.variableTargetPctBps = source["variableTargetPctBps"];
	        this.userAge = source["userAge"];
	        this.ageRule = source["ageRule"];
	        this.targetSumBps = source["targetSumBps"];
	        this.classes = this.convertValues(source["classes"], AssetClassSummary);
	        this.actions = this.convertValues(source["actions"], RebalanceAction);
	        this.accounts = this.convertValues(source["accounts"], AllocationAccountSummary);
	        this.unlinkedHoldings = this.convertValues(source["unlinkedHoldings"], InvestmentHolding);
	        this.warnings = source["warnings"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AssetClass {
	    id: string;
	    budgetId: string;
	    name: string;
	    color: string;
	    assetKind: string;
	    targetPctBps: number;
	    targetFormula: string;
	    sortOrder: number;
	
	    static createFrom(source: any = {}) {
	        return new AssetClass(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.color = source["color"];
	        this.assetKind = source["assetKind"];
	        this.targetPctBps = source["targetPctBps"];
	        this.targetFormula = source["targetFormula"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	
	export class AssetPrice {
	    assetId: string;
	    date: string;
	    priceMicros: number;
	    priceDecimal?: string;
	    rate?: number;
	    rateDecimal?: string;
	    quoteCurrency: string;
	    source: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new AssetPrice(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.assetId = source["assetId"];
	        this.date = source["date"];
	        this.priceMicros = source["priceMicros"];
	        this.priceDecimal = source["priceDecimal"];
	        this.rate = source["rate"];
	        this.rateDecimal = source["rateDecimal"];
	        this.quoteCurrency = source["quoteCurrency"];
	        this.source = source["source"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class AutoBudgetResult {
	    month: string;
	    updatedCount: number;
	    skippedCount: number;
	    totalAllocated: number;
	
	    static createFrom(source: any = {}) {
	        return new AutoBudgetResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.month = source["month"];
	        this.updatedCount = source["updatedCount"];
	        this.skippedCount = source["skippedCount"];
	        this.totalAllocated = source["totalAllocated"];
	    }
	}
	export class AutomationHook {
	    id: string;
	    budgetId: string;
	    name: string;
	    eventType: string;
	    script: string;
	    enabled: boolean;
	    priority: number;
	    sortOrder: number;
	    createdAt: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new AutomationHook(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.eventType = source["eventType"];
	        this.script = source["script"];
	        this.enabled = source["enabled"];
	        this.priority = source["priority"];
	        this.sortOrder = source["sortOrder"];
	        this.createdAt = source["createdAt"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class AutomationTxEvent {
	    id: string;
	    event?: string;
	    date: string;
	    payee: string;
	    account: string;
	    category: string;
	    memo: string;
	    amount: number;
	    cleared: string;
	    isTransfer: boolean;
	    positionId?: string;
	    assetCode?: string;
	    assetKind?: string;
	    quantityScaled?: number;
	    unitPriceMicros?: number;
	
	    static createFrom(source: any = {}) {
	        return new AutomationTxEvent(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.event = source["event"];
	        this.date = source["date"];
	        this.payee = source["payee"];
	        this.account = source["account"];
	        this.category = source["category"];
	        this.memo = source["memo"];
	        this.amount = source["amount"];
	        this.cleared = source["cleared"];
	        this.isTransfer = source["isTransfer"];
	        this.positionId = source["positionId"];
	        this.assetCode = source["assetCode"];
	        this.assetKind = source["assetKind"];
	        this.quantityScaled = source["quantityScaled"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	    }
	}
	export class AutomationTestResult {
	    matched: boolean;
	    before: AutomationTxEvent;
	    after: AutomationTxEvent;
	    changes: Record<string, string>;
	    resolvedCategoryId?: string;
	    resolvedCategoryName?: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new AutomationTestResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.matched = source["matched"];
	        this.before = this.convertValues(source["before"], AutomationTxEvent);
	        this.after = this.convertValues(source["after"], AutomationTxEvent);
	        this.changes = source["changes"];
	        this.resolvedCategoryId = source["resolvedCategoryId"];
	        this.resolvedCategoryName = source["resolvedCategoryName"];
	        this.error = source["error"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class BackupSnapshot {
	    id: string;
	    label: string;
	    auto: boolean;
	    createdAt: string;
	    sizeBytes: number;
	
	    static createFrom(source: any = {}) {
	        return new BackupSnapshot(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.label = source["label"];
	        this.auto = source["auto"];
	        this.createdAt = source["createdAt"];
	        this.sizeBytes = source["sizeBytes"];
	    }
	}
	export class Budget {
	    id: string;
	    name: string;
	    currencyCode: string;
	    currencyLocale: string;
	    dateLocale: string;
	    sourceType: string;
	    sourcePath?: string;
	    createdAt: string;
	    latestMonth: string;
	    transactionCount: number;
	    accountCount: number;
	
	    static createFrom(source: any = {}) {
	        return new Budget(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.currencyCode = source["currencyCode"];
	        this.currencyLocale = source["currencyLocale"];
	        this.dateLocale = source["dateLocale"];
	        this.sourceType = source["sourceType"];
	        this.sourcePath = source["sourcePath"];
	        this.createdAt = source["createdAt"];
	        this.latestMonth = source["latestMonth"];
	        this.transactionCount = source["transactionCount"];
	        this.accountCount = source["accountCount"];
	    }
	}
	export class CategoryBudgetRow {
	    categoryId: string;
	    masterCategoryId: string;
	    name: string;
	    hidden: boolean;
	    sortableIndex: number;
	    budgeted: number;
	    activity: number;
	    available: number;
	    overspendingHandling?: string;
	    targetAmount?: number;
	    autofillMode: string;
	    autofillAvgMonths: number;
	    isSavings: boolean;
	
	    static createFrom(source: any = {}) {
	        return new CategoryBudgetRow(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.categoryId = source["categoryId"];
	        this.masterCategoryId = source["masterCategoryId"];
	        this.name = source["name"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.budgeted = source["budgeted"];
	        this.activity = source["activity"];
	        this.available = source["available"];
	        this.overspendingHandling = source["overspendingHandling"];
	        this.targetAmount = source["targetAmount"];
	        this.autofillMode = source["autofillMode"];
	        this.autofillAvgMonths = source["autofillAvgMonths"];
	        this.isSavings = source["isSavings"];
	    }
	}
	export class MasterCategoryBudgetGroup {
	    masterCategoryId: string;
	    name: string;
	    hidden: boolean;
	    sortableIndex: number;
	    budgeted: number;
	    activity: number;
	    available: number;
	    categories: CategoryBudgetRow[];
	
	    static createFrom(source: any = {}) {
	        return new MasterCategoryBudgetGroup(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.masterCategoryId = source["masterCategoryId"];
	        this.name = source["name"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.budgeted = source["budgeted"];
	        this.activity = source["activity"];
	        this.available = source["available"];
	        this.categories = this.convertValues(source["categories"], CategoryBudgetRow);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class BudgetMonthView {
	    budgetId: string;
	    month: string;
	    currencyCode: string;
	    decimalPlaces: number;
	    toBeBudgeted: number;
	    incomeThisMonth: number;
	    totalBudgeted: number;
	    totalActivity: number;
	    totalAvailable: number;
	    overspentLastMonth: number;
	    onBudgetCash: number;
	    trackingBalance: number;
	    netWorth: number;
	    availableMonths: string[];
	    groups: MasterCategoryBudgetGroup[];
	
	    static createFrom(source: any = {}) {
	        return new BudgetMonthView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.month = source["month"];
	        this.currencyCode = source["currencyCode"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.toBeBudgeted = source["toBeBudgeted"];
	        this.incomeThisMonth = source["incomeThisMonth"];
	        this.totalBudgeted = source["totalBudgeted"];
	        this.totalActivity = source["totalActivity"];
	        this.totalAvailable = source["totalAvailable"];
	        this.overspentLastMonth = source["overspentLastMonth"];
	        this.onBudgetCash = source["onBudgetCash"];
	        this.trackingBalance = source["trackingBalance"];
	        this.netWorth = source["netWorth"];
	        this.availableMonths = source["availableMonths"];
	        this.groups = this.convertValues(source["groups"], MasterCategoryBudgetGroup);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class BulkTransactionPatch {
	    cleared?: string;
	    categoryId?: string;
	    payeeName?: string;
	    memo?: string;
	    accountId?: string;
	    flag?: string;
	
	    static createFrom(source: any = {}) {
	        return new BulkTransactionPatch(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.cleared = source["cleared"];
	        this.categoryId = source["categoryId"];
	        this.payeeName = source["payeeName"];
	        this.memo = source["memo"];
	        this.accountId = source["accountId"];
	        this.flag = source["flag"];
	    }
	}
	export class Category {
	    id: string;
	    budgetId: string;
	    masterCategoryId: string;
	    name: string;
	    hidden: boolean;
	    sortableIndex: number;
	    note?: string;
	    targetAmount?: number;
	    autofillMode: string;
	    autofillAvgMonths: number;
	    allocationAssetClassId?: string;
	    isSavings: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Category(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.masterCategoryId = source["masterCategoryId"];
	        this.name = source["name"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.note = source["note"];
	        this.targetAmount = source["targetAmount"];
	        this.autofillMode = source["autofillMode"];
	        this.autofillAvgMonths = source["autofillAvgMonths"];
	        this.allocationAssetClassId = source["allocationAssetClassId"];
	        this.isSavings = source["isSavings"];
	    }
	}
	
	export class CategorySpendItem {
	    id: string;
	    name: string;
	    amount: number;
	    percentage: number;
	
	    static createFrom(source: any = {}) {
	        return new CategorySpendItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.amount = source["amount"];
	        this.percentage = source["percentage"];
	    }
	}
	export class CreatePositionRequest {
	    budgetId: string;
	    accountId: string;
	    assetId: string;
	    onBudget: boolean;
	    inAllocation?: boolean;
	    assetClassOverrideId?: string;
	    note?: string;
	    openingQuantityScaled?: number;
	    openingUnitsDecimal?: string;
	    openingUnitPriceMicros?: number;
	    openingUnitPriceDecimal?: string;
	    openingDate?: string;
	
	    static createFrom(source: any = {}) {
	        return new CreatePositionRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.assetId = source["assetId"];
	        this.onBudget = source["onBudget"];
	        this.inAllocation = source["inAllocation"];
	        this.assetClassOverrideId = source["assetClassOverrideId"];
	        this.note = source["note"];
	        this.openingQuantityScaled = source["openingQuantityScaled"];
	        this.openingUnitsDecimal = source["openingUnitsDecimal"];
	        this.openingUnitPriceMicros = source["openingUnitPriceMicros"];
	        this.openingUnitPriceDecimal = source["openingUnitPriceDecimal"];
	        this.openingDate = source["openingDate"];
	    }
	}
	export class DetectedVault {
	    path: string;
	    name: string;
	    sizeBytes: number;
	    modifiedAt: string;
	    source: string;
	    encrypted: boolean;
	    compatible: boolean;
	    note?: string;
	
	    static createFrom(source: any = {}) {
	        return new DetectedVault(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.name = source["name"];
	        this.sizeBytes = source["sizeBytes"];
	        this.modifiedAt = source["modifiedAt"];
	        this.source = source["source"];
	        this.encrypted = source["encrypted"];
	        this.compatible = source["compatible"];
	        this.note = source["note"];
	    }
	}
	export class FXRate {
	    currencyCode: string;
	    rateToBase: number;
	    rateDecimal?: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new FXRate(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.currencyCode = source["currencyCode"];
	        this.rateToBase = source["rateToBase"];
	        this.rateDecimal = source["rateDecimal"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class GlobalAccountInfo {
	    id: string;
	    budgetId: string;
	    budgetName: string;
	    name: string;
	    accountType: string;
	
	    static createFrom(source: any = {}) {
	        return new GlobalAccountInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.budgetName = source["budgetName"];
	        this.name = source["name"];
	        this.accountType = source["accountType"];
	    }
	}
	export class SubTransaction {
	    id: string;
	    transactionId: string;
	    categoryId: string;
	    categoryName?: string;
	    amount: number;
	    amountMinor?: number;
	    decimalPlaces?: number;
	    baseAmountMinor?: number;
	    baseDecimalPlaces?: number;
	    memo?: string;
	    flag?: string;
	    payeeId?: string;
	    payeeName?: string;
	    transferAccountId?: string;
	    transferPositionId?: string;
	    transferTransactionId?: string;
	    transferCurrency?: string;
	    exchangeRate?: number;
	    transferAmount?: number;
	
	    static createFrom(source: any = {}) {
	        return new SubTransaction(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.transactionId = source["transactionId"];
	        this.categoryId = source["categoryId"];
	        this.categoryName = source["categoryName"];
	        this.amount = source["amount"];
	        this.amountMinor = source["amountMinor"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.baseAmountMinor = source["baseAmountMinor"];
	        this.baseDecimalPlaces = source["baseDecimalPlaces"];
	        this.memo = source["memo"];
	        this.flag = source["flag"];
	        this.payeeId = source["payeeId"];
	        this.payeeName = source["payeeName"];
	        this.transferAccountId = source["transferAccountId"];
	        this.transferPositionId = source["transferPositionId"];
	        this.transferTransactionId = source["transferTransactionId"];
	        this.transferCurrency = source["transferCurrency"];
	        this.exchangeRate = source["exchangeRate"];
	        this.transferAmount = source["transferAmount"];
	    }
	}
	export class Transaction {
	    id: string;
	    budgetId: string;
	    accountId: string;
	    accountName?: string;
	    accountCurrency: string;
	    positionId?: string;
	    assetId?: string;
	    assetCode?: string;
	    assetKind?: string;
	    assetPrecision: number;
	    date: string;
	    amount: number;
	    amountMinor: number;
	    amountDecimal?: string;
	    decimalPlaces: number;
	    quantityScaled: number;
	    quantityDecimal?: string;
	    unitPriceMicros?: number;
	    unitPriceDecimal?: string;
	    baseAmountMinor: number;
	    baseAmountDecimal?: string;
	    baseDecimalPlaces: number;
	    payeeId?: string;
	    payeeName?: string;
	    categoryId?: string;
	    categoryName?: string;
	    masterCategoryName?: string;
	    memo?: string;
	    cleared: string;
	    flag?: string;
	    transferAccountId?: string;
	    transferPositionId?: string;
	    transferTransactionId?: string;
	    transferCurrency?: string;
	    exchangeRate: number;
	    fxRate: number;
	    transferAmount?: number;
	    matchedTxId?: string;
	    subTransactions?: SubTransaction[];
	
	    static createFrom(source: any = {}) {
	        return new Transaction(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.accountCurrency = source["accountCurrency"];
	        this.positionId = source["positionId"];
	        this.assetId = source["assetId"];
	        this.assetCode = source["assetCode"];
	        this.assetKind = source["assetKind"];
	        this.assetPrecision = source["assetPrecision"];
	        this.date = source["date"];
	        this.amount = source["amount"];
	        this.amountMinor = source["amountMinor"];
	        this.amountDecimal = source["amountDecimal"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.quantityScaled = source["quantityScaled"];
	        this.quantityDecimal = source["quantityDecimal"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.unitPriceDecimal = source["unitPriceDecimal"];
	        this.baseAmountMinor = source["baseAmountMinor"];
	        this.baseAmountDecimal = source["baseAmountDecimal"];
	        this.baseDecimalPlaces = source["baseDecimalPlaces"];
	        this.payeeId = source["payeeId"];
	        this.payeeName = source["payeeName"];
	        this.categoryId = source["categoryId"];
	        this.categoryName = source["categoryName"];
	        this.masterCategoryName = source["masterCategoryName"];
	        this.memo = source["memo"];
	        this.cleared = source["cleared"];
	        this.flag = source["flag"];
	        this.transferAccountId = source["transferAccountId"];
	        this.transferPositionId = source["transferPositionId"];
	        this.transferTransactionId = source["transferTransactionId"];
	        this.transferCurrency = source["transferCurrency"];
	        this.exchangeRate = source["exchangeRate"];
	        this.fxRate = source["fxRate"];
	        this.transferAmount = source["transferAmount"];
	        this.matchedTxId = source["matchedTxId"];
	        this.subTransactions = this.convertValues(source["subTransactions"], SubTransaction);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImportExecuteResult {
	    importedCount: number;
	    skippedCount: number;
	    matchedCount: number;
	    errors: string[];
	    transactions: Transaction[];
	
	    static createFrom(source: any = {}) {
	        return new ImportExecuteResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.importedCount = source["importedCount"];
	        this.skippedCount = source["skippedCount"];
	        this.matchedCount = source["matchedCount"];
	        this.errors = source["errors"];
	        this.transactions = this.convertValues(source["transactions"], Transaction);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ImportParser {
	    id: string;
	    budgetId: string;
	    name: string;
	    description: string;
	    accountId: string;
	    positionId?: string;
	    accountName?: string;
	    fileTypes: string;
	    script: string;
	    sortOrder: number;
	    createdAt: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new ImportParser(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.description = source["description"];
	        this.accountId = source["accountId"];
	        this.positionId = source["positionId"];
	        this.accountName = source["accountName"];
	        this.fileTypes = source["fileTypes"];
	        this.script = source["script"];
	        this.sortOrder = source["sortOrder"];
	        this.createdAt = source["createdAt"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class ParsedTransactionPreview {
	    rowIndex: number;
	    date: string;
	    amount: number;
	    amountMinor: number;
	    decimalPlaces: number;
	    currencyCode: string;
	    positionId?: string;
	    assetCode?: string;
	    assetKind?: string;
	    quantityScaled?: number;
	    unitPriceMicros?: number;
	    payee: string;
	    payeeName: string;
	    memo: string;
	    category: string;
	    categoryId: string;
	    categoryName: string;
	    cleared: string;
	    externalId?: string;
	    transferAccountId?: string;
	    isDuplicate: boolean;
	    matchedTxId?: string;
	    matchedPayee?: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new ParsedTransactionPreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.rowIndex = source["rowIndex"];
	        this.date = source["date"];
	        this.amount = source["amount"];
	        this.amountMinor = source["amountMinor"];
	        this.decimalPlaces = source["decimalPlaces"];
	        this.currencyCode = source["currencyCode"];
	        this.positionId = source["positionId"];
	        this.assetCode = source["assetCode"];
	        this.assetKind = source["assetKind"];
	        this.quantityScaled = source["quantityScaled"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.payee = source["payee"];
	        this.payeeName = source["payeeName"];
	        this.memo = source["memo"];
	        this.category = source["category"];
	        this.categoryId = source["categoryId"];
	        this.categoryName = source["categoryName"];
	        this.cleared = source["cleared"];
	        this.externalId = source["externalId"];
	        this.transferAccountId = source["transferAccountId"];
	        this.isDuplicate = source["isDuplicate"];
	        this.matchedTxId = source["matchedTxId"];
	        this.matchedPayee = source["matchedPayee"];
	        this.error = source["error"];
	    }
	}
	export class ImportPreviewResult {
	    transactions: ParsedTransactionPreview[];
	    errors: string[];
	    duplicateCount: number;
	    matchCount: number;
	    validCount: number;
	    currencyCode: string;
	    extractedText?: string;
	
	    static createFrom(source: any = {}) {
	        return new ImportPreviewResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.transactions = this.convertValues(source["transactions"], ParsedTransactionPreview);
	        this.errors = source["errors"];
	        this.duplicateCount = source["duplicateCount"];
	        this.matchCount = source["matchCount"];
	        this.validCount = source["validCount"];
	        this.currencyCode = source["currencyCode"];
	        this.extractedText = source["extractedText"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class MasterCategory {
	    id: string;
	    budgetId: string;
	    name: string;
	    hidden: boolean;
	    sortableIndex: number;
	    categories: Category[];
	
	    static createFrom(source: any = {}) {
	        return new MasterCategory(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.categories = this.convertValues(source["categories"], Category);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class MonthlyTrendPoint {
	    month: string;
	    income: number;
	    expense: number;
	    net: number;
	
	    static createFrom(source: any = {}) {
	        return new MonthlyTrendPoint(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.month = source["month"];
	        this.income = source["income"];
	        this.expense = source["expense"];
	        this.net = source["net"];
	    }
	}
	export class NetWorthPoint {
	    month: string;
	    onBudget: number;
	    tracking: number;
	    netWorth: number;
	
	    static createFrom(source: any = {}) {
	        return new NetWorthPoint(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.month = source["month"];
	        this.onBudget = source["onBudget"];
	        this.tracking = source["tracking"];
	        this.netWorth = source["netWorth"];
	    }
	}
	
	export class Payee {
	    id: string;
	    budgetId: string;
	    name: string;
	    targetAccountId?: string;
	    targetPositionId?: string;
	    autoFillCategoryId?: string;
	
	    static createFrom(source: any = {}) {
	        return new Payee(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.targetAccountId = source["targetAccountId"];
	        this.targetPositionId = source["targetPositionId"];
	        this.autoFillCategoryId = source["autoFillCategoryId"];
	    }
	}
	export class PayeeStats {
	    id: string;
	    name: string;
	    isTransfer: boolean;
	    txCount: number;
	    lastDate: string;
	
	    static createFrom(source: any = {}) {
	        return new PayeeStats(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.isTransfer = source["isTransfer"];
	        this.txCount = source["txCount"];
	        this.lastDate = source["lastDate"];
	    }
	}
	export class PayeeCluster {
	    key: string;
	    recommendedName: string;
	    totalTx: number;
	    payees: PayeeStats[];
	
	    static createFrom(source: any = {}) {
	        return new PayeeCluster(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.key = source["key"];
	        this.recommendedName = source["recommendedName"];
	        this.totalTx = source["totalTx"];
	        this.payees = this.convertValues(source["payees"], PayeeStats);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Portfolio {
	    id: string;
	    name: string;
	    baseCurrency: string;
	    sortOrder: number;
	    createdAt: string;
	
	    static createFrom(source: any = {}) {
	        return new Portfolio(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.baseCurrency = source["baseCurrency"];
	        this.sortOrder = source["sortOrder"];
	        this.createdAt = source["createdAt"];
	    }
	}
	export class PortfolioAccountPriority {
	    id: string;
	    portfolioId: string;
	    assetClassId: string;
	    assetCode: string;
	    accountId: string;
	    accountName: string;
	    budgetId: string;
	    budgetName: string;
	    priorityOrder: number;
	
	    static createFrom(source: any = {}) {
	        return new PortfolioAccountPriority(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.assetClassId = source["assetClassId"];
	        this.assetCode = source["assetCode"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.budgetId = source["budgetId"];
	        this.budgetName = source["budgetName"];
	        this.priorityOrder = source["priorityOrder"];
	    }
	}
	export class PortfolioAssetClass {
	    id: string;
	    portfolioId: string;
	    name: string;
	    color: string;
	    assetKind: string;
	    targetFormula: string;
	    sortOrder: number;
	
	    static createFrom(source: any = {}) {
	        return new PortfolioAssetClass(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.name = source["name"];
	        this.color = source["color"];
	        this.assetKind = source["assetKind"];
	        this.targetFormula = source["targetFormula"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class PortfolioAssetEval {
	    earmarkId: string;
	    assetCode: string;
	    assetName: string;
	    assetKind: string;
	    quoteCurrency: string;
	    precision: number;
	    accountId: string;
	    accountName?: string;
	    mode: string;
	    amountDecimal: string;
	    currencyCode: string;
	    withinClassFormula: string;
	    isAutoSplit: boolean;
	    formulaError?: string;
	    withinClassTargetPctDecimal: string;
	    effectivePortfolioTargetPctDecimal: string;
	    actualUnitsDecimal: string;
	    actualValueBaseDecimal: string;
	    actualPctDecimal: string;
	    targetValueBaseDecimal: string;
	    deltaValueBaseDecimal: string;
	    driftPctDecimal: string;
	    wasScaled: boolean;
	    overEarmarkWarning?: string;
	    accountPriorities?: PortfolioAccountPriority[];
	
	    static createFrom(source: any = {}) {
	        return new PortfolioAssetEval(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.earmarkId = source["earmarkId"];
	        this.assetCode = source["assetCode"];
	        this.assetName = source["assetName"];
	        this.assetKind = source["assetKind"];
	        this.quoteCurrency = source["quoteCurrency"];
	        this.precision = source["precision"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.mode = source["mode"];
	        this.amountDecimal = source["amountDecimal"];
	        this.currencyCode = source["currencyCode"];
	        this.withinClassFormula = source["withinClassFormula"];
	        this.isAutoSplit = source["isAutoSplit"];
	        this.formulaError = source["formulaError"];
	        this.withinClassTargetPctDecimal = source["withinClassTargetPctDecimal"];
	        this.effectivePortfolioTargetPctDecimal = source["effectivePortfolioTargetPctDecimal"];
	        this.actualUnitsDecimal = source["actualUnitsDecimal"];
	        this.actualValueBaseDecimal = source["actualValueBaseDecimal"];
	        this.actualPctDecimal = source["actualPctDecimal"];
	        this.targetValueBaseDecimal = source["targetValueBaseDecimal"];
	        this.deltaValueBaseDecimal = source["deltaValueBaseDecimal"];
	        this.driftPctDecimal = source["driftPctDecimal"];
	        this.wasScaled = source["wasScaled"];
	        this.overEarmarkWarning = source["overEarmarkWarning"];
	        this.accountPriorities = this.convertValues(source["accountPriorities"], PortfolioAccountPriority);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PortfolioClassEval {
	    id: string;
	    portfolioId: string;
	    name: string;
	    color: string;
	    assetKind: string;
	    targetFormula: string;
	    isAutoSplit: boolean;
	    formulaError?: string;
	    sortOrder: number;
	    targetPctDecimal: string;
	    actualValueBaseDecimal: string;
	    actualPctDecimal: string;
	    targetValueBaseDecimal: string;
	    deltaValueBaseDecimal: string;
	    driftPctDecimal: string;
	    withinClassTargetSumDecimal: string;
	    withinClassTargetWarning?: string;
	    assets: PortfolioAssetEval[];
	    accountPriorities: PortfolioAccountPriority[];
	
	    static createFrom(source: any = {}) {
	        return new PortfolioClassEval(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.name = source["name"];
	        this.color = source["color"];
	        this.assetKind = source["assetKind"];
	        this.targetFormula = source["targetFormula"];
	        this.isAutoSplit = source["isAutoSplit"];
	        this.formulaError = source["formulaError"];
	        this.sortOrder = source["sortOrder"];
	        this.targetPctDecimal = source["targetPctDecimal"];
	        this.actualValueBaseDecimal = source["actualValueBaseDecimal"];
	        this.actualPctDecimal = source["actualPctDecimal"];
	        this.targetValueBaseDecimal = source["targetValueBaseDecimal"];
	        this.deltaValueBaseDecimal = source["deltaValueBaseDecimal"];
	        this.driftPctDecimal = source["driftPctDecimal"];
	        this.withinClassTargetSumDecimal = source["withinClassTargetSumDecimal"];
	        this.withinClassTargetWarning = source["withinClassTargetWarning"];
	        this.assets = this.convertValues(source["assets"], PortfolioAssetEval);
	        this.accountPriorities = this.convertValues(source["accountPriorities"], PortfolioAccountPriority);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class PortfolioEarmark {
	    id: string;
	    portfolioId: string;
	    assetClassId: string;
	    assetCode: string;
	    accountId: string;
	    accountName?: string;
	    mode: string;
	    amountDecimal: string;
	    currencyCode: string;
	    withinClassFormula: string;
	    sortOrder: number;
	
	    static createFrom(source: any = {}) {
	        return new PortfolioEarmark(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.assetClassId = source["assetClassId"];
	        this.assetCode = source["assetCode"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.mode = source["mode"];
	        this.amountDecimal = source["amountDecimal"];
	        this.currencyCode = source["currencyCode"];
	        this.withinClassFormula = source["withinClassFormula"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class TaxLocationHint {
	    assetClassId: string;
	    assetClassName: string;
	    assetCode: string;
	    currentAccountId: string;
	    currentAccountName: string;
	    preferredAccountId: string;
	    preferredAccountName: string;
	    amountBaseDecimal: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new TaxLocationHint(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.assetClassId = source["assetClassId"];
	        this.assetClassName = source["assetClassName"];
	        this.assetCode = source["assetCode"];
	        this.currentAccountId = source["currentAccountId"];
	        this.currentAccountName = source["currentAccountName"];
	        this.preferredAccountId = source["preferredAccountId"];
	        this.preferredAccountName = source["preferredAccountName"];
	        this.amountBaseDecimal = source["amountBaseDecimal"];
	        this.message = source["message"];
	    }
	}
	export class RebalanceRecommendation {
	    level: string;
	    action: string;
	    assetClassId: string;
	    assetClassName: string;
	    assetCode?: string;
	    accountId?: string;
	    accountName?: string;
	    budgetName?: string;
	    amountBaseDecimal: string;
	    unitsDecimal?: string;
	    reason: string;
	
	    static createFrom(source: any = {}) {
	        return new RebalanceRecommendation(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.level = source["level"];
	        this.action = source["action"];
	        this.assetClassId = source["assetClassId"];
	        this.assetClassName = source["assetClassName"];
	        this.assetCode = source["assetCode"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.budgetName = source["budgetName"];
	        this.amountBaseDecimal = source["amountBaseDecimal"];
	        this.unitsDecimal = source["unitsDecimal"];
	        this.reason = source["reason"];
	    }
	}
	export class PortfolioVariable {
	    id: string;
	    portfolioId: string;
	    name: string;
	    valueDecimal: string;
	    sortOrder: number;
	
	    static createFrom(source: any = {}) {
	        return new PortfolioVariable(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.name = source["name"];
	        this.valueDecimal = source["valueDecimal"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class PortfolioEvaluationView {
	    portfolio: Portfolio;
	    baseCurrency: string;
	    baseDecimalPlaces: number;
	    totalValueBaseDecimal: string;
	    newCashBaseDecimal: string;
	    projectedValueBaseDecimal: string;
	    targetPctSumDecimal: string;
	    targetSumWarning?: string;
	    overEarmarkWarnings: string[];
	    variables: PortfolioVariable[];
	    builtInVariables: Record<string, string>;
	    classes: PortfolioClassEval[];
	    classRecommendations: RebalanceRecommendation[];
	    assetRecommendations: RebalanceRecommendation[];
	    taxLocationHints: TaxLocationHint[];
	
	    static createFrom(source: any = {}) {
	        return new PortfolioEvaluationView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.portfolio = this.convertValues(source["portfolio"], Portfolio);
	        this.baseCurrency = source["baseCurrency"];
	        this.baseDecimalPlaces = source["baseDecimalPlaces"];
	        this.totalValueBaseDecimal = source["totalValueBaseDecimal"];
	        this.newCashBaseDecimal = source["newCashBaseDecimal"];
	        this.projectedValueBaseDecimal = source["projectedValueBaseDecimal"];
	        this.targetPctSumDecimal = source["targetPctSumDecimal"];
	        this.targetSumWarning = source["targetSumWarning"];
	        this.overEarmarkWarnings = source["overEarmarkWarnings"];
	        this.variables = this.convertValues(source["variables"], PortfolioVariable);
	        this.builtInVariables = source["builtInVariables"];
	        this.classes = this.convertValues(source["classes"], PortfolioClassEval);
	        this.classRecommendations = this.convertValues(source["classRecommendations"], RebalanceRecommendation);
	        this.assetRecommendations = this.convertValues(source["assetRecommendations"], RebalanceRecommendation);
	        this.taxLocationHints = this.convertValues(source["taxLocationHints"], TaxLocationHint);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Position {
	    id: string;
	    budgetId: string;
	    accountId: string;
	    accountName?: string;
	    accountType?: string;
	    assetId: string;
	    assetCode?: string;
	    assetName?: string;
	    assetKind?: string;
	    quoteCurrency?: string;
	    precision: number;
	    unitPriceMicros?: number;
	    unitPriceDecimal?: string;
	    onBudget: boolean;
	    inAllocation: boolean;
	    assetClassOverrideId?: string;
	    effectiveAssetClassId?: string;
	    hidden: boolean;
	    sortableIndex: number;
	    note?: string;
	    quantityScaled: number;
	    clearedQuantityScaled: number;
	    unclearedQuantityScaled: number;
	    units: number;
	    unitsDecimal?: string;
	    bookValueBaseMinor: number;
	    marketValueQuoteMinor: number;
	    marketValueBaseMinor: number;
	    marketValueQuoteDecimal?: string;
	    marketValueBaseDecimal?: string;
	
	    static createFrom(source: any = {}) {
	        return new Position(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.accountName = source["accountName"];
	        this.accountType = source["accountType"];
	        this.assetId = source["assetId"];
	        this.assetCode = source["assetCode"];
	        this.assetName = source["assetName"];
	        this.assetKind = source["assetKind"];
	        this.quoteCurrency = source["quoteCurrency"];
	        this.precision = source["precision"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.unitPriceDecimal = source["unitPriceDecimal"];
	        this.onBudget = source["onBudget"];
	        this.inAllocation = source["inAllocation"];
	        this.assetClassOverrideId = source["assetClassOverrideId"];
	        this.effectiveAssetClassId = source["effectiveAssetClassId"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.note = source["note"];
	        this.quantityScaled = source["quantityScaled"];
	        this.clearedQuantityScaled = source["clearedQuantityScaled"];
	        this.unclearedQuantityScaled = source["unclearedQuantityScaled"];
	        this.units = source["units"];
	        this.unitsDecimal = source["unitsDecimal"];
	        this.bookValueBaseMinor = source["bookValueBaseMinor"];
	        this.marketValueQuoteMinor = source["marketValueQuoteMinor"];
	        this.marketValueBaseMinor = source["marketValueBaseMinor"];
	        this.marketValueQuoteDecimal = source["marketValueQuoteDecimal"];
	        this.marketValueBaseDecimal = source["marketValueBaseDecimal"];
	    }
	}
	export class PriceFetchTestResult {
	    ok: boolean;
	    price: number;
	    currency: string;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new PriceFetchTestResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.price = source["price"];
	        this.currency = source["currency"];
	        this.error = source["error"];
	    }
	}
	export class PriceFetcher {
	    id: string;
	    budgetId: string;
	    name: string;
	    script: string;
	    sortOrder: number;
	    createdAt: string;
	    updatedAt: string;
	
	    static createFrom(source: any = {}) {
	        return new PriceFetcher(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.name = source["name"];
	        this.script = source["script"];
	        this.sortOrder = source["sortOrder"];
	        this.createdAt = source["createdAt"];
	        this.updatedAt = source["updatedAt"];
	    }
	}
	export class PriceRefreshItem {
	    holdingId: string;
	    name: string;
	    mode: string;
	    price?: number;
	    currency?: string;
	    updated: boolean;
	    skipped?: boolean;
	    error?: string;
	
	    static createFrom(source: any = {}) {
	        return new PriceRefreshItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.holdingId = source["holdingId"];
	        this.name = source["name"];
	        this.mode = source["mode"];
	        this.price = source["price"];
	        this.currency = source["currency"];
	        this.updated = source["updated"];
	        this.skipped = source["skipped"];
	        this.error = source["error"];
	    }
	}
	export class PriceRefreshResult {
	    updated: number;
	    failed: number;
	    skipped: number;
	    dryRun: boolean;
	    items: PriceRefreshItem[];
	
	    static createFrom(source: any = {}) {
	        return new PriceRefreshResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.updated = source["updated"];
	        this.failed = source["failed"];
	        this.skipped = source["skipped"];
	        this.dryRun = source["dryRun"];
	        this.items = this.convertValues(source["items"], PriceRefreshItem);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class ReconcileAccountRequest {
	    budgetId: string;
	    accountId: string;
	    statementDate: string;
	    statementBalanceMinor: number;
	    categoryId?: string;
	    memo?: string;
	    createAdjustment: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ReconcileAccountRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.statementDate = source["statementDate"];
	        this.statementBalanceMinor = source["statementBalanceMinor"];
	        this.categoryId = source["categoryId"];
	        this.memo = source["memo"];
	        this.createAdjustment = source["createAdjustment"];
	    }
	}
	export class ReconcileAccountResult {
	    reconciledCount: number;
	    previousClearedMinor: number;
	    statementBalanceMinor: number;
	    adjustmentMinor: number;
	    adjustmentTxId?: string;
	
	    static createFrom(source: any = {}) {
	        return new ReconcileAccountResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.reconciledCount = source["reconciledCount"];
	        this.previousClearedMinor = source["previousClearedMinor"];
	        this.statementBalanceMinor = source["statementBalanceMinor"];
	        this.adjustmentMinor = source["adjustmentMinor"];
	        this.adjustmentTxId = source["adjustmentTxId"];
	    }
	}
	export class ReconcilePositionRequest {
	    budgetId: string;
	    positionId: string;
	    statementQuantityScaled: number;
	    statementUnitsDecimal?: string;
	    statementDate?: string;
	    categoryId?: string;
	    memo?: string;
	    createAdjustmentIfDiff: boolean;
	
	    static createFrom(source: any = {}) {
	        return new ReconcilePositionRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.positionId = source["positionId"];
	        this.statementQuantityScaled = source["statementQuantityScaled"];
	        this.statementUnitsDecimal = source["statementUnitsDecimal"];
	        this.statementDate = source["statementDate"];
	        this.categoryId = source["categoryId"];
	        this.memo = source["memo"];
	        this.createAdjustmentIfDiff = source["createAdjustmentIfDiff"];
	    }
	}
	export class ReconcilePositionResult {
	    positionId: string;
	    reconciledCount: number;
	    deltaQuantityScaled: number;
	    deltaUnitsDecimal?: string;
	    adjustmentTx?: Transaction;
	
	    static createFrom(source: any = {}) {
	        return new ReconcilePositionResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.positionId = source["positionId"];
	        this.reconciledCount = source["reconciledCount"];
	        this.deltaQuantityScaled = source["deltaQuantityScaled"];
	        this.deltaUnitsDecimal = source["deltaUnitsDecimal"];
	        this.adjustmentTx = this.convertValues(source["adjustmentTx"], Transaction);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ReportData {
	    budgetId: string;
	    currencyCode: string;
	    startMonth: string;
	    endMonth: string;
	    totalIncome: number;
	    totalExpense: number;
	    netSavings: number;
	    savingsRate: number;
	    onBudgetBalance: number;
	    trackingBalance: number;
	    netWorth: number;
	    monthlyTrends: MonthlyTrendPoint[];
	    netWorthTrends: NetWorthPoint[];
	    categorySpending: CategorySpendItem[];
	    topPayees: CategorySpendItem[];
	    availableMonths?: string[];
	
	    static createFrom(source: any = {}) {
	        return new ReportData(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.currencyCode = source["currencyCode"];
	        this.startMonth = source["startMonth"];
	        this.endMonth = source["endMonth"];
	        this.totalIncome = source["totalIncome"];
	        this.totalExpense = source["totalExpense"];
	        this.netSavings = source["netSavings"];
	        this.savingsRate = source["savingsRate"];
	        this.onBudgetBalance = source["onBudgetBalance"];
	        this.trackingBalance = source["trackingBalance"];
	        this.netWorth = source["netWorth"];
	        this.monthlyTrends = this.convertValues(source["monthlyTrends"], MonthlyTrendPoint);
	        this.netWorthTrends = this.convertValues(source["netWorthTrends"], NetWorthPoint);
	        this.categorySpending = this.convertValues(source["categorySpending"], CategorySpendItem);
	        this.topPayees = this.convertValues(source["topPayees"], CategorySpendItem);
	        this.availableMonths = source["availableMonths"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SaveAssetRequest {
	    id?: string;
	    budgetId: string;
	    code: string;
	    name: string;
	    kind: string;
	    quoteCurrency: string;
	    precision: number;
	    assetClassId?: string;
	    ticker?: string;
	    valuationMode?: string;
	    unitPriceMicros?: number;
	    unitPriceDecimal?: string;
	    pricePluginId?: string;
	    priceParamsJson?: string;
	    notes?: string;
	
	    static createFrom(source: any = {}) {
	        return new SaveAssetRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.code = source["code"];
	        this.name = source["name"];
	        this.kind = source["kind"];
	        this.quoteCurrency = source["quoteCurrency"];
	        this.precision = source["precision"];
	        this.assetClassId = source["assetClassId"];
	        this.ticker = source["ticker"];
	        this.valuationMode = source["valuationMode"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.unitPriceDecimal = source["unitPriceDecimal"];
	        this.pricePluginId = source["pricePluginId"];
	        this.priceParamsJson = source["priceParamsJson"];
	        this.notes = source["notes"];
	    }
	}
	export class SaveInvestmentHoldingRequest {
	    budgetId: string;
	    id: string;
	    accountId: string;
	    name: string;
	    ticker: string;
	    assetClassId: string;
	    currencyCode: string;
	    valueMinor: number;
	    units: number;
	    unitPriceMinor: number;
	    unitPriceMicros: number;
	    valuationMode: string;
	    pricePluginId: string;
	    priceParamsJson: string;
	    categoryId: string;
	    notes: string;
	    useAccountBalance: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SaveInvestmentHoldingRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.id = source["id"];
	        this.accountId = source["accountId"];
	        this.name = source["name"];
	        this.ticker = source["ticker"];
	        this.assetClassId = source["assetClassId"];
	        this.currencyCode = source["currencyCode"];
	        this.valueMinor = source["valueMinor"];
	        this.units = source["units"];
	        this.unitPriceMinor = source["unitPriceMinor"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.valuationMode = source["valuationMode"];
	        this.pricePluginId = source["pricePluginId"];
	        this.priceParamsJson = source["priceParamsJson"];
	        this.categoryId = source["categoryId"];
	        this.notes = source["notes"];
	        this.useAccountBalance = source["useAccountBalance"];
	    }
	}
	export class SavePortfolioAssetClassRequest {
	    id?: string;
	    portfolioId: string;
	    name: string;
	    color: string;
	    assetKind: string;
	    targetFormula: string;
	    sortOrder?: number;
	
	    static createFrom(source: any = {}) {
	        return new SavePortfolioAssetClassRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.name = source["name"];
	        this.color = source["color"];
	        this.assetKind = source["assetKind"];
	        this.targetFormula = source["targetFormula"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class SavePortfolioEarmarkRequest {
	    id?: string;
	    portfolioId: string;
	    assetClassId: string;
	    assetCode: string;
	    accountId?: string;
	    mode: string;
	    amountDecimal: string;
	    currencyCode?: string;
	    withinClassFormula?: string;
	    sortOrder?: number;
	
	    static createFrom(source: any = {}) {
	        return new SavePortfolioEarmarkRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.assetClassId = source["assetClassId"];
	        this.assetCode = source["assetCode"];
	        this.accountId = source["accountId"];
	        this.mode = source["mode"];
	        this.amountDecimal = source["amountDecimal"];
	        this.currencyCode = source["currencyCode"];
	        this.withinClassFormula = source["withinClassFormula"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class SavePortfolioRequest {
	    id?: string;
	    name: string;
	    baseCurrency: string;
	    sortOrder?: number;
	
	    static createFrom(source: any = {}) {
	        return new SavePortfolioRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.baseCurrency = source["baseCurrency"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class SavePortfolioVariableRequest {
	    id?: string;
	    portfolioId: string;
	    name: string;
	    valueDecimal: string;
	    sortOrder?: number;
	
	    static createFrom(source: any = {}) {
	        return new SavePortfolioVariableRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.portfolioId = source["portfolioId"];
	        this.name = source["name"];
	        this.valueDecimal = source["valueDecimal"];
	        this.sortOrder = source["sortOrder"];
	    }
	}
	export class SaveScheduledTransactionRequest {
	    id?: string;
	    budgetId: string;
	    accountId: string;
	    positionId?: string;
	    date: string;
	    frequency: string;
	    amount: number;
	    payeeName: string;
	    categoryId: string;
	    memo: string;
	
	    static createFrom(source: any = {}) {
	        return new SaveScheduledTransactionRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.positionId = source["positionId"];
	        this.date = source["date"];
	        this.frequency = source["frequency"];
	        this.amount = source["amount"];
	        this.payeeName = source["payeeName"];
	        this.categoryId = source["categoryId"];
	        this.memo = source["memo"];
	    }
	}
	export class SaveTransactionRequest {
	    id?: string;
	    budgetId: string;
	    accountId: string;
	    positionId?: string;
	    date: string;
	    amount: number;
	    quantityScaled?: number;
	    quantityDecimal?: string;
	    unitPriceMicros?: number;
	    unitPriceDecimal?: string;
	    payeeName: string;
	    categoryId: string;
	    memo: string;
	    cleared: string;
	    flag: string;
	    transferAccountId?: string;
	    transferPositionId?: string;
	    exchangeRate?: number;
	    transferAmount?: number;
	    subTransactions?: SubTransaction[];
	
	    static createFrom(source: any = {}) {
	        return new SaveTransactionRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.positionId = source["positionId"];
	        this.date = source["date"];
	        this.amount = source["amount"];
	        this.quantityScaled = source["quantityScaled"];
	        this.quantityDecimal = source["quantityDecimal"];
	        this.unitPriceMicros = source["unitPriceMicros"];
	        this.unitPriceDecimal = source["unitPriceDecimal"];
	        this.payeeName = source["payeeName"];
	        this.categoryId = source["categoryId"];
	        this.memo = source["memo"];
	        this.cleared = source["cleared"];
	        this.flag = source["flag"];
	        this.transferAccountId = source["transferAccountId"];
	        this.transferPositionId = source["transferPositionId"];
	        this.exchangeRate = source["exchangeRate"];
	        this.transferAmount = source["transferAmount"];
	        this.subTransactions = this.convertValues(source["subTransactions"], SubTransaction);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ScheduledTransaction {
	    id: string;
	    budgetId: string;
	    accountId: string;
	    positionId?: string;
	    accountName?: string;
	    accountCurrency: string;
	    date: string;
	    frequency: string;
	    amount: number;
	    payeeId?: string;
	    payeeName?: string;
	    categoryId?: string;
	    categoryName?: string;
	    memo?: string;
	
	    static createFrom(source: any = {}) {
	        return new ScheduledTransaction(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.positionId = source["positionId"];
	        this.accountName = source["accountName"];
	        this.accountCurrency = source["accountCurrency"];
	        this.date = source["date"];
	        this.frequency = source["frequency"];
	        this.amount = source["amount"];
	        this.payeeId = source["payeeId"];
	        this.payeeName = source["payeeName"];
	        this.categoryId = source["categoryId"];
	        this.categoryName = source["categoryName"];
	        this.memo = source["memo"];
	    }
	}
	export class SetPortfolioAccountPrioritiesRequest {
	    portfolioId: string;
	    assetClassId: string;
	    assetCode?: string;
	    accountIds: string[];
	
	    static createFrom(source: any = {}) {
	        return new SetPortfolioAccountPrioritiesRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.portfolioId = source["portfolioId"];
	        this.assetClassId = source["assetClassId"];
	        this.assetCode = source["assetCode"];
	        this.accountIds = source["accountIds"];
	    }
	}
	
	
	export class TradeOrConvertRequest {
	    budgetId: string;
	    date: string;
	    fromPositionId: string;
	    fromQuantityScaled: number;
	    fromUnitsDecimal?: string;
	    toPositionId: string;
	    toQuantityScaled: number;
	    toUnitsDecimal?: string;
	    feeMinor?: number;
	    feeQuantityScaled?: number;
	    feeDecimal?: string;
	    feeCategoryId?: string;
	    categoryId?: string;
	    cleared?: string;
	    memo?: string;
	
	    static createFrom(source: any = {}) {
	        return new TradeOrConvertRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.date = source["date"];
	        this.fromPositionId = source["fromPositionId"];
	        this.fromQuantityScaled = source["fromQuantityScaled"];
	        this.fromUnitsDecimal = source["fromUnitsDecimal"];
	        this.toPositionId = source["toPositionId"];
	        this.toQuantityScaled = source["toQuantityScaled"];
	        this.toUnitsDecimal = source["toUnitsDecimal"];
	        this.feeMinor = source["feeMinor"];
	        this.feeQuantityScaled = source["feeQuantityScaled"];
	        this.feeDecimal = source["feeDecimal"];
	        this.feeCategoryId = source["feeCategoryId"];
	        this.categoryId = source["categoryId"];
	        this.cleared = source["cleared"];
	        this.memo = source["memo"];
	    }
	}
	export class TradeOrConvertResult {
	    fromTx?: Transaction;
	    toTx?: Transaction;
	
	    static createFrom(source: any = {}) {
	        return new TradeOrConvertResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.fromTx = this.convertValues(source["fromTx"], Transaction);
	        this.toTx = this.convertValues(source["toTx"], Transaction);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class TransactionFilterRequest {
	    budgetId: string;
	    accountId?: string;
	    positionId?: string;
	    assetId?: string;
	    search?: string;
	    categoryId?: string;
	    limit?: number;
	    offset?: number;
	
	    static createFrom(source: any = {}) {
	        return new TransactionFilterRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.accountId = source["accountId"];
	        this.positionId = source["positionId"];
	        this.assetId = source["assetId"];
	        this.search = source["search"];
	        this.categoryId = source["categoryId"];
	        this.limit = source["limit"];
	        this.offset = source["offset"];
	    }
	}
	export class TransactionListResult {
	    transactions: Transaction[];
	    currencyCode: string;
	    totalCount: number;
	    totalInflow: number;
	    totalOutflow: number;
	    availableMonths?: string[];
	
	    static createFrom(source: any = {}) {
	        return new TransactionListResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.transactions = this.convertValues(source["transactions"], Transaction);
	        this.currencyCode = source["currencyCode"];
	        this.totalCount = source["totalCount"];
	        this.totalInflow = source["totalInflow"];
	        this.totalOutflow = source["totalOutflow"];
	        this.availableMonths = source["availableMonths"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class UpdatePositionRequest {
	    budgetId: string;
	    positionId: string;
	    onBudget?: boolean;
	    inAllocation?: boolean;
	    assetClassOverrideId?: string;
	    hidden?: boolean;
	    sortableIndex?: number;
	    note?: string;
	
	    static createFrom(source: any = {}) {
	        return new UpdatePositionRequest(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.budgetId = source["budgetId"];
	        this.positionId = source["positionId"];
	        this.onBudget = source["onBudget"];
	        this.inAllocation = source["inAllocation"];
	        this.assetClassOverrideId = source["assetClassOverrideId"];
	        this.hidden = source["hidden"];
	        this.sortableIndex = source["sortableIndex"];
	        this.note = source["note"];
	    }
	}
	export class VaultInfo {
	    path: string;
	    name: string;
	    sizeBytes: number;
	    schemaVersion: string;
	    cipher: string;
	    createdAt: string;
	    budgetCount: number;
	
	    static createFrom(source: any = {}) {
	        return new VaultInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.name = source["name"];
	        this.sizeBytes = source["sizeBytes"];
	        this.schemaVersion = source["schemaVersion"];
	        this.cipher = source["cipher"];
	        this.createdAt = source["createdAt"];
	        this.budgetCount = source["budgetCount"];
	    }
	}

}

export namespace ynab4 {
	
	export class DetectedYNAB {
	    path: string;
	    name: string;
	    currencyCode: string;
	    currencyLocale: string;
	    accountCount: number;
	    categoryCount: number;
	    transactionCount: number;
	    earliestDate: string;
	    latestDate: string;
	    modifiedAt: string;
	    alreadyImported: boolean;
	
	    static createFrom(source: any = {}) {
	        return new DetectedYNAB(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.path = source["path"];
	        this.name = source["name"];
	        this.currencyCode = source["currencyCode"];
	        this.currencyLocale = source["currencyLocale"];
	        this.accountCount = source["accountCount"];
	        this.categoryCount = source["categoryCount"];
	        this.transactionCount = source["transactionCount"];
	        this.earliestDate = source["earliestDate"];
	        this.latestDate = source["latestDate"];
	        this.modifiedAt = source["modifiedAt"];
	        this.alreadyImported = source["alreadyImported"];
	    }
	}

}

