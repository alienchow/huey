/**
 * Shared Starlark / Python Coding Pad (`starlark_editor.js`).
 * Progressive enhancement over `.code-textarea` powered by local offline CodeMirror 6:
 *   - Python/Starlark syntax highlighting
 *   - Absolute & hybrid Relative Line Numbers (`Rel #`, persisted in `huey_editor_relnum`)
 *   - Instant Compartment-based Vim mode (`Vim`, persisted in `huey_editor_vim`)
 *   - 4-space Tab indentation, bracket matching, undo/redo history
 *   - Two-way sync with the underlying `<textarea>` for 100% E2E & form compatibility
 */

import {
  EditorState,
  EditorView,
  Compartment,
  keymap,
  lineNumbers,
  highlightActiveLine,
  highlightActiveLineGutter,
  drawSelection,
  highlightSpecialChars,
  defaultKeymap,
  history,
  historyKeymap,
  indentWithTab,
  syntaxHighlighting,
  HighlightStyle,
  bracketMatching,
  indentUnit,
  python,
  tags,
  vim,
  getCM,
  Vim,
} from './vendor/cm_starlark.js';

const STORAGE_VIM = 'huey_editor_vim';
const STORAGE_RELNUM = 'huey_editor_relnum';

const activeInstances = new WeakMap();
const viewControllers = new WeakMap();
let vimExRegistered = false;
let pendingRestoreFullscreen = null;

function ensureVimExCommands() {
  if (vimExRegistered || !Vim || typeof Vim.defineEx !== 'function') return;
  vimExRegistered = true;

  const lookup = (cm) => (cm?.cm6 ? viewControllers.get(cm.cm6) : null);

  Vim.defineEx('quit', 'q', (cm) => {
    lookup(cm)?.exitFullscreen();
  });
  Vim.defineEx('write', 'w', (cm) => {
    lookup(cm)?.triggerSave(true);
  });
  Vim.defineEx('wq', 'wq', (cm) => {
    const ctrl = lookup(cm);
    ctrl?.exitFullscreen();
    ctrl?.triggerSave(false);
  });
  Vim.defineEx('xit', 'x', (cm) => {
    const ctrl = lookup(cm);
    ctrl?.exitFullscreen();
    ctrl?.triggerSave(false);
  });

  if (typeof Vim.defineOption === 'function') {
    Vim.defineOption('relativenumber', false, 'boolean', ['rnu'], (val, cm) => {
      if (val === undefined) {
        return lookup(cm)?.getRelNum() ?? false;
      }
      lookup(cm)?.setRelNum(Boolean(val));
    });
    Vim.defineOption('number', true, 'boolean', ['nu'], (val, cm) => {
      if (val === undefined) {
        return !(lookup(cm)?.getRelNum() ?? false);
      }
      if (val) {
        lookup(cm)?.setRelNum(false);
      }
    });
  }
}

const starlarkHighlightStyle = HighlightStyle.define([
  {
    tag: [
      tags.keyword,
      tags.controlKeyword,
      tags.definitionKeyword,
      tags.moduleKeyword,
      tags.operatorKeyword,
    ],
    class: 'cm-tok-kw',
  },
  { tag: [tags.string, tags.special(tags.string)], class: 'cm-tok-str' },
  { tag: [tags.number, tags.integer, tags.float], class: 'cm-tok-num' },
  { tag: [tags.comment, tags.lineComment, tags.blockComment], class: 'cm-tok-comment' },
  {
    tag: [
      tags.function(tags.variableName),
      tags.function(tags.propertyName),
      tags.definition(tags.variableName),
    ],
    class: 'cm-tok-fn',
  },
  { tag: [tags.bool, tags.null, tags.atom, tags.self], class: 'cm-tok-bool' },
  {
    tag: [
      tags.operator,
      tags.compareOperator,
      tags.arithmeticOperator,
      tags.logicOperator,
      tags.punctuation,
    ],
    class: 'cm-tok-op',
  },
  { tag: [tags.variableName, tags.propertyName], class: 'cm-tok-var' },
  { tag: [tags.className, tags.typeName, tags.standard(tags.name)], class: 'cm-tok-builtin' },
]);

function readBoolPref(key, fallback = false) {
  try {
    const raw = window.localStorage?.getItem(key);
    if (raw === 'true') return true;
    if (raw === 'false') return false;
  } catch {
    // Ignore storage access errors in restricted webviews.
  }
  return fallback;
}

function writeBoolPref(key, value) {
  try {
    window.localStorage?.setItem(key, value ? 'true' : 'false');
  } catch {
    // Ignore storage access errors.
  }
}

function makeLineNumbersExtension(isRelative, activeLineNo) {
  if (!isRelative) {
    return lineNumbers();
  }
  return lineNumbers({
    formatNumber(lineNo) {
      if (lineNo === activeLineNo) return String(lineNo);
      return String(Math.abs(lineNo - activeLineNo));
    },
  });
}

function resolveVimModeBadge(evt, cm) {
  const mode = evt?.mode;
  if (mode === 'insert') return { label: 'INSERT', cls: 'is-insert' };
  if (mode === 'replace') return { label: 'REPLACE', cls: 'is-insert' };
  if (mode === 'visual') {
    if (evt?.subMode === 'linewise') return { label: 'V-LINE', cls: 'is-visual' };
    if (evt?.subMode === 'blockwise') return { label: 'V-BLOCK', cls: 'is-visual' };
    return { label: 'VISUAL', cls: 'is-visual' };
  }
  if (mode === 'normal') return { label: 'NORMAL', cls: 'is-normal' };

  const v = cm?.state?.vim;
  if (v?.insertMode) return { label: 'INSERT', cls: 'is-insert' };
  if (v?.visualBlock) return { label: 'V-BLOCK', cls: 'is-visual' };
  if (v?.visualLine) return { label: 'V-LINE', cls: 'is-visual' };
  if (v?.visualMode) return { label: 'VISUAL', cls: 'is-visual' };
  return { label: 'NORMAL', cls: 'is-normal' };
}

/**
 * Mounts a CodeMirror 6 Starlark/Python coding pad over a `<textarea>`.
 * Keeps the `<textarea>` in sync for form/E2E compatibility.
 *
 * @param {HTMLTextAreaElement | null} textarea
 * @param {{ onChange?: (value: string) => void, minHeight?: number }} [options]
 */
export function mountStarlarkEditor(textarea, options = {}) {
  if (!textarea || !textarea.parentNode) return null;

  const existing = activeInstances.get(textarea);
  if (existing) {
    existing.destroy();
  }

  let vimEnabled = readBoolPref(STORAGE_VIM, false);
  let relNumEnabled = readBoolPref(STORAGE_RELNUM, false);
  let isFullscreen = false;
  let lastActiveLine = 1;
  let syncingFromCM = false;
  let syncingFromTextarea = false;
  let destroyed = false;
  let attachedCM = null;
  let vimModeHandler = null;
  let backdropEl = null;

  const vimCompartment = new Compartment();
  const lineNumCompartment = new Compartment();

  // Build wrapper shell: toolbar + editor host + visually-hidden synced textarea
  const pad = document.createElement('div');
  pad.className = 'cm-starlark-pad';
  pad.setAttribute('data-testid', 'starlark-coding-pad');
  if (options.minHeight) {
    pad.style.setProperty('--cm-min-height', `${Number(options.minHeight)}px`);
  }

  const toolbar = document.createElement('div');
  toolbar.className = 'cm-starlark-toolbar';
  toolbar.innerHTML = `
    <div class="cm-toolbar-left">
      <span class="cm-toolbar-lang">STARLARK</span>
      <span
        class="cm-vim-mode-badge ${vimEnabled ? 'is-normal' : 'hidden'}"
        data-testid="editor-vim-mode"
      >NORMAL</span>
    </div>
    <div class="cm-toolbar-right">
      <button
        type="button"
        class="cm-toolbar-btn ${relNumEnabled ? 'is-active' : ''}"
        data-testid="editor-relnum-toggle"
        aria-pressed="${relNumEnabled ? 'true' : 'false'}"
        title="Toggle relative line numbers"
      >Rel #</button>
      <button
        type="button"
        class="cm-toolbar-btn ${vimEnabled ? 'is-active' : ''}"
        data-testid="editor-vim-toggle"
        aria-pressed="${vimEnabled ? 'true' : 'false'}"
        title="Toggle Vim keybindings"
      >Vim</button>
      <button
        type="button"
        class="cm-toolbar-btn"
        data-testid="editor-fullscreen-toggle"
        aria-pressed="false"
        title="Expand editor to full screen"
      >Expand</button>
    </div>
  `;

  const host = document.createElement('div');
  host.className = 'cm-starlark-host';

  textarea.parentNode.insertBefore(pad, textarea);
  pad.appendChild(toolbar);
  pad.appendChild(host);
  pad.appendChild(textarea);

  textarea.classList.add('cm-starlark-hidden-ta');
  textarea.setAttribute('tabindex', '-1');
  textarea.setAttribute('aria-hidden', 'true');

  const vimModeBadge = toolbar.querySelector('[data-testid="editor-vim-mode"]');
  const relNumBtn = toolbar.querySelector('[data-testid="editor-relnum-toggle"]');
  const vimBtn = toolbar.querySelector('[data-testid="editor-vim-toggle"]');
  const fullscreenBtn = toolbar.querySelector('[data-testid="editor-fullscreen-toggle"]');

  const renderVimBadge = (evt, cm) => {
    if (!vimModeBadge) return;
    if (!vimEnabled) {
      vimModeBadge.classList.add('hidden');
      return;
    }
    const { label, cls } = resolveVimModeBadge(evt, cm);
    vimModeBadge.textContent = label;
    vimModeBadge.classList.remove('hidden', 'is-normal', 'is-insert', 'is-visual');
    vimModeBadge.classList.add(cls);
  };

  const detachVimListener = () => {
    if (attachedCM && vimModeHandler) {
      try {
        attachedCM.off('vim-mode-change', vimModeHandler);
      } catch {
        // Ignore teardown errors if CM shim already disposed.
      }
    }
    attachedCM = null;
    vimModeHandler = null;
  };

  const attachVimListener = (view) => {
    detachVimListener();
    if (!vimEnabled || destroyed) return;
    const cm = getCM(view);
    if (!cm) return;
    attachedCM = cm;
    vimModeHandler = (evt) => {
      renderVimBadge(evt, cm);
    };
    cm.on('vim-mode-change', vimModeHandler);
    renderVimBadge(null, cm);
  };

  const updateListener = EditorView.updateListener.of((update) => {
    if (destroyed) return;

    if (update.docChanged && !syncingFromTextarea) {
      const nextVal = update.state.doc.toString();
      if (textarea.value !== nextVal) {
        syncingFromCM = true;
        textarea.value = nextVal;
        textarea.dispatchEvent(new Event('input', { bubbles: true }));
        syncingFromCM = false;
      }
      options.onChange?.(nextVal);
    }

    if (relNumEnabled && (update.selectionSet || update.docChanged)) {
      const curLine = update.state.doc.lineAt(update.state.selection.main.head).number;
      if (curLine !== lastActiveLine) {
        lastActiveLine = curLine;
        queueMicrotask(() => {
          if (destroyed || !relNumEnabled) return;
          view.dispatch({
            effects: lineNumCompartment.reconfigure(
              makeLineNumbersExtension(true, lastActiveLine)
            ),
          });
        });
      }
    }

    if (vimEnabled) {
      const cm = getCM(update.view);
      if (cm && cm !== attachedCM) {
        attachVimListener(update.view);
      } else if (cm) {
        renderVimBadge(null, cm);
      }
    }
  });

  const initialDoc = textarea.value || '';

  const state = EditorState.create({
    doc: initialDoc,
    extensions: [
      // Vim MUST precede defaultKeymap/historyKeymap/indentWithTab
      vimCompartment.of(vimEnabled ? vim() : []),
      lineNumCompartment.of(makeLineNumbersExtension(relNumEnabled, lastActiveLine)),
      highlightActiveLineGutter(),
      highlightActiveLine(),
      highlightSpecialChars(),
      drawSelection(),
      history(),
      bracketMatching(),
      indentUnit.of('    '),
      python(),
      syntaxHighlighting(starlarkHighlightStyle),
      keymap.of([indentWithTab, ...defaultKeymap, ...historyKeymap]),
      updateListener,
    ],
  });

  const view = new EditorView({
    state,
    parent: host,
  });

  if (vimEnabled) {
    attachVimListener(view);
  }

  // Two-way sync: external `.fill()` / programmatic input on the hidden textarea
  const onTextareaSync = () => {
    if (syncingFromCM || destroyed) return;
    const nextVal = textarea.value;
    if (nextVal === view.state.doc.toString()) return;
    syncingFromTextarea = true;
    view.dispatch({
      changes: { from: 0, to: view.state.doc.length, insert: nextVal },
    });
    syncingFromTextarea = false;
    options.onChange?.(nextVal);
  };

  textarea.addEventListener('input', onTextareaSync);
  textarea.addEventListener('change', onTextareaSync);

  // Clicking the associated <label for="..."> focuses CodeMirror instead of hidden textarea
  const labelFor = textarea.id
    ? document.querySelector(`label[for="${CSS.escape(textarea.id)}"]`)
    : null;
  const onLabelClick = (e) => {
    e.preventDefault();
    view.focus();
  };
  labelFor?.addEventListener('click', onLabelClick);

  // Toolbar toggles
  const setRelNum = (next) => {
    if (destroyed) return;
    const want = Boolean(next);
    relNumEnabled = want;
    writeBoolPref(STORAGE_RELNUM, relNumEnabled);
    lastActiveLine = view.state.doc.lineAt(view.state.selection.main.head).number;
    view.dispatch({
      effects: lineNumCompartment.reconfigure(
        makeLineNumbersExtension(relNumEnabled, lastActiveLine)
      ),
    });
    relNumBtn?.classList.toggle('is-active', relNumEnabled);
    relNumBtn?.setAttribute('aria-pressed', relNumEnabled ? 'true' : 'false');
  };

  const onToggleRelNum = () => {
    if (destroyed) return;
    setRelNum(!relNumEnabled);
    view.focus();
  };

  const onToggleVim = () => {
    if (destroyed) return;
    vimEnabled = !vimEnabled;
    writeBoolPref(STORAGE_VIM, vimEnabled);
    if (vimEnabled) {
      view.dispatch({ effects: vimCompartment.reconfigure(vim()) });
      attachVimListener(view);
    } else {
      detachVimListener();
      view.dispatch({ effects: vimCompartment.reconfigure([]) });
      renderVimBadge(null, null);
    }
    vimBtn?.classList.toggle('is-active', vimEnabled);
    vimBtn?.setAttribute('aria-pressed', vimEnabled ? 'true' : 'false');
    view.focus();
  };

  const setFullscreen = (next) => {
    const want = Boolean(next);
    if (want === isFullscreen) return;
    isFullscreen = want;
    pad.classList.toggle('starlark-editor-fullscreen', isFullscreen);
    if (fullscreenBtn) {
      fullscreenBtn.classList.toggle('is-active', isFullscreen);
      fullscreenBtn.setAttribute('aria-pressed', isFullscreen ? 'true' : 'false');
      fullscreenBtn.textContent = isFullscreen ? 'Exit' : 'Expand';
      fullscreenBtn.title = isFullscreen ? 'Exit full screen' : 'Expand editor to full screen';
    }
    if (isFullscreen) {
      if (!backdropEl) {
        backdropEl = document.createElement('div');
        backdropEl.className = 'cm-starlark-backdrop';
        backdropEl.setAttribute('data-testid', 'editor-fullscreen-backdrop');
        backdropEl.addEventListener('click', () => setFullscreen(false));
        document.body.appendChild(backdropEl);
      }
      document.body.classList.add('cm-starlark-fs-open');
    } else {
      if (backdropEl) {
        backdropEl.remove();
        backdropEl = null;
      }
      document.body.classList.remove('cm-starlark-fs-open');
    }
    if (!destroyed) {
      view.requestMeasure();
      view.focus();
    }
  };

  const onToggleFullscreen = () => {
    if (destroyed) return;
    setFullscreen(!isFullscreen);
  };

  const onWindowKeydown = (e) => {
    if (destroyed || !isFullscreen) return;
    // Vim-safe: never intercept Escape while Vim mode is active (Escape exits INSERT/VISUAL mode).
    if (e.key === 'Escape' && !vimEnabled) {
      e.preventDefault();
      e.stopPropagation();
      setFullscreen(false);
    }
  };

  relNumBtn?.addEventListener('click', onToggleRelNum);
  vimBtn?.addEventListener('click', onToggleVim);
  fullscreenBtn?.addEventListener('click', onToggleFullscreen);
  window.addEventListener('keydown', onWindowKeydown);

  ensureVimExCommands();
  viewControllers.set(view, {
    getRelNum: () => relNumEnabled,
    setRelNum,
    exitFullscreen: () => {
      if (!destroyed && isFullscreen) {
        setFullscreen(false);
      }
    },
    triggerSave: (keepFullscreen = false) => {
      if (destroyed) return;
      if (keepFullscreen && isFullscreen) {
        pendingRestoreFullscreen = {
          id: textarea.id || '',
          head: view.state.selection.main.head,
          ts: Date.now(),
        };
      } else {
        pendingRestoreFullscreen = null;
      }
      if (typeof options.onSave === 'function') {
        options.onSave(view.state.doc.toString());
        return;
      }
      const saveBtn = pad
        .closest('.panel-card, .parsers-right, main, body')
        ?.querySelector('#parser-save-btn, #hook-save-btn, #pf-save-btn');
      if (saveBtn && !saveBtn.disabled) {
        saveBtn.click();
      }
    },
  });

  // Restore full-screen & cursor seamlessly after `:w` triggers a save re-render.
  if (
    pendingRestoreFullscreen &&
    Date.now() - pendingRestoreFullscreen.ts < 3000 &&
    pendingRestoreFullscreen.id === (textarea.id || '')
  ) {
    const restoreHead = Math.min(pendingRestoreFullscreen.head, view.state.doc.length);
    pendingRestoreFullscreen = null;
    setFullscreen(true);
    view.dispatch({ selection: { anchor: restoreHead } });
    view.focus();
  }

  const handle = {
    view,
    getValue() {
      return view.state.doc.toString();
    },
    setValue(val) {
      const next = String(val ?? '');
      if (next === view.state.doc.toString()) return;
      syncingFromTextarea = true;
      view.dispatch({
        changes: { from: 0, to: view.state.doc.length, insert: next },
      });
      syncingFromTextarea = false;
      if (textarea.value !== next) {
        syncingFromCM = true;
        textarea.value = next;
        syncingFromCM = false;
      }
    },
    focus() {
      view.focus();
    },
    destroy() {
      if (destroyed) return;
      destroyed = true;
      if (isFullscreen) {
        isFullscreen = false;
        pad.classList.remove('starlark-editor-fullscreen');
      }
      if (backdropEl) {
        backdropEl.remove();
        backdropEl = null;
      }
      document.body.classList.remove('cm-starlark-fs-open');
      detachVimListener();
      textarea.removeEventListener('input', onTextareaSync);
      textarea.removeEventListener('change', onTextareaSync);
      labelFor?.removeEventListener('click', onLabelClick);
      relNumBtn?.removeEventListener('click', onToggleRelNum);
      vimBtn?.removeEventListener('click', onToggleVim);
      fullscreenBtn?.removeEventListener('click', onToggleFullscreen);
      window.removeEventListener('keydown', onWindowKeydown);
      viewControllers.delete(view);
      view.destroy();
      activeInstances.delete(textarea);
    },
  };

  activeInstances.set(textarea, handle);
  return handle;
}
