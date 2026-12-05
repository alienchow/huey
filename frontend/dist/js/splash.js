/**
 * App Splash Screen (`splash.js`).
 * Features Huey snowfox mascot, Swiss Tech typographic grid, live storage scan steps,
 * Branch A (detected encrypted vaults -> unlock) and Branch B (no vault -> create & encrypt).
 */

import { api, isWailsRuntime } from './api.js';
import {
  escapeHtml,
  escapeAttr,
  formatBytes,
  formatDateTime,
  evaluatePasswordStrength,
} from './format.js';
import { showToast, openPromptModal } from './ui.js';
import { getMascotSrc } from './theme.js';

export function renderSplashScreen(container, { startup, onUnlocked }) {
  const detectedVaults = Array.isArray(startup?.detectedVaults) ? startup.detectedVaults : [];
  const compatibleVaults = detectedVaults.filter((v) => v.compatible !== false);
  const detectedYNAB = Array.isArray(startup?.detectedYNAB) ? startup.detectedYNAB : [];
  const defaultVaultPath = startup?.defaultVaultPath || 'huey.huey.db';
  const appVersion = startup?.appVersion || '1.0.0';

  let mode = compatibleVaults.length > 0 ? 'unlock' : 'create';
  let selectedPath = compatibleVaults[0]?.path || '';
  let customPath = defaultVaultPath;
  let scanPhase = 'scanning'; // 'scanning' -> 'verifying' -> 'ready'

  function render() {
    const step1State = scanPhase === 'scanning' ? 'active' : 'done';
    const step2State = scanPhase === 'verifying' ? 'active' : (scanPhase === 'ready' ? 'done' : 'pending');

    container.innerHTML = `
      <div class="splash-shell">
        <!-- Left Architectural Brand Panel -->
        <section class="splash-brand-panel">
          <div class="splash-hero-center">
            <div class="mascot-frame">
              <img
                src="${escapeAttr(getMascotSrc())}"
                alt="Huey the snowfox mascot"
                class="splash-mascot-img"
                data-huey-mascot
                data-testid="splash-mascot"
              />
            </div>
            <div class="splash-wordmark-block">
              <h1 class="splash-title" data-testid="splash-title">HUEY FINANCE</h1>
            </div>
          </div>

          <div class="splash-scan-panel" data-testid="splash-scan-steps">
            <div class="scan-step scan-step-${step1State}">
              <span class="scan-index">01</span>
              <span class="scan-label">STORAGE</span>
              <span class="scan-status">
                ${step1State === 'done'
                  ? (compatibleVaults.length > 0 ? `${compatibleVaults.length} VAULT${compatibleVaults.length > 1 ? 'S' : ''} FOUND` : '0 VAULTS FOUND')
                  : 'CHECKING…'}
              </span>
            </div>
            <div class="scan-step scan-step-${step2State}">
              <span class="scan-index">02</span>
              <span class="scan-label">VAULT STATUS</span>
              <span class="scan-status">
                ${step2State === 'done'
                  ? (compatibleVaults.length > 0 ? 'READY' : 'NONE FOUND')
                  : (step2State === 'active' ? 'INSPECTING…' : 'QUEUED')}
              </span>
            </div>
            ${detectedYNAB.length > 0 ? `
              <div class="scan-step scan-step-done scan-step-ynab" data-testid="splash-ynab-notice">
                <span class="scan-index">03</span>
                <span class="scan-label">LEGACY BUDGET DETECTED</span>
                <span class="scan-status scan-status-accent">${detectedYNAB.length} BUDGET${detectedYNAB.length > 1 ? 'S' : ''} READY TO IMPORT</span>
              </div>
            ` : ''}
          </div>

          <div class="splash-brand-footer">
            <span class="mono-meta">v${escapeHtml(appVersion)}</span>
          </div>
        </section>

        <!-- Right Interactive Vault Auth / Creation Panel -->
        <section class="splash-action-panel">
          ${mode === 'unlock' ? renderUnlockBranch() : renderCreateBranch()}
        </section>
      </div>
    `;

    bindEvents();
  }

  function renderUnlockBranch() {
    const cardsHtml = compatibleVaults.map((v, idx) => {
      const checked = v.path === selectedPath;
      const sourceTag = (v.source || 'local').replace(/_/g, ' ').toUpperCase();
      return `
        <label class="vault-card ${checked ? 'vault-card-selected' : ''}" data-testid="detected-vault-card-${idx}">
          <input
            type="radio"
            name="vaultPath"
            value="${escapeAttr(v.path)}"
            class="vault-radio"
            ${checked ? 'checked' : ''}
            data-testid="detected-vault-radio-${idx}"
          />
          <div class="vault-card-body">
            <div class="vault-card-top">
              <span class="vault-card-name">${escapeHtml(v.name || 'Huey Vault')}</span>
              <span class="swiss-tag">${escapeHtml(sourceTag)}</span>
            </div>
            <div class="vault-card-path mono-text" title="${escapeAttr(v.path)}">${escapeHtml(v.path)}</div>
            <div class="vault-card-meta">
              <span class="tabular-num">${escapeHtml(formatBytes(v.sizeBytes))}</span>
              <span class="meta-sep">·</span>
              <span>Modified ${escapeHtml(formatDateTime(v.modifiedAt))}</span>
              ${v.encrypted ? '<span class="meta-sep">·</span><span class="text-emerald">Encrypted</span>' : ''}
            </div>
          </div>
        </label>
      `;
    }).join('');

    return `
      <div class="splash-form-wrap" data-testid="splash-unlock-branch">
        <div class="splash-form-header">
          <h2 class="splash-form-title">Unlock Vault</h2>
        </div>

        <form id="unlock-vault-form" class="swiss-form" novalidate>
          <div class="field">
            <div class="field-label-row">
              <span class="field-label">VAULTS (${compatibleVaults.length})</span>
              <button type="button" class="link-btn" id="rescan-vaults-btn" data-testid="rescan-vaults-btn">Re-scan</button>
            </div>
            <div class="vault-card-list" data-testid="detected-vault-list">
              ${cardsHtml}
            </div>
          </div>

          <div class="field">
            <label class="field-label" for="unlock-password">PASSPHRASE</label>
            <div class="password-input-wrap">
              <input
                id="unlock-password"
                type="password"
                class="input"
                autocomplete="current-password"
                placeholder="Enter vault passphrase…"
                required
                data-testid="unlock-password-input"
              />
              <button type="button" class="pw-toggle-btn" data-toggle-pw="unlock-password" aria-label="Show password">SHOW</button>
            </div>
          </div>

          <div class="inline-error hidden" id="unlock-error" role="alert" data-testid="unlock-error"></div>

          <div class="splash-primary-actions">
            <button type="submit" class="btn btn-primary btn-lg btn-block" id="unlock-submit-btn" data-testid="unlock-vault-btn">
              Unlock Vault
            </button>
          </div>
        </form>

        <div class="splash-divider"><span>OR</span></div>

        <div class="splash-secondary-actions">
          <button type="button" class="btn btn-secondary" id="open-other-vault-btn" data-testid="open-other-vault-btn">
            Open Other File…
          </button>
          <button type="button" class="btn btn-secondary" id="switch-to-create-btn" data-testid="switch-to-create-btn">
            Create New Vault
          </button>
        </div>
      </div>
    `;
  }

  function renderCreateBranch() {
    const hasExisting = compatibleVaults.length > 0;
    return `
      <div class="splash-form-wrap" data-testid="splash-create-branch">
        <div class="splash-form-header">
          <h2 class="splash-form-title">Create New Vault</h2>
        </div>

        <form id="create-vault-form" class="swiss-form" novalidate>
          <div class="field">
            <div class="field-label-row">
              <label class="field-label" for="create-vault-path">VAULT FILE PATH</label>
              <button type="button" class="link-btn" id="browse-new-path-btn" data-testid="browse-new-path-btn">Choose Location…</button>
            </div>
            <input
              id="create-vault-path"
              type="text"
              class="input mono-text"
              value="${escapeAttr(customPath)}"
              required
              data-testid="create-vault-path-input"
            />
          </div>

          <div class="field">
            <label class="field-label" for="create-password">PASSPHRASE</label>
            <div class="password-input-wrap">
              <input
                id="create-password"
                type="password"
                class="input"
                autocomplete="new-password"
                placeholder="Minimum 8 characters…"
                required
                data-testid="create-password-input"
              />
              <button type="button" class="pw-toggle-btn" data-toggle-pw="create-password" aria-label="Show password">SHOW</button>
            </div>
            <div class="strength-meter" id="pw-strength-meter" data-testid="password-strength-meter">
              <div class="strength-bars">
                <span class="strength-seg" data-seg="1"></span>
                <span class="strength-seg" data-seg="2"></span>
                <span class="strength-seg" data-seg="3"></span>
                <span class="strength-seg" data-seg="4"></span>
              </div>
              <span class="strength-label" id="pw-strength-label">Enter passphrase</span>
            </div>
          </div>

          <div class="field">
            <label class="field-label" for="create-password-confirm">CONFIRM PASSPHRASE</label>
            <div class="password-input-wrap">
              <input
                id="create-password-confirm"
                type="password"
                class="input"
                autocomplete="new-password"
                placeholder="Re-enter master passphrase…"
                required
                data-testid="create-password-confirm-input"
              />
              <button type="button" class="pw-toggle-btn" data-toggle-pw="create-password-confirm" aria-label="Show password">SHOW</button>
            </div>
          </div>

          <div class="encryption-notice">
            <p class="encryption-notice-body">
              Your passphrase is never stored. If you lose it, the vault cannot be recovered.
            </p>
          </div>

          <div class="inline-error hidden" id="create-error" role="alert" data-testid="create-error"></div>

          <div class="splash-primary-actions">
            <button type="submit" class="btn btn-primary btn-lg btn-block" id="create-submit-btn" data-testid="create-vault-btn">
              Create Vault
            </button>
          </div>
        </form>

        <div class="splash-divider"><span>OR</span></div>

        <div class="splash-secondary-actions">
          ${hasExisting ? `
            <button type="button" class="btn btn-secondary" id="back-to-unlock-btn" data-testid="back-to-unlock-btn">
              ← Back to Detected Vaults
            </button>
          ` : ''}
          <button type="button" class="btn btn-secondary" id="locate-existing-vault-btn" data-testid="locate-existing-vault-btn">
            Locate Existing Vault…
          </button>
        </div>
      </div>
    `;
  }

  function bindEvents() {
    // Password show/hide toggles
    container.querySelectorAll('[data-toggle-pw]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const targetId = btn.getAttribute('data-toggle-pw');
        const input = container.querySelector(`#${targetId}`);
        if (!input) return;
        const isHidden = input.type === 'password';
        input.type = isHidden ? 'text' : 'password';
        btn.textContent = isHidden ? 'HIDE' : 'SHOW';
      });
    });

    if (mode === 'unlock') {
      // Radio selection
      container.querySelectorAll('input[name="vaultPath"]').forEach((radio) => {
        radio.addEventListener('change', (e) => {
          selectedPath = e.target.value;
          container.querySelectorAll('.vault-card').forEach((card) => {
            const r = card.querySelector('input[name="vaultPath"]');
            card.classList.toggle('vault-card-selected', r && r.value === selectedPath);
          });
        });
      });

      const unlockForm = container.querySelector('#unlock-vault-form');
      const pwInput = container.querySelector('#unlock-password');
      const errEl = container.querySelector('#unlock-error');
      const submitBtn = container.querySelector('#unlock-submit-btn');

      if (scanPhase === 'ready') {
        pwInput?.focus();
      }

      unlockForm?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const password = pwInput.value;
        if (!selectedPath) {
          errEl.textContent = 'Please select a vault file.';
          errEl.classList.remove('hidden');
          return;
        }
        if (!password) {
          errEl.textContent = 'Please enter your master passphrase.';
          errEl.classList.remove('hidden');
          pwInput.focus();
          return;
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Unlocking…';
        try {
          const info = await api.unlockVault(selectedPath, password);
          await onUnlocked(info, { newlyCreated: false });
        } catch (err) {
          errEl.textContent = err.message || 'Incorrect passphrase or corrupted vault file.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Unlock Vault';
          pwInput.select();
          pwInput.focus();
        }
      });

      container.querySelector('#rescan-vaults-btn')?.addEventListener('click', async () => {
        try {
          const fresh = await api.detectVaults();
          const list = Array.isArray(fresh) ? fresh : [];
          detectedVaults.splice(0, detectedVaults.length, ...list);
          compatibleVaults.splice(0, compatibleVaults.length, ...list.filter((v) => v.compatible !== false));
          if (compatibleVaults.length > 0) {
            selectedPath = compatibleVaults[0].path;
          } else {
            mode = 'create';
          }
          render();
          showToast(`Storage scan complete: ${compatibleVaults.length} compatible vault(s)`, 'info');
        } catch (err) {
          showToast(err.message || 'Vault scan failed', 'error');
        }
      });

      container.querySelector('#open-other-vault-btn')?.addEventListener('click', handleBrowseExisting);
      container.querySelector('#switch-to-create-btn')?.addEventListener('click', () => {
        mode = 'create';
        render();
      });
    } else {
      const createForm = container.querySelector('#create-vault-form');
      const pathInput = container.querySelector('#create-vault-path');
      const pwInput = container.querySelector('#create-password');
      const confirmInput = container.querySelector('#create-password-confirm');
      const errEl = container.querySelector('#create-error');
      const submitBtn = container.querySelector('#create-submit-btn');

      const updateStrength = () => {
        const res = evaluatePasswordStrength(pwInput.value);
        const meter = container.querySelector('#pw-strength-meter');
        const label = container.querySelector('#pw-strength-label');
        if (meter) {
          meter.setAttribute('data-level', res.level);
          meter.querySelectorAll('.strength-seg').forEach((seg) => {
            const n = Number(seg.getAttribute('data-seg'));
            seg.classList.toggle('active', n <= res.score);
          });
        }
        if (label) label.textContent = res.label;
      };

      pwInput?.addEventListener('input', updateStrength);

      pathInput?.addEventListener('input', (e) => {
        customPath = e.target.value;
      });

      createForm?.addEventListener('submit', async (e) => {
        e.preventDefault();
        const filePath = pathInput.value.trim();
        const password = pwInput.value;
        const confirm = confirmInput.value;

        if (!filePath) {
          errEl.textContent = 'Vault file path is required.';
          errEl.classList.remove('hidden');
          return;
        }
        if (password.length < 8) {
          errEl.textContent = 'Passphrase must be at least 8 characters long.';
          errEl.classList.remove('hidden');
          pwInput.focus();
          return;
        }
        if (password !== confirm) {
          errEl.textContent = 'Passphrases do not match.';
          errEl.classList.remove('hidden');
          confirmInput.focus();
          return;
        }

        errEl.classList.add('hidden');
        submitBtn.disabled = true;
        submitBtn.textContent = 'Creating Vault…';
        try {
          const info = await api.createVault(filePath, password);
          await onUnlocked(info, { newlyCreated: true });
        } catch (err) {
          errEl.textContent = err.message || 'Failed to create vault.';
          errEl.classList.remove('hidden');
          submitBtn.disabled = false;
          submitBtn.textContent = 'Create Vault';
        }
      });

      container.querySelector('#browse-new-path-btn')?.addEventListener('click', async () => {
        try {
          const chosen = await api.browseNewVaultPath();
          if (chosen) {
            customPath = chosen;
            if (pathInput) pathInput.value = chosen;
          }
        } catch (err) {
          showToast(err.message || 'Unable to open file dialog', 'error');
        }
      });

      container.querySelector('#back-to-unlock-btn')?.addEventListener('click', () => {
        mode = 'unlock';
        render();
      });

      container.querySelector('#locate-existing-vault-btn')?.addEventListener('click', handleBrowseExisting);
    }
  }

  async function handleBrowseExisting() {
    const addSelectedPath = (chosen) => {
      if (!chosen) return;
      const exists = compatibleVaults.find((v) => v.path === chosen);
      if (!exists) {
        const name = chosen.split(/[\\/]/).pop() || chosen;
        compatibleVaults.unshift({
          path: chosen,
          name,
          sizeBytes: 0,
          modifiedAt: new Date().toISOString(),
          source: 'selected',
          encrypted: true,
          compatible: true,
        });
      }
      selectedPath = chosen;
      mode = 'unlock';
      render();
    };

    try {
      const chosen = await api.browseVaultFile();
      if (chosen) {
        addSelectedPath(chosen);
        return;
      }
      if (!isWailsRuntime()) {
        openPromptModal({
          title: 'Locate Existing Vault',
          kicker: 'VAULT FILE PATH',
          label: 'ENCRYPTED VAULT PATH (.huey.db)',
          placeholder: '/path/to/vault.huey.db',
          submitLabel: 'Select Vault',
          testId: 'manual-vault-path-modal',
          onSubmit: async (manualPath) => {
            addSelectedPath(manualPath);
          },
        });
      }
    } catch (err) {
      showToast(err.message || 'Could not browse for vault file', 'error');
    }
  }

  // Run crisp, brisk live scanning progression so the user sees the 01 -> 02 verification steps
  render();
  setTimeout(() => {
    scanPhase = 'verifying';
    updateScanStepsOnly();
  }, 140);
  setTimeout(() => {
    scanPhase = 'ready';
    updateScanStepsOnly();
  }, 320);

  function updateScanStepsOnly() {
    const panel = container.querySelector('[data-testid="splash-scan-steps"]');
    if (!panel) return;
    const step1 = panel.children[0];
    const step2 = panel.children[1];
    if (step1) {
      step1.className = `scan-step scan-step-${scanPhase === 'scanning' ? 'active' : 'done'}`;
      const st = step1.querySelector('.scan-status');
      if (st && scanPhase !== 'scanning') {
        st.textContent = compatibleVaults.length > 0
          ? `${compatibleVaults.length} VAULT${compatibleVaults.length > 1 ? 'S' : ''} FOUND`
          : '0 VAULTS FOUND';
      }
    }
    if (step2) {
      const s2 = scanPhase === 'verifying' ? 'active' : (scanPhase === 'ready' ? 'done' : 'pending');
      step2.className = `scan-step scan-step-${s2}`;
      const st = step2.querySelector('.scan-status');
      if (st) {
        st.textContent = s2 === 'done'
          ? (compatibleVaults.length > 0 ? 'READY' : 'NONE FOUND')
          : (s2 === 'active' ? 'INSPECTING…' : 'QUEUED');
      }
    }
  }
}
