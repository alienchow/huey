/**
 * Supercharged Transactions Search Autocomplete & Filter Chips (`tx_search.js`).
 * Builds classic-style grouped suggestions (Payee, Category, Account, Status, Operators)
 * and serializes structured chips into backend `ListTransactions` query tokens.
 */

import { escapeHtml, escapeAttr } from './format.js';

const FIELD_LABELS = {
  payee: 'Payee',
  category: 'Category',
  account: 'Account',
  status: 'Status',
  flag: 'Flag',
  memo: 'Memo',
  outflow: 'Outflow',
  inflow: 'Inflow',
  amount: 'Amount',
  date: 'Date',
};

const KNOWN_FIELDS = new Set(Object.keys(FIELD_LABELS));

function quoteTokenValue(raw) {
  const s = String(raw || '').trim();
  if (!s) return '""';
  if (/[\s"]/.test(s)) {
    return `"${s.replace(/"/g, '\\"')}"`;
  }
  return s;
}

export function formatChipToken(chip) {
  const prefix = chip.negated ? '-' : '';
  return `${prefix}${chip.field}:${quoteTokenValue(chip.value)}`;
}

export function formatChipDisplay(chip) {
  const fieldLabel = FIELD_LABELS[chip.field] || chip.field;
  const valLabel = chip.displayValue || (String(chip.value).toLowerCase() === 'none' ? '<Blank>' : chip.value);
  return {
    prefix: `${chip.negated ? '− ' : ''}${fieldLabel}:`,
    value: valLabel,
  };
}

function matchesQuery(candidate, q) {
  if (!q) return true;
  const hay = String(candidate || '').toLowerCase();
  const needle = q.toLowerCase();
  if (hay.includes(needle)) return true;
  // Subsequence match for fuzzy autocomplete suggestions
  let qi = 0;
  for (let i = 0; i < hay.length && qi < needle.length; i += 1) {
    if (hay[i] === needle[qi]) qi += 1;
  }
  return qi === needle.length;
}

/**
 * Returns grouped suggestion items for `#tx-search-input`.
 * Each item has:
 *   { group, kind: 'chip' | 'template', label, subLabel?, chip?, template? }
 */
export function buildSearchSuggestions(rawInput, { payees = [], categoryGroups = [], accounts = [] }) {
  const trimmed = String(rawInput || '').trim();
  const negated = trimmed.startsWith('-');
  const body = negated ? trimmed.slice(1) : trimmed;

  let explicitField = '';
  let term = body;
  const colonIdx = body.indexOf(':');
  if (colonIdx > 0) {
    const maybeField = body.slice(0, colonIdx).toLowerCase();
    if (KNOWN_FIELDS.has(maybeField)) {
      explicitField = maybeField;
      term = body.slice(colonIdx + 1).replace(/^"|"$/g, '').trim();
    }
  }

  const items = [];
  const wantsField = (f) => !explicitField || explicitField === f;
  const wantsBlank = !term || matchesQuery('blank', term) || matchesQuery('none', term) || matchesQuery('empty', term);

  // If user typed an explicit operator with a value (e.g. outflow:>50, memo:coffee, date:2026-12-03),
  // put an immediate "Add filter chip" suggestion at the top.
  if (explicitField && term && ['outflow', 'inflow', 'amount', 'memo', 'date'].includes(explicitField)) {
    items.push({
      group: 'APPLY FILTER',
      kind: 'chip',
      label: `${negated ? 'Exclude ' : ''}${FIELD_LABELS[explicitField]}: ${term}`,
      subLabel: 'Press Enter to add chip',
      chip: { field: explicitField, value: term, negated },
    });
  }

  // Numeric quick amount filters (e.g. typing "50" suggests Outflow >50, Outflow 50, Inflow >50)
  if (!explicitField && /^\d+(\.\d{1,2})?$/.test(term)) {
    items.push(
      {
        group: 'AMOUNT FILTERS',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Outflow: >${term}`,
        subLabel: `Outflow greater than ${term}`,
        chip: { field: 'outflow', value: `>${term}`, negated },
      },
      {
        group: 'AMOUNT FILTERS',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Outflow: ${term}`,
        subLabel: `Exact outflow ${term}`,
        chip: { field: 'outflow', value: term, negated },
      },
      {
        group: 'AMOUNT FILTERS',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Inflow: >${term}`,
        subLabel: `Inflow greater than ${term}`,
        chip: { field: 'inflow', value: `>${term}`, negated },
      }
    );
  }

  // Payees
  const maxPayees = term ? 6 : 4;
  if (wantsField('payee')) {
    const seen = new Set();
    const matchedPayees = [];
    for (const p of payees || []) {
      const name = (p?.name || '').trim();
      if (!name || p.targetAccountId || seen.has(name.toLowerCase())) continue;
      if (matchesQuery(name, term)) {
        seen.add(name.toLowerCase());
        matchedPayees.push(name);
      }
      if (matchedPayees.length >= maxPayees) break;
    }
    for (const name of matchedPayees) {
      items.push({
        group: 'PAYEES',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Payee: ${name}`,
        chip: { field: 'payee', value: name, negated },
      });
    }
    if (wantsBlank) {
      items.push({
        group: 'PAYEES',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Payee: <Blank>`,
        subLabel: 'Transactions with no payee',
        chip: { field: 'payee', value: 'none', displayValue: '<Blank>', negated },
      });
    }
  }

  // Categories
  const maxCats = term ? 6 : 4;
  if (wantsField('category')) {
    const matchedCats = [];
    for (const g of categoryGroups || []) {
      for (const c of g.categories || []) {
        const name = (c?.name || '').trim();
        if (!name) continue;
        if (matchesQuery(name, term) || matchesQuery(g.name, term)) {
          matchedCats.push({ name, groupName: g.name });
        }
        if (matchedCats.length >= maxCats) break;
      }
      if (matchedCats.length >= maxCats) break;
    }
    for (const c of matchedCats) {
      items.push({
        group: 'CATEGORIES',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Category: ${c.name}`,
        subLabel: c.groupName,
        chip: { field: 'category', value: c.name, negated },
      });
    }
    if (wantsBlank) {
      items.push({
        group: 'CATEGORIES',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Category: <Blank>`,
        subLabel: 'Uncategorized transactions',
        chip: { field: 'category', value: 'none', displayValue: '<Blank>', negated },
      });
    }
  }

  // Accounts
  if (wantsField('account')) {
    const matchedAccs = (accounts || [])
      .filter((a) => a?.name && matchesQuery(a.name, term))
      .slice(0, 4);
    for (const a of matchedAccs) {
      items.push({
        group: 'ACCOUNTS',
        kind: 'chip',
        label: `${negated ? 'Exclude ' : ''}Account: ${a.name}`,
        subLabel: (a.currencyCode || '').toUpperCase(),
        chip: { field: 'account', value: a.name, negated },
      });
    }
  }

  // Statuses
  if (wantsField('status')) {
    const statuses = ['Cleared', 'Uncleared', 'Reconciled'];
    for (const st of statuses) {
      if (matchesQuery(st, term)) {
        items.push({
          group: 'STATUS',
          kind: 'chip',
          label: `${negated ? 'Exclude ' : ''}Status: ${st}`,
          chip: { field: 'status', value: st.toLowerCase(), displayValue: st, negated },
        });
      }
    }
  }

  // Flags
  if (wantsField('flag')) {
    const flags = [
      { value: 'red', label: 'Red' },
      { value: 'orange', label: 'Orange' },
      { value: 'yellow', label: 'Yellow' },
      { value: 'green', label: 'Green' },
      { value: 'blue', label: 'Blue' },
      { value: 'purple', label: 'Purple' },
      { value: 'any', label: 'Any Flag' },
      { value: 'none', label: 'Unflagged' },
    ];
    for (const fl of flags) {
      if (explicitField === 'flag' ? (!term || matchesQuery(fl.label, term) || matchesQuery(fl.value, term)) : (term && (matchesQuery(fl.value, term) || matchesQuery('flag', term)))) {
        items.push({
          group: 'FLAGS',
          kind: 'chip',
          label: `${negated ? 'Exclude ' : ''}Flag: ${fl.label}`,
          chip: { field: 'flag', value: fl.value, displayValue: fl.label, negated },
        });
      }
    }
  }

  // Quick Operator Hints (shown when input is empty or partially matches an operator)
  if (!explicitField) {
    const hints = [
      { code: 'flag:red', desc: 'Filter by flag color (red..purple, any, none)', template: 'flag:' },
      { code: 'outflow:>50', desc: 'Outflow greater than 50', template: 'outflow:>' },
      { code: 'inflow:>100', desc: 'Inflow greater than 100', template: 'inflow:>' },
      { code: 'memo:...', desc: 'Filter by memo text', template: 'memo:' },
      { code: '-payee:...', desc: 'Exclude a payee (prefix - to negate)', template: '-payee:' },
      { code: 'date:YYYY-MM-DD', desc: 'Exact date, >date, or start..end', template: 'date:' },
    ];
    for (const h of hints) {
      if (!term || matchesQuery(h.code, term) || matchesQuery(h.desc, term)) {
        items.push({
          group: 'OPERATORS & HINTS',
          kind: 'template',
          label: h.code,
          subLabel: h.desc,
          template: h.template,
        });
      }
    }
  }

  return items;
}

export function renderSearchDropdownHtml(suggestions, activeIdx = -1) {
  const footerHtml = `
    <div class="tx-search-dd-footer" data-testid="tx-search-dd-footer">
      <span class="tx-dd-footer-label">Operators:</span>
      <code>outflow:&gt;50</code>
      <code>inflow:&gt;100</code>
      <code>memo:…</code>
      <code>-payee:…</code>
      <code>status:cleared</code>
      <code>flag:red</code>
      <code>date:YYYY-MM-DD</code>
    </div>
  `;

  if (!suggestions || suggestions.length === 0) {
    return `
      <div class="tx-search-dropdown-empty">Press Enter to search free text (fuzzy match supported)</div>
      ${footerHtml}
    `;
  }

  let html = '';
  let lastGroup = '';
  suggestions.forEach((item, idx) => {
    if (item.group !== lastGroup) {
      lastGroup = item.group;
      html += `<div class="tx-search-dd-group">${escapeHtml(item.group)}</div>`;
    }
    const isActive = idx === activeIdx;
    html += `
      <button
        type="button"
        class="tx-search-dd-item ${isActive ? 'active' : ''} ${item.kind === 'template' ? 'tx-search-dd-hint' : ''}"
        data-dd-idx="${idx}"
        data-testid="tx-search-suggestion-${idx}"
      >
        <span class="tx-search-dd-label ${item.kind === 'template' ? 'mono-text' : ''}">${escapeHtml(item.label)}</span>
        ${item.subLabel ? `<span class="tx-search-dd-sub">${escapeHtml(item.subLabel)}</span>` : ''}
      </button>
    `;
  });
  return `<div class="tx-search-dd-scroll">${html}</div>${footerHtml}`;
}
