/*
 * WiFi Transfer for LG webOS TV.
 *
 * webOS apps can't write to USB drives, but the TV's built-in web browser can
 * download to one. This app finds WiFi Transfer on the PC, pairs with it once
 * using the PIN, lists the PC's files, and opens the TV browser on a PC page
 * whose "Save" links download straight to the pen drive.
 *
 * Plain ES5 + XMLHttpRequest so it runs on older TVs (webOS 3.x, Chromium 38).
 */
(function () {
  'use strict';

  var PORT = 8765;
  var SIG = 'wifitransfer-v1';
  var STORE = 'wt.pair';    // the PC in use
  var PAIRS = 'wt.pairs';   // every PC this TV has paired with: { name: {host, token} }

  var S = {
    host: null, token: null, pc: null,   // paired PC
    tvName: 'LG TV', tvIP: null,
    files: [], filesKey: '', sel: {},
    pin: '', addr: '', screen: null, fails: 0,
    pairs: {},
    choosing: false   // user asked to pick a PC: don't reconnect on our own
  };

  // ---------- helpers ----------
  function $(id) { return document.getElementById(id); }
  function esc(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }
  function fmtSize(b) {
    var u = ['B', 'KB', 'MB', 'GB', 'TB'], i = 0;
    while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
    return (i ? b.toFixed(b < 10 ? 1 : 0) : b) + ' ' + u[i];
  }
  function pad2(n) { return (n < 10 ? '0' : '') + n; }
  var MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  function fmtTime(ms) {
    var d = new Date(ms), now = new Date();
    var t = pad2(d.getHours()) + ':' + pad2(d.getMinutes());
    if (d.toDateString() === now.toDateString()) return 'Today ' + t;
    return d.getDate() + ' ' + MONTHS[d.getMonth()] + ' ' + t;
  }
  function isImg(n) { return /\.(jpe?g|png|gif|webp|bmp)$/i.test(n); }
  function count(obj) { var n = 0; for (var k in obj) if (obj.hasOwnProperty(k)) n++; return n; }

  function req(method, url, body, timeout, cb) {
    var x = new XMLHttpRequest(), done = false;
    function finish(status, data) { if (done) return; done = true; cb(status, data); }
    try {
      x.open(method, url, true);
      x.timeout = timeout;
      if (body) x.setRequestHeader('Content-Type', 'text/plain');
      x.onload = function () {
        var d = null;
        try { d = JSON.parse(x.responseText); } catch (e) {}
        finish(x.status, d);
      };
      x.onerror = function () { finish(0, null); };
      x.ontimeout = function () { finish(0, null); };
      x.send(body || null);
    } catch (e) { finish(0, null); }
    setTimeout(function () { try { x.abort(); } catch (e) {} finish(0, null); }, timeout + 500);
  }

  // ---------- webOS system calls ----------
  var bridges = [];
  function luna(uri, params, cb) {
    if (!window.PalmServiceBridge) { if (cb) cb(null); return; }
    var b = new window.PalmServiceBridge();
    bridges.push(b); // keep a reference until it answers
    b.onservicecallback = function (msg) {
      bridges.splice(bridges.indexOf(b), 1);
      var r = null;
      try { r = JSON.parse(msg); } catch (e) {}
      if (cb) cb(r);
    };
    b.call(uri, JSON.stringify(params || {}));
  }

  function loadTVInfo(cb) {
    var pending = 2;
    function step() { if (--pending === 0) cb(); }
    luna('luna://com.palm.connectionmanager/getStatus', {}, function (r) {
      if (r) {
        var w = r.wired, wf = r.wifi;
        if (w && w.state === 'connected' && w.ipAddress) S.tvIP = w.ipAddress;
        else if (wf && wf.state === 'connected' && wf.ipAddress) S.tvIP = wf.ipAddress;
      }
      step();
    });
    luna('luna://com.webos.service.tv.systemproperty/getSystemInfo', { keys: ['modelName'] }, function (r) {
      if (r && r.modelName) S.tvName = 'LG TV ' + r.modelName;
      step();
    });
  }

  function openInBrowser(url) {
    if (!window.PalmServiceBridge) { window.open(url, '_blank'); return; } // testing on a computer
    luna('luna://com.webos.applicationManager/launch',
      { id: 'com.webos.app.browser', params: { target: url } },
      function (r) {
        if (!r || r.returnValue === false) {
          showMessage('Could not open the TV browser',
            'Open the Web Browser app on the TV and go to:<br><b class="mono">' + esc(url.split('?')[0]) + '</b>',
            [{ label: 'OK' }]);
        }
      });
  }

  function exitApp() { window.close(); }

  // ---------- saved pairing ----------
  function loadPair() {
    try {
      var p = JSON.parse(localStorage.getItem(STORE) || 'null');
      if (p && p.host && p.token) { S.host = p.host; S.token = p.token; S.pc = p.pc; return true; }
    } catch (e) {}
    return false;
  }
  function loadPairs() {
    try { S.pairs = JSON.parse(localStorage.getItem(PAIRS) || '{}') || {}; } catch (e) { S.pairs = {}; }
    if (S.pc && S.token && !S.pairs[S.pc]) S.pairs[S.pc] = { host: S.host, token: S.token };
  }
  function savePair() {
    localStorage.setItem(STORE, JSON.stringify({ host: S.host, token: S.token, pc: S.pc }));
    if (S.pc) S.pairs[S.pc] = { host: S.host, token: S.token };
    localStorage.setItem(PAIRS, JSON.stringify(S.pairs));
  }
  function forgetPair() {
    localStorage.removeItem(STORE);
    if (S.pc) delete S.pairs[S.pc];
    localStorage.setItem(PAIRS, JSON.stringify(S.pairs));
    S.token = null;
  }

  // ---------- focus / remote navigation ----------
  var cur = null;

  function visible(el) {
    if (el.disabled || el.offsetParent === null) return false;
    var ov = $('overlay');
    return ov.hidden || ov.contains(el);
  }
  function focusables() {
    var all = document.querySelectorAll('.f'), out = [];
    for (var i = 0; i < all.length; i++) if (visible(all[i])) out.push(all[i]);
    return out;
  }
  function setFocus(el) {
    if (cur) cur.className = cur.className.replace(/\s*\bfocus\b/g, '');
    cur = el;
    if (!el) return;
    el.className += ' focus';
    // keep focused file row on screen
    var box = $('fileList');
    if (box.contains(el)) {
      var top = el.offsetTop, bottom = top + el.offsetHeight;
      if (top < box.scrollTop) box.scrollTop = top;
      else if (bottom > box.scrollTop + box.clientHeight) box.scrollTop = bottom - box.clientHeight;
    }
  }
  function focusFirst(preferId) {
    var el = preferId && $(preferId);
    if (el && visible(el)) { setFocus(el); return; }
    var f = focusables();
    setFocus(f.length ? f[0] : null);
  }
  function move(dir) {
    var list = focusables();
    if (!cur || list.indexOf(cur) < 0) { focusFirst(); return; }
    var r = cur.getBoundingClientRect();
    var cx = r.left + r.width / 2, cy = r.top + r.height / 2;
    var best = null, bestScore = Infinity;
    for (var i = 0; i < list.length; i++) {
      var el = list[i];
      if (el === cur) continue;
      var e = el.getBoundingClientRect();
      var ex = e.left + e.width / 2, ey = e.top + e.height / 2;
      var main, side;
      if (dir === 'left' || dir === 'right') {
        main = dir === 'right' ? e.left - r.right : r.left - e.right;
        if ((dir === 'right' && ex <= cx + 2) || (dir === 'left' && ex >= cx - 2)) continue;
        side = (e.bottom > r.top && e.top < r.bottom) ? 0 : Math.abs(ey - cy);
      } else {
        main = dir === 'down' ? e.top - r.bottom : r.top - e.bottom;
        if ((dir === 'down' && ey <= cy + 2) || (dir === 'up' && ey >= cy - 2)) continue;
        side = (e.right > r.left && e.left < r.right) ? 0 : Math.abs(ex - cx);
      }
      var score = Math.max(main, 0) + side * 3;
      if (score < bestScore) { bestScore = score; best = el; }
    }
    if (best) setFocus(best);
  }

  document.addEventListener('mouseover', function (e) {
    var el = e.target;
    while (el && el !== document && !(el.className && /\bf\b/.test(el.className))) el = el.parentNode;
    if (el && el !== document && visible(el)) setFocus(el);
  });

  document.addEventListener('keydown', function (e) {
    var k = e.keyCode;
    if (k >= 37 && k <= 40) {
      e.preventDefault();
      move({ 37: 'left', 38: 'up', 39: 'right', 40: 'down' }[k]);
      return;
    }
    if (k === 13) { e.preventDefault(); if (cur && !cur.disabled) cur.click(); return; }
    if (k === 461 || k === 27 || (k === 8 && S.screen !== 'manual' && S.screen !== 'pair')) {
      e.preventDefault(); goBack(); return;
    }
    // Number keys on the remote (and keyboard) for address / PIN entry
    var digit = (k >= 48 && k <= 57) ? k - 48 : (k >= 96 && k <= 105) ? k - 96 : -1;
    if (S.screen === 'pair') {
      if (digit >= 0) { e.preventDefault(); pinKey(String(digit)); }
      else if (k === 8) { e.preventDefault(); pinKey('del'); }
    } else if (S.screen === 'manual') {
      if (digit >= 0) { e.preventDefault(); addrKey(String(digit)); }
      else if (k === 190 || k === 110) { e.preventDefault(); addrKey('.'); }
      else if (k === 8) { e.preventDefault(); addrKey('del'); }
    }
  });

  // ---------- screens ----------
  function show(name, focusId) {
    var all = document.querySelectorAll('.screen');
    for (var i = 0; i < all.length; i++) all[i].className = 'screen';
    $('scr-' + name).className = 'screen show';
    S.screen = name;
    focusFirst(focusId);
  }
  function setStatus(cls, text) { var s = $('status'); s.className = 'status ' + cls; s.textContent = text; }

  function showMessage(title, html, buttons) {
    $('ovTitle').textContent = title;
    $('ovText').innerHTML = html;
    var box = $('ovButtons');
    box.innerHTML = '';
    for (var i = 0; i < buttons.length; i++) {
      (function (b, first) {
        var el = document.createElement('button');
        el.className = 'f' + (first ? ' primary' : '');
        el.textContent = b.label;
        el.onclick = function () { closeMessage(); if (b.action) b.action(); };
        box.appendChild(el);
      })(buttons[i], i === 0);
    }
    S.prevFocus = cur;
    $('overlay').hidden = false;
    focusFirst();
  }
  function closeMessage() {
    $('overlay').hidden = true;
    if (S.prevFocus && visible(S.prevFocus)) setFocus(S.prevFocus); else focusFirst();
  }

  function goBack() {
    if (!$('overlay').hidden) { closeMessage(); return; }
    if (S.screen === 'manual' || S.screen === 'pair') { startScan(S.choosing); return; }
    if (S.screen === 'scan' && S.choosing && S.token) { openFiles(); return; }
    if (S.screen === 'files') {
      showMessage('Exit WiFi Transfer?', 'Files keep downloading in the TV browser if any are in progress.',
        [{ label: 'Exit', action: exitApp }, { label: 'Stay' }]);
      return;
    }
    exitApp();
  }

  // ---------- 1. scan ----------
  var scanGen = 0;

  // A probe we give up on keeps its connection attempt open inside the browser
  // until the network itself gives up (about 3 s on Linux/webOS, up to 75 s on
  // other systems). Browsers allow about 256 open attempts; once they're used
  // up, every new request (including the one to the real PC) just waits in a
  // queue. So remember recent give-ups, across searches, and stay under budget.
  var PROBE_TIMEOUT = 3000, LINGER_MS = 80000, SOCKET_BUDGET = 190;
  var gaveUp = [];
  function lingering() {
    var cutoff = Date.now() - LINGER_MS;
    while (gaveUp.length && gaveUp[0] < cutoff) gaveUp.shift();
    return gaveUp.length;
  }

  // Finds this TV's IPv4 address with WebRTC, for when the system call fails.
  function webrtcIP(cb) {
    var PC = window.RTCPeerConnection || window.webkitRTCPeerConnection;
    if (!PC) { cb(null); return; }
    var done = false, pc;
    function finish(ip) { if (done) return; done = true; try { pc.close(); } catch (e) {} cb(ip); }
    try {
      pc = new PC({ iceServers: [] });
      pc.createDataChannel('x');
      pc.onicecandidate = function (e) {
        var m = e && e.candidate && /(\d+\.\d+\.\d+\.\d+)/.exec(e.candidate.candidate);
        if (m && /^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(m[1])) finish(m[1]);
      };
      var offer = pc.createOffer(function (o) { pc.setLocalDescription(o); }, function () { finish(null); });
      if (offer && offer.then) offer.then(function (o) { pc.setLocalDescription(o); }, function () { finish(null); });
    } catch (e) { finish(null); return; }
    setTimeout(function () { finish(null); }, 1500);
  }

  // choosing = true when the user asked to pick a PC (Change PC / Search again).
  function startScan(choosing) {
    S.choosing = choosing === true;
    var gen = ++scanGen;
    stopPolling();
    setStatus('', '');
    show('scan', 'btnRescan');
    $('found').innerHTML = '';
    $('scanBar').style.width = '0';
    $('scanPct').textContent = '';
    $('scanText').textContent = 'Looking for your PC\u2026';

    var forced = /[?&]subnet=([\d.]+)/.exec(location.search); // for testing off-TV
    if (forced) { scanSubnet(gen, forced[1]); return; }
    if (S.tvIP) { scanSubnet(gen, S.tvIP.split('.').slice(0, 3).join('.')); return; }
    webrtcIP(function (ip) {
      if (gen !== scanGen) return;
      if (ip) { S.tvIP = ip; scanSubnet(gen, ip.split('.').slice(0, 3).join('.')); }
      else scanSubnet(gen, null);
    });
  }

  function scanSubnet(gen, prefix) {
    var found = $('found');
    var hosts = [], seen = {};
    function add(h) { if (h && !seen[h]) { seen[h] = true; hosts.push(h); } }
    // PCs this TV has paired with before go first, so they show up at once.
    add(S.host);
    for (var name in S.pairs) if (S.pairs.hasOwnProperty(name)) add(S.pairs[name].host);
    var guess = prefix || '192.168.1';
    for (var i = 1; i < 255; i++) add(guess + '.' + i + ':' + PORT);
    $('scanText').textContent = (S.choosing ? 'Looking for PCs on ' : 'Looking for your PC on ') + guess + '.x\u2026';
    var next = 0, active = 0, doneCount = 0, results = 0, LIMIT = 40, waiting = false;

    function launch() {
      if (gen !== scanGen) return;
      while (active < LIMIT && next < hosts.length && active + lingering() < SOCKET_BUDGET) {
        probe(hosts[next++]);
      }
      if (next < hosts.length && active < LIMIT && !waiting) {
        // Over budget: wait for old connection attempts to expire.
        waiting = true;
        setTimeout(function () { waiting = false; launch(); }, 1000);
      }
      if (active === 0 && next >= hosts.length) finished();
    }
    function probe(host) {
      active++;
      var t0 = Date.now();
      req('GET', 'http://' + host + '/api/hello', null, PROBE_TIMEOUT, function (status, d) {
        if (status === 0 && Date.now() - t0 >= PROBE_TIMEOUT - 100) gaveUp.push(Date.now());
        if (gen !== scanGen) return;
        active--; doneCount++;
        $('scanBar').style.width = Math.round(doneCount / hosts.length * 100) + '%';
        $('scanPct').textContent = Math.round(doneCount / hosts.length * 100) + '%';
        if (status === 200 && d && d.app === SIG) foundPC(host, d.name);
        launch();
      });
    }
    function foundPC(host, name) {
      results++;
      // Previously paired PC that moved to a new address: reconnect silently,
      // unless the user is choosing a PC.
      if (!S.choosing && S.token && name === S.pc) {
        tryToken(host, function (ok) {
          if (ok && gen === scanGen) { scanGen++; S.host = host; savePair(); openFiles(); }
        });
      }
      var b = document.createElement('button');
      b.className = 'f item';
      b.innerHTML = '<div class="grow"><div class="name">' + esc(name) + '</div><div class="meta mono">' + esc(host) + '</div></div>' +
        '<span class="go">' + (S.token && name === S.pc ? 'Current' : S.pairs[name] ? 'Connect' : 'Pair') + ' &rsaquo;</span>';
      b.onclick = function () { scanGen++; choosePC(host, name); };
      $('found').appendChild(b);
      if (results === 1) setFocus(b);
    }
    function finished() {
      if (gen !== scanGen) return;
      $('scanBar').style.width = '100%';
      $('scanPct').textContent = '';
      $('scanText').textContent = results
        ? (S.choosing && S.token ? 'Select a PC. Press Back to stay on ' + S.pc + '.' : 'Select your PC.')
        : prefix
          ? 'No PC found. Make sure WiFi Transfer is open on the PC, then search again.'
          : 'No PC found. Choose \u201cType the PC address\u201d and enter the address shown on the PC.';
      if (!results) focusFirst(prefix ? 'btnRescan' : 'btnManual');
    }
    launch();
  }

  function tryToken(host, cb) {
    req('GET', 'http://' + host + '/api/tv/files?t=' + encodeURIComponent(S.token), null, 3000, function (st) { cb(st === 200); });
  }

  function choosePC(host, name) {
    var saved = S.pairs[name];
    if (saved && saved.token) {
      var prev = { host: S.host, token: S.token, pc: S.pc };
      S.token = saved.token;
      tryToken(host, function (ok) {
        if (ok) { S.host = host; S.pc = name; savePair(); openFiles(); return; }
        // That PC forgot this TV: pair again, but keep the current PC until it works.
        delete S.pairs[name];
        S.host = prev.host; S.token = prev.token; S.pc = prev.pc;
        startPair(host, name);
      });
      return;
    }
    startPair(host, name);
  }

  // ---------- 2. manual address ----------
  function buildPad(el, keys, onKey) {
    el.innerHTML = '';
    for (var i = 0; i < keys.length; i++) {
      (function (k) {
        var b = document.createElement('button');
        b.className = 'f' + (k.cls ? ' ' + k.cls : '');
        b.innerHTML = k.label;
        if (k.id) b.id = k.id;
        b.onclick = function () { onKey(k.key); };
        el.appendChild(b);
      })(keys[i]);
    }
  }
  function digitKeys() {
    return [1, 2, 3, 'del', 4, 5, 6, 'x', 7, 8, 9, 'y'].map(function (k) {
      return k === 'del' ? { key: 'del', label: '&#9003;', cls: 'word' } : { key: String(k), label: String(k) };
    });
  }

  function startManual() {
    scanGen++;
    S.addr = S.tvIP ? S.tvIP.split('.').slice(0, 3).join('.') + '.' : '';
    var keys = digitKeys();
    keys[7] = { key: '.', label: '.' };
    keys[11] = { key: ':', label: ':' };
    keys.push({ key: '0', label: '0' }, { key: 'back', label: 'Back', cls: 'word' }, { key: 'go', label: 'Connect', cls: 'wide primary', id: 'addrGo' });
    buildPad($('addrPad'), keys, addrKey);
    $('manualErr').textContent = '';
    renderAddr();
    show('manual', 'addrGo');
  }
  function renderAddr() { $('addrEntry').textContent = S.addr; }
  function addrKey(k) {
    $('manualErr').textContent = '';
    if (k === 'del') S.addr = S.addr.slice(0, -1);
    else if (k === 'back') { startScan(S.choosing); return; }
    else if (k === 'go') { connectManual(); return; }
    else if (S.addr.length < 21) S.addr += k;
    renderAddr();
  }
  function connectManual() {
    var host = S.addr.replace(/^https?:\/\//, '').replace(/\/.*$/, '');
    if (!/^\d{1,3}(\.\d{1,3}){3}(:\d+)?$/.test(host)) { $('manualErr').textContent = 'That doesn’t look like an address. Example: 192.168.1.20'; return; }
    if (host.indexOf(':') < 0) host += ':' + PORT;
    $('manualErr').textContent = 'Connecting…';
    req('GET', 'http://' + host + '/api/hello', null, 4000, function (st, d) {
      if (st === 200 && d && d.app === SIG) { $('manualErr').textContent = ''; choosePC(host, d.name); }
      else $('manualErr').textContent = 'Couldn’t reach WiFi Transfer at ' + host + '. Is it open on the PC?';
    });
  }

  // ---------- 3. pair with PIN ----------
  var pairHost = null, pairName = null, pairing = false;

  function startPair(host, name) {
    pairHost = host; pairName = name;
    S.pin = '';
    $('pairPc').textContent = name || host;
    $('pairErr').textContent = '';
    var keys = digitKeys();
    keys[7] = { key: 'clear', label: 'Clear', cls: 'word' };
    keys[11] = { key: 'back', label: 'Back', cls: 'word' };
    keys.push({ key: '0', label: '0', id: 'pin0' }, { key: 'go', label: 'Pair', cls: 'wide primary' });
    buildPad($('pinPad'), keys, pinKey);
    renderPin();
    show('pair');
  }
  function renderPin() {
    var html = '';
    for (var i = 0; i < 6; i++) html += '<span class="' + (i === S.pin.length ? 'cur' : '') + '">' + (S.pin.charAt(i) || '') + '</span>';
    $('pinBoxes').innerHTML = html;
  }
  function pinKey(k) {
    if (pairing) return;
    $('pairErr').textContent = '';
    if (k === 'del') S.pin = S.pin.slice(0, -1);
    else if (k === 'clear') S.pin = '';
    else if (k === 'back') { startScan(S.choosing); return; }
    else if (k === 'go') { if (S.pin.length === 6) doPair(); else $('pairErr').textContent = 'The PIN has 6 digits.'; return; }
    else if (S.pin.length < 6) S.pin += k;
    renderPin();
    if (S.pin.length === 6) doPair();
  }
  function doPair() {
    pairing = true;
    $('pairErr').textContent = 'Pairing…';
    req('POST', 'http://' + pairHost + '/api/pair', JSON.stringify({ pin: S.pin, name: S.tvName }), 6000, function (st, d) {
      pairing = false;
      if (st === 200 && d && d.token) {
        S.host = pairHost; S.token = d.token; S.pc = d.pc || pairName;
        savePair();
        openFiles();
        return;
      }
      S.pin = ''; renderPin();
      $('pairErr').textContent = (d && d.error) || 'Couldn’t reach the PC. Try again.';
    });
  }

  // ---------- 4. files ----------
  var pollTimer = null;

  function stopPolling() { if (pollTimer) { clearInterval(pollTimer); pollTimer = null; } }

  function openFiles() {
    scanGen++;
    S.choosing = false;
    S.files = []; S.filesKey = ''; S.sel = {}; S.fails = 0;
    $('filesTitle').textContent = 'Files on ' + (S.pc || 'PC');
    $('fileList').innerHTML = '';
    show('files', 'btnAll');
    setStatus('on', 'Connected to ' + (S.pc || 'PC'));
    loadFiles(true);
    stopPolling();
    pollTimer = setInterval(function () {
      if (!document.hidden && !document.webkitHidden) loadFiles(false);
    }, 4000);
  }

  function loadFiles(first) {
    req('GET', 'http://' + S.host + '/api/tv/files?t=' + encodeURIComponent(S.token), null, 5000, function (st, d) {
      if (S.screen !== 'files') return;
      if (st === 401) {
        stopPolling(); forgetPair();
        showMessage('Pair again', 'This TV was unpaired on the PC. Enter the PIN again to reconnect.',
          [{ label: 'OK', action: function () { startPair(S.host, S.pc); } }]);
        return;
      }
      if (st !== 200 || !d) {
        if (++S.fails >= 2) setStatus('off', (S.pc || 'PC') + ' is not responding');
        if (first) startScan(); // PC may have a new address
        return;
      }
      S.fails = 0;
      setStatus('on', 'Connected to ' + (S.pc || 'PC'));
      var key = JSON.stringify(d.files);
      if (key === S.filesKey) return;
      S.filesKey = key;
      S.files = d.files || [];
      var still = {};
      for (var i = 0; i < S.files.length; i++) if (S.sel[S.files[i].name]) still[S.files[i].name] = true;
      S.sel = still;
      renderFiles();
    });
  }

  function renderFiles() {
    var box = $('fileList');
    var focusedName = cur && cur.getAttribute && cur.getAttribute('data-name');
    var html = '';
    for (var i = 0; i < S.files.length; i++) {
      var f = S.files[i], sel = !!S.sel[f.name];
      var ext = f.name.indexOf('.') >= 0 ? f.name.split('.').pop().slice(0, 4) : 'file';
      var thumb = isImg(f.name)
        ? '<img src="http://' + S.host + '/dl/' + encodeURIComponent(f.name) + '?inline=1&t=' + encodeURIComponent(S.token) + '&v=' + f.modified + '" alt="">'
        : esc(ext);
      html += '<button class="f item' + (sel ? ' sel' : '') + '" data-i="' + i + '" data-name="' + esc(f.name) + '">' +
        '<span class="check">' + (sel ? '&#10003;' : '') + '</span>' +
        '<span class="ext">' + thumb + '</span>' +
        '<div class="grow"><div class="name">' + esc(f.name) + '</div><div class="meta">' + fmtTime(f.modified) + '</div></div>' +
        '<span class="size">' + fmtSize(f.size) + '</span></button>';
    }
    box.innerHTML = html;
    $('noFiles').hidden = S.files.length > 0;
    box.style.display = S.files.length ? '' : 'none'; // the list box would push the message off screen
    var rows = box.querySelectorAll('.item');
    for (var j = 0; j < rows.length; j++) {
      rows[j].onclick = function () { toggle(S.files[+this.getAttribute('data-i')].name, this); };
      if (focusedName && rows[j].getAttribute('data-name') === focusedName) setFocus(rows[j]);
    }
    if (cur && !visible(cur)) focusFirst('btnAll');
    updateButtons();
  }

  function toggle(name, row) {
    if (S.sel[name]) delete S.sel[name]; else S.sel[name] = true;
    var on = !!S.sel[name];
    row.className = row.className.replace(/\s*\bsel\b/g, '') + (on ? ' sel' : '');
    row.querySelector('.check').innerHTML = on ? '&#10003;' : '';
    updateButtons();
  }

  function updateButtons() {
    var n = count(S.sel);
    var save = $('btnSave');
    save.disabled = n === 0;
    save.textContent = n > 1 ? 'Save ' + n + ' files to USB' : 'Save to USB';
    $('btnAll').textContent = n && n === S.files.length ? 'Clear selection' : 'Select all';
    $('btnAll').disabled = S.files.length === 0;
  }

  function saveSelected() {
    var names = [];
    for (var i = 0; i < S.files.length; i++) if (S.sel[S.files[i].name]) names.push(S.files[i].name);
    if (!names.length) return;
    var url = 'http://' + S.host + '/tv?t=' + encodeURIComponent(S.token);
    if (names.length === S.files.length && names.length > 1) url += '&all=1';
    else for (var j = 0; j < names.length; j++) url += '&f=' + encodeURIComponent(names[j]);
    showMessage('Opening the TV browser',
      'Choose <b>Save</b> next to each file to save it to your pen drive.<br>Press <b>Back</b> on the remote to return here when you’re done.',
      [{ label: 'Open browser', action: function () { openInBrowser(url); S.sel = {}; renderFiles(); } }, { label: 'Cancel' }]);
  }

  $('btnSave').onclick = saveSelected;
  $('btnAll').onclick = function () {
    var all = count(S.sel) === S.files.length;
    S.sel = {};
    if (!all) for (var i = 0; i < S.files.length; i++) S.sel[S.files[i].name] = true;
    renderFiles();
  };
  $('btnPc').onclick = function () {
    showMessage('Change PC?', 'This TV will look for PCs on the network again. You can pair with a different PC.',
      [{ label: 'Search for PCs', action: function () { startScan(true); } }, { label: 'Cancel' }]);
  };
  $('btnRescan').onclick = function () { startScan(S.choosing); };
  $('btnManual').onclick = startManual;

  // ---------- start ----------
  function fit() {
    var s = Math.min(window.innerWidth / 1920, window.innerHeight / 1080);
    var r = $('root');
    r.style.webkitTransformOrigin = r.style.transformOrigin = '0 0';
    r.style.webkitTransform = r.style.transform = s === 1 ? '' : 'scale(' + s + ')';
  }
  window.addEventListener('resize', fit);
  fit();

  loadTVInfo(function () {
    var paired = loadPair();
    loadPairs();
    if (paired) {
      setStatus('', 'Connecting to ' + (S.pc || 'PC') + '…');
      tryToken(S.host, function (ok) { if (ok) openFiles(); else startScan(); });
    } else {
      startScan();
    }
  });

  // Coming back from the browser: refresh right away.
  document.addEventListener('webkitvisibilitychange', function () { if (!document.webkitHidden && S.screen === 'files') loadFiles(false); });
  document.addEventListener('visibilitychange', function () { if (!document.hidden && S.screen === 'files') loadFiles(false); });
})();
