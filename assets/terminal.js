/* ThowiShell · Terminal web resiliente (xterm.js + SSE/POST)
   La sesion vive en el servidor: si se cae la red o se recarga la
   pagina se reengancha a la misma shell. La salida lleva offset
   absoluto; al reconectar se pide solo lo que falta. La entrada va
   encolada con secuencia y se reenvia sin duplicar. Reconexion
   automatica con backoff exponencial + jitter, sin limite. */
(function () {
  'use strict';

  function b64encode(str) {
    var bytes = new TextEncoder().encode(str), bin = '';
    bytes.forEach(function (b) { bin += String.fromCharCode(b); });
    return btoa(bin);
  }
  function b64decode(b64) {
    var bin = atob(b64), bytes = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
    return bytes;
  }
  function randId() {
    var a = new Uint8Array(8);
    (window.crypto || {}).getRandomValues ? crypto.getRandomValues(a)
      : a.forEach(function (_, i) { a[i] = Math.random() * 256; });
    return Array.prototype.map.call(a, function (b) {
      return ('0' + b.toString(16)).slice(-2);
    }).join('');
  }

  function mount(el, opts) {
    opts = opts || {};
    var base = (opts.base || '/terminal').replace(/\/$/, '');
    var csrf = opts.csrf || '';
    var onStatus = opts.onStatus || function () {};
    var storeKey = 'thowishell-term:' + base;

    var term = new Terminal({
      cursorBlink: true, fontSize: 14, lineHeight: 1.25,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
      scrollback: 5000, allowProposedApi: true
    });
    var fit = null;
    if (window.FitAddon && window.FitAddon.FitAddon) {
      fit = new window.FitAddon.FitAddon();
      term.loadAddon(fit);
    }
    term.open(el);
    function doFit() { if (fit) { try { fit.fit(); } catch (e) {} } }
    doFit();

    /* Indicador minimo de estado: un punto, sin texto. */
    var dot = document.createElement('div');
    dot.className = 'term-status';
    dot.setAttribute('role', 'status');
    el.appendChild(dot);
    function setStatus(estado) {
      dot.dataset.estado = estado;
      dot.title = estado === 'conectada' ? 'Conectado' : 'Reconectando';
      dot.setAttribute('aria-label', dot.title);
      onStatus(estado, sessionId);
    }

    /* Estado persistido entre recargas: sesion, cliente y secuencia
       de entrada. El offset no: al recargar, la pantalla esta vacia y
       se pide el replay completo. */
    var saved = {};
    try { saved = JSON.parse(sessionStorage.getItem(storeKey) || '{}'); } catch (e) {}
    var sessionId = saved.id || null;
    var cliente = saved.cliente || randId();
    var seq = saved.seq || 0;
    function persist() {
      try {
        sessionStorage.setItem(storeKey, JSON.stringify(
          { id: sessionId, cliente: cliente, seq: seq }));
      } catch (e) {}
    }
    persist();

    var offset = null;      // proximo byte de salida esperado
    var source = null;
    var ended = false;
    var backoff = 500;
    var retryTimer = null;
    var lastEvent = 0;

    function post(path, body) {
      return fetch(base + path, {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-TOKEN': csrf },
        body: JSON.stringify(body || {})
      });
    }

    /* Entrada encolada: un envio en vuelo, reintento con la misma
       secuencia; el servidor descarta duplicados. */
    var inputQueue = '', pendingChunk = null, sending = false, inputTimer = null;
    function queueInput(data) {
      if (inputQueue.length > 512 * 1024) return; // tope de seguridad
      inputQueue += data;
      if (!inputTimer) inputTimer = setTimeout(function () {
        inputTimer = null; flushInput();
      }, 8);
    }
    function flushInput() {
      if (sending || !sessionId) return;
      if (!pendingChunk) {
        if (!inputQueue) return;
        pendingChunk = { seq: ++seq, data: inputQueue.slice(0, 16384) };
        inputQueue = inputQueue.slice(pendingChunk.data.length);
        persist();
      }
      sending = true;
      var chunk = pendingChunk, sid = sessionId;
      post('/sesiones/' + sid + '/entrada',
        { cliente: cliente, seq: chunk.seq, data: b64encode(chunk.data) })
        .then(function (r) {
          sending = false;
          if (r.ok) { pendingChunk = null; flushInput(); }
          else if (r.status === 404 || r.status === 410) sessionGone();
          else scheduleRetry();
        })
        .catch(function () { sending = false; scheduleRetry(); });
    }

    var mods = { ctrl: false, alt: false };
    var modButtons = {};
    function setMod(name, on) {
      mods[name] = on;
      if (modButtons[name]) modButtons[name].classList.toggle('active', on);
    }
    function applyMods(data) {
      if (!mods.ctrl && !mods.alt) return data;
      var out = data;
      if (mods.ctrl && data.length === 1) {
        var code = data.toUpperCase().charCodeAt(0);
        if (code >= 64 && code <= 95) out = String.fromCharCode(code & 31);
        else if (data === ' ') out = '\x00';
      }
      if (mods.alt) out = '\x1b' + out;
      setMod('ctrl', false); setMod('alt', false);
      return out;
    }
    term.onData(function (data) { queueInput(applyMods(data)); });

    var resizeTimer = null;
    function sendResize() {
      if (!sessionId) return;
      post('/sesiones/' + sessionId + '/tamano',
        { cols: term.cols, rows: term.rows }).catch(function () {});
    }
    term.onResize(function () {
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(sendResize, 120);
    });
    if (window.ResizeObserver) new ResizeObserver(doFit).observe(el);
    window.addEventListener('resize', doFit);

    function sessionGone() {
      /* La sesion expiro o el servidor reinicio: shell nueva, y la
         entrada encolada para la vieja se descarta. */
      pendingChunk = null; inputQueue = '';
      offset = null;
      if (source) { source.close(); source = null; }
      scheduleRetry(true);
    }
    function scheduleRetry(now) {
      if (ended || retryTimer) return;
      setStatus('reconectando');
      var wait = now ? 50 : backoff + Math.random() * backoff * 0.5;
      backoff = Math.min(backoff * 2, 15000);
      retryTimer = setTimeout(function () { retryTimer = null; start(); }, wait);
    }
    function connect() {
      if (source) source.close();
      var url = base + '/sesiones/' + sessionId + '/flujo';
      if (offset !== null) url += '?desde=' + offset;
      source = new EventSource(url);
      lastEvent = Date.now();
      source.addEventListener('hola', function (ev) {
        lastEvent = Date.now();
        var h = {};
        try { h = JSON.parse(ev.data); } catch (e) {}
        if (h.truncado && offset !== null && h.desde > offset) {
          term.writeln('\r\n\x1b[38;5;244m— salida omitida —\x1b[0m');
        }
        /* El replay viene DESPUES del hola: el offset debe quedar en
           el inicio del replay (h.desde), no en h.total. Si se adelanta
           al total, el manejador de data descarta el replay por
           duplicado y el prompt ya dibujado nunca se pinta (solo se ve
           el cursor hasta dar Enter). */
        if (offset === null || h.total < offset || h.desde > offset) {
          offset = h.desde;
        }
      });
      source.addEventListener('data', function (ev) {
        lastEvent = Date.now();
        var end = parseInt(ev.lastEventId, 10);
        if (!isNaN(end) && offset !== null && end <= offset) return;
        term.write(b64decode(ev.data));
        if (!isNaN(end)) offset = end;
      });
      source.addEventListener('ping', function () { lastEvent = Date.now(); });
      source.addEventListener('end', function () { finish(); });
      source.onopen = function () {
        lastEvent = Date.now();
        backoff = 500;
        setStatus('conectada');
        sendResize();   // el tamano actual, por si cambio sin red
        flushInput();   // entrada encolada durante la caida
        term.focus();
      };
      source.onerror = function () {
        if (ended) return;
        if (source) { source.close(); source = null; }
        scheduleRetry();
      };
    }
    /* Vigilante: sin datos ni ping en 25 s, la conexion esta muerta
       aunque el navegador no lo haya notado (redes muy malas). */
    setInterval(function () {
      if (!ended && source && Date.now() - lastEvent > 25000) {
        source.close(); source = null;
        scheduleRetry(true);
      }
    }, 5000);
    window.addEventListener('online', function () {
      if (!ended && !source) scheduleRetry(true);
    });

    function finish() {
      if (ended) return;
      ended = true;
      if (source) source.close();
      sessionId = null; persist();
      setStatus('cerrada');
      term.writeln('\r\n\x1b[38;5;244m— sesión terminada —\x1b[0m');
    }
    function start() {
      if (ended) return;
      doFit();
      post('/sesiones', { id: sessionId || '', cols: term.cols, rows: term.rows })
        .then(function (r) {
          if (!r.ok) throw new Error('HTTP ' + r.status);
          return r.json();
        })
        .then(function (d) {
          if (!d.resumed && d.id !== sessionId) {
            term.clear();
            offset = null;
            pendingChunk = null; inputQueue = '';
          }
          sessionId = d.id;
          persist();
          connect();
        })
        .catch(function () { scheduleRetry(); });
    }

    /* Teclas extra estilo Termux para movil: barra sobre el teclado
       con paginas deslizables y CTRL/ALT pegajosos. */
    function buildExtraKeys() {
      var touch = window.matchMedia && window.matchMedia('(pointer: coarse)').matches;
      if (opts.extraKeys === false || !touch || !el.parentElement) return null;
      var ESC = '\x1b';
      var pages = [
        [['ESC', ESC], ['TAB', '\t'], ['CTRL', null, 'ctrl'], ['ALT', null, 'alt'],
         ['-', '-'], ['↓', ESC + '[B', null, true], ['↑', ESC + '[A', null, true]],
        [['/', '/'], ['HOME', ESC + '[H'], ['←', ESC + '[D', null, true],
         ['→', ESC + '[C', null, true], ['END', ESC + '[F'], ['PGUP', ESC + '[5~'], ['PGDN', ESC + '[6~']],
        [['|', '|'], ['~', '~'], ['`', '`'], ['$', '$'], ['&', '&'], [';', ';'], [':', ':'],
         ['*', '*'], ['?', '?'], ['(', '('], [')', ')'], ['[', '['], [']', ']'], ['{', '{']],
        [['}', '}'], ['<', '<'], ['>', '>'], ['\\', '\\'], ['"', '"'], ["'", "'"],
         ['F1', ESC + 'OP'], ['F2', ESC + 'OQ'], ['F3', ESC + 'OR'], ['F4', ESC + 'OS'],
         ['F5', ESC + '[15~'], ['F6', ESC + '[17~'], ['F7', ESC + '[18~'], ['F8', ESC + '[19~']],
        [['F9', ESC + '[20~'], ['F10', ESC + '[21~'], ['F11', ESC + '[23~'], ['F12', ESC + '[24~'],
         ['INS', ESC + '[2~'], ['DEL', ESC + '[3~']]
      ];
      var bar = document.createElement('div');
      bar.className = 'tk-keys';
      bar.setAttribute('aria-label', 'Teclas extra de terminal');
      var track = document.createElement('div');
      track.className = 'tk-keys-track';
      pages.forEach(function (keys) {
        var page = document.createElement('div');
        page.className = 'tk-keys-page';
        keys.forEach(function (k) {
          var btn = document.createElement('button');
          btn.type = 'button';
          btn.className = 'tk-key' + (k[2] ? ' mod' : '');
          btn.textContent = k[0];
          btn.setAttribute('aria-label', 'Tecla ' + k[0]);
          if (k[2]) modButtons[k[2]] = btn;
          var repeat = null, delay = null;
          function press() {
            if (k[2]) { setMod(k[2], !mods[k[2]]); return; }
            queueInput(applyMods(k[1]));
          }
          btn.addEventListener('pointerdown', function (e) {
            e.preventDefault();
            press();
            if (k[3]) {
              delay = setTimeout(function () { repeat = setInterval(press, 60); }, 420);
            }
          });
          ['pointerup', 'pointerleave', 'pointercancel'].forEach(function (ev) {
            btn.addEventListener(ev, function () {
              clearTimeout(delay); clearInterval(repeat);
            });
          });
          page.appendChild(btn);
        });
        track.appendChild(page);
      });
      var dots = document.createElement('div');
      dots.className = 'tk-keys-dots';
      pages.forEach(function (_, i) {
        var d = document.createElement('span');
        if (i === 0) d.className = 'on';
        dots.appendChild(d);
      });
      function syncHeight() {
        var i = Math.round(track.scrollLeft / Math.max(1, track.clientWidth));
        var page = track.children[i];
        if (page) track.style.height = page.offsetHeight + 'px';
        Array.prototype.forEach.call(dots.children, function (d, j) {
          d.classList.toggle('on', j === i);
        });
        return i;
      }
      track.addEventListener('scroll', syncHeight, { passive: true });
      window.addEventListener('resize', syncHeight);
      bar.appendChild(track);
      bar.appendChild(dots);
      el.parentElement.appendChild(bar);

      var vv = window.visualViewport;
      function place() {
        var kb = vv ? Math.max(0, window.innerHeight - vv.height - vv.offsetTop) : 0;
        var open = kb > 80;
        bar.classList.toggle('show', open);
        bar.style.bottom = kb + 'px';
        if (open) syncHeight();
        document.documentElement.style.setProperty('--tk-kb',
          open ? (kb + bar.offsetHeight) + 'px' : '0px');
      }
      if (vv) { vv.addEventListener('resize', place); vv.addEventListener('scroll', place); }
      window.addEventListener('resize', place);
      place();
      return bar;
    }
    buildExtraKeys();

    setStatus('reconectando');
    start();

    return {
      term: term,
      fit: doFit,
      nueva: function () {
        var old = sessionId;
        if (source) source.close();
        if (old) post('/sesiones/' + old + '/cerrar', {}).catch(function () {});
        sessionId = null; offset = null;
        pendingChunk = null; inputQueue = '';
        persist();
        term.clear();
        ended = false;
        start();
      },
      cerrar: function () {
        var old = sessionId;
        if (old) post('/sesiones/' + old + '/cerrar', {}).then(finish).catch(finish);
        else finish();
      },
      limpiar: function () { term.clear(); term.focus(); },
      enfocar: function () { term.focus(); },
      enviar: function (data) { queueInput(applyMods(String(data))); }
    };
  }

  window.ThowiTerminal = { mount: mount };

  // Auto-montaje en la pagina de terminal: #term con data-csrf.
  var el = document.getElementById('term');
  if (el && el.dataset.csrf !== undefined) {
    window.__thowiTerm = mount(el, { base: '/terminal', csrf: el.dataset.csrf });
    if (window.__thowiPaintTheme) window.__thowiPaintTheme();
  }
})();
