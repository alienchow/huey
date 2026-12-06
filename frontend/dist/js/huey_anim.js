/**
 * Little Huey Mascot Animations (`huey_anim.js`).
 *
 * Progressively enhances all `img[data-huey-mascot]` elements (Splash, Sidebar,
 * empty states) with an exact-aligned SVG eye overlay preserving Huey's canonical
 * round Snowfox look across all 5 themes:
 *   1. Smooth cursor & focused-input eye tracking (rAF-throttled, zero layout thrash)
 *   2. Natural soft blinking (~3.5-6s interval, 120ms closed) + subtle idle breathing
 *   3. Password-field privacy reaction (cute closed `˘ ˘` eyelids while typing secrets)
 *   4. Micro-celebration hop (`window.triggerHueyHop()`)
 *   5. Full `prefers-reduced-motion: reduce` respect
 */

const SVG_NS = 'http://www.w3.org/2000/svg';

// Measured pixel centers & radii across all 5 canonical mascot PNGs (viewBox 0 0 100 100).
const LEFT_EYE = { cx: 42.25, cy: 33.92 };
const RIGHT_EYE = { cx: 57.58, cy: 33.92 };
const COVER_CY = 34.04;
const COVER_RX = 2.34;
const COVER_RY = 2.10;
const PUPIL_R = 1.88;
const GLINT_R = 0.52;
const MAX_EYE_OFFSET = 2.1; // viewBox units; clearly visible even at 36px sidebar size
const MAX_EYE_UP = -1.1;    // upward clamp so looking straight up clears Silicon Valley aviator rims

const BLINK_MIN_MS = 3200;
const BLINK_MAX_MS = 5500;
const BLINK_DURATION_MS = 170;
const HOP_DURATION_MS = 440;

let initialized = false;
let domObserver = null;
let reducedMotionQuery = null;
let reducedMotion = false;
let privacyActive = false;
let watchedPasswordInput = null;
let passwordAttrObserver = null;

// Eye-tracking state (batched via requestAnimationFrame)
let targetX = null;
let targetY = null;
let rafId = 0;

// Blink scheduler state
let blinkScheduleTimer = 0;
let blinkCloseTimer = 0;

// Active mascot wrappers
const activeWrappers = new Set();
const hopTimers = new WeakMap();
let hopUntilTs = 0;

const MASCOT_SELECTOR = 'img[data-huey-mascot], img[data-huey-anim]';

function detectVariant(img) {
  if (img.classList.contains('splash-mascot-img')) return 'splash';
  if (img.classList.contains('sidebar-mascot')) return 'sidebar';
  if (img.classList.contains('theme-card-mascot')) return 'theme-card';
  if (img.classList.contains('empty-mascot')) return 'empty';
  if (img.classList.contains('empty-mascot-sm')) return 'empty-sm';
  return 'default';
}

function buildEyeOverlaySvg() {
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('viewBox', '0 0 100 100');
  svg.setAttribute('preserveAspectRatio', 'xMidYMid meet');
  svg.setAttribute('class', 'huey-eye-overlay');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('focusable', 'false');

  // Fur-matched cover ellipses mask the static PNG eyes cleanly across all 5 themes
  // while clearing Silicon Valley aviator rims (y <= 31.75%) and Classic visor shadow (y <= 31.95%).
  const coverHtml = `
    <ellipse class="huey-eye-cover" cx="${LEFT_EYE.cx}" cy="${COVER_CY}" rx="${COVER_RX}" ry="${COVER_RY}" />
    <ellipse class="huey-eye-cover" cx="${RIGHT_EYE.cx}" cy="${COVER_CY}" rx="${COVER_RX}" ry="${COVER_RY}" />
  `;

  // Animated open eyes: outer lid scales Y during blink; inner pupil translates via CSS vars.
  const openHtml = `
    <g class="huey-eyes-open">
      <g class="huey-eye-lid" style="transform-origin: ${LEFT_EYE.cx}px ${LEFT_EYE.cy}px;">
        <g class="huey-eye-pupil">
          <circle cx="${LEFT_EYE.cx}" cy="${LEFT_EYE.cy}" r="${PUPIL_R}" fill="#232326" />
          <circle cx="${(LEFT_EYE.cx - 0.54).toFixed(2)}" cy="${(LEFT_EYE.cy - 0.56).toFixed(2)}" r="${GLINT_R}" fill="#FFFFFF" />
        </g>
      </g>
      <g class="huey-eye-lid" style="transform-origin: ${RIGHT_EYE.cx}px ${RIGHT_EYE.cy}px;">
        <g class="huey-eye-pupil">
          <circle cx="${RIGHT_EYE.cx}" cy="${RIGHT_EYE.cy}" r="${PUPIL_R}" fill="#232326" />
          <circle cx="${(RIGHT_EYE.cx - 0.54).toFixed(2)}" cy="${(RIGHT_EYE.cy - 0.56).toFixed(2)}" r="${GLINT_R}" fill="#FFFFFF" />
        </g>
      </g>
    </g>
  `;

  // Polite closed happy-arc `˘ ˘` eyelids shown during password entry and pats.
  const closedHtml = `
    <g class="huey-eyes-closed">
      <path d="M 40.05 33.45 Q 42.25 35.65 44.45 33.45" fill="none" stroke="#232326" stroke-width="2.0" stroke-linecap="round" />
      <path d="M 55.38 33.45 Q 57.58 35.65 59.78 33.45" fill="none" stroke="#232326" stroke-width="2.0" stroke-linecap="round" />
    </g>
  `;

  svg.innerHTML = coverHtml + openHtml + closedHtml;
  return svg;
}

function pruneDisconnectedWrappers() {
  for (const wrap of activeWrappers) {
    if (!wrap.isConnected) {
      activeWrappers.delete(wrap);
    }
  }
}

export function enhanceHueyMascots(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  const imgs = root.matches?.(MASCOT_SELECTOR)
    ? [root]
    : Array.from(root.querySelectorAll(MASCOT_SELECTOR));

  for (const img of imgs) {
    if (img.dataset.hueyAnimated === '1') {
      const existingWrap = img.closest('.huey-mascot-wrap');
      if (existingWrap) activeWrappers.add(existingWrap);
      continue;
    }
    const parent = img.parentNode;
    if (!parent) continue;

    const variant = detectVariant(img);
    const wrap = document.createElement('span');
    wrap.className = `huey-mascot-wrap huey-variant-${variant}`;
    if (variant === 'splash' || variant === 'empty' || variant === 'empty-sm') {
      wrap.classList.add('huey-mascot-breathe');
    }
    if (privacyActive) {
      wrap.classList.add('huey-privacy');
    }

    const stage = document.createElement('span');
    stage.className = 'huey-mascot-stage';

    parent.insertBefore(wrap, img);
    stage.appendChild(img);
    stage.appendChild(buildEyeOverlaySvg());
    wrap.appendChild(stage);

    img.dataset.hueyAnimated = '1';
    activeWrappers.add(wrap);

    wrap.addEventListener('click', (ev) => {
      if (reducedMotion) return;
      if (variant !== 'theme-card') {
        ev.stopPropagation();
      }
      patHuey(wrap);
    });

    // If a celebration hop is already in flight (e.g. across a sidebar re-render),
    // resume hopping on the newly mounted wrapper for the remaining duration.
    const remainingHop = hopUntilTs - Date.now();
    if (!reducedMotion && remainingHop > 40) {
      wrap.classList.add('huey-hop');
      const t = window.setTimeout(() => {
        wrap.classList.remove('huey-hop');
        hopTimers.delete(wrap);
      }, remainingHop);
      hopTimers.set(wrap, t);
    }
  }
}

const patTimers = new WeakMap();

function patHuey(wrap) {
  if (!wrap || reducedMotion) return;
  const prev = patTimers.get(wrap);
  if (prev) clearTimeout(prev);

  wrap.classList.remove('huey-pat', 'huey-pat-happy');
  void wrap.offsetWidth;
  wrap.classList.add('huey-pat', 'huey-pat-happy');

  // Spawn a tiny floating heart on document.body (position: fixed) so ancestor overflow:hidden never clips it
  const rect = wrap.getBoundingClientRect();
  const heart = document.createElement('span');
  heart.className = 'huey-pat-heart';
  heart.setAttribute('aria-hidden', 'true');
  heart.textContent = '♥';
  heart.style.left = `${(rect.left + rect.width / 2).toFixed(1)}px`;
  heart.style.top = `${Math.max(18, rect.top + 4).toFixed(1)}px`;
  document.body.appendChild(heart);
  window.setTimeout(() => heart.remove(), 680);

  const t = window.setTimeout(() => {
    wrap.classList.remove('huey-pat', 'huey-pat-happy');
    patTimers.delete(wrap);
  }, 650);
  patTimers.set(wrap, t);
}

function setPrivacy(active) {
  const next = Boolean(active);
  if (next === privacyActive) return;
  privacyActive = next;
  pruneDisconnectedWrappers();
  for (const wrap of activeWrappers) {
    wrap.classList.toggle('huey-privacy', privacyActive);
    if (privacyActive) {
      wrap.classList.remove('huey-blink');
    }
  }
}

function unwatchPasswordInput() {
  if (passwordAttrObserver) {
    passwordAttrObserver.disconnect();
    passwordAttrObserver = null;
  }
  watchedPasswordInput = null;
}

function watchPasswordInput(input) {
  unwatchPasswordInput();
  if (!input) return;
  watchedPasswordInput = input;
  passwordAttrObserver = new MutationObserver(() => {
    if (document.activeElement !== watchedPasswordInput) {
      unwatchPasswordInput();
      setPrivacy(false);
      return;
    }
    const isSecret = watchedPasswordInput.type === 'password';
    setPrivacy(isSecret);
    if (!isSecret) {
      aimEyesAtElement(watchedPasswordInput);
    }
  });
  passwordAttrObserver.observe(input, { attributes: true, attributeFilter: ['type'] });
}

function isPasswordField(el) {
  return Boolean(
    el &&
    el.tagName === 'INPUT' &&
    (el.type === 'password' || (el.getAttribute('type') || '').toLowerCase() === 'password')
  );
}

function isTrackableInput(el) {
  if (!el) return false;
  if (el.tagName === 'TEXTAREA') return true;
  if (el.tagName === 'INPUT') {
    const t = (el.type || 'text').toLowerCase();
    return t !== 'hidden' && t !== 'checkbox' && t !== 'radio' && t !== 'button' && t !== 'submit' && t !== 'file';
  }
  return false;
}

function scheduleEyeFlush() {
  if (reducedMotion || rafId) return;
  rafId = window.requestAnimationFrame(flushEyePositions);
}

function flushEyePositions() {
  rafId = 0;
  if (reducedMotion) return;
  pruneDisconnectedWrappers();
  if (activeWrappers.size === 0) return;

  // Read phase: measure all wrappers before mutating styles (zero layout thrash).
  const measurements = [];
  for (const wrap of activeWrappers) {
    const rect = wrap.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) continue;
    measurements.push({ wrap, rect });
  }

  // Write phase: update CSS custom properties on each wrapper.
  for (const { wrap, rect } of measurements) {
    if (targetX === null || targetY === null) {
      wrap.style.setProperty('--huey-eye-x', '0px');
      wrap.style.setProperty('--huey-eye-y', '0px');
      continue;
    }
    const eyeCenterX = rect.left + rect.width * 0.5;
    const eyeCenterY = rect.top + rect.height * 0.34;
    const dx = targetX - eyeCenterX;
    const dy = targetY - eyeCenterY;
    const dist = Math.hypot(dx, dy);
    if (dist < 1) {
      wrap.style.setProperty('--huey-eye-x', '0px');
      wrap.style.setProperty('--huey-eye-y', '0px');
      continue;
    }
    // Smooth asymptotic falloff so pupils & subtle head lean respond naturally at both close and far distances.
    const mag = (dist / (dist + 140)) * MAX_EYE_OFFSET;
    const ox = (dx / dist) * mag;
    const oy = Math.max(MAX_EYE_UP, (dy / dist) * mag);
    const tilt = ((dx / dist) * (dist / (dist + 220)) * 3.5);
    const shiftX = ((dx / dist) * (dist / (dist + 220)) * 1.5);
    wrap.style.setProperty('--huey-eye-x', `${ox.toFixed(3)}px`);
    wrap.style.setProperty('--huey-eye-y', `${oy.toFixed(3)}px`);
    wrap.style.setProperty('--huey-tilt', `${tilt.toFixed(2)}deg`);
    wrap.style.setProperty('--huey-shift-x', `${shiftX.toFixed(2)}px`);
  }
}

function aimEyesAtElement(el) {
  if (reducedMotion || !el || typeof el.getBoundingClientRect !== 'function') return;
  const rect = el.getBoundingClientRect();
  if (rect.width <= 0 && rect.height <= 0) return;
  targetX = rect.left + rect.width * 0.35;
  targetY = rect.top + rect.height * 0.5;
  scheduleEyeFlush();
}

function resetEyesToCenter() {
  targetX = null;
  targetY = null;
  pruneDisconnectedWrappers();
  for (const wrap of activeWrappers) {
    wrap.style.setProperty('--huey-eye-x', '0px');
    wrap.style.setProperty('--huey-eye-y', '0px');
    wrap.style.setProperty('--huey-tilt', '0deg');
    wrap.style.setProperty('--huey-shift-x', '0px');
  }
}

function onPointerMove(e) {
  if (reducedMotion) return;
  if (privacyActive) {
    const active = document.activeElement;
    if (!isPasswordField(active) || !active.isConnected || active.offsetParent === null) {
      unwatchPasswordInput();
      setPrivacy(false);
    } else {
      return;
    }
  }
  targetX = e.clientX;
  targetY = e.clientY;
  scheduleEyeFlush();
}

function onFocusIn(e) {
  const el = e.target;
  if (isPasswordField(el)) {
    watchPasswordInput(el);
    setPrivacy(true);
    return;
  }
  // If the focused element is a toggled-visible password input (e.g., user clicked SHOW),
  // keep observing so clicking HIDE immediately re-closes Huey's eyes.
  if (el && el.tagName === 'INPUT' && (el.dataset.hueyPassword === '1' || /pass|secret/i.test(el.id || el.name || ''))) {
    watchPasswordInput(el);
  } else {
    unwatchPasswordInput();
  }
  setPrivacy(false);
  if (isTrackableInput(el)) {
    aimEyesAtElement(el);
  }
}

function onFocusOut() {
  queueMicrotask(() => {
    const active = document.activeElement;
    if (isPasswordField(active)) {
      watchPasswordInput(active);
      setPrivacy(true);
      return;
    }
    unwatchPasswordInput();
    setPrivacy(false);
  });
}

function scheduleNextBlink() {
  clearTimeout(blinkScheduleTimer);
  if (reducedMotion) return;
  const delay = BLINK_MIN_MS + Math.floor(Math.random() * (BLINK_MAX_MS - BLINK_MIN_MS));
  blinkScheduleTimer = window.setTimeout(() => {
    if (!document.hidden && !reducedMotion && !privacyActive) {
      pruneDisconnectedWrappers();
      for (const wrap of activeWrappers) {
        wrap.classList.add('huey-blink');
      }
      clearTimeout(blinkCloseTimer);
      blinkCloseTimer = window.setTimeout(() => {
        for (const wrap of activeWrappers) {
          wrap.classList.remove('huey-blink');
        }
      }, BLINK_DURATION_MS);
    }
    scheduleNextBlink();
  }, delay);
}

/**
 * Triggers a subtle joyous micro-celebration hop (~420ms) on all visible Huey mascots.
 * Safe no-op under `prefers-reduced-motion: reduce`.
 */
export function triggerHueyHop() {
  const active = document.activeElement;
  if (privacyActive && (!isPasswordField(active) || !active.isConnected || active.offsetParent === null)) {
    unwatchPasswordInput();
    setPrivacy(false);
  }
  if (reducedMotion) return;
  hopUntilTs = Date.now() + HOP_DURATION_MS;
  enhanceHueyMascots(document);
  pruneDisconnectedWrappers();
  for (const wrap of activeWrappers) {
    const prevTimer = hopTimers.get(wrap);
    if (prevTimer) clearTimeout(prevTimer);
    wrap.classList.remove('huey-hop');
    // Force restart cleanly via next frame so repeated calls always animate.
    window.requestAnimationFrame(() => {
      if (!wrap.isConnected) return;
      wrap.classList.add('huey-hop');
      const t = window.setTimeout(() => {
        wrap.classList.remove('huey-hop');
        hopTimers.delete(wrap);
      }, HOP_DURATION_MS);
      hopTimers.set(wrap, t);
    });
  }
}

function handleReducedMotionChange(e) {
  reducedMotion = Boolean(e.matches);
  if (reducedMotion) {
    clearTimeout(blinkScheduleTimer);
    clearTimeout(blinkCloseTimer);
    if (rafId) {
      window.cancelAnimationFrame(rafId);
      rafId = 0;
    }
    resetEyesToCenter();
    for (const wrap of activeWrappers) {
      wrap.classList.remove('huey-blink', 'huey-hop');
    }
  } else {
    scheduleNextBlink();
  }
}

export function initHueyAnimations() {
  if (initialized) {
    enhanceHueyMascots(document);
    return;
  }
  initialized = true;

  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    reducedMotionQuery = window.matchMedia('(prefers-reduced-motion: reduce)');
    reducedMotion = Boolean(reducedMotionQuery.matches);
    if (typeof reducedMotionQuery.addEventListener === 'function') {
      reducedMotionQuery.addEventListener('change', handleReducedMotionChange);
    }
  }

  // Expose globally for celebration hooks & Playwright verification.
  if (typeof window !== 'undefined') {
    window.triggerHueyHop = triggerHueyHop;
  }

  enhanceHueyMascots(document);

  if (typeof MutationObserver !== 'undefined' && document.body) {
    domObserver = new MutationObserver((mutations) => {
      for (const m of mutations) {
        if (m.type !== 'childList' || m.addedNodes.length === 0) continue;
        for (const node of m.addedNodes) {
          if (node.nodeType !== 1) continue;
          if (node.matches?.(MASCOT_SELECTOR) || node.querySelector?.(MASCOT_SELECTOR)) {
            enhanceHueyMascots(node);
          }
        }
      }
    });
    domObserver.observe(document.body, { childList: true, subtree: true });
  }

  window.addEventListener('pointermove', onPointerMove, { passive: true });
  document.addEventListener('focusin', onFocusIn, true);
  document.addEventListener('focusout', onFocusOut, true);

  if (!reducedMotion) {
    scheduleNextBlink();
  }
}
