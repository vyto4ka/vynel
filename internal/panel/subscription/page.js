(function () {
  var cfgEl = document.getElementById('sub-cfg');
  var L = {};
  var ssrOS = '';
  if (cfgEl && cfgEl.textContent) {
    try {
      var parsed = JSON.parse(cfgEl.textContent);
      L = parsed.labels || {};
      ssrOS = parsed.detectedOS || '';
    } catch (_) {}
  }

  var avImg = document.querySelector('.avatar-img');
  if (avImg) {
    function showAvatarFallback() {
      avImg.style.display = 'none';
      var fb = avImg.nextElementSibling;
      if (fb) fb.hidden = false;
    }
    avImg.addEventListener('error', showAvatarFallback);
    if (avImg.complete && avImg.naturalWidth === 0) showAvatarFallback();
  }

  var webviewHint = document.getElementById('webview-hint');
  if (webviewHint) {
    var uaStr = navigator.userAgent || '';
    var isWebView = /Telegram|WhatsApp|Instagram|FBAN|FBAV|Line\/|Viber/i.test(uaStr) ||
      typeof window.TelegramWebviewProxy !== 'undefined' ||
      typeof window.TelegramWebview !== 'undefined';
    if (isWebView) webviewHint.hidden = false;
  }

  var qrBox = document.getElementById('qr-box');
  if (qrBox && window.matchMedia) {
    var mq = window.matchMedia('(min-width: 900px)');
    var qrUserToggled = false;
    qrBox.addEventListener('toggle', function () {
      if (qrBox._autoSync) return;
      qrUserToggled = true;
    });
    function syncQR() {
      qrBox._autoSync = true;
      if (mq.matches) {
        qrBox.open = true;
      } else if (!qrUserToggled) {
        qrBox.open = false;
      }
      setTimeout(function () { qrBox._autoSync = false; }, 0);
    }
    syncQR();
    if (mq.addEventListener) mq.addEventListener('change', syncQR);
  }

  function copyValue(text, inputEl) {
    if (!text) return Promise.resolve(false);
    function syncFallback() {
      try {
        if (inputEl && document.body.contains(inputEl)) {
          inputEl.focus();
          inputEl.select();
          if (inputEl.setSelectionRange) inputEl.setSelectionRange(0, text.length);
          if (document.execCommand && document.execCommand('copy')) return true;
        }
      } catch (_) {}
      try {
        var ta = document.createElement('textarea');
        ta.value = text;
        ta.setAttribute('readonly', '');
        ta.style.position = 'fixed';
        ta.style.top = '-9999px';
        ta.style.left = '-9999px';
        document.body.appendChild(ta);
        ta.focus();
        ta.select();
        if (ta.setSelectionRange) ta.setSelectionRange(0, text.length);
        var ok = !!(document.execCommand && document.execCommand('copy'));
        document.body.removeChild(ta);
        return ok;
      } catch (_) {
        return false;
      }
    }
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text).then(function () { return true; }, function () {
        return syncFallback();
      });
    }
    return Promise.resolve(syncFallback());
  }

  var uInput = document.getElementById('u');
  var copyHint = document.getElementById('copy-hint');
  function promptManualCopy() {
    if (uInput) {
      uInput.focus();
      uInput.select();
      if (uInput.setSelectionRange) uInput.setSelectionRange(0, uInput.value.length);
    }
    if (copyHint) copyHint.hidden = false;
  }

  if (uInput) {
    uInput.addEventListener('click', function () {
      uInput.select();
      if (uInput.setSelectionRange) uInput.setSelectionRange(0, uInput.value.length);
    });
  }

  var cBtn = document.getElementById('c');
  if (cBtn && uInput) {
    var cSpan = cBtn.querySelector('span');
    var cTimer = null;
    cBtn.addEventListener('click', function () {
      copyValue(uInput.value, uInput).then(function (ok) {
        if (!ok) {
          promptManualCopy();
          return;
        }
        if (copyHint) copyHint.hidden = true;
        if (!cSpan) return;
        cSpan.textContent = L.copied || 'Copied';
        if (cTimer) clearTimeout(cTimer);
        cTimer = setTimeout(function () {
          cSpan.textContent = L.copy || 'Copy';
        }, 1600);
      });
    });
  }

  var bars = document.getElementById('chart-bars');
  var info = document.getElementById('chart-info');
  if (bars && info) {
    var cols = [].slice.call(bars.querySelectorAll('.day-col'));
    function showDay(el) {
      cols.forEach(function (x) { x.classList.remove('on'); });
      el.classList.add('on');
      info.textContent = '';
      var b = document.createElement('b');
      b.textContent = el.dataset.date || '';
      info.appendChild(b);
      info.appendChild(document.createTextNode(' · ↓ ' + (el.dataset.down || '0') + ' · ↑ ' + (el.dataset.up || '0')));
    }
    cols.forEach(function (el) {
      el.addEventListener('click', function () { showDay(el); });
      el.addEventListener('mouseenter', function () { showDay(el); });
    });
  }

  function detectClientOS() {
    var uaDataPlat = (navigator.userAgentData && navigator.userAgentData.platform) ? String(navigator.userAgentData.platform).toLowerCase() : '';
    if (uaDataPlat.indexOf('win') >= 0) return 'windows';
    if (uaDataPlat.indexOf('android') >= 0) return 'android';
    if (uaDataPlat.indexOf('ios') >= 0) return 'ios';
    if (uaDataPlat.indexOf('mac') >= 0) {
      if (navigator.maxTouchPoints && navigator.maxTouchPoints > 1) return 'ios';
      return 'macos';
    }
    if (uaDataPlat.indexOf('linux') >= 0 || uaDataPlat.indexOf('chrome os') >= 0 || uaDataPlat.indexOf('cros') >= 0) return 'linux';

    var ua = navigator.userAgent || '';
    var plat = navigator.platform || '';
    if (/android/i.test(ua)) return 'android';
    if (/iphone|ipad|ipod/i.test(ua)) return 'ios';
    if (/macintosh|mac os x|macintel/i.test(ua) || /mac/i.test(plat)) {
      if (navigator.maxTouchPoints && navigator.maxTouchPoints > 1) return 'ios';
      return 'macos';
    }
    if (/windows|win64|win32|wow64/i.test(ua) || /win/i.test(plat)) return 'windows';
    if (/linux|x11|cros/i.test(ua) || /linux/i.test(plat)) return 'linux';
    return ssrOS || 'ios';
  }

  var detected = detectClientOS();
  var osNames = { ios: 'iOS', android: 'Android', windows: 'Windows', macos: 'macOS', linux: 'Linux' };
  var tabsWrap = document.getElementById('os-tabs');
  var grid = document.getElementById('apps-grid');
  var badge = document.getElementById('os-badge');
  var gTitle = document.getElementById('guide-title');
  var step2El = document.getElementById('guide-step-2');

  if (tabsWrap && grid) {
    var tabs = [].slice.call(tabsWrap.querySelectorAll('.os-tab'));
    var cards = [].slice.call(grid.querySelectorAll('.app'));

    tabs.forEach(function (t) {
      t.classList.toggle('detected', t.dataset.os === detected);
    });
    if (badge && osNames[detected]) {
      badge.textContent = (L.yourOS || '') + osNames[detected];
      badge.style.display = 'inline-flex';
    }

    function hasPlatform(ps, os) {
      if (!ps) return true;
      var parts = ps.split(/\s+/);
      for (var k = 0; k < parts.length; k++) {
        if (parts[k] === os) return true;
      }
      return false;
    }

    function updateDownloadLink(card, os) {
      var dl = card.querySelector('.app-dl');
      if (!dl) return;
      var href = dl.getAttribute('data-dl-' + os) || dl.getAttribute('data-dl-default') || '';
      if (href) {
        dl.setAttribute('href', href);
        dl.style.display = '';
      } else {
        dl.removeAttribute('href');
        dl.style.display = 'none';
      }
    }

    function selectOS(os) {
      tabs.forEach(function (t) { t.classList.toggle('on', t.dataset.os === os); });
      var shown = 0;
      var recCard = null;
      cards.forEach(function (el) {
        var ps = (el.dataset.p || '').trim();
        var ok = hasPlatform(ps, os);
        el.style.display = ok ? '' : 'none';
        var isRec = ok && shown === 0;
        if (isRec) recCard = el;
        el.classList.toggle('rec', isRec);
        var tag = el.querySelector('.rec-tag');
        if (tag) tag.style.display = isRec ? '' : 'none';
        if (ok) {
          updateDownloadLink(el, os);
          shown++;
        }
      });
      if (!shown) {
        cards.forEach(function (el, idx) {
          el.style.display = '';
          var isRec = idx === 0;
          if (isRec) recCard = el;
          el.classList.toggle('rec', isRec);
          var tag = el.querySelector('.rec-tag');
          if (tag) tag.style.display = isRec ? '' : 'none';
          updateDownloadLink(el, os);
        });
      }
      if (gTitle && osNames[os]) {
        gTitle.textContent = (L.howOn || '') + osNames[os];
      }
      if (step2El) {
        var copyOnly = recCard && recCard.dataset.hasLink === '0';
        step2El.textContent = (copyOnly ? L.step2Copy : L.step2) || step2El.textContent;
      }
    }

    grid.addEventListener('click', function (e) {
      var b = e.target && e.target.closest ? e.target.closest('.app-copy') : null;
      if (b) {
        var sp = b.querySelector('span');
        var val = uInput ? uInput.value : '';
        copyValue(val, uInput).then(function (ok) {
          if (!ok) {
            promptManualCopy();
            return;
          }
          if (copyHint) copyHint.hidden = true;
          if (!sp) return;
          sp.textContent = L.copied || 'Copied';
          setTimeout(function () {
            sp.textContent = L.copyLink || 'Copy link';
          }, 1600);
        });
        return;
      }
      var addLink = e.target && e.target.closest ? e.target.closest('.app-add') : null;
      if (!addLink) return;
      var card = addLink.closest('.app');
      if (!card || !L.appFallback) return;
      var cancelled = false;
      function cancel() { cancelled = true; }
      function onVis() {
        if (document.visibilityState === 'hidden') cancel();
      }
      document.addEventListener('visibilitychange', onVis);
      window.addEventListener('pagehide', cancel, { once: true });
      window.addEventListener('blur', cancel, { once: true });
      setTimeout(function () {
        document.removeEventListener('visibilitychange', onVis);
        window.removeEventListener('pagehide', cancel);
        window.removeEventListener('blur', cancel);
        if (cancelled || document.visibilityState !== 'visible') return;
        var hint = card.querySelector('.app-hint');
        if (!hint) {
          hint = document.createElement('div');
          hint.className = 'app-hint';
          card.appendChild(hint);
        }
        hint.textContent = L.appFallback;
        hint.hidden = false;
      }, 1500);
    });

    tabs.forEach(function (t) {
      t.addEventListener('click', function () {
        selectOS(t.dataset.os);
      });
    });

    selectOS(detected);
  }

  var dCard = document.getElementById('sec-devices') || document.getElementById('devices-card');
  if (dCard && dCard.dataset.base) {
    var base = dCard.dataset.base;
    var limit = parseInt(dCard.dataset.limit || '0', 10) || 0;
    var list = document.getElementById('dev-list');
    var counter = document.getElementById('dev-counter');
    var fullBanner = document.getElementById('hwid-full-banner');
    var armTimers = typeof WeakMap === 'function' ? new WeakMap() : null;
    dCard.addEventListener('click', function (e) {
      var btn = e.target && e.target.closest ? e.target.closest('.dev-del') : null;
      if (!btn || btn.disabled) return;
      if (!btn.classList.contains('arm')) {
        btn.classList.add('arm');
        btn.textContent = L.sure || 'Sure?';
        var prevTimer = armTimers ? armTimers.get(btn) : btn._armTimer;
        if (prevTimer) clearTimeout(prevTimer);
        var timer = setTimeout(function () {
          if (armTimers) armTimers.delete(btn);
          else btn._armTimer = null;
          if (btn.isConnected && btn.classList.contains('arm') && !btn.disabled) {
            btn.classList.remove('arm');
            btn.textContent = L.del || 'Delete';
          }
        }, 3500);
        if (armTimers) armTimers.set(btn, timer);
        else btn._armTimer = timer;
        return;
      }
      var activeTimer = armTimers ? armTimers.get(btn) : btn._armTimer;
      if (activeTimer) {
        clearTimeout(activeTimer);
        if (armTimers) armTimers.delete(btn);
        else btn._armTimer = null;
      }
      var id = btn.dataset.id;
      btn.disabled = true;
      btn.textContent = '…';
      fetch(base + encodeURIComponent(id) + '/delete', { method: 'POST', headers: { 'X-Vynel': '1' } })
        .then(function (r) {
          if (!r.ok) throw new Error('err');
          var row = btn.closest('.dev-row');
          if (row) row.remove();
          if (list) {
            var left = list.querySelectorAll('.dev-row').length;
            if (!left) {
              list.innerHTML = '';
              var emp = document.createElement('div');
              emp.className = 'empty-dev';
              emp.textContent = L.noDev || '';
              list.appendChild(emp);
            }
            if (counter && counter.textContent) {
              counter.textContent = counter.textContent.replace(/^\d+/, String(left));
            }
            if (fullBanner && limit > 0 && left < limit) {
              fullBanner.hidden = true;
            }
          }
        })
        .catch(function () {
          btn.disabled = false;
          btn.classList.remove('arm');
          btn.textContent = L.err || 'Error';
          setTimeout(function () {
            if (btn.isConnected && !btn.disabled && !btn.classList.contains('arm')) {
              btn.textContent = L.del || 'Delete';
            }
          }, 2500);
        });
    });
  }
})();
