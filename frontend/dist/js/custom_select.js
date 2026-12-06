/**
 * Universal Theme-Native Custom Select (`custom_select.js`).
 * Progressively enhances all `<select>` elements across the app via MutationObserver
 * with a WKWebView-safe, viewport-clamped popover featuring type-to-fuzzy-search
 * and keyboard/mouse selection while keeping native `<select>` `.value` and `change`
 * listeners 100% intact.
 */

const CHEVRON_SVG = `<svg class="huey-select-chevron" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 6l4 4 4-4"/></svg>`;
const MAX_RENDERED_OPTIONS = 250;

const nativeValueDesc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value');
const nativeSelectedIndexDesc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'selectedIndex');

const upgradedMap = new WeakMap(); // HTMLSelectElement -> { wrap, trigger, labelEl, sync, observer }

let activeState = null; // { selectEl, trigger, popover, searchInput, listEl, options, activeIdx, cleanup }
let globalObserver = null;

function fuzzyScore(query, text) {
  const q = String(query || '').trim().toLowerCase();
  if (!q) return 1;
  const t = String(text || '').toLowerCase();
  if (!t) return null;
  if (t.startsWith(q)) return 1000 - t.length;
  const subIdx = t.indexOf(q);
  if (subIdx !== -1) return 500 - subIdx;

  // Ordered subsequence match
  let qi = 0;
  let firstMatch = -1;
  let lastMatch = -1;
  let gaps = 0;
  for (let ti = 0; ti < t.length && qi < q.length; ti += 1) {
    if (t[ti] === q[qi]) {
      if (firstMatch === -1) firstMatch = ti;
      else gaps += (ti - lastMatch - 1);
      lastMatch = ti;
      qi += 1;
    }
  }
  if (qi < q.length) return null;
  return Math.max(1, 200 - gaps * 2 - (lastMatch - firstMatch));
}

function collectOptions(selectEl) {
  const items = [];
  const children = Array.from(selectEl.children || []);
  for (const child of children) {
    if (child.tagName === 'OPTGROUP') {
      const groupLabel = child.label || '';
      const groupDisabled = Boolean(child.disabled);
      for (const opt of Array.from(child.children || [])) {
        if (opt.tagName !== 'OPTION') continue;
        items.push({
          value: opt.value,
          label: opt.textContent?.trim() || opt.label || opt.value,
          disabled: groupDisabled || Boolean(opt.disabled),
          group: groupLabel,
        });
      }
    } else if (child.tagName === 'OPTION') {
      items.push({
        value: child.value,
        label: child.textContent?.trim() || child.label || child.value,
        disabled: Boolean(child.disabled),
        group: '',
      });
    }
  }
  return items;
}

export function closeActiveCustomSelect({ restoreFocus = false } = {}) {
  if (!activeState) return;
  const { trigger, popover, cleanup } = activeState;
  activeState = null;
  cleanup?.();
  popover?.remove();
  if (trigger) {
    trigger.setAttribute('aria-expanded', 'false');
    trigger.classList.remove('is-open');
    if (restoreFocus && trigger.isConnected) {
      trigger.focus();
    }
  }
}

function positionPopover(trigger, popover) {
  const rect = trigger.getBoundingClientRect();
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const minW = Math.max(rect.width, 180);
  const maxW = Math.min(Math.max(minW, 320), vw - 16);
  popover.style.minWidth = `${Math.round(minW)}px`;
  popover.style.maxWidth = `${Math.round(maxW)}px`;

  const popRect = popover.getBoundingClientRect();
  const popH = popRect.height || 260;
  const popW = Math.max(minW, popRect.width || minW);

  const spaceBelow = vh - rect.bottom - 8;
  const spaceAbove = rect.top - 8;
  const openAbove = spaceBelow < Math.min(popH, 220) && spaceAbove > spaceBelow;

  let top = openAbove ? Math.max(8, rect.top - popH - 4) : Math.min(vh - popH - 8, rect.bottom + 4);
  if (top < 8) top = 8;

  let left = rect.left;
  if (left + popW > vw - 8) {
    left = Math.max(8, vw - popW - 8);
  }

  popover.style.top = `${Math.round(top)}px`;
  popover.style.left = `${Math.round(left)}px`;
  popover.classList.toggle('is-flipped', openAbove);
}

function openCustomSelect(selectEl) {
  const entry = upgradedMap.get(selectEl);
  if (!entry || selectEl.disabled) return;
  if (activeState && activeState.selectEl === selectEl) {
    closeActiveCustomSelect({ restoreFocus: true });
    return;
  }
  closeActiveCustomSelect();

  const { trigger } = entry;
  const allOptions = collectOptions(selectEl);

  const popover = document.createElement('div');
  popover.className = 'huey-select-popover';
  popover.setAttribute('role', 'listbox');
  const origTestId = selectEl.getAttribute('data-testid');
  if (origTestId) {
    popover.setAttribute('data-testid', `${origTestId}-popover`);
  }

  const showSearch = allOptions.length > 5;
  const searchWrap = document.createElement('div');
  searchWrap.className = 'huey-select-search-wrap';
  const searchInput = document.createElement('input');
  searchInput.type = 'text';
  searchInput.className = 'huey-select-search';
  searchInput.placeholder = 'Search…';
  searchInput.autocomplete = 'off';
  searchInput.spellcheck = false;
  searchInput.setAttribute('aria-label', 'Filter options');
  if (origTestId) {
    searchInput.setAttribute('data-testid', `${origTestId}-search`);
  }
  searchWrap.appendChild(searchInput);

  const listEl = document.createElement('div');
  listEl.className = 'huey-select-options';

  if (showSearch) {
    popover.appendChild(searchWrap);
  } else {
    popover.tabIndex = -1;
  }
  popover.appendChild(listEl);
  document.body.appendChild(popover);

  trigger.setAttribute('aria-expanded', 'true');
  trigger.classList.add('is-open');

  let filteredOptions = [];
  let activeIdx = -1;

  const commitSelection = (opt) => {
    if (!opt || opt.disabled) return;
    const prevVal = nativeValueDesc ? nativeValueDesc.get.call(selectEl) : selectEl.value;
    if (nativeValueDesc) {
      nativeValueDesc.set.call(selectEl, opt.value);
    } else {
      selectEl.value = opt.value;
    }
    entry.sync();
    closeActiveCustomSelect({ restoreFocus: true });
    if (prevVal !== opt.value) {
      selectEl.dispatchEvent(new Event('input', { bubbles: true }));
      selectEl.dispatchEvent(new Event('change', { bubbles: true }));
    }
  };

  const renderList = (query) => {
    const q = String(query || '').trim();
    const scored = [];
    for (let i = 0; i < allOptions.length; i += 1) {
      const opt = allOptions[i];
      const labelScore = fuzzyScore(q, opt.label);
      const groupScore = opt.group ? fuzzyScore(q, `${opt.group} ${opt.label}`) : null;
      const best = labelScore !== null && groupScore !== null
        ? Math.max(labelScore, groupScore)
        : (labelScore !== null ? labelScore : groupScore);
      if (best !== null) {
        scored.push({ opt, score: best, domIdx: i });
      }
    }

    if (q !== '') {
      scored.sort((a, b) => (b.score - a.score) || (a.domIdx - b.domIdx));
    }

    const totalMatches = scored.length;
    const truncated = totalMatches > MAX_RENDERED_OPTIONS;
    filteredOptions = scored.slice(0, MAX_RENDERED_OPTIONS).map((s) => s.opt);
    const currentVal = nativeValueDesc ? nativeValueDesc.get.call(selectEl) : selectEl.value;

    // When searching, highlight the top-ranked match; at rest, highlight current selection
    if (q !== '') {
      activeIdx = filteredOptions.findIndex((o) => !o.disabled);
    } else {
      activeIdx = filteredOptions.findIndex((o) => !o.disabled && o.value === currentVal);
      if (activeIdx === -1) {
        activeIdx = filteredOptions.findIndex((o) => !o.disabled);
      }
    }

    listEl.innerHTML = '';
    if (filteredOptions.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'huey-select-empty';
      empty.textContent = 'No matches';
      listEl.appendChild(empty);
      positionPopover(trigger, popover);
      return;
    }

    let lastGroup = null;
    filteredOptions.forEach((opt, idx) => {
      if (q === '' && opt.group && opt.group !== lastGroup) {
        lastGroup = opt.group;
        const grp = document.createElement('div');
        grp.className = 'huey-select-group';
        grp.textContent = opt.group;
        listEl.appendChild(grp);
      } else if (q === '' && !opt.group && lastGroup !== null) {
        lastGroup = null;
      }

      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'huey-select-option';
      if (opt.value === currentVal) btn.classList.add('is-selected');
      if (idx === activeIdx) btn.classList.add('is-active');
      if (opt.disabled) btn.disabled = true;
      btn.setAttribute('role', 'option');
      btn.setAttribute('aria-selected', opt.value === currentVal ? 'true' : 'false');
      btn.setAttribute('data-opt-idx', String(idx));
      btn.setAttribute('data-opt-value', opt.value);
      btn.textContent = opt.label;

      btn.addEventListener('mouseenter', () => {
        if (opt.disabled) return;
        setActiveIndex(idx);
      });
      btn.addEventListener('mousedown', (ev) => {
        ev.preventDefault();
        commitSelection(opt);
      });
      listEl.appendChild(btn);
    });

    if (truncated) {
      const hint = document.createElement('div');
      hint.className = 'huey-select-truncated';
      hint.textContent = `Showing ${MAX_RENDERED_OPTIONS} of ${totalMatches} — type to narrow…`;
      listEl.appendChild(hint);
    }

    positionPopover(trigger, popover);
    const activeBtn = listEl.querySelector('.huey-select-option.is-active');
    activeBtn?.scrollIntoView({ block: 'nearest' });
  };

  const setActiveIndex = (nextIdx) => {
    activeIdx = nextIdx;
    listEl.querySelectorAll('.huey-select-option').forEach((el) => {
      const i = Number.parseInt(el.getAttribute('data-opt-idx') || '-1', 10);
      el.classList.toggle('is-active', i === activeIdx);
    });
    const activeBtn = listEl.querySelector('.huey-select-option.is-active');
    activeBtn?.scrollIntoView({ block: 'nearest' });
  };

  const moveActive = (delta) => {
    if (filteredOptions.length === 0) return;
    let idx = activeIdx;
    for (let step = 0; step < filteredOptions.length; step += 1) {
      idx = (idx + delta + filteredOptions.length) % filteredOptions.length;
      if (!filteredOptions[idx].disabled) {
        setActiveIndex(idx);
        return;
      }
    }
  };

  const handleKeyDown = (e) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      moveActive(1);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      moveActive(-1);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      e.stopPropagation();
      if (activeIdx >= 0 && filteredOptions[activeIdx]) {
        commitSelection(filteredOptions[activeIdx]);
      } else {
        closeActiveCustomSelect({ restoreFocus: true });
      }
      selectEl.dispatchEvent(new CustomEvent('huey-select-commit', { bubbles: true, detail: { via: 'enter' } }));
    } else if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      closeActiveCustomSelect({ restoreFocus: true });
    } else if (e.key === 'Tab') {
      closeActiveCustomSelect({ restoreFocus: false });
      const tabEv = new CustomEvent('huey-select-tab', {
        bubbles: true,
        cancelable: true,
        detail: { shiftKey: Boolean(e.shiftKey) },
      });
      if (!selectEl.dispatchEvent(tabEv)) {
        e.preventDefault();
        e.stopPropagation();
      }
    }
  };

  if (showSearch) {
    searchInput.addEventListener('input', () => renderList(searchInput.value));
    searchInput.addEventListener('keydown', handleKeyDown);
  } else {
    popover.addEventListener('keydown', handleKeyDown);
  }

  const onOutsideMouseDown = (e) => {
    if (popover.contains(e.target) || trigger.contains(e.target)) return;
    closeActiveCustomSelect();
  };

  const onScroll = (e) => {
    if (popover.contains(e.target)) return;
    if (!trigger.isConnected) {
      closeActiveCustomSelect();
      return;
    }
    positionPopover(trigger, popover);
  };

  const onResize = () => {
    if (!trigger.isConnected) {
      closeActiveCustomSelect();
      return;
    }
    positionPopover(trigger, popover);
  };

  window.addEventListener('mousedown', onOutsideMouseDown, true);
  window.addEventListener('scroll', onScroll, true);
  window.addEventListener('resize', onResize);

  activeState = {
    selectEl,
    trigger,
    popover,
    searchInput,
    listEl,
    cleanup: () => {
      window.removeEventListener('mousedown', onOutsideMouseDown, true);
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('resize', onResize);
    },
  };

  renderList('');
  if (showSearch) {
    searchInput.focus();
  } else {
    popover.focus({ preventScroll: true });
  }
}

function copyLayoutClasses(selectEl, wrap, trigger) {
  const skip = new Set(['huey-native-select', 'hidden']);
  const wrapCarry = [];
  const trigCarry = ['huey-select-trigger'];

  for (const cls of Array.from(selectEl.classList)) {
    if (skip.has(cls)) continue;
    trigCarry.push(cls);
    if (
      cls.startsWith('filter-')
      || cls.startsWith('tx-bulk-')
      || cls.startsWith('alloc-')
      || cls.startsWith('plugins-')
      || cls.startsWith('inline-merge-')
      || cls.startsWith('tf-')
      || cls.startsWith('split-')
      || cls === 'sidebar-select'
      || cls === 'qa-input'
    ) {
      wrapCarry.push(cls);
    }
  }

  wrap.className = `huey-select-wrap ${wrapCarry.join(' ')}`.trim();
  if (selectEl.classList.contains('hidden')) {
    wrap.classList.add('hidden');
  }
  trigger.className = trigCarry.join(' ');
}

export function upgradeSelect(selectEl) {
  if (!selectEl || selectEl.tagName !== 'SELECT') return;
  if (selectEl.multiple || Number(selectEl.size || 0) > 1) return;
  if (selectEl.hasAttribute('data-native-select')) return;
  if (upgradedMap.has(selectEl)) {
    upgradedMap.get(selectEl).sync();
    return;
  }
  if (!selectEl.parentNode) return;

  const wrap = document.createElement('div');
  const trigger = document.createElement('button');
  trigger.type = 'button';
  trigger.setAttribute('aria-haspopup', 'listbox');
  trigger.setAttribute('aria-expanded', 'false');

  const origTestId = selectEl.getAttribute('data-testid');
  if (origTestId) {
    trigger.setAttribute('data-testid', `${origTestId}-trigger`);
  }
  const origAriaLabel = selectEl.getAttribute('aria-label');
  if (origAriaLabel) {
    trigger.setAttribute('aria-label', origAriaLabel);
  }
  const origTitle = selectEl.getAttribute('title');
  if (origTitle) {
    trigger.setAttribute('title', origTitle);
  }

  const labelEl = document.createElement('span');
  labelEl.className = 'huey-select-label';
  trigger.appendChild(labelEl);
  trigger.insertAdjacentHTML('beforeend', CHEVRON_SVG);

  copyLayoutClasses(selectEl, wrap, trigger);

  // Move select inside wrapper, keeping it visually transparent with pointer-events: none
  // so Playwright selectOption() and native form/JS reads continue working seamlessly.
  selectEl.parentNode.insertBefore(wrap, selectEl);
  wrap.appendChild(selectEl);
  wrap.appendChild(trigger);

  selectEl.classList.add('huey-native-select');
  selectEl.tabIndex = -1;
  selectEl.setAttribute('aria-hidden', 'true');

  const sync = () => {
    const selOpt = selectEl.options[selectEl.selectedIndex];
    labelEl.textContent = selOpt ? (selOpt.textContent?.trim() || selOpt.label || selOpt.value) : '';
    trigger.disabled = Boolean(selectEl.disabled);
    trigger.classList.toggle('input-invalid', selectEl.classList.contains('input-invalid'));
    wrap.classList.toggle('hidden', selectEl.classList.contains('hidden'));
    wrap.classList.toggle('is-disabled', Boolean(selectEl.disabled));
  };

  // Intercept programmatic `selectEl.value = ...` & `selectEl.selectedIndex = ...`
  if (nativeValueDesc) {
    Object.defineProperty(selectEl, 'value', {
      configurable: true,
      get() {
        return nativeValueDesc.get.call(this);
      },
      set(v) {
        nativeValueDesc.set.call(this, v);
        sync();
      },
    });
  }
  if (nativeSelectedIndexDesc) {
    Object.defineProperty(selectEl, 'selectedIndex', {
      configurable: true,
      get() {
        return nativeSelectedIndexDesc.get.call(this);
      },
      set(v) {
        nativeSelectedIndexDesc.set.call(this, v);
        sync();
      },
    });
  }

  selectEl.addEventListener('change', sync);
  selectEl.addEventListener('click', (e) => {
    if (e.isTrusted && !selectEl.disabled) {
      e.preventDefault();
      openCustomSelect(selectEl);
    }
  });

  trigger.addEventListener('click', (e) => {
    e.preventDefault();
    e.stopPropagation();
    openCustomSelect(selectEl);
  });

  trigger.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && activeState && activeState.selectEl === selectEl) {
      e.preventDefault();
      e.stopPropagation();
      closeActiveCustomSelect({ restoreFocus: true });
      return;
    }
    if (e.key === 'Enter' && selectEl.dataset.enterAdvance === '1') {
      e.preventDefault();
      e.stopPropagation();
      selectEl.dispatchEvent(new CustomEvent('huey-select-commit', { bubbles: true, detail: { via: 'enter' } }));
      return;
    }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      openCustomSelect(selectEl);
      return;
    }
    if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      openCustomSelect(selectEl);
      const searchInp = activePopover?.popover?.querySelector('.huey-select-search');
      if (searchInp) {
        searchInp.value = e.key;
        searchInp.dispatchEvent(new Event('input', { bubbles: true }));
      }
    }
  });

  // Observe option/optgroup/disabled/class changes on this select
  const localObserver = new MutationObserver(() => {
    sync();
  });
  localObserver.observe(selectEl, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ['disabled', 'class', 'selected'],
  });

  upgradedMap.set(selectEl, { wrap, trigger, labelEl, sync, observer: localObserver });
  sync();
}

export function upgradeAllSelects(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  if (root.tagName === 'SELECT') {
    upgradeSelect(root);
    return;
  }
  root.querySelectorAll('select').forEach((sel) => upgradeSelect(sel));
}

export function initCustomSelects() {
  if (globalObserver) {
    upgradeAllSelects(document);
    return;
  }
  upgradeAllSelects(document);

  globalObserver = new MutationObserver((mutations) => {
    if (activeState && !activeState.selectEl.isConnected) {
      closeActiveCustomSelect();
    }
    for (const m of mutations) {
      for (const node of m.addedNodes) {
        if (node.nodeType !== 1) continue;
        if (node.tagName === 'SELECT') {
          upgradeSelect(node);
        } else if (typeof node.querySelectorAll === 'function') {
          const selects = node.querySelectorAll('select');
          if (selects.length > 0) {
            selects.forEach((sel) => upgradeSelect(sel));
          }
        }
      }
    }
  });

  globalObserver.observe(document.body, { childList: true, subtree: true });
}
