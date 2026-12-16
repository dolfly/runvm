/**
 * runvm — WebBrain actionability + ref-frame epoch contract (MIT).
 *
 * The upstream WebBrain content scripts (accessibility-tree.js, content.js)
 * fold their "is this element actually clickable right now" reasoning into the
 * middle of click_ax and several site-specific handlers. That reasoning is
 * real but implicit: there is no single rule table a caller can read, and no
 * error code that says *which* rule refused the action.
 *
 * This module makes those rules explicit and testable. It is runvm's own MIT
 * code (not copied from WebBrain), written against a plain state object rather
 * than a live DOM, so the same function runs in two places:
 *
 *   - in the page, where check_actionability() adapts a real Element into the
 *     state object and reports the first failing rule with its error code;
 *   - in Node (scripts/contract_actionability.js), where the contract
 *     fixtures in contract/webbrain/fixtures.json feed state objects straight
 *     into actionability() — no browser, no DOM library, no npm dependency.
 *
 * The five rules and their error codes are the contract documented in
 * docs/webbrain-contract.md. Keep the two in sync.
 */
(function (root) {
  'use strict';

  // ── Error codes (the contract's vocabulary) ────────────────────────────
  var CODES = {
    OCCLUDED: 'occluded',
    OUT_OF_VIEWPORT: 'out_of_viewport',
    NOT_ACTIONABLE: 'not_actionable',
    STALE_EPOCH: 'stale_epoch',
    NOT_FOUND: 'not_found',
  };

  function verdict(actionable, code, reason, extra) {
    var out = { actionable: !!actionable, code: code || null, reason: reason || '' };
    if (extra) {
      for (var key in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, key)) out[key] = extra[key];
      }
    }
    return out;
  }

  // ── Text normalization (rule R4) ───────────────────────────────────────
  //
  // Selector/text matching must compare normalized text, so a model's
  // half-width "hello" still matches a page's full-width "ｈｅｌｌｏ" and extra
  // whitespace never breaks an otherwise-equal match.
  function normalizeText(value) {
    var text = String(value == null ? '' : value);
    try {
      if (typeof text.normalize === 'function') text = text.normalize('NFKC');
    } catch (e) { /* normalization is best-effort */ }
    // Explicit full-width ASCII fallback (U+FF01..U+FF5E -> U+0021..U+007E)
    // for engines without String.prototype.normalize, and full-width space.
    text = text.replace(/[\uFF01-\uFF5E]/g, function (ch) {
      return String.fromCharCode(ch.charCodeAt(0) - 0xFEE0);
    });
    text = text.replace(/\u3000/g, ' ');
    return text.replace(/\s+/g, ' ').trim();
  }

  function matchesText(haystack, needle, mode) {
    var h = normalizeText(haystack);
    var n = normalizeText(needle);
    if (n === '') return false;
    if (mode === 'exact') return h === n;
    if (mode === 'prefix') return h.indexOf(n) === 0;
    return h.indexOf(n) !== -1; // 'contains' (the default)
  }

  // ── Pure rule engine ───────────────────────────────────────────────────
  //
  // state is the normalized snapshot of one element the DOM adapter extracts:
  //   action        'click' | 'type' | 'scroll' | 'check'
  //   rect          {x, y, width, height} in viewport (CSS) pixels
  //   display       computed display ('block' | 'none' | ...)
  //   visibility    computed visibility ('visible' | 'hidden' | 'collapse')
  //   opacity       computed opacity ('1' | '0' | ...)
  //   connected     element.isConnected
  //   inViewport    whether the rect intersects the viewport
  //   occluded      whether a different element covers the rect's center
  //   occludedBy    {tag, text, kind} of the covering element, when occluded
  //   scrollable    whether scrolling can move the element into view
  //   scrolled      whether a scroll attempt has already been made
  //   epoch         epoch the ref was minted in
  //   currentEpoch  the page's current epoch
  //   text          the action's text to match (click-by-text only)
  //   textMatch     'exact' | 'prefix' | 'contains'
  //   elementText   the element's accessible text (for text matching)
  //
  // The first failing rule wins, in the order below.
  function actionability(state) {
    var s = state || {};
    var action = s.action || 'click';

    // R5 — ref frame epoch: a ref minted in an earlier snapshot is rejected
    // outright, even if the element is still connected. This is the runvm
    // upgrade on top of the DO-363 snapshot-validity contract.
    if (s.currentEpoch != null && s.epoch != null && s.epoch !== s.currentEpoch) {
      return verdict(false, CODES.STALE_EPOCH,
        'ref_id belongs to an earlier snapshot (epoch ' + s.epoch + ', current ' + s.currentEpoch +
        '). Re-read the accessibility tree to get a fresh ref_id.');
    }

    // R3 — not actionable. A detached element can never receive any action.
    if (s.connected === false) {
      return verdict(false, CODES.NOT_ACTIONABLE, 'element is no longer connected to the document.');
    }
    // The rendering checks (display/visibility/opacity/size) apply only to
    // click, the one pointer action: a click needs a hit-able target, but
    // typing into a hidden native input behind a custom-styled wrapper (and
    // programmatic set_checked on a hidden checkbox) are legitimate patterns.
    if (action === 'click') {
      if (s.display === 'none') {
        return verdict(false, CODES.NOT_ACTIONABLE, 'element has display:none.');
      }
      if (s.visibility === 'hidden' || s.visibility === 'collapse') {
        return verdict(false, CODES.NOT_ACTIONABLE, 'element has visibility:' + s.visibility + '.');
      }
      if (s.opacity === '0' || s.opacity === 0) {
        return verdict(false, CODES.NOT_ACTIONABLE, 'element has opacity 0.');
      }
      var rect = s.rect || {};
      var width = Number(rect.width) || 0;
      var height = Number(rect.height) || 0;
      if (!(width > 0) || !(height > 0)) {
        return verdict(false, CODES.NOT_ACTIONABLE,
          'element has zero rendered size (' + width + 'x' + height + ').');
      }
    }

    // R4 — text matching (click-by-text only): compare after normalization.
    if (s.text != null && s.text !== '') {
      if (!matchesText(s.elementText || '', s.text, s.textMatch || 'contains')) {
        return verdict(false, CODES.NOT_FOUND,
          'no element text matches "' + s.text + '" after normalization.');
      }
    }

    // R1/R2 apply only to click, the one pointer action: typing into an
    // off-screen field is legitimate, and scroll is itself the way to reach an
    // off-screen element.
    if (action === 'click') {
      // R1 — occlusion: never hard-click an element another surface covers
      // (modal/overlay, fixed bottom bar, or the area a soft keyboard holds).
      if (s.occluded) {
        var by = s.occludedBy || {};
        var what = by.tag ? ' <' + by.tag + '>' : '';
        return verdict(false, CODES.OCCLUDED,
          'element is occluded by' + what + '. Dismiss the overlay/keyboard/bottom bar first, then re-read and retry.',
          { occludedBy: by });
      }

      // R2 — off-viewport: scroll first; fail only when scrolling cannot help.
      if (!s.inViewport) {
        if (s.scrolled === true || s.scrollable === false) {
          return verdict(false, CODES.OUT_OF_VIEWPORT,
            'element is outside the viewport and scrolling could not bring it into view.',
            { scrollable: s.scrollable !== false });
        }
        return verdict(false, CODES.OUT_OF_VIEWPORT,
          'element is outside the viewport; scroll it into view first.',
          { scrollFirst: true });
      }
    }

    return verdict(true, null, '');
  }

  // ── DOM adapter (page only) ────────────────────────────────────────────
  function rectOf(el) {
    try {
      var r = el.getBoundingClientRect();
      return {
        x: r.x != null ? r.x : (r.left || 0),
        y: r.y != null ? r.y : (r.top || 0),
        width: r.width || 0,
        height: r.height || 0,
      };
    } catch (e) {
      return { x: 0, y: 0, width: 0, height: 0 };
    }
  }

  function viewportSize() {
    try {
      if (typeof root.innerWidth === 'number' && typeof root.innerHeight === 'number') {
        return { width: root.innerWidth, height: root.innerHeight };
      }
    } catch (e) { /* not a window */ }
    return { width: 0, height: 0 };
  }

  function rectInViewport(rect) {
    if (!rect || !(rect.width > 0) || !(rect.height > 0)) return false;
    var vp = viewportSize();
    if (vp.width <= 0 || vp.height <= 0) return true; // unknown viewport: don't claim off-screen
    return (rect.x + rect.width) > 0 && (rect.y + rect.height) > 0 &&
      rect.x < vp.width && rect.y < vp.height;
  }

  function occluderAt(el, rect) {
    try {
      if (typeof document === 'undefined' || typeof document.elementFromPoint !== 'function') return null;
      var vp = viewportSize();
      if (vp.width <= 0 || vp.height <= 0) return null;
      var cx = Math.max(0, Math.min(rect.x + rect.width / 2, vp.width - 1));
      var cy = Math.max(0, Math.min(rect.y + rect.height / 2, vp.height - 1));
      var top = document.elementFromPoint(cx, cy);
      if (!top || top === el || (typeof el.contains === 'function' && el.contains(top))) return null;
      var kind = 'overlay';
      try {
        var cs = typeof getComputedStyle === 'function' ? getComputedStyle(top) : null;
        if (cs && (cs.position === 'fixed' || cs.position === 'sticky')) kind = 'fixed-overlay';
      } catch (e) { /* best-effort classification */ }
      return {
        tag: String(top.tagName || 'div').toLowerCase(),
        text: String(top.innerText || top.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 80),
        kind: kind,
      };
    } catch (e) {
      return null;
    }
  }

  function accessibleText(el) {
    try {
      if (typeof root.__wb_ax_name === 'function') {
        var name = root.__wb_ax_name(el);
        if (name) return name;
      }
    } catch (e) { /* fall through */ }
    try {
      return String(el.innerText || el.textContent || el.getAttribute('aria-label') || el.getAttribute('title') || '').replace(/\s+/g, ' ').trim();
    } catch (e) {
      return '';
    }
  }

  function elementState(el, opts) {
    opts = opts || {};
    var rect = rectOf(el);
    var style = null;
    try {
      if (typeof getComputedStyle === 'function') style = getComputedStyle(el);
    } catch (e) { /* best-effort */ }
    var inViewport = rectInViewport(rect);
    var occluder = inViewport ? occluderAt(el, rect) : null;
    return {
      action: opts.action || 'click',
      rect: rect,
      display: style ? style.display : ((el.style && el.style.display) || 'block'),
      visibility: style ? style.visibility : 'visible',
      opacity: style ? String(style.opacity) : '1',
      connected: !(el && el.isConnected === false),
      inViewport: inViewport,
      occluded: !!occluder,
      occludedBy: occluder,
      scrollable: true,
      scrolled: opts.scrolled === true,
      text: opts.text,
      textMatch: opts.textMatch || 'contains',
      elementText: accessibleText(el),
    };
  }

  // ── Ref-frame epoch (page only) ────────────────────────────────────────
  function currentEpoch() {
    return (typeof root.__wbAxEpoch === 'number') ? root.__wbAxEpoch : 0;
  }

  function bumpEpoch() {
    var next = currentEpoch() + 1;
    root.__wbAxEpoch = next;
    sweepRefEpoch();
    return next;
  }

  function refEpoch(refId) {
    if (refId == null || !root.__wbRefEpoch) return undefined;
    return root.__wbRefEpoch[refId];
  }

  function stampRefEpoch(refId) {
    if (refId == null) return;
    if (!root.__wbRefEpoch) root.__wbRefEpoch = Object.create(null);
    root.__wbRefEpoch[refId] = currentEpoch();
  }

  function sweepRefEpoch() {
    if (!root.__wbRefEpoch || !root.__wbElementMap) return;
    for (var key in root.__wbRefEpoch) {
      if (!(key in root.__wbElementMap)) delete root.__wbRefEpoch[key];
    }
  }

  // ── check_actionability (the content action the Go driver gates on) ────
  function checkActionability(params) {
    params = params || {};
    var refId = typeof params.ref_id === 'string' ? params.ref_id : '';
    var action = params.action || 'click';
    if (!refId) {
      return { success: false, actionable: false, code: CODES.NOT_FOUND, error: 'check_actionability requires ref_id' };
    }
    if (typeof root.__wb_ax_lookup !== 'function') {
      return { success: false, actionable: false, code: CODES.NOT_FOUND, error: 'accessibility-tree.js not injected' };
    }

    // Epoch first, so a stale-but-still-connected ref reports the distinct
    // stale_epoch code instead of falling through to a generic "not found".
    var epoch = refEpoch(refId);
    var current = currentEpoch();
    if (epoch !== current) {
      return {
        success: false,
        actionable: false,
        code: CODES.STALE_EPOCH,
        error: 'ref_id ' + refId + ' belongs to an earlier snapshot (epoch ' + epoch + ', current ' + current +
          '). Re-read the accessibility tree to get a fresh ref_id.',
      };
    }

    var el = root.__wb_ax_lookup(refId);
    if (!el) {
      return {
        success: false,
        actionable: false,
        code: CODES.NOT_FOUND,
        error: 'ref_id ' + refId + ' not found. The element may have been removed or the page replaced.',
      };
    }

    var opts = { action: action, text: params.text, textMatch: params.text_match };
    var first = actionability(elementState(el, opts));
    if (first.actionable) {
      return { success: true, actionable: true, code: null };
    }
    if (first.code === CODES.OUT_OF_VIEWPORT && first.scrollFirst) {
      // R2's "scroll first, fail only when scrolling cannot help".
      try {
        if (typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'center', inline: 'center' });
      } catch (e) { /* best-effort */ }
      opts.scrolled = true;
      var again = actionability(elementState(el, opts));
      if (again.actionable) {
        return { success: true, actionable: true, code: null, scrolled: true };
      }
      return {
        success: false,
        actionable: false,
        code: again.code,
        scrolled: true,
        error: again.reason,
        occludedBy: again.occludedBy,
        rect: again.rect,
      };
    }
    return {
      success: false,
      actionable: false,
      code: first.code,
      error: first.reason,
      occludedBy: first.occludedBy,
      rect: first.rect,
    };
  }

  // ── Page wiring (only where the upstream scripts are present) ──────────
  function wirePage() {
    if (!root || typeof root !== 'object') return;
    if (root.__wbAxActionabilityWired) return; // re-eval must not double-wrap
    root.__wbAxActionabilityWired = true;

    // Initialize the epoch counters once per injection.
    if (typeof root.__wbAxEpoch !== 'number') root.__wbAxEpoch = 0;
    if (!root.__wbRefEpoch) root.__wbRefEpoch = Object.create(null);

    // Every snapshot (get_accessibility_tree) increments the epoch, then the
    // refs that snapshot emitted are stamped with that epoch. Refs minted in
    // an older epoch are rejected by check_actionability.
    if (typeof root.__generateAccessibilityTree === 'function') {
      var originalTree = root.__generateAccessibilityTree;
      root.__generateAccessibilityTree = function () {
        bumpEpoch();
        var tree = originalTree.apply(this, arguments);
        var observed = [];
        try {
          if (typeof root.__wb_ax_observed_refs === 'function') {
            observed = root.__wb_ax_observed_refs(tree) || [];
          }
        } catch (e) { /* observed refs are best-effort */ }
        for (var i = 0; i < observed.length; i++) {
          stampRefEpoch(observed[i].ref);
        }
        return tree;
      };
    }

    // Refs minted outside a snapshot (content.js calls __wb_ax_ref directly
    // for a handful of post-dispatch hints) belong to the current frame.
    if (typeof root.__wb_ax_ref === 'function') {
      var originalRef = root.__wb_ax_ref;
      root.__wb_ax_ref = function (el) {
        var refId = originalRef.apply(this, arguments);
        if (refId) stampRefEpoch(refId);
        return refId;
      };
    }

    // Register the content action the Go driver dispatches before a
    // ref-addressed control action.
    if (typeof root.chrome === 'object' && root.chrome && root.chrome.runtime &&
        typeof root.chrome.runtime.onMessage === 'object' &&
        typeof root.chrome.runtime.onMessage.addListener === 'function') {
      root.chrome.runtime.onMessage.addListener(function (msg, sender, sendResponse) {
        if (!msg || msg.target !== 'content' || msg.action !== 'check_actionability') return;
        sendResponse(checkActionability(msg.params || {}));
        return true; // answered synchronously; stop the listener loop
      });
    }
  }

  // ── Exports ────────────────────────────────────────────────────────────
  var api = {
    codes: CODES,
    normalizeText: normalizeText,
    matchesText: matchesText,
    actionability: actionability,
    elementState: elementState,
    checkActionability: checkActionability,
  };

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = api;
  }
  if (root && typeof root === 'object') {
    root.__webbrainActionability = actionability;
    root.__webbrainNormalizeText = normalizeText;
    root.__webbrainMatchesText = matchesText;
    root.__webbrainActionabilityCodes = CODES;
    root.__webbrainCheckActionability = checkActionability;
  }
  wirePage();
})(typeof window !== 'undefined' ? window : globalThis);
