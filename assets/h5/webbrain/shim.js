/**
 * runvm — WebBrain content-script driver (shim).
 *
 * WebBrain's content scripts (accessibility-tree.js, content.js) are written
 * for the Chrome/Firefox extension environment: they register their page
 * tools as chrome.runtime.onMessage listeners and answer with sendResponse.
 * runvm's H5 backend is a plain WebKit view with no extension runtime, so
 * this shim (1) stubs the two chrome.runtime entry points the scripts touch,
 * (2) captures the listeners they register, and (3) exposes
 * window.__webbrainRun(action, params) which invokes a captured handler
 * directly and resolves with its sendResponse payload.
 *
 * MIT License — runvm's own code. The two scripts it loads alongside are
 * GPL-3.0-or-later from https://github.com/webbrain-one/webbrain (see
 * README.md in this directory for provenance).
 */
(function () {
  if (window.__webbrainReady) return;

  // The content scripts key their "newest installed copy" guard on this
  // generation marker; give every loaded copy the same value so handlers
  // answer instead of returning early.
  window.__webbrain_generation = 1;

  var listeners = [];
  // The page (a bare WebKit view) has no chrome namespace of its own; if
  // something else defined one, preserve its runtime bits and only override
  // the two entry points the scripts use.
  var existing = window.chrome && window.chrome.runtime;
  window.chrome = window.chrome || {};
  window.chrome.runtime = existing || {};
  window.chrome.runtime.onMessage = window.chrome.runtime.onMessage || {};
  window.chrome.runtime.onMessage.addListener = function (fn) {
    listeners.push(fn);
    return undefined;
  };
  window.chrome.runtime.onMessage.removeListener = function (fn) {
    var i = listeners.indexOf(fn);
    if (i >= 0) listeners.splice(i, 1);
  };
  if (typeof window.chrome.runtime.sendMessage !== 'function') {
    window.chrome.runtime.sendMessage = function (_msg, cb) {
      try { if (cb) cb({}); } catch (e) { /* stub */ }
      return undefined;
    };
  }
  window.chrome.runtime.lastError = null;

  /**
   * Invoke a WebBrain content-script action (get_accessibility_tree, click_ax,
   * type, press_keys, scroll, set_checked, ...) and resolve with the payload
   * the handler would have sendResponse'd to the extension.
   *
   * @param {string} action content-script action name
   * @param {object} params handler parameters (ref_id/text/...)
   * @param {number} timeoutMs hard cap (default 30s)
   * @returns {Promise<object>} the handler's response object
   */
  window.__webbrainRun = function (action, params, timeoutMs) {
    return new Promise(function (resolve) {
      var cap = timeoutMs || 30000;
      var deadline = Date.now() + cap;
      var sender = { url: location.href, tab: { id: 1 }, id: 'runvm-shim' };
      var msg = { target: 'content', action: action, params: params || {}, actionDeadlineAt: deadline };
      var responded = false;
      var done = function (resp) {
        if (responded) return;
        responded = true;
        resolve(resp);
      };
      var settled = false;
      var timer = setTimeout(function () {
        settled = true;
        done({ success: false, noDispatch: true, timedOut: true, error: 'webbrain action timed out after ' + cap + 'ms' });
      }, cap);
      var sync = true;
      for (var i = 0; i < listeners.length; i++) {
        var r;
        try {
          r = listeners[i](msg, sender, done);
        } catch (e) {
          clearTimeout(timer);
          done({ success: false, error: String((e && e.message) || e) });
          return;
        }
        if (r === true) { sync = false; break; } // async: sendResponse will fire
      }
      if (sync && !settled) {
        clearTimeout(timer);
        done({ success: false, error: 'no content handler answered action ' + action });
      }
    });
  };

  /**
   * Screen-structure fingerprint (structural guard, DO-493).
   *
   * Samples the page's *interactive structure* — the set of id/class/role
   * signatures of elements that can be clicked or typed into — plus
   * origin/path and, when one exists, the SPA app-root signature. The Go side
   * keeps the previous fingerprint and compares the two with Jaccard
   * similarity before dispatching a control action, so a stale ref_id that
   * still resolves to a *different* screen refuses instead of silently
   * clicking the wrong thing.
   *
   * Text changes never move the fingerprint: only the interactive-element
   * identity set (tag/id/class/role) is sampled, never names or text content.
   */
  window.__webbrainFingerprint = function () {
    function classTokens(el) {
      var cls = el && el.className;
      if (!cls) return '';
      // SVGAnimatedString (SVG class) exposes its value under .baseVal.
      var raw = typeof cls === 'object' && cls.baseVal ? cls.baseVal : String(cls);
      var parts = raw.trim().split(/\s+/).filter(Boolean).sort();
      return parts.length ? '.' + parts.join('.') : '';
    }
    function sig(el) {
      var tag = String(el.tagName || '').toLowerCase();
      var id = el.id ? '#' + el.id : '';
      var role = el.getAttribute ? (el.getAttribute('role') || '') : '';
      return tag + id + classTokens(el) + (role ? '[' + role + ']' : '');
    }
    var interactiveRoles = /^(button|link|checkbox|radio|textbox|combobox|menuitem|menuitemcheckbox|menuitemradio|option|tab|switch|slider|spinbutton|searchbox|listbox|gridcell)$/;
    function isInteractive(el) {
      if (!el || el.nodeType !== 1) return false;
      var tag = String(el.tagName || '').toLowerCase();
      if (tag === 'a' || tag === 'button' || tag === 'input' || tag === 'select' || tag === 'textarea' || tag === 'summary') return true;
      if (el.getAttribute) {
        var ce = el.getAttribute('contenteditable');
        if (ce !== null && ce !== 'false') return true;
        if (el.hasAttribute('onclick')) return true;
        if (el.hasAttribute('tabindex')) return true;
        var role = el.getAttribute('role') || '';
        if (role && interactiveRoles.test(role)) return true;
      }
      return false;
    }
    // App root: the first matching SPA mount selector wins. When none matches,
    // root stays empty and the Go side treats a path change as a hard screen
    // change (a normal multi-page site), so a stale ref can never slip through
    // on the strength of a shared <body>.
    var root = '';
    var rootSelectors = ['#root', '#app', '#__next', '#nuxt'];
    for (var i = 0; i < rootSelectors.length; i++) {
      var r = document.querySelector(rootSelectors[i]);
      if (r) { root = sig(r); break; }
    }
    var seen = {};
    var candidates = document.querySelectorAll('a, button, input, select, textarea, summary, [contenteditable], [onclick], [role], [tabindex]');
    for (var j = 0; j < candidates.length; j++) {
      var el = candidates[j];
      if (!isInteractive(el)) continue;
      seen[sig(el)] = true;
    }
    return {
      origin: location.origin || '',
      path: location.pathname + location.search,
      root: root,
      elements: Object.keys(seen).sort(),
    };
  };

  window.__webbrainReady = true;
})();
